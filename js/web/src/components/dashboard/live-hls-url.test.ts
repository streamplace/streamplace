import { describe, expect, it } from "vitest";
import { liveHlsUrl } from "./live-hls-url";

describe("liveHlsUrl", () => {
  it("builds a public playlist URL that ends in .m3u8", () => {
    expect(liveHlsUrl("https://stream.place", "did:plc:abc")).toBe(
      "https://stream.place/xrpc/place.stream.playback.getLivePlaylist?streamer=did%3Aplc%3Aabc&index.m3u8",
    );
  });

  it("strips a trailing slash on the node origin", () => {
    expect(liveHlsUrl("https://node.example/", "alice.bsky.social")).toBe(
      "https://node.example/xrpc/place.stream.playback.getLivePlaylist?streamer=alice.bsky.social&index.m3u8",
    );
  });
});
