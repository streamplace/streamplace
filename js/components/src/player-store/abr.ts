export const HIGH_QUALITY_STORAGE_KEY = "player-allow-high-quality";
export const DEFAULT_ABR_MAX_EDGE = 1080;
export const DEFAULT_ABR_MAX_FPS = 60.5;

export type AbrTrackInfo = {
  width?: number;
  height?: number;
  frameRate?: number;
  framerate?: { num?: number; den?: number };
};

export type SegmentVideoInfo = {
  codec?: string;
  width?: number;
  height?: number;
  framerate?: { num: number; den: number };
};

export type WebRTCRenditionPlan = {
  rendition: string;
  allowAV1: boolean;
};

export function readAllowHighQualitySync(): boolean {
  try {
    if (typeof localStorage !== "undefined") {
      return localStorage.getItem(HIGH_QUALITY_STORAGE_KEY) === "true";
    }
  } catch {
    // localStorage unavailable (private browsing, SSR, native)
  }
  return false;
}

export function shortEdge(width?: number, height?: number): number {
  const w = width && width > 0 ? width : 0;
  const h = height && height > 0 ? height : 0;
  if (w > 0 && h > 0) return Math.min(w, h);
  return h || w;
}

export function trackFrameRate(info: AbrTrackInfo): number {
  if (
    typeof info.frameRate === "number" &&
    Number.isFinite(info.frameRate) &&
    info.frameRate > 0
  ) {
    return info.frameRate;
  }
  const num = info.framerate?.num ?? 0;
  const den = info.framerate?.den ?? 0;
  if (num > 0 && den > 0) {
    return num / den;
  }
  return 0;
}

export function renditionHeight(name: string): number | null {
  const m = /^(\d+)p$/i.exec(name.trim());
  return m ? Number(m[1]) : null;
}

export function levelDisplayName(level: {
  width?: number;
  height?: number;
  bitrate?: number;
  bandwidth?: number;
}): string {
  const edge = shortEdge(level.width, level.height);
  if (edge > 0) return `${edge}p`;
  const bps = level.bitrate ?? level.bandwidth ?? 0;
  return `${Math.round(bps / 1000)}k`;
}

export function exceedsDefaultAbrCap(info: AbrTrackInfo): boolean {
  const edge = shortEdge(info.width, info.height);
  if (edge > DEFAULT_ABR_MAX_EDGE) return true;
  const fps = trackFrameRate(info);
  if (fps > DEFAULT_ABR_MAX_FPS) return true;
  return false;
}

/**
 * Returns the sorted indices of levels allowed under the default 1080p60-ish
 * cap, or `null` when no level exceeds the cap (uncapped). When every level
 * exceeds the cap, returns `[0]` so playback still works on the lowest rung.
 */
export function allowedHlsAutoLevels(levels: AbrTrackInfo[]): number[] | null {
  if (levels.length === 0) return null;
  const safe: number[] = [];
  for (let i = 0; i < levels.length; i++) {
    if (!exceedsDefaultAbrCap(levels[i])) safe.push(i);
  }
  if (safe.length === levels.length) return null;
  return safe.length > 0 ? safe : [0];
}

/**
 * Maps an hls.js ABR level pick onto the allowed safe levels: keeps `level`
 * when allowed, else picks the highest allowed level below it, or the lowest
 * allowed level if every level below it exceeds the cap.
 */
export function clampHlsAutoLevel(
  level: number,
  levels: AbrTrackInfo[],
  allowHighQuality: boolean,
): number {
  if (allowHighQuality || level < 0) return level;
  const allowed = allowedHlsAutoLevels(levels);
  if (!allowed || allowed.includes(level)) return level;
  for (let i = allowed.length - 1; i >= 0; i--) {
    if (allowed[i] < level) return allowed[i];
  }
  return allowed[0];
}

