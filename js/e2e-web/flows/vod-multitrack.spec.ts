import { expect, test } from "@playwright/test";
import { execFileSync } from "node:child_process";
import { writeFile } from "node:fs/promises";
import path from "node:path";
import { uploadFixture } from "./upload-fixture";

// Track selection, signing and publication happen on the node, not in the
// iOS/Android uploaders. Drive the real upload UI once, then inspect the PDS
// and the bytes it references; the clients don't expose this mapping.
const fixture = path.resolve(
  __dirname,
  "../../../test/fixtures/av1-12-aac.mp4",
);
const pds = process.env.PDS_HTTP_URL;
const repo = process.env.ACCOUNT_DID;

test.skip(!process.env.SERVER_HTTPS_URL, "upload needs the HTTPS harness");

type Stream = {
  index: number;
  id: string;
  codec_name: string;
  codec_type: "video" | "audio";
  channels?: number;
  sample_rate?: string;
};

function probe(file: string): {
  streams: Stream[];
  packets: { stream_index: number; data_hash: string }[];
} {
  return JSON.parse(
    execFileSync("ffprobe", [
      "-v",
      "error",
      "-show_entries",
      "stream=index,id,codec_type,codec_name,channels,sample_rate:packet=stream_index,data_hash",
      "-show_data_hash",
      "sha256",
      "-of",
      "json",
      file,
    ]).toString(),
  );
}

test("draft publication retains each imported AV1/AAC track", async ({
  page,
  request,
}, testInfo) => {
  test.setTimeout(4 * 60_000);
  if (!pds || !repo) throw new Error("expected local PDS and account DID");
  const watchPath = await uploadFixture(page, fixture);
  const getRecord = async (collection: string, rkey: string) => {
    const url = `${pds}/xrpc/com.atproto.repo.getRecord`;
    const response = await request.get(url, {
      params: { repo, collection, rkey },
    });
    expect(response.ok(), await response.text()).toBe(true);
    return response.json();
  };
  const video = await getRecord(
    "place.stream.video",
    watchPath.split("/").pop()!,
  );
  const refs: { uri: string; cid: string }[] = video.value.source.tracks;
  expect(refs).toHaveLength(13);
  const tracks = await Promise.all(
    refs.map(async ({ uri, cid }) => {
      const rkey = uri.split("/").pop()!;
      const record = await getRecord("place.stream.media.track", rkey);
      expect(record).toMatchObject({ uri, cid });
      return record.value;
    }),
  );
  const blob = tracks[0].track.blob;
  const blobs = new Set(tracks.map(({ track }) => track.blob));
  expect(blobs).toEqual(new Set([blob]));
  const ids = tracks.map(({ track }) => Number(track.trackId));
  expect(new Set(ids).size).toBe(13);

  const blobUrl = "/xrpc/place.stream.playback.getVideoBlob";
  const response = await request.get(blobUrl, {
    params: { cid: blob, did: repo },
  });
  expect(response.ok()).toBe(true);
  const file = testInfo.outputPath("published.mp4");
  await writeFile(file, await response.body());
  const output = probe(file);
  expect(output.streams.map(({ id }) => Number(id)).sort()).toEqual(ids.sort());
  expect(output.streams.filter((s) => s.codec_type === "video")).toHaveLength(
    1,
  );
  const source = probe(fixture);
  const matched = new Set<number>();
  for (const { track, metadata } of tracks) {
    const id = Number(track.trackId);
    const stream = output.streams.find((s) => Number(s.id) === id)!;
    expect(stream.codec_type).toBe(track.mediaType);
    const packets = output.packets.filter(
      (p) => p.stream_index === stream.index,
    );
    expect(packets.length).toBeGreaterThan(0);
    if (track.mediaType === "video") {
      expect(stream.codec_name).toBe("av1");
      expect(metadata.video).toMatchObject({
        codec: "av1",
        width: 128,
        height: 72,
      });
      continue;
    }
    // AAC packets pass through. Identify this track by an interior packet's
    // payload, independently of both input and output stream ordering.
    const hash = packets[Math.floor(packets.length / 2)].data_hash;
    const original = source.packets.find((p) => p.data_hash === hash);
    expect(original, `source packet for track ${track.trackId}`).toBeDefined();
    const input = source.streams.find(
      (s) => s.index === original!.stream_index,
    )!;
    matched.add(input.index);
    expect(input.codec_type).toBe("audio");
    expect(stream).toMatchObject({
      codec_name: "aac",
      sample_rate: input.sample_rate,
      channels: input.channels,
    });
    expect(metadata.audio).toMatchObject({
      codec: "aac",
      rate: Number(input.sample_rate),
      channels: input.channels,
    });
  }
  expect(matched.size).toBe(12);
});
