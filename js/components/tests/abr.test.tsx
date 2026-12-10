import { describe, expect, it } from "vitest";
import {
  allowedHlsAutoLevels,
  clampHlsAutoLevel,
  exceedsDefaultAbrCap,
  hlsLevelFrameRate,
  levelDisplayName,
  nativeMaxResolution,
  resolveWebRTCRendition,
} from "../src/player-store/abr";

describe("ABR default 1080p60-ish cap", () => {
  it("classifies tracks above 1080p or 60fps as exceeding the default cap", () => {
    expect(
      exceedsDefaultAbrCap({ width: 640, height: 360, frameRate: 30 }),
    ).toBe(false);
    expect(
      exceedsDefaultAbrCap({ width: 1280, height: 720, frameRate: 60 }),
    ).toBe(false);
    expect(
      exceedsDefaultAbrCap({ width: 1920, height: 1080, frameRate: 60 }),
    ).toBe(false);
    expect(
      exceedsDefaultAbrCap({
        width: 1920,
        height: 1080,
        framerate: { num: 60000, den: 1001 },
      }),
    ).toBe(false);
    expect(
      exceedsDefaultAbrCap({ width: 1080, height: 1920, frameRate: 60 }),
    ).toBe(false);
    expect(
      exceedsDefaultAbrCap({ width: 1920, height: 1080, frameRate: 120 }),
    ).toBe(true);
    expect(
      exceedsDefaultAbrCap({ width: 2560, height: 1440, frameRate: 60 }),
    ).toBe(true);
    expect(
      exceedsDefaultAbrCap({ width: 1440, height: 2560, frameRate: 60 }),
    ).toBe(true);
    expect(
      exceedsDefaultAbrCap({ width: 3840, height: 2160, frameRate: 30 }),
    ).toBe(true);
    expect(
      exceedsDefaultAbrCap({
        width: 3840,
        height: 2160,
        framerate: { num: 120, den: 1 },
      }),
    ).toBe(true);
    expect(exceedsDefaultAbrCap({ width: 0, height: 0, frameRate: 0 })).toBe(
      false,
    );
  });

  it("allows full ABR across safe HLS levels while excluding interleaved or leading >60fps rungs", () => {
    const standard = [
      { width: 640, height: 360, frameRate: 30 },
      { width: 1280, height: 720, frameRate: 60 },
      { width: 1920, height: 1080, frameRate: 60 },
      { width: 3840, height: 2160, frameRate: 120 },
    ];
    expect(allowedHlsAutoLevels(standard)).toEqual([0, 1, 2]);
    expect(clampHlsAutoLevel(3, standard, false)).toBe(2);
    expect(clampHlsAutoLevel(3, standard, true)).toBe(3);

    // Interleaved high-fps rung: 1080p30 stays selectable, 720p120 snaps to 360p30.
    const interleaved = [
      { width: 640, height: 360, frameRate: 30 },
      { width: 1280, height: 720, frameRate: 120 },
      { width: 1920, height: 1080, frameRate: 30 },
    ];
    expect(allowedHlsAutoLevels(interleaved)).toEqual([0, 2]);
    expect(clampHlsAutoLevel(2, interleaved, false)).toBe(2);
    expect(clampHlsAutoLevel(1, interleaved, false)).toBe(0);
    expect(clampHlsAutoLevel(0, interleaved, false)).toBe(0);

    // Leading above-cap rung: ABR can step freely between 720p30 and 1080p30,
    // and never selects 360p120.
    const leadingHighFps = [
      { width: 640, height: 360, frameRate: 120 },
      { width: 1280, height: 720, frameRate: 30 },
      { width: 1920, height: 1080, frameRate: 30 },
    ];
    expect(allowedHlsAutoLevels(leadingHighFps)).toEqual([1, 2]);
    expect(clampHlsAutoLevel(2, leadingHighFps, false)).toBe(2);
    expect(clampHlsAutoLevel(1, leadingHighFps, false)).toBe(1);
    expect(clampHlsAutoLevel(0, leadingHighFps, false)).toBe(1);

    // Portrait ladder
    expect(
      allowedHlsAutoLevels([
        { width: 720, height: 1280, frameRate: 60 },
        { width: 1080, height: 1920, frameRate: 60 },
        { width: 2160, height: 3840, frameRate: 120 },
      ]),
    ).toEqual([0, 1]);

    // Nothing exceeds cap -> null (uncapped)
    expect(
      allowedHlsAutoLevels([
        { width: 426, height: 240, frameRate: 30 },
        { width: 640, height: 360, frameRate: 30 },
      ]),
    ).toBeNull();

    // Every rung exceeds cap -> stay on lowest rung rather than failing
    expect(
      allowedHlsAutoLevels([
        { width: 2560, height: 1440, frameRate: 60 },
        { width: 3840, height: 2160, frameRate: 120 },
      ]),
    ).toEqual([0]);
  });

  it("resolves missing live HLS level framerates from segment video metadata", () => {
    const segmentVideos = [
      {
        codec: "av1",
        width: 1920,
        height: 1080,
        framerate: { num: 120, den: 1 },
      },
      {
        codec: "h264",
        width: 1920,
        height: 1080,
        framerate: { num: 60, den: 1 },
      },
    ];
    expect(
      hlsLevelFrameRate(
        { width: 1920, height: 1080, videoCodec: "av01.0.12M.08" },
        segmentVideos,
      ),
    ).toBe(120);
    expect(
      hlsLevelFrameRate(
        { width: 1920, height: 1080, videoCodec: "avc1.640028" },
        segmentVideos,
      ),
    ).toBe(60);
    expect(
      hlsLevelFrameRate(
        { width: 1920, height: 1080, frameRate: 59.94, videoCodec: "av01" },
        segmentVideos,
      ),
    ).toBe(59.94);
  });

  it("formats display names using the short edge for portrait and landscape", () => {
    expect(levelDisplayName({ width: 1920, height: 1080 })).toBe("1080p");
    expect(levelDisplayName({ width: 1080, height: 1920 })).toBe("1080p");
    expect(levelDisplayName({ width: 3840, height: 2160 })).toBe("2160p");
    expect(levelDisplayName({ height: 0, bitrate: 600_000 })).toBe("600k");
  });
});

