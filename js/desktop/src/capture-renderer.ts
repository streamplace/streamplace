import type {
  CaptureConfig,
  StreamWebsiteCaptureBridge,
} from "./capture-bridge";
import { runFmp4 } from "./capture-fmp4";
import { forceStereoOpusSdp } from "./stream-website-config";

declare global {
  interface Window {
    SP_CAPTURE: StreamWebsiteCaptureBridge;
  }
}

const STATS_INTERVAL_MS = 5000;
const ICE_GATHER_TIMEOUT_MS = 2000;
const AUDIO_MAX_BITRATE_BPS = 128_000;

interface StatsSnapshot {
  videoBytes: number;
  videoFrames: number;
  audioBytes: number;
  timestampMs: number;
}

function createSilentAudioTrack(): {
  track: MediaStreamAudioTrack;
  cleanup: () => void;
} {
  const ctx = new AudioContext({ sampleRate: 48000 });
  const osc = ctx.createOscillator();
  const gain = ctx.createGain();
  gain.gain.value = 0;
  const dest = ctx.createMediaStreamDestination();
  dest.channelCount = 2;
  osc.connect(gain);
  gain.connect(dest);
  osc.start();
  const [track] = dest.stream.getAudioTracks();
  return {
    track,
    cleanup: () => {
      try {
        osc.stop();
      } catch {
        // already stopped
      }
      ctx.close().catch(() => undefined);
    },
  };
}

function preferH264Codecs(transceiver: RTCRtpTransceiver): void {
  if (typeof transceiver.setCodecPreferences !== "function") return;
  const capabilities = RTCRtpSender.getCapabilities("video");
  if (!capabilities?.codecs.length) return;
  const h264: RTCRtpCodec[] = [];
  const other: RTCRtpCodec[] = [];
  for (const codec of capabilities.codecs) {
    if (codec.mimeType.toLowerCase() === "video/h264") {
      h264.push(codec);
    } else {
      other.push(codec);
    }
  }
  if (h264.length > 0) {
    transceiver.setCodecPreferences([...h264, ...other]);
  }
}

function waitForIceGathering(
  pc: RTCPeerConnection,
): Promise<RTCSessionDescription | null> {
  if (pc.iceGatheringState === "complete") {
    return Promise.resolve(pc.localDescription);
  }
  return new Promise((resolve) => {
    let settled = false;
    const finish = () => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      pc.removeEventListener("icegatheringstatechange", onStateChange);
      resolve(pc.localDescription);
    };
    const onStateChange = () => {
      if (pc.iceGatheringState === "complete") {
        finish();
      }
    };
    const timer = setTimeout(finish, ICE_GATHER_TIMEOUT_MS);
    pc.addEventListener("icegatheringstatechange", onStateChange);
  });
}

