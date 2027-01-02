import { expect, test } from "@playwright/test";
import { readFile } from "node:fs/promises";
import { loginThroughPds } from "./login";

// app.bsky.video.*, called the way Bluesky's social-app does when this node is
// its video service: upload limits, a raw upload, job polling, then a post
// embedding the returned blob, played back from /watch/{did}/{cid}. The node
// publishes with the user's OAuth session, so log in first. Backend-only:
// there is no Streamplace app surface, so there is no mobile counterpart.
const HTTPS_URL = process.env.SERVER_HTTPS_URL;

test.skip(!HTTPS_URL, "harness started without its HTTPS hostnames");

test("bsky-video: upload a video, embed it in a post, and play it from /watch", async ({
  page,
}) => {
  test.setTimeout(180_000);
  await loginThroughPds(page);
  const video = (await readFile(process.env.E2E_FIXTURE_MP4!)).toString(
    "base64",
  );

  const result = await page.evaluate(
    async ({ pdsUrl, handle, password, did, video }) => {
      const nodeDid = (await (await fetch("/.well-known/did.json")).json()).id;
      const pds = (path: string, init?: RequestInit) =>
        fetch(`${pdsUrl}/xrpc/${path}`, init).then(async (res) => {
          if (!res.ok) throw new Error(`${path}: ${await res.text()}`);
          return res.json();
        });
      const session = await pds("com.atproto.server.createSession", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ identifier: handle, password }),
      });
      const auth = { Authorization: `Bearer ${session.accessJwt}` };
      const serviceAuth = async (aud: string, lxm: string) =>
        (
          await pds(
            `com.atproto.server.getServiceAuth?${new URLSearchParams({ aud, lxm, exp: `${Math.floor(Date.now() / 1000) + 1800}` })}`,
            { headers: auth },
          )
        ).token;

      const limitsToken = await serviceAuth(
        nodeDid,
        "app.bsky.video.getUploadLimits",
      );
      const limits = await (
        await fetch("/xrpc/app.bsky.video.getUploadLimits", {
          headers: { Authorization: `Bearer ${limitsToken}` },
        })
      ).json();

      // The upload token is for the user's PDS, as the client mints it. The
      // harness's DID documents name the PDS by its HTTPS hostname.
      const uploadToken = await serviceAuth(
        `did:web:${new URL(pdsUrl).hostname}`,
        "com.atproto.repo.uploadBlob",
      );
      const bytes = Uint8Array.from(atob(video), (c) => c.charCodeAt(0));
      const upload = await (
        await fetch(
          `/xrpc/app.bsky.video.uploadVideo?${new URLSearchParams({ did, name: "e2e.mp4" })}`,
          {
            method: "POST",
            headers: {
              "Content-Type": "video/mp4",
              Authorization: `Bearer ${uploadToken}`,
            },
            body: bytes,
          },
        )
      ).json();

      let job = upload;
      const deadline = Date.now() + 120_000;
      while (
        upload.jobId &&
        job.state !== "JOB_STATE_COMPLETED" &&
        job.state !== "JOB_STATE_FAILED" &&
        Date.now() < deadline
      ) {
        await new Promise((resolve) => setTimeout(resolve, 1000));
        job = (
          await (
            await fetch(
              `/xrpc/app.bsky.video.getJobStatus?jobId=${upload.jobId}`,
            )
          ).json()
        ).jobStatus;
      }
      if (job.state !== "JOB_STATE_COMPLETED") {
        return { limits, upload, job };
      }

      await pds("com.atproto.repo.createRecord", {
        method: "POST",
        headers: { ...auth, "Content-Type": "application/json" },
        body: JSON.stringify({
          repo: did,
          collection: "app.bsky.feed.post",
          record: {
            $type: "app.bsky.feed.post",
            text: "e2e video",
            createdAt: new Date().toISOString(),
            embed: { $type: "app.bsky.embed.video", video: job.blob },
          },
        }),
      });
      const cid = job.blob.ref.$link;
      const pdsBlob = await fetch(
        `${pdsUrl}/xrpc/com.atproto.sync.getBlob?${new URLSearchParams({ did, cid })}`,
      );
      const pdsBlobSize = (await pdsBlob.arrayBuffer()).byteLength;

      // Playback by (did, cid), as an AppView's playlist URL addresses it.
      const watch = `/watch/${encodeURIComponent(did)}/${cid}`;
      const master = await (await fetch(`${watch}/playlist.m3u8`)).text();
      const variant = master
        .split("\n")
        .find((line) => line && !line.startsWith("#"))!;
      const media = await (await fetch(variant)).text();
      const lines = media.split("\n");
      const rangeLine = lines.find((line) =>
        line.startsWith("#EXT-X-BYTERANGE:"),
      );
      if (!rangeLine) {
        return { limits, upload, job, pdsBlobSize, master, media };
      }
      const range = rangeLine
        .slice("#EXT-X-BYTERANGE:".length)
        .split("@")
        .map(Number);
      const segmentURL = lines.find(
        (line, i) => i > 0 && lines[i - 1].startsWith("#EXT-X-BYTERANGE:"),
      )!;
      const segment = new Uint8Array(
        await (
          await fetch(segmentURL, {
            headers: { Range: `bytes=${range[1]}-${range[1] + range[0] - 1}` },
          })
        ).arrayBuffer(),
      );
      const thumbnail = new Image();
      thumbnail.src = `${watch}/thumbnail.jpg`;
      await thumbnail.decode();

      return {
        limits,
        upload,
        job,
        pdsBlobSize,
        master,
        segmentLength: segment.length,
        segmentHasMoof: new TextDecoder("latin1")
          .decode(segment)
          .includes("moof"),
        thumbnailWidth: thumbnail.naturalWidth,
      };
    },
    {
      pdsUrl: process.env.PDS_HTTPS_URL!,
      handle: process.env.ACCOUNT_HANDLE!,
      password: process.env.ACCOUNT_PASSWORD!,
      did: process.env.ACCOUNT_DID!,
      video,
    },
  );

  expect(result.limits.canUpload).toBe(true);
  expect(result.upload.jobId, JSON.stringify(result)).toBeTruthy();
  expect(result.job.state, JSON.stringify(result.job)).toBe(
    "JOB_STATE_COMPLETED",
  );
  expect(result.job.blob.mimeType).toBe("video/mp4");
  expect(result.pdsBlobSize).toBe(result.job.blob.size);
  expect(result.master).toContain("#EXT-X-STREAM-INF:");
  expect(result.master).toContain("#EXT-X-MEDIA:TYPE=AUDIO");
  expect(result.segmentHasMoof, JSON.stringify(result)).toBe(true);
  expect(result.thumbnailWidth).toBeGreaterThan(0);
});
