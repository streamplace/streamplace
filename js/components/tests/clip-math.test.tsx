import { describe, expect, it } from "vitest";
import {
  applyDurationPreset,
  clampInPoint,
  clampOutPoint,
  computeInitialBounds,
  formatClipSpan,
  formatClipTimestamp,
  moveRange,
  resolveLiveClipRange,
} from "../../app/components/clip/clip-math";

describe("clip-math", () => {
  it("computes initial bounds anchored to the live edge in live mode", () => {
    expect(computeInitialBounds(55, 0, "live")).toEqual({
      inTime: 25,
      outTime: 55,
    });
    expect(computeInitialBounds(12, 0, "live")).toEqual({
      inTime: 0,
      outTime: 12,
    });
  });

  it("centers initial bounds around current playTime in vod mode", () => {
    expect(computeInitialBounds(120, 60, "vod")).toEqual({
      inTime: 45,
      outTime: 75,
    });
    expect(computeInitialBounds(120, 5, "vod")).toEqual({
      inTime: 0,
      outTime: 30,
    });
  });

  it("clamps in and out handles to preserve minimum clip span", () => {
    expect(clampInPoint(29.5, 30, 60)).toBe(28);
    expect(clampInPoint(-4, 30, 60)).toBe(0);
    expect(clampOutPoint(10.5, 10, 60)).toBe(12);
    expect(clampOutPoint(80, 10, 60)).toBe(60);
  });

  it("moves a selection without changing its length, stopping at the edges", () => {
    expect(moveRange(12.34, 30, 0, 60)).toEqual({
      inTime: 12.3,
      outTime: 42.3,
    });
    expect(moveRange(-5, 30, 0, 60)).toEqual({ inTime: 0, outTime: 30 });
    expect(moveRange(50, 30, 0, 60)).toEqual({ inTime: 30, outTime: 60 });
  });

  it("applies duration presets cleanly for live and vod modes", () => {
    expect(applyDurationPreset(15, 20, 50, 60, "live")).toEqual({
      inTime: 35,
      outTime: 50,
    });
    expect(applyDurationPreset(15, 20, 50, 60, "vod")).toEqual({
      inTime: 20,
      outTime: 35,
    });
  });

  it("formats clip timestamps and spans with tabular tenths", () => {
    expect(formatClipTimestamp(12.44)).toBe("0:12.4");
    expect(formatClipTimestamp(3725)).toBe("1:02:05.0");
    expect(formatClipSpan(17.6)).toBe("17.6s");
    expect(formatClipSpan(75)).toBe("1m 15s");
  });

  it("snaps live clip range back to the overlapping MUXL segment start", () => {
    const base = 1_760_000_000_000;
    const segs = [base, base + 2000, base + 4000, base + 6000];
    // [1.2s, 5.1s] overlaps segments starting at +0ms, +2000ms, +4000ms (not +6000ms).
    const { startIso, endIso } = resolveLiveClipRange(base, 1.2, 5.1, segs);
    expect(Date.parse(startIso)).toBe(base);
    expect(Date.parse(endIso)).toBeGreaterThanOrEqual(base + 4000);
    expect(Date.parse(endIso)).toBeLessThan(base + 6000);
  });
});
