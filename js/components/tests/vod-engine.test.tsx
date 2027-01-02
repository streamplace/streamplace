import { afterEach, expect, it, vi } from "vitest";
import {
  VodEngine,
  type VodGlobals,
} from "../src/components/mobile-player/vod-engine/engine";
import {
  decodeTime,
  type Manifest,
  type Track,
} from "../src/components/mobile-player/vod-engine/mse";

const ascii = (s: string) => new TextEncoder().encode(s);
const text = (b: Uint8Array) => new TextDecoder().decode(b).trim();
function box(type: string, ...parts: Uint8Array[]) {
  const size = 8 + parts.reduce((n, p) => n + p.length, 0);
  const out = new Uint8Array(size);
  new DataView(out.buffer).setUint32(0, size);
  out.set(ascii(type), 4);
  parts.reduce((at, p) => (out.set(p, at), at + p.length), 8);
  return out;
}
function tfdt(ticks: number, version: 0 | 1) {
  const body = new Uint8Array(version ? 12 : 8);
  body[0] = version;
  const v = new DataView(body.buffer);
  if (version) v.setBigUint64(4, BigInt(ticks));
  else v.setUint32(4, ticks);
  return box("tfdt", body);
}
// A segment as the node stores it: a leading uuid box (here naming it), then moof.
function fragment(label: string, ticks: number) {
  const uuid = box("uuid", ascii(label.padEnd(16)));
  const moof = box("moof", box("traf", tfdt(ticks, 1)));
  const out = new Uint8Array(uuid.length + moof.length);
  out.set(uuid);
  out.set(moof, uuid.length);
  return out;
}

it("reads tfdt past uuid boxes, in both versions", () => {
  expect(decodeTime(fragment("x", 2 ** 40))).toBe(2 ** 40);
  const empty = new Uint8Array(8);
  const moof = box(
    "moof",
    box("mfhd", empty),
    box("traf", box("tfhd", empty), tfdt(90, 0)),
  );
  expect(decodeTime(moof)).toBe(90);
});

type Append = { label: string; at: number };

// Records appends by label and placement, and keeps `buffered` from them.
class FakeSourceBuffer extends EventTarget {
  timestampOffset = 0;
  updating = false;
  appends: Append[] = [];
  ranges: [number, number][] = [];
  get buffered() {
    const r = [...this.ranges].sort((a, b) => a[0] - b[0]);
    const merged: [number, number][] = [];
    for (const [s, e] of r) {
      const last = merged.at(-1);
      if (last && s <= last[1] + 1e-6) last[1] = Math.max(last[1], e);
      else merged.push([s, e]);
    }
    return {
      length: merged.length,
      start: (i: number) => merged[i][0],
      end: (i: number) => merged[i][1],
    };
  }
  private op(run: () => void) {
    this.updating = true;
    run();
    setTimeout(() => {
      this.updating = false;
      this.dispatchEvent(new Event("updateend"));
    });
  }
  appendBuffer(data: Uint8Array) {
    this.op(() => {
      if (text(data.subarray(4, 8)) !== "uuid") {
        this.appends.push({ label: text(data), at: NaN });
        return;
      }
      const at = this.timestampOffset + decodeTime(data) / 1000;
      this.appends.push({ label: text(data.subarray(8, 24)), at });
      this.ranges.push([at, at + 2]);
    });
  }
  remove(start: number, end: number) {
    this.op(() => {
      this.ranges = this.ranges.filter(([s, e]) => e <= start || s >= end);
    });
  }
  changeType() {}
}

// 2 s segments, the timeline jumping 10 s (a discontinuity) at segment 2.
const ticks = (i: number) => 5000 + i * 2000 + (i >= 2 ? 10000 : 0);
const track = (id: string, type: Track["type"], height?: number): Track => ({
  id,
  type,
  codec: "x",
  height,
  bandwidth: height ? height * 1e5 : 1e5,
  timescale: 1000,
  init: btoa(`init ${id}`),
  url: id,
  first: 0,
  offsets: Array.from({ length: 40 }, (_, i) => i * 100),
  sizes: Array(40).fill(100),
  durations: Array(40).fill(2000),
});