function normalizedCodecName(codec?: string): string | null {
  if (!codec) return null;
  const lower = codec.toLowerCase();
  if (lower === "av1" || lower.startsWith("av01")) return "av1";
  if (lower === "h264" || lower.startsWith("avc1") || lower.startsWith("avc3"))
    return "h264";
  return lower;
}

/**
 * Resolves an HLS level's framerate, falling back to matching the latest live
 * segment's video tracks when live HLS omits FRAME-RATE from EXT-X-STREAM-INF.
 */
export function hlsLevelFrameRate(
  level: {
    width?: number;
    height?: number;
    frameRate?: number;
    videoCodec?: string;
    codecSet?: string;
  },
  segmentVideos?: SegmentVideoInfo[] | null,
): number {
  if (
    typeof level.frameRate === "number" &&
    Number.isFinite(level.frameRate) &&
    level.frameRate > 0
  ) {
    return level.frameRate;
  }
  if (!segmentVideos?.length) return 0;
  const levelCodec = normalizedCodecName(level.videoCodec ?? level.codecSet);
  const match = segmentVideos.find(
    (v) =>
      v.width === level.width &&
      v.height === level.height &&
      (!levelCodec || normalizedCodecName(v.codec) === levelCodec),
  );
  return match ? trackFrameRate(match) : 0;
}

export function bestCappedLiveRendition(
  liveRenditions: { name: string }[] | null | undefined,
): string | null {
  if (!liveRenditions?.length) return null;
  let bestName: string | null = null;
  let bestHeight = 0;
  for (const r of liveRenditions) {
    const h = renditionHeight(r.name);
    if (h !== null && h <= DEFAULT_ABR_MAX_EDGE && h > bestHeight) {
      bestHeight = h;
      bestName = r.name;
    }
  }
  return bestName;
}

/**
 * Resolves the WebRTC rendition name and whether AV1 should be offered.
 * In "auto" mode without `allowHighQuality`, sources above 1080p60-ish fall
 * back to a capped H.264 fallback on source (omitting AV1) or the highest
 * <=1080p live rendition, while never blocking playback if only a higher
 * rendition exists.
 */
export function resolveWebRTCRendition(params: {
  selectedRendition: string;
  allowHighQuality: boolean;
  smoothAV1: boolean;
  videos?: SegmentVideoInfo[] | null;
  liveRenditions?: { name: string }[] | null;
}): WebRTCRenditionPlan {
  const {
    selectedRendition,
    allowHighQuality,
    smoothAV1,
    videos,
    liveRenditions,
  } = params;
  if (selectedRendition === "audio") {
    return { rendition: "audio", allowAV1: false };
  }
  if (selectedRendition === "source") {
    return { rendition: "source", allowAV1: smoothAV1 };
  }
  if (selectedRendition && selectedRendition !== "auto") {
    return { rendition: selectedRendition, allowAV1: smoothAV1 };
  }

  // "auto" (or empty)
  const source = videos?.[0];
  if (allowHighQuality || !source || !exceedsDefaultAbrCap(source)) {
    return { rendition: "source", allowAV1: smoothAV1 };
  }

  const hasCappedH264Fallback =
    normalizedCodecName(source.codec) === "av1" &&
    !!videos
      ?.slice(1)
      .some(
        (v) =>
          normalizedCodecName(v.codec) === "h264" && !exceedsDefaultAbrCap(v),
      );
  if (hasCappedH264Fallback) {
    return { rendition: "source", allowAV1: false };
  }

  const capped = bestCappedLiveRendition(liveRenditions);
  if (capped) {
    return { rendition: capped, allowAV1: false };
  }

  return { rendition: "source", allowAV1: smoothAV1 };
}
export type NativeVideoTrackInfo = {
  size?: { width?: number; height?: number } | null;
  frameRate?: number | null;
  bitrate?: number | null;
  peakBitrate?: number | null;
};

function trackDimensions(
  track: NativeVideoTrackInfo,
): { width: number; height: number } | null {
  const width = track.size?.width ?? 0;
  const height = track.size?.height ?? 0;
  return width > 0 && height > 0 ? { width, height } : null;
}

