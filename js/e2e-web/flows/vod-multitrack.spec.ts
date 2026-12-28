import { expect, test } from "@playwright/test";
import { execFileSync } from "node:child_process";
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
  codec_name: string;
  codec_type: "video" | "audio";
  channels?: number;
  sample_rate?: string;
};

function probe(input: string): {
  streams: Stream[];
  packets: { stream_index: number; data_hash: string }[];
} {
  return JSON.parse(
    execFileSync("ffprobe", [
      "-v",
      "error",
      "-show_entries",
      "stream=index,codec_type,codec_name,channels,sample_rate:packet=stream_index,data_hash",
      "-show_data_hash",
      "sha256",
      "-of",
      "json",
      input,
    ]).toString(),
  );
}

test("draft publication gives each imported AV1/AAC track its own record and blob", async ({
  page,
  request,
}) => {
  test.setTimeout(4 * 60_000);
  if (!pds || !repo) throw new Error("expected local PDS and account DID");
  const watchPath = await uploadFixture(page, fixture);
  const rkey = watchPath.split("/").pop()!;
  const getRecord = async (collection: string, rkey: string) => {
    const url = `${pds}/xrpc/com.atproto.repo.getRecord`;
    const response = await request.get(url, {
      params: { repo, collection, rkey },
    });
    expect(response.ok(), await response.text()).toBe(true);
    return response.json();
  };
  const video = await getRecord("place.stream.video", rkey);
  const refs: { uri: string; cid: string }[] = video.value.source.tracks;
  expect(refs).toHaveLength(13);
  const tracks = await Promise.all(
    refs.map(async ({ uri, cid }) => {
      const record = await getRecord(
        "ing.dasl.muxl.track",
        uri.split("/").pop()!,
      );
      expect(record).toMatchObject({ uri, cid });
      return record.value;
    }),
  );
  expect(new Set(tracks.map(({ content }) => content.cid)).size).toBe(13);

  // The record describes exactly the bytes the node serves for its CID.
  for (const { content } of tracks) {
    const response = await request.get(
      "/xrpc/place.stream.playback.getVideoBlob",
      { params: { cid: content.cid, did: repo } },
    );
    expect(response.ok()).toBe(true);
    expect(await response.body()).toHaveLength(content.size);
  }

  expect(tracks[0].media).toMatchObject({
    $type: "ing.dasl.muxl.track#video",
    codec: expect.stringMatching(/^av01\./),
    codedWidth: 128,
    codedHeight: 72,
  });

  // Every source track plays. The master playlist lists audio in track order,
  // and AAC packets pass through: match each to the source by a packet's
  // payload.
  const source = probe(fixture);
  const matched = new Set<number>();
  const audio = tracks.slice(1);
  const uri = encodeURIComponent(`at://${repo}/place.stream.video/${rkey}`);
  const playlistUrl = `${process.env.SERVER_URL}/xrpc/place.stream.playback.getVideoPlaylist?uri=${uri}`;
  // The node indexes the video off the PDS firehose.
  let master = "";
  await expect
    .poll(
      async () => {
        const response = await request.get(playlistUrl);
        master = await response.text();
        return response.status();
      },
      { timeout: 30_000 },
    )
    .toBe(200);
  const audioUrls = [
    ...master.matchAll(/^#EXT-X-MEDIA:TYPE=AUDIO.*URI="([^"]+)"/gm),
  ].map((m) => new URL(m[1], process.env.SERVER_URL).href);
  expect(audioUrls).toHaveLength(audio.length);
  for (const url of audioUrls) {
    const { streams, packets } = probe(url);
    expect(streams).toHaveLength(1);
    const hash = packets[Math.floor(packets.length / 2)].data_hash;
    const original = source.packets.find((p) => p.data_hash === hash);
    expect(original, `source packet for ${url}`).toBeDefined();
    const input = source.streams.find(
      (s) => s.index === original!.stream_index,
    )!;
    matched.add(input.index);
    expect(streams[0]).toMatchObject({
      codec_name: "aac",
      sample_rate: input.sample_rate,
      channels: input.channels,
    });
  }
  expect(matched.size).toBe(12);
  const shape = (rate: unknown, channels: unknown) => `${rate}/${channels}`;
  expect(
    audio
      .map(({ media }) => shape(media.sampleRate, media.numberOfChannels))
      .sort(),
  ).toEqual(
    source.streams
      .filter((s) => s.codec_type === "audio")
      .map((s) => shape(s.sample_rate, s.channels))
      .sort(),
  );
});