describe("WebRTC rendition planning", () => {
  const av14kWithH2641080 = [
    {
      codec: "av1",
      width: 3840,
      height: 2160,
      framerate: { num: 120, den: 1 },
    },
    {
      codec: "h264",
      width: 1920,
      height: 1080,
      framerate: { num: 60, den: 1 },
    },
  ];

  it("drops AV1 on auto for a 4K120 AV1 source with 1080p60 H.264 fallback even with smooth AV1", () => {
    expect(
      resolveWebRTCRendition({
        selectedRendition: "auto",
        allowHighQuality: false,
        smoothAV1: true,
        videos: av14kWithH2641080,
        liveRenditions: [{ name: "1080p" }, { name: "720p" }],
      }),
    ).toEqual({ rendition: "source", allowAV1: false });
  });

  it("offers AV1 on auto once the user has opted into high quality", () => {
    expect(
      resolveWebRTCRendition({
        selectedRendition: "auto",
        allowHighQuality: true,
        smoothAV1: true,
        videos: av14kWithH2641080,
        liveRenditions: [{ name: "1080p" }],
      }),
    ).toEqual({ rendition: "source", allowAV1: true });

    // Still respects device decoder capability when smoothAV1 is false.
    expect(
      resolveWebRTCRendition({
        selectedRendition: "auto",
        allowHighQuality: true,
        smoothAV1: false,
        videos: av14kWithH2641080,
        liveRenditions: [{ name: "1080p" }],
      }),
    ).toEqual({ rendition: "source", allowAV1: false });
  });

  it("respects an explicit source pick even before allowHighQuality is updated", () => {
    expect(
      resolveWebRTCRendition({
        selectedRendition: "source",
        allowHighQuality: false,
        smoothAV1: true,
        videos: av14kWithH2641080,
        liveRenditions: [{ name: "1080p" }],
      }),
    ).toEqual({ rendition: "source", allowAV1: true });
  });

  it("caps 1080p120 AV1 to its 1080p60 H.264 fallback even with no named live renditions", () => {
    expect(
      resolveWebRTCRendition({
        selectedRendition: "auto",
        allowHighQuality: false,
        smoothAV1: true,
        videos: [
          {
            codec: "av1",
            width: 1920,
            height: 1080,
            framerate: { num: 120, den: 1 },
          },
          {
            codec: "h264",
            width: 1920,
            height: 1080,
            framerate: { num: 60, den: 1 },
          },
        ],
        liveRenditions: [],
      }),
    ).toEqual({ rendition: "source", allowAV1: false });
  });

  it("falls back to highest <=1080p live rendition when the H.264 source/fallback also exceeds 1080p60", () => {
    expect(
      resolveWebRTCRendition({
        selectedRendition: "auto",
        allowHighQuality: false,
        smoothAV1: true,
        videos: [
          {
            codec: "h264",
            width: 3840,
            height: 2160,
            framerate: { num: 60, den: 1 },
          },
        ],
        liveRenditions: [
          { name: "1440p" },
          { name: "1080p" },
          { name: "720p" },
        ],
      }),
    ).toEqual({ rendition: "1080p", allowAV1: false });
  });

  it("still plays a 4K120 AV1-only stream when no capped fallback or rendition exists", () => {
    expect(
      resolveWebRTCRendition({
        selectedRendition: "auto",
        allowHighQuality: false,
        smoothAV1: true,
        videos: [av14kWithH2641080[0]],
        liveRenditions: [],
      }),
    ).toEqual({ rendition: "source", allowAV1: true });
  });

  it("does not cap AV1 sources that are already within 1080p60 (e.g. 360p AV1)", () => {
    expect(
      resolveWebRTCRendition({
        selectedRendition: "auto",
        allowHighQuality: false,
        smoothAV1: true,
        videos: [
          {
            codec: "av1",
            width: 640,
            height: 360,
            framerate: { num: 30, den: 1 },
          },
          {
            codec: "h264",
            width: 426,
            height: 240,
            framerate: { num: 30, den: 1 },
          },
        ],
        liveRenditions: [{ name: "240p" }],
      }),
    ).toEqual({ rendition: "source", allowAV1: true });
  });
});

