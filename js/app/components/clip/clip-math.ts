export const MIN_CLIP_SECONDS = 2;
export const MAX_CLIP_SECONDS = 3600;
export const DEFAULT_CLIP_SECONDS = 30;
export const LIVE_BUFFER_SECONDS = 60;

export function roundTenths(value: number): number {
  return Math.round(value * 10) / 10;
}

export function computeInitialBounds(
  duration: number,
  playTime: number,
  mode: "live" | "vod",
): { inTime: number; outTime: number } {
  if (!Number.isFinite(duration) || duration <= 0) {
    return { inTime: 0, outTime: 0 };
  }
  const span = Math.min(DEFAULT_CLIP_SECONDS, duration);
  if (mode === "live") {
    return {
      inTime: roundTenths(Math.max(0, duration - span)),
      outTime: roundTenths(duration),
    };
  }
  const safePlay = Number.isFinite(playTime) ? Math.max(0, playTime) : 0;
  const rawIn = Math.max(0, Math.min(duration - span, safePlay - span / 2));
  return {
    inTime: roundTenths(rawIn),
    outTime: roundTenths(Math.min(duration, rawIn + span)),
  };
}

export function clampInPoint(
  nextIn: number,
  outTime: number,
  duration: number,
): number {
  if (duration <= 0) return 0;
  const minSpan = Math.min(MIN_CLIP_SECONDS, Math.max(0.5, duration));
  const minAllowed = Math.max(0, outTime - MAX_CLIP_SECONDS);
  const maxAllowed = Math.max(0, outTime - minSpan);
  return roundTenths(Math.max(minAllowed, Math.min(maxAllowed, nextIn)));
}

export function clampOutPoint(
  nextOut: number,
  inTime: number,
  duration: number,
): number {
  if (duration <= 0) return 0;
  const minSpan = Math.min(MIN_CLIP_SECONDS, Math.max(0.5, duration));
  const minAllowed = Math.min(duration, inTime + minSpan);
  const maxAllowed = Math.min(duration, inTime + MAX_CLIP_SECONDS);
  return roundTenths(Math.max(minAllowed, Math.min(maxAllowed, nextOut)));
}

// Moves the whole selection, keeping its length, within [min, max].
export function moveRange(
  nextIn: number,
  span: number,
  min: number,
  max: number,
): { inTime: number; outTime: number } {
  const start = roundTenths(Math.max(min, Math.min(max - span, nextIn)));
  return { inTime: start, outTime: roundTenths(start + span) };
}

export function applyDurationPreset(
  presetSeconds: number,
  inTime: number,
  outTime: number,
  duration: number,
  mode: "live" | "vod",
): { inTime: number; outTime: number } {
  if (duration <= 0) return { inTime: 0, outTime: 0 };
  const target = Math.min(Math.max(MIN_CLIP_SECONDS, presetSeconds), duration);
  if (mode === "live") {
    const newIn = Math.max(0, outTime - target);
    const newOut = Math.min(duration, newIn + target);
    return { inTime: roundTenths(newIn), outTime: roundTenths(newOut) };
  }
  const newOut = Math.min(duration, inTime + target);
  const newIn = Math.max(0, newOut - target);
  return { inTime: roundTenths(newIn), outTime: roundTenths(newOut) };
}

export function formatClipTimestamp(seconds: number): string {
  const clamped = Math.max(0, Number.isFinite(seconds) ? seconds : 0);
  const totalTenths = Math.round(clamped * 10);
  const tenths = totalTenths % 10;
  const wholeSeconds = Math.floor(totalTenths / 10);
  const hours = Math.floor(wholeSeconds / 3600);
  const minutes = Math.floor((wholeSeconds % 3600) / 60);
  const secs = wholeSeconds % 60;
  const pad = (n: number) => String(n).padStart(2, "0");
  if (hours > 0) {
    return `${hours}:${pad(minutes)}:${pad(secs)}.${tenths}`;
  }
  return `${minutes}:${pad(secs)}.${tenths}`;
}

export function formatClipSpan(seconds: number): string {
  const clamped = Math.max(0, Number.isFinite(seconds) ? seconds : 0);
  if (clamped < 60) {
    return `${clamped.toFixed(1)}s`;
  }
  const mins = Math.floor(clamped / 60);
  const secs = Math.round(clamped % 60);
  return secs > 0 ? `${mins}m ${secs}s` : `${mins}m`;
}

export interface LiveClipSegment {
  startMs: number;
  durationMs: number;
}

