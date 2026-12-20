import { registerAacEncoder } from "@mediabunny/aac-encoder";
import {
  canEncodeAudio,
  MediaStreamAudioTrackSource,
  MediaStreamVideoTrackSource,
  Mp4OutputFormat,
  Output,
  StreamTarget,
  type StreamTargetChunk,
} from "mediabunny";
import type {
  CaptureConfig,
  StreamWebsiteCaptureBridge,
} from "./capture-bridge";

// The node's own encoder settings for OBS: CBR, 1s keyframes, AAC 160k + Opus 128k.
const KEYFRAME_INTERVAL_S = 1;
const AAC_BITRATE_BPS = 160_000;
const OPUS_BITRATE_BPS = 128_000;
const STATS_INTERVAL_MS = 5000;

class FatalPushError extends Error {}

/** Pushes one fMP4 session; resolves only when `signal` aborts. */
async function pushSession(
  bridge: StreamWebsiteCaptureBridge,
  config: CaptureConfig,
  videoTrack: MediaStreamVideoTrack,
  audioTrack: MediaStreamAudioTrack,
  signal: AbortSignal,
): Promise<void> {
  // Each source takes over its track, so every session gets its own clones.
  const videoClone = videoTrack.clone();
  const aacClone = audioTrack.clone();
  const opusClone = audioTrack.clone();
  let fail!: (err: unknown) => void;
  const failed = new Promise<never>((_, reject) => (fail = reject));
  failed.catch(() => undefined); // late failures after teardown are moot
  let videoBytes = 0;
  let videoFrames = 0;
  let lastTimestamp = -Infinity;
  let encoderCodec = "?";

  const output = new Output({
    format: new Mp4OutputFormat({
      fastStart: "fragmented",
      minimumFragmentDuration: 0,
    }),
    target: new StreamTarget(
      new WritableStream<StreamTargetChunk>({
        write: (chunk) => bridge.pushChunk(chunk.data).catch(fail),
      }),
    ),
  });
  const video = new MediaStreamVideoTrackSource(videoClone, {
    codec: config.codec === "av1" ? "av1" : "avc",
    bitrate: config.bitrateKbps * 1000,
    bitrateMode: "constant",
    keyFrameInterval: KEYFRAME_INTERVAL_S,
    // MediaStream sources default to realtime, which may drop frames for latency.
    onEncoderConfig: (encoderConfig) => {
      encoderConfig.latencyMode = "quality";
      encoderConfig.framerate = config.fps;
      encoderCodec = encoderConfig.codec;
    },
    onEncodedPacket: (packet) => {
      if (packet.timestamp < lastTimestamp) {
        fail(new FatalPushError("video encoder reordered frames (B-frames)"));
      }
      lastTimestamp = packet.timestamp;
      videoBytes += packet.byteLength;
      videoFrames++;
    },
  });
  // Both codecs ride along so the node never transcodes audio.
  const aac = new MediaStreamAudioTrackSource(aacClone, {
    codec: "aac",
    bitrate: AAC_BITRATE_BPS,
  });
  const opus = new MediaStreamAudioTrackSource(opusClone, {
    codec: "opus",
    bitrate: OPUS_BITRATE_BPS,
  });
  output.addVideoTrack(video);
  output.addAudioTrack(aac);
  output.addAudioTrack(opus);
  for (const source of [video, aac, opus]) source.errorPromise.catch(fail);

  let prev = { bytes: 0, frames: 0, at: performance.now() };
  const stats = setInterval(() => {
    const now = performance.now();
    const sec = Math.max((now - prev.at) / 1000, 0.001);
    bridge.log(
      "info",
      `stats: ${encoderCodec} video=${Math.round(((videoBytes - prev.bytes) * 8) / sec / 1000)}kbps @ ${((videoFrames - prev.frames) / sec).toFixed(1)}fps, frames=${videoFrames}`,
    );
    prev = { bytes: videoBytes, frames: videoFrames, at: now };
  }, STATS_INTERVAL_MS);

  let onAbort!: () => void;
  const aborted = new Promise<void>((resolve) => (onAbort = resolve));
  signal.addEventListener("abort", onAbort);
  if (signal.aborted) onAbort();
  try {
    await bridge.startPush();
    await Promise.race([output.start(), failed]);
    bridge.log("info", `fMP4 push started (${config.codec})`);
    await Promise.race([failed, aborted]);
  } finally {
    signal.removeEventListener("abort", onAbort);
    clearInterval(stats);
    await output.cancel().catch(() => undefined);
    for (const track of [videoClone, aacClone, opusClone]) track.stop();
  }
}

export async function runFmp4(
  bridge: StreamWebsiteCaptureBridge,
  config: CaptureConfig,
  videoTrack: MediaStreamVideoTrack,
  audioTrack: MediaStreamAudioTrack,
  signal: AbortSignal,
): Promise<void> {
  if (!(await canEncodeAudio("aac"))) {
    registerAacEncoder();
    bridge.log("info", "no native AAC encoder; using the WASM AAC encoder");
  }
  let backoffMs = 1000;
  while (!signal.aborted) {
    const startedAt = performance.now();
    try {
      await pushSession(bridge, config, videoTrack, audioTrack, signal);
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err);
      if (err instanceof FatalPushError || /HTTP (401|403)\b/.test(message)) {
        bridge.fatal(message);
        return;
      }
      if (performance.now() - startedAt > 30_000) backoffMs = 1000;
      bridge.log(
        "warn",
        `fMP4 push failed (${message}); retrying in ${backoffMs}ms`,
      );
      await new Promise((resolve) => setTimeout(resolve, backoffMs));
      backoffMs = Math.min(backoffMs * 2, 10_000);
    }
  }
}