async function formatStatsLine(
  pc: RTCPeerConnection,
  prev: StatsSnapshot | null,
): Promise<{ line: string; next: StatsSnapshot }> {
  const report = await pc.getStats();
  const now = performance.now();
  const codecs = new Map<string, string>();
  let videoBytes = 0;
  let videoFrames = 0;
  let audioBytes = 0;
  let width = 0;
  let height = 0;
  let fps = 0;
  let videoCodec = "?";
  let audioCodec = "?";
  let qualityLimitation = "none";

  report.forEach((stat) => {
    if (stat.type === "codec" && typeof stat.mimeType === "string") {
      codecs.set(stat.id, stat.mimeType.replace(/^(video|audio)\//i, ""));
    }
  });

  report.forEach((stat) => {
    if (stat.type !== "outbound-rtp") return;
    if (stat.kind === "video") {
      videoBytes = Number(stat.bytesSent ?? 0);
      videoFrames = Number(stat.framesEncoded ?? 0);
      width = Number(stat.frameWidth ?? 0);
      height = Number(stat.frameHeight ?? 0);
      fps = Number(stat.framesPerSecond ?? 0);
      if (typeof stat.codecId === "string" && codecs.has(stat.codecId)) {
        videoCodec = codecs.get(stat.codecId) ?? "?";
      }
      if (typeof stat.qualityLimitationReason === "string") {
        qualityLimitation = stat.qualityLimitationReason;
      }
    } else if (stat.kind === "audio") {
      audioBytes = Number(stat.bytesSent ?? 0);
      if (typeof stat.codecId === "string" && codecs.has(stat.codecId)) {
        audioCodec = codecs.get(stat.codecId) ?? "?";
      }
    }
  });

  const elapsedSec = prev
    ? Math.max((now - prev.timestampMs) / 1000, 0.001)
    : 0;
  const videoKbps = prev
    ? Math.round(((videoBytes - prev.videoBytes) * 8) / elapsedSec / 1000)
    : 0;
  const audioKbps = prev
    ? Math.round(((audioBytes - prev.audioBytes) * 8) / elapsedSec / 1000)
    : 0;
  const encodedFps = prev
    ? ((videoFrames - prev.videoFrames) / elapsedSec).toFixed(1)
    : fps.toFixed(1);

  return {
    line: `stats: ${width}x${height} @ ${encodedFps}fps (reported ${fps.toFixed(1)}fps), video=${videoKbps}kbps (${videoCodec}), audio=${audioKbps}kbps (${audioCodec}), frames=${videoFrames}, limit=${qualityLimitation}, state=${pc.connectionState}`,
    next: { videoBytes, videoFrames, audioBytes, timestampMs: now },
  };
}

async function run(): Promise<void> {
  const bridge = window.SP_CAPTURE;
  const config: CaptureConfig = await bridge.getConfig();

  bridge.log(
    "info",
    `requesting display capture ${config.width}x${config.height}@${config.fps}fps (max ${config.bitrateKbps}kbps)`,
  );

  const stream = await navigator.mediaDevices.getDisplayMedia({
    video: {
      width: { ideal: config.width, max: config.width },
      height: { ideal: config.height, max: config.height },
      frameRate: { ideal: config.fps, max: config.fps },
    },
    audio: {
      echoCancellation: false,
      noiseSuppression: false,
      autoGainControl: false,
    },
  });

  const videoTrack = stream.getVideoTracks()[0];
  if (!videoTrack) {
    throw new Error("Display capture returned no video track");
  }
  // Treat capture as live motion video rather than low-FPS static screenshare.
  videoTrack.contentHint = "motion";
  try {
    await videoTrack.applyConstraints({
      width: { ideal: config.width },
      height: { ideal: config.height },
      frameRate: { ideal: config.fps },
    });
  } catch (err) {
    bridge.log(
      "warn",
      `applyConstraints warning: ${err instanceof Error ? err.message : String(err)}`,
    );
  }

  let audioTrack = stream.getAudioTracks()[0];
  let silentFallback: ReturnType<typeof createSilentAudioTrack> | null = null;
  if (!audioTrack) {
    bridge.log(
      "warn",
      "Display capture returned no audio track; falling back to silent stereo track",
    );
    silentFallback = createSilentAudioTrack();
    audioTrack = silentFallback.track;
  }

  const videoSettings = videoTrack.getSettings();
  const audioSettings = audioTrack.getSettings();
  bridge.log(
    "info",
    `captured tracks: video=${videoSettings.width ?? "?"}x${videoSettings.height ?? "?"}@${videoSettings.frameRate ?? "?"}fps, audio=${audioSettings.sampleRate ?? "?"}Hz/${audioSettings.channelCount ?? "?"}ch`,
  );

  let activePc: RTCPeerConnection | null = null;
  let statsTimer: ReturnType<typeof setInterval> | null = null;
  let stopped = false;
  let backoffMs = 1000;

  const stopPc = () => {
    if (statsTimer) {
      clearInterval(statsTimer);
      statsTimer = null;
    }
    if (activePc) {
      activePc.close();
      activePc = null;
    }
  };

  window.addEventListener("beforeunload", () => {
    stopped = true;
    stopPc();
    for (const track of stream.getTracks()) {
      track.stop();
    }
    silentFallback?.cleanup();
  });

  videoTrack.addEventListener("ended", () => {
    if (!stopped) {
      bridge.fatal("Captured video track ended");
    }
  });

  if (config.transport === "fmp4") {
    const stop = new AbortController();
    window.addEventListener("beforeunload", () => stop.abort());
    await runFmp4(bridge, config, videoTrack, audioTrack, stop.signal);
    return;
  }

  const connect = async (): Promise<void> => {
    if (stopped) return;
    stopPc();

    const pc = new RTCPeerConnection({ bundlePolicy: "max-bundle" });
    activePc = pc;

    const videoTransceiver = pc.addTransceiver(videoTrack, {
      direction: "sendonly",
      streams: [stream],
    });
    preferH264Codecs(videoTransceiver);

    const audioTransceiver = pc.addTransceiver(audioTrack, {
      direction: "sendonly",
      streams: [stream],
    });

    const videoParams = videoTransceiver.sender.getParameters();
    videoParams.degradationPreference = "maintain-resolution";
    if (!videoParams.encodings || videoParams.encodings.length === 0) {
      videoParams.encodings = [{}];
    }
    videoParams.encodings[0].maxBitrate = config.bitrateKbps * 1000;
    videoParams.encodings[0].maxFramerate = config.fps;
    await videoTransceiver.sender.setParameters(videoParams);

    const audioParams = audioTransceiver.sender.getParameters();
    if (!audioParams.encodings || audioParams.encodings.length === 0) {
      audioParams.encodings = [{}];
    }
    audioParams.encodings[0].maxBitrate = AUDIO_MAX_BITRATE_BPS;
    await audioTransceiver.sender.setParameters(audioParams);

    let prevStats: StatsSnapshot = {
      videoBytes: 0,
      videoFrames: 0,
      audioBytes: 0,
      timestampMs: performance.now(),
    };
    let reconnecting = false;
    const scheduleReconnect = (reason: string) => {
      if (stopped || reconnecting || activePc !== pc) return;
      reconnecting = true;
      const delayMs = backoffMs;
      backoffMs = Math.min(backoffMs * 2, 10_000);
      bridge.log("warn", `${reason}; reconnecting WHIP in ${delayMs}ms`);
      stopPc();
      setTimeout(() => {
        connect().catch((err) => {
          const message = err instanceof Error ? err.message : String(err);
          if (message.includes("HTTP 401") || message.includes("HTTP 403")) {
            bridge.fatal(message);
            return;
          }
          scheduleReconnect(`WHIP error: ${message}`);
        });
      }, delayMs);
    };

    pc.addEventListener("connectionstatechange", () => {
      bridge.log("info", `WebRTC connection state: ${pc.connectionState}`);
      if (pc.connectionState === "connected") {
        backoffMs = 1000;
      } else if (pc.connectionState === "failed") {
        scheduleReconnect("WebRTC peer connection failed");
      }
    });

    const offer = await pc.createOffer();
    if (!offer.sdp) {
      throw new Error("RTCPeerConnection.createOffer produced empty SDP");
    }
    const stereoOffer: RTCSessionDescriptionInit = {
      type: offer.type,
      sdp: forceStereoOpusSdp(offer.sdp),
    };
    await pc.setLocalDescription(stereoOffer);

    const gathered = await waitForIceGathering(pc);
    if (!gathered?.sdp) {
      throw new Error("ICE gathering completed without a local description");
    }

    bridge.log("info", "sending WHIP SDP offer");
    const { answerSdp } = await bridge.sendWhipOffer(gathered.sdp);
    if (stopped || activePc !== pc) return;

    await pc.setRemoteDescription({ type: "answer", sdp: answerSdp });
    bridge.log("info", "WHIP SDP answer applied");

    statsTimer = setInterval(async () => {
      if (stopped || activePc !== pc) return;
      try {
        const { line, next } = await formatStatsLine(pc, prevStats);
        prevStats = next;
        bridge.log("info", line);
      } catch (err) {
        bridge.log(
          "warn",
          `stats error: ${err instanceof Error ? err.message : String(err)}`,
        );
      }
    }, STATS_INTERVAL_MS);
  };

  while (!stopped) {
    try {
      await connect();
      return;
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err);
      if (message.includes("HTTP 401") || message.includes("HTTP 403")) {
        bridge.fatal(message);
        return;
      }
      const delayMs = backoffMs;
      backoffMs = Math.min(backoffMs * 2, 10_000);
      bridge.log(
        "warn",
        `initial WHIP connect failed (${message}); retrying in ${delayMs}ms`,
      );
      await new Promise((resolve) => setTimeout(resolve, delayMs));
    }
  }
}

run().catch((err) => {
  const message = err instanceof Error ? err.message : String(err);
  window.SP_CAPTURE.fatal(message);
});
