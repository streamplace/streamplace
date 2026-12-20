import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import type { View as NativeView } from "react-native";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { createStore } from "zustand";
import {
  SeekBar,
  storyboardFrameAt,
  type VodStoryboard,
} from "../src/components/mobile-player/ui/seek-bar";
import { LivestreamContext } from "../src/livestream-store/context";
import { PlayerContext } from "../src/player-store/context";
import { PlayerProtocol, PlayerStatus } from "../src/player-store/player-state";
import { makePlayerStore } from "../src/player-store/player-store";

const native = vi.hoisted(() => ({
  views: [] as any[],
  images: [] as any[],
  gestures: {} as Record<string, Record<string, (event?: any) => void>>,
  platform: "ios",
}));

// Native layout and accessibility events enter through these adapters. Seeking
// uses the real player store, including its update to the video element.
vi.mock("react-native", () => ({
  Platform: {
    get OS() {
      return native.platform;
    },
  },
  Image: Object.assign(
    (props: any) => {
      native.images.push(props);
      return createElement("img", { src: props.source?.uri });
    },
    { prefetch: async () => true },
  ),
  View: (props: any) => {
    native.views.push(props);
    return createElement(
      "div",
      { "data-testid": props.testID },
      props.children,
    );
  },
}));
vi.mock("react-native-reanimated", async () => {
  const { View } = await vi.importMock<{ View: typeof NativeView }>(
    "react-native",
  );
  return {
    default: { View },
    useSharedValue: (value: number) => ({ value }),
    useDerivedValue: (read: () => number) => ({ value: read() }),
    useAnimatedStyle: (read: () => unknown) => read(),
  };
});
vi.mock("react-native-gesture-handler", () => {
  const gesture = (
    name: string,
    callbacks: Record<string, (event?: unknown) => void>,
  ) => {
    native.gestures[name] = callbacks;
    return {};
  };
  return {
    useHoverGesture: (callbacks: Record<string, (event?: unknown) => void>) =>
      gesture("hover", callbacks),
    usePanGesture: (callbacks: Record<string, (event?: unknown) => void>) =>
      gesture("pan", callbacks),
    useTapGesture: (callbacks: Record<string, (event?: unknown) => void>) =>
      gesture("tap", callbacks),
    useCompetingGestures: () => ({}),
    useSimultaneousGestures: () => ({}),
    GestureDetector: ({ children }: any) => children,
  };
});
vi.mock(
  "../src/player-store",
  () => import("../src/player-store/player-store"),
);
vi.mock("../src/livestream-store", () => ({}));
vi.mock("../src/streamplace-store", () => ({
  useStreamplaceStore: () => "http://node.test",
}));
vi.mock("../src/storage", () => ({ default: { getItem: async () => null } }));
vi.mock("../src/components/ui", async () => ({
  Text: ({ children }: any) => createElement("span", null, children),
  useTheme: () => ({ theme: { colors: { primary: "test-accent" } } }),
}));