// Parse the X-Clip-Segments header ("startMs:durationMs,...") emitted by place.stream.live.getClip.
export function parseClipSegmentsHeader(
  header: string | null | undefined,
): LiveClipSegment[] {
  if (!header) return [];
  const out: LiveClipSegment[] = [];
  for (const entry of header.split(",")) {
    const trimmed = entry.trim();
    if (!trimmed) continue;
    const sep = trimmed.indexOf(":");
    if (sep <= 0) continue;
    const startMs = Number(trimmed.slice(0, sep));
    const durationMs = Number(trimmed.slice(sep + 1));
    if (
      Number.isFinite(startMs) &&
      startMs > 0 &&
      Number.isFinite(durationMs) &&
      durationMs > 0
    ) {
      out.push({ startMs, durationMs });
    }
  }
  return out;
}

// Align [inTime, outTime] (seconds within a live preview MP4) to wall-clock RFC3339
// timestamps covering the overlapping surviving MUXL segments. When clipSegments is
// present (from X-Clip-Segments), maps through the preview's actual surviving segment
// timeline so earlier jump-cut excisions do not shift selections onto deleted gaps.
export function resolveLiveClipRange(
  windowStartMs: number,
  inTime: number,
  outTime: number,
  segmentStartsMs: number[],
  clipSegments?: LiveClipSegment[],
): { startIso: string; endIso: string } {
  if (clipSegments && clipSegments.length > 0) {
    const startMs = Math.max(0, Math.floor(inTime * 1000));
    const endMs = Math.max(startMs + 1, Math.ceil(outTime * 1000));
    let firstIdx = -1;
    let lastIdx = -1;
    let presCur = 0;
    for (let i = 0; i < clipSegments.length; i++) {
      const durMs = Math.max(1, Math.round(clipSegments[i].durationMs));
      const presEnd = presCur + durMs;
      if (presEnd > startMs && presCur < endMs) {
        if (firstIdx < 0) firstIdx = i;
        lastIdx = i;
      }
      presCur = presEnd;
    }
    if (firstIdx < 0) {
      firstIdx = clipSegments.length - 1;
      lastIdx = clipSegments.length - 1;
    }
    const fromMs = clipSegments[firstIdx].startMs;
    const lastSeg = clipSegments[lastIdx];
    let toMs =
      lastSeg.startMs + Math.max(Math.round(lastSeg.durationMs) - 1, 1);
    if (
      lastIdx + 1 < clipSegments.length &&
      clipSegments[lastIdx + 1].startMs > lastSeg.startMs
    ) {
      toMs = Math.min(toMs, clipSegments[lastIdx + 1].startMs - 1);
    }
    if (toMs <= fromMs) {
      toMs = fromMs + 1;
    }
    return {
      startIso: new Date(fromMs).toISOString(),
      endIso: new Date(toMs).toISOString(),
    };
  }

  const rawStartMs = windowStartMs + Math.floor(Math.max(0, inTime) * 1000);
  const rawEndMs =
    windowStartMs + Math.ceil(Math.max(inTime + 1, outTime) * 1000);

  let effectiveStartMs = rawStartMs;
  let effectiveEndMs = rawEndMs;

  if (segmentStartsMs.length > 0) {
    const sorted = [...segmentStartsMs].sort((a, b) => a - b);
    let overlappingStart: number | null = null;
    for (const s of sorted) {
      if (s <= rawStartMs) {
        overlappingStart = s;
      } else {
        break;
      }
    }
    if (overlappingStart !== null && rawStartMs - overlappingStart <= 5000) {
      effectiveStartMs = overlappingStart;
    } else if (sorted[0] > rawStartMs && sorted[0] < rawEndMs) {
      effectiveStartMs = sorted[0];
    }

    let lastIncluded: number | null = null;
    for (const s of sorted) {
      if (s >= effectiveStartMs && s < rawEndMs) {
        lastIncluded = s;
      }
    }
    if (lastIncluded !== null) {
      effectiveEndMs = Math.max(effectiveStartMs + 1000, lastIncluded + 250);
    } else {
      effectiveEndMs = Math.max(effectiveStartMs + 2500, rawEndMs);
    }
  } else if (effectiveEndMs - effectiveStartMs < 3500) {
    effectiveStartMs = Math.max(windowStartMs, rawStartMs - 1500);
    effectiveEndMs = Math.max(effectiveStartMs + 3000, rawEndMs);
  }

  return {
    startIso: new Date(effectiveStartMs).toISOString(),
    endIso: new Date(effectiveEndMs).toISOString(),
  };
}
