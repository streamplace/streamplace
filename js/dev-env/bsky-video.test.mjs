import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { readFile, rename, writeFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import test from "node:test";
import { setTimeout as sleep } from "node:timers/promises";
import { promisify } from "node:util";

const exec = promisify(execFile);
const {
  ACCOUNT_DID: did,
  PDS_HTTP_URL: pds,
  SERVER_URL: origin,
  SP_E2E_BSKY_VIDEO_CONFIG: configPath,
} = process.env;
const limitsMethod = "app.bsky.video.getUploadLimits";
const blobMethod = "com.atproto.repo.uploadBlob";

function rpc(host, method, query = {}) {
  const url = new URL(`/xrpc/${method}`, host);
  url.search = new URLSearchParams(query);
  return url;
}

async function ok(response, status) {
  if (!response.ok || (status !== undefined && response.status !== status)) {
    assert.fail(
      `${response.url}: ${response.status}: ${await response.text()}`,
    );
  }
  return response;
}

function postJson(body, token) {
  return {
    method: "POST",
    headers: {
      "content-type": "application/json",
      ...(token && { authorization: `Bearer ${token}` }),
    },
    body: JSON.stringify(body),
  };
}

async function probe(input) {
  const { stdout } = await exec(
    "ffprobe",
    [
      "-v",
      "error",
      "-count_frames",
      "-show_entries",
      "stream=codec_type,codec_name,height,nb_read_frames",
      "-of",
      "json",
      `${input}`,
    ],
    { timeout: 20000 },
  );
  const { streams } = JSON.parse(stdout);
  assert.ok(
    streams.some((s) => s.codec_type === "video" && +s.nb_read_frames > 0),
    `no playable video: ${input}`,
  );
  return streams;
}

// An origin can hold the first request or return a retryable miss. Never let a
// CDN retain a partial or negative response while the source is being rendered.
async function asset(url, lazy = false) {
  const deadline = Date.now() + 45000;
  for (;;) {
    const res = await fetch(url);
    if (lazy && res.status === 503 && Date.now() < deadline) {
      assert.match(res.headers.get("cache-control") ?? "", /no-store/i);
      await res.arrayBuffer();
      await sleep(250);
      continue;
    }
    await ok(res);
    assert.equal(res.headers.get("access-control-allow-origin"), "*");
    assert.match(res.headers.get("cache-control") ?? "", /immutable/i);
    return res;
  }
}

async function playback(base, work, { lazy = false, heights = [] } = {}) {
  const master = new URL("playlist.m3u8", base);
  const manifest = await (await asset(master, lazy)).text();
  assert.match(manifest, /^#EXTM3U/);
  await probe(master);
  const variants = [
    ...manifest.matchAll(/^#EXT-X-STREAM-INF:[^\n]*\n([^#\s][^\r\n]*)/gm),
  ];
  assert.ok(variants.length > 0, manifest);
  const measured = new Set();
  for (const [, uri] of variants) {
    const url = new URL(uri, master);
    const list = await (await asset(url)).text();
    assert.match(list, /#EXT-X-ENDLIST/);
    const segmentUri = list
      .split(/\r?\n/)
      .find((line) => line && !line.startsWith("#"));
    assert.ok(segmentUri, list);
    const segmentUrl = new URL(segmentUri, url);
    const segment = Buffer.from(await (await asset(segmentUrl)).arrayBuffer());
    const range = await ok(
      await fetch(segmentUrl, { headers: { range: "bytes=0-15" } }),
      206,
    );
    assert.equal(
      range.headers.get("content-range"),
      `bytes 0-15/${segment.length}`,
    );
    assert.deepEqual(
      Buffer.from(await range.arrayBuffer()),
      segment.subarray(0, 16),
    );
    // fMP4 needs its init section; plain TS segments can be probed on their own.
    const initUri = list.match(/^#EXT-X-MAP:[^\n]*?URI="([^"]+)"/m)?.[1];
    const init =
      initUri && (await (await asset(new URL(initUri, url))).arrayBuffer());
    const file = join(work, "segment.bin");
    await writeFile(
      file,
      init ? Buffer.concat([Buffer.from(init), segment]) : segment,
    );
    for (const input of [file, url]) {
      const video = (await probe(input)).find((s) => s.codec_type === "video");
      assert.equal(video.codec_name, "h264");
      measured.add(video.height);
    }
  }
  for (const height of heights)
    assert.ok(measured.has(height), `missing playable ${height}p variant`);
  const thumbnail = new URL("thumbnail.jpg", base);
  const jpg = await asset(thumbnail);
  assert.match(jpg.headers.get("content-type") ?? "", /^image\/jpeg/i);
  await jpg.arrayBuffer();
  assert.equal((await probe(thumbnail))[0].codec_name, "mjpeg");
}

test(
  "video upload, PDS publication, origin playback and takedown",
  { timeout: 180000 },
  async () => {
    const cfg = JSON.parse(await readFile(configPath, "utf8"));
    const work = dirname(configPath);
    const login = await ok(
      await fetch(
        rpc(pds, "com.atproto.server.createSession"),
        postJson({
          identifier: process.env.ACCOUNT_HANDLE,
          password: process.env.ACCOUNT_PASSWORD,
        }),
      ),
    );
    const { accessJwt } = await login.json();
    const authorization = `Bearer ${accessJwt}`;
    async function serviceAuth(aud, lxm, extra = {}) {
      const res = await ok(
        await fetch(
          rpc(pds, "com.atproto.server.getServiceAuth", { aud, lxm, ...extra }),
          { headers: { authorization } },
        ),
      );
      return `Bearer ${(await res.json()).token}`;
    }
    async function limits() {
      const authorization = await serviceAuth(cfg.did, limitsMethod);
      return (
        await ok(
          await fetch(rpc(origin, limitsMethod), {
            headers: { authorization },
          }),
        )
      ).json();
    }
    async function upload(name, type, body) {
      const aud = `did:web:${new URL(process.env.PDS_HTTPS_URL).hostname}`;
      const authorization = await serviceAuth(aud, blobMethod, {
        exp: Math.floor(Date.now() / 1000) + 1800,
      });
      return fetch(rpc(origin, "app.bsky.video.uploadVideo", { did, name }), {
        method: "POST",
        headers: { authorization, "content-type": type },
        body,
      });
    }
    async function poll(jobId) {
      const url = rpc(origin, "app.bsky.video.getJobStatus", { jobId });
      const deadline = Date.now() + 45000;
      for (;;) {
        const { jobStatus: job } = await (await ok(await fetch(url))).json();
        assert.equal(job.jobId, jobId);
        assert.equal(job.did, did);
        assert.notEqual(job.state, "JOB_STATE_FAILED", JSON.stringify(job));
        if (job.state === "JOB_STATE_COMPLETED") return job.blob;
        assert.ok(Date.now() < deadline, JSON.stringify(job));
        await sleep(250);
      }
    }
    async function publish(blob) {
      // uploadBlob is untethered until a real repo record references the BlobRef.
      await ok(
        await fetch(
          rpc(pds, "com.atproto.repo.createRecord"),
          postJson(
            {
              repo: did,
              collection: "app.bsky.feed.post",
              validate: false,
              record: {
                $type: "app.bsky.feed.post",
                text: "Video fixture",
                createdAt: new Date().toISOString(),
                embed: { $type: "app.bsky.embed.video", video: blob },
              },
            },
            accessJwt,
          ),
        ),
      );
    }
    function watch(cid) {
      return new URL(
        `${cfg.prefix}/${encodeURIComponent(did)}/${cid}/`,
        origin,
      );
    }
    const unknown = await fetch(
      rpc(origin, "app.bsky.video.getJobStatus", { jobId: "missing" }),
    );
    assert.equal(unknown.status, 400);
    assert.equal((await unknown.json()).error, "invalid jobId");
    const missing = await fetch(
      rpc(origin, "app.bsky.video.uploadVideo", { did, name: "test.mp4" }),
      { method: "POST" },
    );
    assert.equal(missing.status, 401);
    assert.equal((await missing.json()).error, "missing token");
    const wrongAudience = await serviceAuth(
      `did:web:${new URL(process.env.PDS_HTTPS_URL).hostname}`,
      limitsMethod,
    );
    const unauthorized = await fetch(rpc(origin, limitsMethod), {
      headers: { authorization: wrongAudience },
    });
    assert.equal(unauthorized.status, 401);
    const initial = await limits();
    assert.equal(initial.canUpload, true);
    assert.equal(initial.remainingDailyVideos, cfg.dailyVideos);
    assert.equal(initial.remainingDailyBytes, cfg.dailyBytes);

    // One second is enough to exercise every input container and the full ladder.
    const mp4 = join(work, "source.mp4");
    const gif = join(work, "source.gif");
    const mov = join(work, "source.mov");
    const webm = join(work, "source.webm");
    const mpeg = join(work, "source.mpg");
    await exec("ffmpeg", [
      "-v",
      "error",
      "-f",
      "lavfi",
      "-i",
      "testsrc2=size=1920x1080:rate=8",
      "-f",
      "lavfi",
      "-i",
      "sine=frequency=440",
      "-t",
      "1",
      "-c:v",
      "libx264",
      "-threads",
      "2",
      "-c:a",
      "aac",
      mp4,
    ]);
    await exec("ffmpeg", [
      "-v",
      "error",
      "-threads",
      "2",
      "-filter_threads",
      "1",
      "-i",
      mp4,
      "-vf",
      "scale=160:90",
      "-an",
      gif,
      "-vf",
      "scale=160:90",
      "-c:v",
      "libvpx-vp9",
      "-c:a",
      "libopus",
      webm,
      "-vf",
      "scale=160:90",
      "-r",
      "25",
      "-c:v",
      "mpeg2video",
      "-c:a",
      "mp2",
      mpeg,
      "-c",
      "copy",
      mov,
    ]);
    let inputBytes = 0;
    const uploaded = new Set();
    for (const [file, type] of [
      [mp4, "video/mp4"],
      [gif, "image/gif"],
      [mov, "video/quicktime"],
      [webm, "video/webm"],
      [mpeg, "video/mpeg"],
    ]) {
      const body = await readFile(file);
      inputBytes += body.length;
      const { jobId, did: issuer } = await (
        await ok(await upload(`clip.${file.split(".").at(-1)}`, type, body))
      ).json();
      assert.ok(jobId, "upload must return a bare jobStatus, not a wrapper");
      assert.equal(issuer, did);
      const blob = await poll(jobId);
      assert.equal(blob.$type, "blob");
      assert.equal(blob.mimeType, "video/mp4");
      assert.ok(blob.size > 0 && blob.size <= 100000000);
      const cid = blob.ref.$link;
      assert.match(cid, /^bafkrei[a-z2-7]+$/);
      uploaded.add(cid);
      if (file === mp4) {
        const duplicate = await (
          await ok(await upload("renamed.mp4", type, body))
        ).json();
        assert.equal(duplicate.jobId, jobId);
        assert.deepEqual(await poll(duplicate.jobId), blob);
        inputBytes += body.length;
      }
      await publish(blob);
      const bytes = await (
        await ok(
          await fetch(rpc(pds, "com.atproto.sync.getBlob", { did, cid })),
        )
      ).arrayBuffer();
      assert.equal(bytes.byteLength, blob.size);
      const canonical = join(work, "canonical.mp4");
      await writeFile(canonical, Buffer.from(bytes));
      const streams = await probe(canonical);
      assert.equal(
        streams.find((s) => s.codec_type === "video").codec_name,
        "h264",
      );
      assert.deepEqual(
        streams
          .filter((s) => s.codec_type === "audio")
          .map((s) => s.codec_name),
        file === gif ? [] : ["aac"],
      );
      if (file === mp4 || file === gif) {
        await playback(watch(cid), work, {
          heights: file === mp4 ? [360, 720, 1080] : [],
        });
      }
    }
    const exhausted = await limits();
    assert.equal(exhausted.canUpload, false);
    assert.equal(exhausted.remainingDailyVideos, 0);
    assert.equal(exhausted.remainingDailyBytes, cfg.dailyBytes - inputBytes);
    const overQuota = await upload(
      "another.mp4",
      "video/mp4",
      await readFile("test/fixtures/short-video.mp4"),
    );
    assert.equal(overQuota.ok, false);
    assert.equal(
      (await overQuota.json()).error,
      "User has exceeded daily upload videos limit",
    );

    // A distinct video goes only to the PDS, never the upload service.
    const body = await readFile("test/fixtures/5sec.mp4");
    const direct = await ok(
      await fetch(rpc(pds, blobMethod), {
        method: "POST",
        headers: { authorization, "content-type": "video/mp4" },
        body,
      }),
    );
    const { blob } = await direct.json();
    const cid = blob.ref.$link;
    assert.ok(!uploaded.has(cid), "lazy test must miss the rendition cache");
    await publish(blob);
    const base = watch(cid);
    await playback(base, work, { lazy: true });

    async function denied(name) {
      const res = await fetch(new URL(name, base));
      assert.equal(res.status, 404);
      assert.match(res.headers.get("cache-control") ?? "", /no-store/i);
    }
    await writeFile(`${cfg.denylistFile}.new`, `${did}/${cid}\n`);
    await rename(`${cfg.denylistFile}.new`, cfg.denylistFile);
    await denied("playlist.m3u8");
    await denied("thumbnail.jpg");
    const purge = new URL("/bsky-video/purge", process.env.SERVER_INTERNAL_URL);
    purge.search = new URLSearchParams({ did, cid });
    await ok(await fetch(purge, { method: "POST" }), 204);
    await writeFile(`${cfg.denylistFile}.new`, "");
    await rename(`${cfg.denylistFile}.new`, cfg.denylistFile);
    await denied("playlist.m3u8");
  },
);