function setup(inits?: Track["inits"]) {
  const manifest: Manifest = {
    uri: "at://did:plc:a/place.stream.video/r",
    sid: "s",
    durationMs: 80_000,
    tracks: [
      { ...track("v0", "video", 240), inits },
      track("v1", "video", 720),
      track("a", "audio"),
    ],
    sources: [{ type: "http" }],
  };
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    const range = (init.headers as Record<string, string>).Range;
    const i = Number(range.match(/bytes=(\d+)-/)![1]) / 100;
    return new Response(fragment(`${url}:${i}`, ticks(i)), { status: 206 });
  });
  const video = Object.assign(new EventTarget(), {
    currentTime: 0,
    paused: true,
    removeAttribute() {},
    load() {},
  });
  const sb = { video: new FakeSourceBuffer(), audio: new FakeSourceBuffer() };
  const ms = { readyState: "open", endOfStream() {} };
  const engine = new VodEngine({
    video: video as unknown as HTMLVideoElement,
    mediaSource: ms as unknown as MediaSource,
    sourceBuffers: sb as unknown as {
      video: SourceBuffer;
      audio: SourceBuffer;
    },
    manifest,
    appended: { v0: 1 },
  });
  return { engine, video, sb, ms };
}

async function until(done: () => boolean) {
  for (let i = 0; i < 200 && !done(); i++)
    await new Promise((r) => setTimeout(r, 10));
  expect(done()).toBe(true);
}

let engine: VodEngine | undefined;
afterEach(() => {
  engine?.destroy();
  vi.unstubAllGlobals();
  delete (window as Window & VodGlobals).__spVodBoot;
  document.body.replaceChildren();
});

it("appends segments at their manifest start, 30 s ahead, after the boot's", async () => {
  const s = setup();
  engine = s.engine;
  await until(
    () => s.sb.video.appends.length === 15 && s.sb.audio.appends.length === 16,
  );
  expect(s.sb.video.appends.map((a) => a.label)).toEqual(
    Array.from({ length: 15 }, (_, i) => `v0:${i + 1}`),
  );
  s.sb.video.appends.forEach((a, i) => expect(a.at).toBeCloseTo((i + 1) * 2));
  s.sb.audio.appends.forEach((a, i) => expect(a.at).toBeCloseTo(i * 2));
});

it("switches init segments where the track does", async () => {
  const s = setup([
    { from: 3, init: btoa("init black") },
    { from: 5, init: btoa("init v0") },
  ]);
  engine = s.engine;
  await until(() => s.sb.video.appends.length >= 8);
  expect(s.sb.video.appends.slice(0, 8).map((a) => a.label)).toEqual([
    "v0:1",
    "v0:2",
    "init black",
    "v0:3",
    "v0:4",
    "init v0",
    "v0:5",
    "v0:6",
  ]);
});

it("reports a view once, when playback starts", async () => {
  const s = setup();
  engine = s.engine;
  await until(() => s.sb.video.appends.length === 15);
  const fetched = vi.fn(async (_url: URL) => new Response());
  vi.stubGlobal("fetch", fetched);
  const video = Object.assign(s.video, { paused: true });
  video.dispatchEvent(new Event("timeupdate"));
  expect(fetched).not.toHaveBeenCalled();
  video.paused = false;
  video.dispatchEvent(new Event("timeupdate"));
  video.dispatchEvent(new Event("timeupdate"));
  expect(fetched).toHaveBeenCalledTimes(1);
  const url = fetched.mock.calls[0][0];
  expect(url.origin).toBe(location.origin);
  expect(url.pathname).toBe("/xrpc/place.stream.playback.getVideoPlaylist");
  expect(Object.fromEntries(url.searchParams)).toEqual({
    uri: "at://did:plc:a/place.stream.video/r",
    sid: "s",
    track: "v0",
    end: "1",
  });
});

it("refetches from the segment a seek lands in", async () => {
  const s = setup();
  engine = s.engine;
  await until(() => s.sb.video.appends.length === 15);
  s.sb.video.appends = [];
  s.video.currentTime = 61;
  s.video.dispatchEvent(new Event("seeking"));
  await until(() => s.sb.video.appends.length === 10);
  expect(s.sb.video.appends[0]).toMatchObject({ label: "v0:30" });
  expect(s.sb.video.appends[0].at).toBeCloseTo(60);
  expect(s.sb.video.buffered.start(0)).toBeGreaterThanOrEqual(30);
});

