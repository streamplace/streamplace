export const DEFAULT_WHIP_ENDPOINT = "https://stream.place";
export const DEFAULT_WIDTH = 1920;
export const DEFAULT_HEIGHT = 1080;
export const DEFAULT_FPS = 60;
export const DEFAULT_BITRATE_KBPS = 6000;
export const DEFAULT_PARTITION = "persist:stream-website";
export const TRANSPORTS = ["fmp4", "whip"] as const;
export const VIDEO_CODECS = ["h264", "av1"] as const;
export type StreamWebsiteTransport = (typeof TRANSPORTS)[number];
export type StreamWebsiteVideoCodec = (typeof VIDEO_CODECS)[number];

export interface AtprotoCredentials {
  handle: string;
  password: string;
}

export interface StreamWebsiteConfig {
  url: string;
  transport: StreamWebsiteTransport;
  codec: StreamWebsiteVideoCodec;
  whipUrl: string;
  /** Origin of a running node's internal listener; unset starts the bundled node. */
  fmp4Endpoint?: string;
  streamKey: string;
  width: number;
  height: number;
  fps: number;
  bitrateKbps: number;
  showWindow: boolean;
  partition: string;
  atproto?: AtprotoCredentials;
}

export interface RawStreamWebsiteOptions {
  url: string;
  transport: string;
  codec: string;
  whipEndpoint: string;
  fmp4Endpoint?: string;
  streamKey?: string;
  width: string;
  height: string;
  fps: string;
  bitrate: string;
  showWindow: boolean;
  partition: string;
  atprotoHandle?: string;
  atprotoPassword?: string;
}

function parseHttpUrl(raw: string, flagName: string): URL {
  let parsed: URL;
  try {
    parsed = new URL(raw);
  } catch {
    throw new Error(`Invalid ${flagName} URL: ${raw}`);
  }
  if (parsed.protocol !== "http:" && parsed.protocol !== "https:") {
    throw new Error(
      `${flagName} must use http: or https: protocol (got ${parsed.protocol})`,
    );
  }
  return parsed;
}

function parseChoice<T extends string>(
  raw: string,
  flagName: string,
  choices: readonly T[],
): T {
  if (!(choices as readonly string[]).includes(raw)) {
    throw new Error(
      `${flagName} must be one of ${choices.join(", ")} (got ${raw})`,
    );
  }
  return raw as T;
}

function parsePositiveInt(
  raw: string,
  flagName: string,
  min: number,
  max: number,
): number {
  if (!/^\d+$/.test(raw.trim())) {
    throw new Error(`${flagName} must be an integer (got ${raw})`);
  }
  const value = Number.parseInt(raw, 10);
  if (value < min || value > max) {
    throw new Error(
      `${flagName} must be between ${min} and ${max} (got ${raw})`,
    );
  }
  return value;
}

/**
 * Normalizes a WHIP server base URL or full WHIP endpoint URL.
 * Bare origins (e.g. `https://stream.place` or `http://127.0.0.1:38080/`)
 * resolve to Streamplace's `/api/ingest/webrtc` endpoint; explicit paths
 * are preserved verbatim.
 */
export function resolveWhipUrl(endpoint: string): string {
  const parsed = parseHttpUrl(endpoint, "--whip-endpoint");
  if (parsed.pathname === "" || parsed.pathname === "/") {
    parsed.pathname = "/api/ingest/webrtc";
  }
  return parsed.toString();
}

export function parseStreamWebsiteConfig(
  opts: RawStreamWebsiteOptions,
): StreamWebsiteConfig {
  const targetUrl = parseHttpUrl(opts.url, "--stream-website").toString();
  const whipUrl = resolveWhipUrl(opts.whipEndpoint);
  const streamKey = opts.streamKey?.trim() ?? "";
  if (!streamKey) {
    throw new Error(
      "--stream-key (or SP_STREAM_KEY) is required when using --stream-website",
    );
  }
  const rawHandle =
    opts.atprotoHandle?.trim().replace(/^@/, "").toLowerCase() ?? "";
  const rawPassword = opts.atprotoPassword ?? "";
  if (rawHandle && !rawPassword) {
    throw new Error(
      "--atproto-password (or --atproto-password-file / SP_ATPROTO_PASSWORD) is required when using --atproto-handle",
    );
  }
  if (rawPassword && !rawHandle) {
    throw new Error(
      "--atproto-handle (or SP_ATPROTO_HANDLE) is required when using --atproto-password",
    );
  }
  return {
    url: targetUrl,
    transport: parseChoice(opts.transport, "--transport", TRANSPORTS),
    codec: parseChoice(opts.codec, "--codec", VIDEO_CODECS),
    whipUrl,
    ...(opts.fmp4Endpoint
      ? {
          fmp4Endpoint: parseHttpUrl(opts.fmp4Endpoint, "--fmp4-endpoint")
            .origin,
        }
      : {}),
    streamKey,
    width: parsePositiveInt(opts.width, "--width", 160, 7680),
    height: parsePositiveInt(opts.height, "--height", 90, 4320),
    fps: parsePositiveInt(opts.fps, "--fps", 1, 120),
    bitrateKbps: parsePositiveInt(opts.bitrate, "--bitrate", 250, 50000),
    showWindow: opts.showWindow,
    partition: opts.partition,
    ...(rawHandle
      ? { atproto: { handle: rawHandle, password: rawPassword } }
      : {}),
  };
}

/**
 * Ensures stereo Opus parameters are set in the SDP audio section so
 * Chromium does not downmix captured tab audio to mono.
 */
export function forceStereoOpusSdp(sdp: string): string {
  const lineEnding = sdp.includes("\r\n") ? "\r\n" : "\n";
  const lines = sdp.split(/\r?\n/);

  let inAudio = false;
  let opusPayload: string | null = null;
  let fmtpIndex = -1;
  let rtpmapIndex = -1;

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    if (line.startsWith("m=")) {
      if (inAudio) break;
      inAudio = line.startsWith("m=audio ");
      continue;
    }
    if (!inAudio) continue;
    const rtpmapMatch = /^a=rtpmap:(\d+)\s+opus\/48000(?:\/2)?$/i.exec(line);
    if (rtpmapMatch) {
      opusPayload = rtpmapMatch[1];
      rtpmapIndex = i;
      continue;
    }
    if (opusPayload && line.startsWith(`a=fmtp:${opusPayload} `)) {
      fmtpIndex = i;
    }
  }

  if (!opusPayload) {
    return sdp;
  }

  if (fmtpIndex >= 0) {
    const prefix = `a=fmtp:${opusPayload} `;
    const params = lines[fmtpIndex]
      .slice(prefix.length)
      .split(";")
      .map((p) => p.trim())
      .filter(Boolean);
    const hasParam = (key: string) =>
      params.some((p) => p.toLowerCase().startsWith(`${key}=`));
    if (!hasParam("stereo")) params.push("stereo=1");
    if (!hasParam("sprop-stereo")) params.push("sprop-stereo=1");
    lines[fmtpIndex] = `${prefix}${params.join(";")}`;
  } else if (rtpmapIndex >= 0) {
    lines.splice(
      rtpmapIndex + 1,
      0,
      `a=fmtp:${opusPayload} stereo=1;sprop-stereo=1`,
    );
  }

  return lines.join(lineEnding);
}

export function redactArgsForLog(
  args: Record<string, unknown>,
): Record<string, unknown> {
  let next = args;
  for (const key of ["stream-key", "atproto-password"]) {
    if (typeof next[key] === "string" && next[key].length > 0) {
      if (next === args) next = { ...args };
      next[key] = "[redacted]";
    }
  }
  return next;
}
