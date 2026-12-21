import { describe, expect, it } from "vitest";
import { formatTimeParam, parseTimeParam } from "./time-param";

describe("parseTimeParam", () => {
  it("parses a bare number of seconds", () => {
    expect(parseTimeParam("151")).toBe(151);
    expect(parseTimeParam("0")).toBe(0);
    expect(parseTimeParam("90.5")).toBe(90.5);
    expect(parseTimeParam(42)).toBe(42);
  });

  it("parses h/m/s duration strings", () => {
    expect(parseTimeParam("1h2m3s")).toBe(3723);
    expect(parseTimeParam("2m30s")).toBe(150);
    expect(parseTimeParam("90s")).toBe(90);
    expect(parseTimeParam("1h")).toBe(3600);
    expect(parseTimeParam("5m")).toBe(300);
  });

  it("rejects string conversion and duration arithmetic overflow", () => {
    const overflow = "9".repeat(400);
    expect(parseTimeParam(overflow)).toBeNull();
    expect(parseTimeParam(`${overflow}s`)).toBeNull();
    // Each component is finite, but multiplying or summing can overflow.
    const finite = `1${"0".repeat(308)}`;
    expect(parseTimeParam(finite)).toBe(1e308);
    expect(parseTimeParam(`${finite}h`)).toBeNull();
    expect(parseTimeParam(`${finite}m`)).toBeNull();
    const hours = `3${"0".repeat(304)}`;
    expect(parseTimeParam(`${hours}h${finite}s`)).toBeNull();
  });

  it("returns null for missing or malformed values", () => {
    expect(parseTimeParam(undefined)).toBeNull();
    expect(parseTimeParam(null)).toBeNull();
    expect(parseTimeParam("")).toBeNull();
    expect(parseTimeParam("   ")).toBeNull();
    expect(parseTimeParam("abc")).toBeNull();
    expect(parseTimeParam("12x")).toBeNull();
    expect(parseTimeParam("-5")).toBeNull();
    expect(parseTimeParam(-5)).toBeNull();
    expect(parseTimeParam("m")).toBeNull();
    expect(parseTimeParam("1m30")).toBeNull();
    expect(parseTimeParam(NaN)).toBeNull();
    expect(parseTimeParam(Infinity)).toBeNull();
    // Runtime-untyped inputs a URL can produce.
    expect(parseTimeParam(["1"])).toBeNull();
    expect(parseTimeParam({ t: 1 })).toBeNull();
    expect(parseTimeParam(true)).toBeNull();
  });
});

describe("formatTimeParam", () => {
  it("formats seconds into compact h/m/s syntax", () => {
    expect(formatTimeParam(0)).toBe("0s");
    expect(formatTimeParam(16)).toBe("16s");
    expect(formatTimeParam(60)).toBe("1m");
    expect(formatTimeParam(90.9)).toBe("1m30s");
    expect(formatTimeParam(3600)).toBe("1h");
    expect(formatTimeParam(3605)).toBe("1h5s");
    expect(formatTimeParam(4996)).toBe("1h23m16s");
  });

  it("clamps invalid or negative inputs to 0s and round-trips through parseTimeParam", () => {
    expect(formatTimeParam(-10)).toBe("0s");
    expect(formatTimeParam(NaN)).toBe("0s");
    expect(formatTimeParam(Infinity)).toBe("0s");
    for (const s of [0, 1, 59, 60, 150, 3600, 3661, 4996]) {
      expect(parseTimeParam(formatTimeParam(s))).toBe(s);
    }
  });
});