it("buffers the final segment before calling endOfStream when seeking to duration", async () => {
  const s = setup();
  engine = s.engine;
  const endOfStream = vi.spyOn(s.ms, "endOfStream");
  await until(() => s.sb.video.appends.length === 15);
  s.sb.video.appends = [];
  s.sb.audio.appends = [];
  // Seek directly to the exact end (80s) while only [0..32] is buffered.
  s.video.currentTime = 80;
  s.video.dispatchEvent(new Event("seeking"));
  await until(() => endOfStream.mock.calls.length === 1);
  expect(s.sb.video.appends).toEqual([{ label: "v0:39", at: 78 }]);
  expect(s.sb.audio.appends).toEqual([{ label: "a:39", at: 78 }]);
});

it("switches a pinned level after the playing segment, init first", async () => {
  const s = setup();
  engine = s.engine;
  await until(() => s.sb.video.appends.length === 15);
  const switched = vi.fn();
  engine.addEventListener("level", switched);
  s.sb.video.appends = [];
  s.video.currentTime = 3;
  engine.setLevel(1);
  await until(() => s.sb.video.appends.length >= 2);
  expect(s.sb.video.appends.slice(0, 2)).toMatchObject([
    { label: "init v1" },
    { label: "v1:2" },
  ]);
  expect(s.sb.video.appends[1].at).toBeCloseTo(4);
  expect(engine.level).toBe(1);
  expect(switched).toHaveBeenCalled();
});

it("caps automatic ABR upgrades at 1080p until auto-cap is lifted", async () => {
  const manifest: Manifest = {
    uri: "at://did:plc:a/place.stream.video/r",
    sid: "s",
    durationMs: 80_000,
    tracks: [
      { ...track("v360", "video", 360), width: 640, bandwidth: 100 },
      { ...track("v1080", "video", 1080), width: 1920, bandwidth: 200 },
      { ...track("v2160", "video", 2160), width: 3840, bandwidth: 300 },
      track("a", "audio"),
    ],
    sources: [{ type: "http" }],
  };
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    const range = (init.headers as Record<string, string>).Range;
    const i = Number(range.match(/bytes=(\d+)-/)![1]) / 100;
    return new Response(fragment(`${url}:${i}`, ticks(i)), { status: 206 });
  });
  const video = Object.assign(new EventTarget(), {
    currentTime: 0,
    paused: true,
    removeAttribute() {},
    load() {},
  });
  const sb = { video: new FakeSourceBuffer(), audio: new FakeSourceBuffer() };
  const ms = { readyState: "open", endOfStream() {} };
  engine = new VodEngine({
    video: video as unknown as HTMLVideoElement,
    mediaSource: ms as unknown as MediaSource,
    sourceBuffers: sb as unknown as {
      video: SourceBuffer;
      audio: SourceBuffer;
    },
    manifest,
    appended: { v360: 1 },
  });

  // High throughput upgrades from 360p to 1080p, but stops before 2160p.
  await until(() => sb.video.appends.some((a) => a.label.startsWith("v1080:")));
  await until(() => sb.video.appends.length >= 16);
  expect(sb.video.appends.some((a) => a.label.startsWith("v2160:"))).toBe(
    false,
  );
  expect(engine.level).toBe(1);

  // Lifting the cap lets ABR step up to 2160p on subsequent segments.
  engine.setAutoCap(false);
  video.currentTime = 20;
  video.dispatchEvent(new Event("timeupdate"));
  await until(() => sb.video.appends.some((a) => a.label.startsWith("v2160:")));
  expect(engine.level).toBe(2);
});

