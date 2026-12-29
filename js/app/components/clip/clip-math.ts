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

// Align [inTime, outTime] (seconds within a live buffer starting at windowStartMs)
// to wall-clock RFC3339 timestamps covering the overlapping MUXL segments.
export function resolveLiveClipRange(
  windowStartMs: number,
  inTime: number,
  outTime: number,
  segmentStartsMs: number[],
): { startIso: string; endIso: string } {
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