/**
 * Computes expo-video's `maxResolution` cap for native iOS/Android HLS playback.
 * When `availableTracks` are known (after `sourceLoad`), frame rates are also
 * respected so Auto does not select a >60fps track (e.g. 1080p120) when a
 * capped fallback exists, and named picks (e.g. "1440p") cap to that rung's
 * dimensions instead of uncapping all the way to 4K.
 */
export function nativeMaxResolution(
  selectedRendition: string,
  allowHighQuality: boolean,
  sourceVideo?: { width?: number; height?: number } | null,
  availableTracks?: NativeVideoTrackInfo[] | null,
): { width: number; height: number } | null {
  if (selectedRendition === "audio" || selectedRendition === "source") {
    return null;
  }

  const tracksWithSize = (availableTracks ?? [])
    .map((track) => ({ track, dims: trackDimensions(track) }))
    .filter(
      (
        entry,
      ): entry is {
        track: NativeVideoTrackInfo;
        dims: { width: number; height: number };
      } => entry.dims !== null,
    );

  if (!selectedRendition || selectedRendition === "auto") {
    if (allowHighQuality) return null;
    if (tracksWithSize.length > 0) {
      const unsafe = tracksWithSize.filter(({ track, dims }) =>
        exceedsDefaultAbrCap({
          width: dims.width,
          height: dims.height,
          frameRate: track.frameRate ?? undefined,
        }),
      );
      if (unsafe.length === 0) return null;
      // Exclude any safe dimension box that an above-cap track (e.g. 720p120
      // or 1080p120) would also fit inside, so Auto cannot select it.
      const strictlySafe = tracksWithSize.filter(
        ({ track, dims }) =>
          !exceedsDefaultAbrCap({
            width: dims.width,
            height: dims.height,
            frameRate: track.frameRate ?? undefined,
          }) &&
          !unsafe.some(
            (u) => u.dims.width <= dims.width && u.dims.height <= dims.height,
          ),
      );
      if (strictlySafe.length > 0) {
        const best = strictlySafe.reduce((a, b) =>
          b.dims.width * b.dims.height > a.dims.width * a.dims.height ? b : a,
        );
        return best.dims;
      }
      const lowest = tracksWithSize.reduce((a, b) =>
        b.dims.width * b.dims.height < a.dims.width * a.dims.height ? b : a,
      );
      return lowest.dims;
    }
    return resolutionBoxForEdge(DEFAULT_ABR_MAX_EDGE, sourceVideo);
  }

  // Named rendition (e.g. "720p", "1080p", "1440p", "2160p").
  const matching = tracksWithSize.filter(
    ({ track, dims }) =>
      levelDisplayName({
        width: dims.width,
        height: dims.height,
        bitrate: track.peakBitrate ?? track.bitrate ?? undefined,
      }) === selectedRendition,
  );
  if (matching.length > 0) {
    const best = matching.reduce((a, b) =>
      b.dims.width * b.dims.height > a.dims.width * a.dims.height ? b : a,
    );
    return best.dims;
  }

  const h = renditionHeight(selectedRendition);
  if (h === null) {
    return null;
  }
  return resolutionBoxForEdge(h, sourceVideo);
}

function resolutionBoxForEdge(
  capEdge: number,
  sourceVideo?: { width?: number; height?: number } | null,
): { width: number; height: number } {
  const w = sourceVideo?.width ?? 0;
  const h = sourceVideo?.height ?? 0;
  if (w > 0 && h > 0) {
    const longEdge = Math.ceil((capEdge * Math.max(w, h)) / Math.min(w, h));
    return h > w
      ? { width: capEdge, height: longEdge }
      : { width: longEdge, height: capEdge };
  }
  const longEdge = Math.round((capEdge * 16) / 9);
  // When orientation isn't known yet (e.g. VOD before metadata), allow both
  // landscape and portrait up to capEdge while excluding higher rungs.
  return { width: longEdge, height: longEdge };
}