it("still plays a 4K-only VOD when auto-cap is enabled", async () => {
  const manifest: Manifest = {
    uri: "at://did:plc:a/place.stream.video/r",
    sid: "s",
    durationMs: 80_000,
    tracks: [
      { ...track("v2160", "video", 2160), width: 3840, bandwidth: 300 },
      track("a", "audio"),
    ],
    sources: [{ type: "http" }],
  };
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    const range = (init.headers as Record<string, string>).Range;
    const i = Number(range.match(/bytes=(\d+)-/)![1]) / 100;
    return new Response(fragment(`${url}:${i}`, ticks(i)), { status: 206 });
  });
  const video = Object.assign(new EventTarget(), {
    currentTime: 0,
    paused: true,
    removeAttribute() {},
    load() {},
  });
  const sb = { video: new FakeSourceBuffer(), audio: new FakeSourceBuffer() };
  const ms = { readyState: "open", endOfStream() {} };
  engine = new VodEngine({
    video: video as unknown as HTMLVideoElement,
    mediaSource: ms as unknown as MediaSource,
    sourceBuffers: sb as unknown as {
      video: SourceBuffer;
      audio: SourceBuffer;
    },
    manifest,
    appended: { v2160: 1 },
  });
  await until(() => sb.video.appends.length >= 5);
  expect(sb.video.appends[0].label).toBe("v2160:1");
});

it("caps automatic ABR upgrades below a 1080p120 track until auto-cap is lifted", async () => {
  const manifest: Manifest = {
    uri: "at://did:plc:a/place.stream.video/r",
    sid: "s",
    durationMs: 80_000,
    tracks: [
      {
        ...track("v720", "video", 720),
        width: 1280,
        frameRate: 60,
        bandwidth: 100,
      },
      {
        ...track("v1080_120", "video", 1080),
        width: 1920,
        frameRate: 120,
        bandwidth: 200,
      },
      track("a", "audio"),
    ],
    sources: [{ type: "http" }],
  };
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    const range = (init.headers as Record<string, string>).Range;
    const i = Number(range.match(/bytes=(\d+)-/)![1]) / 100;
    return new Response(fragment(`${url}:${i}`, ticks(i)), { status: 206 });
  });
  const video = Object.assign(new EventTarget(), {
    currentTime: 0,
    paused: true,
    removeAttribute() {},
    load() {},
  });
  const sb = { video: new FakeSourceBuffer(), audio: new FakeSourceBuffer() };
  const ms = { readyState: "open", endOfStream() {} };
  engine = new VodEngine({
    video: video as unknown as HTMLVideoElement,
    mediaSource: ms as unknown as MediaSource,
    sourceBuffers: sb as unknown as {
      video: SourceBuffer;
      audio: SourceBuffer;
    },
    manifest,
    appended: { v720: 1 },
  });

  await until(() => sb.video.appends.length >= 15);
  expect(sb.video.appends.some((a) => a.label.startsWith("v1080_120:"))).toBe(
    false,
  );
  expect(engine.levels).toEqual([
    { name: "720p", frameRate: 60 },
    { name: "1080p", frameRate: 120 },
  ]);

  engine.setAutoCap(false);
  video.currentTime = 20;
  video.dispatchEvent(new Event("timeupdate"));
  await until(() =>
    sb.video.appends.some((a) => a.label.startsWith("v1080_120:")),
  );
  expect(engine.level).toBe(1);
});

it.each([
  undefined,
  { track: "a", data: null },
  { track: "other", data: "YXVkaW8=" },
])(
  "gives boot back to React when required audio is missing (%j)",
  async (audio) => {
    vi.resetModules();
    const MS = vi.fn();
    Object.assign(MS, { isTypeSupported: () => true });
    vi.stubGlobal("MediaSource", MS);
    const manifest: Manifest = {
      uri: "at://did:plc:a/place.stream.video/r",
      sid: "s",
      durationMs: 2000,
      tracks: [track("v0", "video", 240), track("a", "audio")],
      sources: [{ type: "http" }],
    };
    document.body.innerHTML = `
    <div id="sp-vod-boot"><video></video></div>
    <script id="sp-vod-manifest" type="application/json">${JSON.stringify(manifest)}</script>
    <script id="sp-vod-starter" type="application/json">${JSON.stringify({
      video: { track: "v0", key: "a2V5", rest: null },
      audio,
    })}</script>`;
    // Re-run the inline entrypoint against this page's globals, not at module load.
    await import("../src/components/mobile-player/vod-engine/boot");
    const boot = (window as Window & VodGlobals).__spVodBoot;
    expect(boot).toBeDefined();
    expect(await boot).toBeUndefined();
    expect(document.getElementById("sp-vod-boot")).toBeNull();
    expect(MS).not.toHaveBeenCalled();
  },
);