let container: HTMLDivElement;
let root: ReturnType<typeof createRoot>;
let store: ReturnType<typeof makePlayerStore>;
let video: HTMLVideoElement;
beforeEach(async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  native.views = [];
  native.images = [];
  native.gestures = {};
  native.platform = "ios";
  container = document.createElement("div");
  root = createRoot(container);
  video = document.createElement("video");
  store = makePlayerStore("recording");
  store.setState({
    mode: "vod",
    duration: 60,
    playTime: 25,
    videoRef: { current: video },
  });
});
afterEach(async () => {
  await act(async () => root.unmount());
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

async function render(storyboard?: VodStoryboard | null) {
  await act(async () =>
    root.render(
      <PlayerContext.Provider
        value={{
          players: { recording: store },
          createPlayer: () => "recording",
          removePlayer() {},
        }}
      >
        <SeekBar storyboard={storyboard} />
      </PlayerContext.Provider>,
    ),
  );
}

it.each([
  ["ArrowLeft", 5, 0],
  ["ArrowDown", 25, 15],
  ["ArrowRight", 55, 60],
  ["ArrowUp", 25, 35],
  ["Home", 25, 0],
  ["End", 25, 60],
  ["Tab", 25, 25],
])(
  "seeks with web key %s without leaving the recording",
  async (key, start, expected) => {
    native.platform = "web";
    store.setState({ playTime: start as number });
    video.currentTime = start as number;
    await render();
    const slider = native.views.find(
      (view) => view.accessibilityRole === "adjustable",
    );
    expect(slider.tabIndex).toBe(0);
    expect(slider["aria-valuemin"]).toBe(0);
    expect(slider["aria-valuemax"]).toBe(60);
    expect(slider["aria-valuenow"]).toBe(start);
    const event = { nativeEvent: { key }, preventDefault: vi.fn() };
    await act(async () => slider.onKeyDown(event));
    expect(store.getState().playTime).toBe(expected);
    expect(video.currentTime).toBe(expected);
    expect(event.preventDefault).toHaveBeenCalledTimes(key === "Tab" ? 0 : 1);
  },
);

it("exposes an adjustable playback position with a real touch target", async () => {
  await render();
  const slider = native.views.find(
    (view) => view.accessibilityRole === "adjustable",
  );
  expect(slider).toBeDefined();
  expect(slider.accessibilityLabel).toBe("Playback position");
  expect(slider.accessibilityValue).toEqual({ min: 0, max: 60, now: 25 });
  expect(slider.style.height).toBeGreaterThanOrEqual(44);
});

it.each([
  ["increment", 25, 35],
  ["increment", 55, 60],
  ["decrement", 25, 15],
  ["decrement", 5, 0],
  ["activate", 25, 25],
])(
  "handles %s at %s seconds without leaving the recording",
  async (actionName, start, expected) => {
    store.setState({ playTime: start as number });
    video.currentTime = start as number;
    await render();
    const slider = native.views.find(
      (view) => view.accessibilityRole === "adjustable",
    );
    expect(slider).toBeDefined();
    await act(async () =>
      slider.onAccessibilityAction({ nativeEvent: { actionName } }),
    );
    expect(store.getState().playTime).toBe(expected);
    expect(video.currentTime).toBe(expected);
  },
);

it.each([
  [-20, 0],
  [8, 0],
  [50, 30],
  [92, 60],
  [120, 60],
])(
  "clamps a tap at %s within the inset track (including side gutters)",
  async (x, expected) => {
    await render();
    await act(async () =>
      native.views
        .find((view) => view.onLayout)
        .onLayout({ nativeEvent: { layout: { width: 100 } } }),
    );
    await act(async () =>
      native.gestures.tap.onDeactivate({ x, canceled: false }),
    );
    expect(store.getState().playTime).toBe(expected);
    expect(video.currentTime).toBe(expected);
  },
);

it("does not seek when a drag is cancelled", async () => {
  await render();
  await act(async () =>
    native.views
      .find((view) => view.onLayout)
      .onLayout({ nativeEvent: { layout: { width: 100 } } }),
  );
  await act(async () => native.gestures.pan.onBegin({ x: 10 }));
  await act(async () => native.gestures.pan.onUpdate({ x: 80 }));
  expect(
    native.views.findLast((v) => v.testID === "seek-bar-track").style[0].height,
  ).toBe(16);
  await act(async () => native.gestures.pan.onFinalize());
  expect(
    native.views.findLast((v) => v.testID === "seek-bar-track").style[0].height,
  ).toBe(4);
  expect(store.getState().playTime).toBe(25);
});

it.each([0, -1])(
  "omits seeking until a valid duration is available (%s)",
  async (duration) => {
    store.setState({ duration });
    await render();
    expect(container.children).toHaveLength(0);
  },
);

it("maps storyboard timestamps across sheet boundaries and clamps extremes", () => {
  const sb: VodStoryboard = {
    interval: 4,
    width: 160,
    height: 90,
    cols: 10,
    rows: 10,
    count: 205,
    sheets: ["/sheet-0.jpg", "/sheet-1.jpg", "/sheet-2.jpg"],
  };
  expect(storyboardFrameAt(sb, -5)).toEqual({
    sheetUrl: "/sheet-0.jpg",
    col: 0,
    row: 0,
  });
  expect(storyboardFrameAt(sb, 48)).toEqual({
    sheetUrl: "/sheet-0.jpg",
    col: 2,
    row: 1,
  });
  expect(storyboardFrameAt(sb, 404)).toEqual({
    sheetUrl: "/sheet-1.jpg",
    col: 1,
    row: 0,
  });
  expect(storyboardFrameAt(sb, 9999)).toEqual({
    sheetUrl: "/sheet-2.jpg",
    col: 4,
    row: 0,
  });
  // A clip's time 0 starts offsetMs into the storyboard.
  expect(storyboardFrameAt({ ...sb, offsetMs: 8000 }, 40)).toEqual({
    sheetUrl: "/sheet-0.jpg",
    col: 2,
    row: 1,
  });
});

it("shows a clamped storyboard preview card on hover and hides it on leave", async () => {
  const sb: VodStoryboard = {
    interval: 4,
    width: 160,
    height: 90,
    cols: 10,
    rows: 10,
    count: 16,
    sheets: ["/sheet-0.jpg"],
  };
  await render(sb);
  await act(async () =>
    native.views
      .find((view) => view.accessibilityRole === "adjustable")
      .onLayout({ nativeEvent: { layout: { width: 600 } } }),
  );
  expect(
    container.querySelector('[data-testid="seek-bar-preview"]'),
  ).toBeNull();

  // Hover in the left snap zone (0..8px): stays active, snaps to 0:00, and expands track.
  await act(async () => native.gestures.hover.onUpdate({ x: 4 }));
  expect(
    container.querySelector('[data-testid="seek-bar-preview"]')?.textContent,
  ).toBe("0:00");
  let previewView = [...native.views]
    .reverse()
    .find((v) => v.testID === "seek-bar-preview");
  expect(previewView.style.left).toBe(8);
  let trackView = [...native.views]
    .reverse()
    .find((v) => v.testID === "seek-bar-track");
  expect(trackView.style[0].height).toBe(16);

  // Hover in the right snap zone: snaps to end (1:00) and stays inset from edge.
  await act(async () => native.gestures.hover.onUpdate({ x: 596 }));
  expect(
    container.querySelector('[data-testid="seek-bar-preview"]')?.textContent,
  ).toBe("1:00");
  previewView = [...native.views]
    .reverse()
    .find((v) => v.testID === "seek-bar-preview");
  expect(previewView.style.left).toBe(432);
  const lastImage = native.images[native.images.length - 1];
  expect(lastImage.source.uri).toBe("/sheet-0.jpg");
  expect(lastImage.style.transform).toEqual([
    { translateX: -5 * 160 },
    { translateY: -1 * 90 },
  ]);

  await act(async () => native.gestures.hover.onFinalize());
  expect(
    container.querySelector('[data-testid="seek-bar-preview"]'),
  ).toBeNull();
  trackView = [...native.views]
    .reverse()
    .find((v) => v.testID === "seek-bar-track");
  expect(trackView.style[0].height).toBe(4);
  expect(trackView.pointerEvents).toBe("none");
});

it("asks again for a storyboard that's still being generated", async () => {
  vi.useFakeTimers();
  const fetchMock = vi
    .fn()
    .mockResolvedValueOnce({ ok: false, status: 404 })
    .mockResolvedValueOnce({
      ok: true,
      status: 200,
      json: async () => ({
        interval: 2,
        offsetMs: 0,
        width: 160,
        height: 90,
        cols: 10,
        rows: 10,
        count: 30,
        sheets: ["/xrpc/place.stream.playback.getVideoStoryboardSheet?sheet=0"],
      }),
    });
  vi.stubGlobal("fetch", fetchMock);
  store.setState({ src: "at://did:plc:abc/place.stream.video/rkey" });
  await render();
  await act(async () =>
    native.views
      .find((view) => view.accessibilityRole === "adjustable")
      .onLayout({ nativeEvent: { layout: { width: 600 } } }),
  );
  await act(async () => native.gestures.hover.onUpdate({ x: 300 }));
  expect(
    container.querySelector('[data-testid="seek-bar-preview-thumb"]'),
  ).toBeNull();

  await act(() => vi.advanceTimersByTimeAsync(5000));
  expect(fetchMock).toHaveBeenCalledTimes(2);
  expect(
    container.querySelector('[data-testid="seek-bar-preview-thumb"]'),
  ).not.toBeNull();
  // Sheet URLs are the node's, not the app origin's.
  expect(native.images[native.images.length - 1].source.uri).toBe(
    "http://node.test/xrpc/place.stream.playback.getVideoStoryboardSheet?sheet=0",
  );
});

it("rewinds a live WebRTC stream into DVR HLS, restores WebRTC on jumpToLive, and hides when DVR is disabled", async () => {
  const lsStore = createStore<any>()(() => ({
    livestream: {
      record: { createdAt: "2026-12-09T00:00:00.000Z" },
    },
    segment: {
      startTime: "2026-12-09T00:00:58.000Z",
      distributionPolicy: { dvrEnabled: true, dvrWindowSeconds: 300 },
    },
  }));
  store.setState({
    mode: "live",
    protocol: PlayerProtocol.WEBRTC,
    duration: 0,
    playTime: 0,
  });

  await act(async () =>
    root.render(
      <LivestreamContext.Provider value={{ store: lsStore }}>
        <PlayerContext.Provider
          value={{
            players: { recording: store },
            createPlayer: () => "recording",
            removePlayer() {},
          }}
        >
          <SeekBar />
        </PlayerContext.Provider>
      </LivestreamContext.Provider>,
    ),
  );

  const slider = native.views.find(
    (view) => view.accessibilityRole === "adjustable",
  );
  expect(slider).toBeDefined();
  expect(slider.accessibilityLabel).toBe("Live DVR position");

  await act(async () =>
    slider.onLayout({ nativeEvent: { layout: { width: 100 } } }),
  );
  await act(async () => native.gestures.hover.onUpdate({ x: 50 }));
  expect(
    container.querySelector('[data-testid="seek-bar-preview"]')?.textContent,
  ).toBe("-0:30");

  await act(async () =>
    native.gestures.tap.onDeactivate({ x: 50, canceled: false }),
  );
  expect(store.getState().protocol).toBe(PlayerProtocol.HLS);
  expect(store.getState().dvrReturnToWebRTC).toBe(true);
  expect(store.getState().pendingDvrBehindSec).toBe(30);

  act(() => store.getState().jumpToLive());
  expect(store.getState().protocol).toBe(PlayerProtocol.WEBRTC);
  expect(store.getState().dvrReturnToWebRTC).toBe(false);
  expect(store.getState().pendingDvrBehindSec).toBeNull();

  // Turning DVR off hides the live seekbar.
  await act(async () =>
    lsStore.setState({
      segment: {
        startTime: "2026-12-09T00:00:58.000Z",
        distributionPolicy: { dvrEnabled: false },
      },
    }),
  );
  expect(container.children).toHaveLength(0);

  // Paused native HLS (no DOM videoRef) resumes playback via togglePlayPause on jumpToLive.
  const toggleSpy = vi.fn();
  const seekSpy = vi.fn();
  store.setState({
    protocol: PlayerProtocol.HLS,
    dvrReturnToWebRTC: false,
    status: PlayerStatus.PAUSE,
    duration: 120,
    seekableStart: 20,
    videoRef: null,
    togglePlayPause: toggleSpy,
    seekTo: seekSpy,
  });
  act(() => store.getState().jumpToLive());
  expect(seekSpy).toHaveBeenCalledWith(118);
  expect(toggleSpy).toHaveBeenCalledTimes(1);
});

it("hides live DVR seekbar when disableDvr is set (Live Dashboard) or during pre-live with an old livestream record", async () => {
  const lsStore = createStore<any>(() => ({
    livestream: {
      record: {
        createdAt: "2026-12-08T01:00:00.000Z",
        lastSeenAt: "2026-12-08T02:00:00.000Z",
        endedAt: "2026-12-08T02:00:00.000Z",
      },
    },
    segment: {
      startTime: "2026-12-09T00:01:00.000Z",
      distributionPolicy: { dvrEnabled: true },
    },
  }));
  store.setState({
    mode: "live",
    protocol: PlayerProtocol.WEBRTC,
    dvrDisabled: false,
    duration: 0,
    playTime: 0,
  });

  await act(async () =>
    root.render(
      <LivestreamContext.Provider value={{ store: lsStore }}>
        <PlayerContext.Provider
          value={{
            players: { recording: store },
            createPlayer: () => "recording",
            removePlayer() {},
          }}
        >
          <SeekBar />
        </PlayerContext.Provider>
      </LivestreamContext.Provider>,
    ),
  );
  // Pre-live with ended prior livestream record must not show a 23-hour rewind bar.
  expect(container.children).toHaveLength(0);

  // Even with an active livestream, dvrDisabled (Live Dashboard monitor) hides DVR seekbar.
  await act(async () => {
    lsStore.setState({
      livestream: {
        record: {
          createdAt: "2026-12-09T00:00:00.000Z",
          lastSeenAt: "2026-12-09T00:01:00.000Z",
        },
      },
      segment: {
        startTime: "2026-12-09T00:01:00.000Z",
        distributionPolicy: { dvrEnabled: true },
      },
    });
    store.setState({ dvrDisabled: true });
  });
  expect(container.children).toHaveLength(0);
});

it("disables pan, tap, and hover gestures when controls are hidden", async () => {
  await act(async () =>
    root.render(
      <PlayerContext.Provider
        value={{
          players: { recording: store },
          createPlayer: () => "recording",
          removePlayer() {},
        }}
      >
        <SeekBar visible={false} />
      </PlayerContext.Provider>,
    ),
  );
  expect(native.gestures.pan.enabled).toBe(false);
  expect(native.gestures.tap.enabled).toBe(false);
  expect(native.gestures.hover.enabled).toBe(false);

  await act(async () =>
    root.render(
      <PlayerContext.Provider
        value={{
          players: { recording: store },
          createPlayer: () => "recording",
          removePlayer() {},
        }}
      >
        <SeekBar visible={true} />
      </PlayerContext.Provider>,
    ),
  );
  expect(native.gestures.pan.enabled).toBe(true);
  expect(native.gestures.tap.enabled).toBe(true);
  expect(native.gestures.hover.enabled).toBe(true);
});
