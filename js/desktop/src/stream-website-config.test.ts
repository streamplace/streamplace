import assert from "node:assert/strict";
import { test } from "node:test";
import {
  DEFAULT_BITRATE_KBPS,
  DEFAULT_FPS,
  DEFAULT_HEIGHT,
  DEFAULT_PARTITION,
  DEFAULT_WHIP_ENDPOINT,
  DEFAULT_WIDTH,
  forceStereoOpusSdp,
  parseStreamWebsiteConfig,
  redactArgsForLog,
  resolveWhipUrl,
} from "./stream-website-config";

test("resolveWhipUrl appends /api/ingest/webrtc to bare origins", () => {
  assert.equal(
    resolveWhipUrl("https://stream.place"),
    "https://stream.place/api/ingest/webrtc",
  );
  assert.equal(
    resolveWhipUrl("https://stream.place/"),
    "https://stream.place/api/ingest/webrtc",
  );
  assert.equal(
    resolveWhipUrl("http://127.0.0.1:38080"),
    "http://127.0.0.1:38080/api/ingest/webrtc",
  );
});

test("resolveWhipUrl preserves explicit WHIP paths", () => {
  assert.equal(
    resolveWhipUrl("https://stream.place/api/ingest/webrtc"),
    "https://stream.place/api/ingest/webrtc",
  );
  assert.equal(
    resolveWhipUrl("https://custom.example.com/whip/ingest"),
    "https://custom.example.com/whip/ingest",
  );
});

test("resolveWhipUrl rejects non-http(s) URLs", () => {
  assert.throws(() => resolveWhipUrl("ftp://stream.place"), /http: or https:/);
  assert.throws(() => resolveWhipUrl("not-a-url"), /Invalid --whip-endpoint/);
});

test("parseStreamWebsiteConfig parses defaults and validates fields", () => {
  const cfg = parseStreamWebsiteConfig({
    url: "https://colibri.social/app/c/did:plc:abc/social.colibri.beta.channel.voice/lounge/livestream",
    transport: "fmp4",
    codec: "h264",
    whipEndpoint: DEFAULT_WHIP_ENDPOINT,
    streamKey: "  zKey123  ",
    width: String(DEFAULT_WIDTH),
    height: String(DEFAULT_HEIGHT),
    fps: String(DEFAULT_FPS),
    bitrate: String(DEFAULT_BITRATE_KBPS),
    showWindow: false,
    partition: DEFAULT_PARTITION,
  });

  assert.equal(cfg.whipUrl, "https://stream.place/api/ingest/webrtc");
  assert.equal(cfg.transport, "fmp4");
  assert.equal(cfg.codec, "h264");
  assert.equal(cfg.fmp4Endpoint, undefined);
  assert.equal(cfg.streamKey, "zKey123");
  assert.equal(cfg.width, 1920);
  assert.equal(cfg.height, 1080);
  assert.equal(cfg.fps, 30);
  assert.equal(cfg.bitrateKbps, 6000);
  assert.equal(cfg.showWindow, false);
  assert.equal(cfg.partition, "persist:stream-website");
});

test("parseStreamWebsiteConfig requires stream key and valid bounds", () => {
  const base = {
    url: "http://127.0.0.1:5173/test",
    transport: "fmp4",
    codec: "h264",
    whipEndpoint: "http://127.0.0.1:38080",
    streamKey: "secret",
    width: "1920",
    height: "1080",
    fps: "30",
    bitrate: "6000",
    showWindow: false,
    partition: DEFAULT_PARTITION,
  };

  assert.throws(
    () => parseStreamWebsiteConfig({ ...base, streamKey: "   " }),
    /--stream-key/,
  );
  assert.throws(
    () => parseStreamWebsiteConfig({ ...base, url: "file:///etc/passwd" }),
    /http: or https:/,
  );
  assert.throws(() => parseStreamWebsiteConfig({ ...base, fps: "0" }), /--fps/);
  assert.throws(
    () => parseStreamWebsiteConfig({ ...base, width: "1280px" }),
    /--width/,
  );
  assert.throws(
    () => parseStreamWebsiteConfig({ ...base, transport: "rtmp" }),
    /--transport must be one of fmp4, whip/,
  );
  // The node only carries H.264 and AV1.
  assert.throws(
    () => parseStreamWebsiteConfig({ ...base, codec: "hevc" }),
    /--codec must be one of h264, av1/,
  );
  assert.throws(
    () => parseStreamWebsiteConfig({ ...base, fmp4Endpoint: "ftp://node" }),
    /--fmp4-endpoint/,
  );
  assert.equal(
    parseStreamWebsiteConfig({
      ...base,
      fmp4Endpoint: "http://127.0.0.1:39090/",
    }).fmp4Endpoint,
    "http://127.0.0.1:39090",
  );
});