describe("native expo-video maxResolution", () => {
  it("caps auto playback at 1080p respecting orientation, and uncovers when allowed or source picked", () => {
    expect(
      nativeMaxResolution("auto", false, { width: 3840, height: 2160 }),
    ).toEqual({ width: 1920, height: 1080 });
    expect(
      nativeMaxResolution("auto", false, { width: 2160, height: 3840 }),
    ).toEqual({ width: 1080, height: 1920 });
    expect(nativeMaxResolution("auto", false, null)).toEqual({
      width: 1920,
      height: 1920,
    });
    expect(
      nativeMaxResolution("auto", true, { width: 3840, height: 2160 }),
    ).toBeNull();
    expect(
      nativeMaxResolution("source", false, { width: 3840, height: 2160 }),
    ).toBeNull();
    expect(
      nativeMaxResolution("720p", false, { width: 3840, height: 2160 }),
    ).toEqual({ width: 1280, height: 720 });
    expect(
      nativeMaxResolution("1440p", true, { width: 3840, height: 2160 }),
    ).toEqual({ width: 2560, height: 1440 });
    expect(
      nativeMaxResolution("2160p", true, { width: 3840, height: 2160 }),
    ).toEqual({ width: 3840, height: 2160 });
    expect(nativeMaxResolution("audio", false)).toBeNull();
  });

  it("avoids >60fps tracks in auto mode and caps named >1080p tracks to their exact dimensions", () => {
    const ladderWith1080p120 = [
      { size: { width: 1280, height: 720 }, frameRate: 60 },
      { size: { width: 1920, height: 1080 }, frameRate: 120 },
    ];
    expect(
      nativeMaxResolution("auto", false, null, ladderWith1080p120),
    ).toEqual({ width: 1280, height: 720 });
    expect(
      nativeMaxResolution("auto", true, null, ladderWith1080p120),
    ).toBeNull();

    const ladderWith4k = [
      { size: { width: 1920, height: 1080 }, frameRate: 60 },
      { size: { width: 2560, height: 1440 }, frameRate: 60 },
      { size: { width: 3840, height: 2160 }, frameRate: 120 },
    ];
    expect(nativeMaxResolution("auto", false, null, ladderWith4k)).toEqual({
      width: 1920,
      height: 1080,
    });
    expect(nativeMaxResolution("1440p", true, null, ladderWith4k)).toEqual({
      width: 2560,
      height: 1440,
    });
    expect(nativeMaxResolution("2160p", true, null, ladderWith4k)).toEqual({
      width: 3840,
      height: 2160,
    });
    // Interleaved high-fps rung: 720p120 fits inside 1920x1080, so cap to 360p30.
    expect(
      nativeMaxResolution("auto", false, null, [
        { size: { width: 640, height: 360 }, frameRate: 30 },
        { size: { width: 1280, height: 720 }, frameRate: 120 },
        { size: { width: 1920, height: 1080 }, frameRate: 30 },
      ]),
    ).toEqual({ width: 640, height: 360 });
  });
});