test("forceStereoOpusSdp adds stereo parameters to existing Opus fmtp", () => {
  const sdp = [
    "v=0",
    "m=audio 9 UDP/TLS/RTP/SAVPF 111",
    "a=rtpmap:111 opus/48000/2",
    "a=fmtp:111 minptime=10;useinbandfec=1",
    "m=video 9 UDP/TLS/RTP/SAVPF 96",
    "a=rtpmap:96 H264/90000",
    "",
  ].join("\r\n");

  const updated = forceStereoOpusSdp(sdp);
  assert.ok(
    updated.includes(
      "a=fmtp:111 minptime=10;useinbandfec=1;stereo=1;sprop-stereo=1\r\n",
    ),
  );
  // Idempotent when called again.
  assert.equal(forceStereoOpusSdp(updated), updated);
});

test("forceStereoOpusSdp inserts fmtp line when Opus has none", () => {
  const sdp = [
    "v=0",
    "m=audio 9 UDP/TLS/RTP/SAVPF 111",
    "a=rtpmap:111 opus/48000/2",
    "",
  ].join("\r\n");

  const updated = forceStereoOpusSdp(sdp);
  assert.ok(
    updated.includes(
      "a=rtpmap:111 opus/48000/2\r\na=fmtp:111 stereo=1;sprop-stereo=1\r\n",
    ),
  );
});

test("redactArgsForLog redacts stream-key and atproto-password without mutating input", () => {
  const input = {
    "stream-website": "https://example.com",
    "stream-key": "super-secret",
    "atproto-password": "pds-password",
  };
  const redacted = redactArgsForLog(input);
  assert.equal(redacted["stream-key"], "[redacted]");
  assert.equal(redacted["atproto-password"], "[redacted]");
  assert.equal(input["stream-key"], "super-secret");
  assert.equal(input["atproto-password"], "pds-password");
});

test("parseStreamWebsiteConfig validates optional ATProto credentials", () => {
  const base = {
    url: "https://example.com/livestream",
    transport: "whip",
    codec: "h264",
    whipEndpoint: DEFAULT_WHIP_ENDPOINT,
    streamKey: "test-key",
    width: String(DEFAULT_WIDTH),
    height: String(DEFAULT_HEIGHT),
    fps: String(DEFAULT_FPS),
    bitrate: String(DEFAULT_BITRATE_KBPS),
    showWindow: false,
    partition: DEFAULT_PARTITION,
  };

  assert.equal(parseStreamWebsiteConfig(base).atproto, undefined);

  assert.deepEqual(
    parseStreamWebsiteConfig({
      ...base,
      atprotoHandle: "  @SideChannel.iameli.xyz ",
      atprotoPassword: "pw",
    }).atproto,
    { handle: "sidechannel.iameli.xyz", password: "pw" },
  );

  assert.throws(
    () =>
      parseStreamWebsiteConfig({
        ...base,
        atprotoHandle: "sidechannel.iameli.xyz",
      }),
    /--atproto-password/,
  );

  assert.throws(
    () =>
      parseStreamWebsiteConfig({
        ...base,
        atprotoPassword: "pw",
      }),
    /--atproto-handle/,
  );
});
