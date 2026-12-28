import { act, createElement, ReactNode, useRef } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { VodControls } from "../src/components/mobile-player/ui/vod-controls";
import { NativeVideo } from "../src/components/mobile-player/video-async.native";
import VideoRetry from "../src/components/mobile-player/video-retry";
import { PlayerContext } from "../src/player-store/context";
import { PlayerProtocol } from "../src/player-store/player-state";
import { makePlayerStore } from "../src/player-store/player-store";

const native = vi.hoisted(() => ({ player: null as any }));
vi.mock("expo-video", () => ({
  VideoView: () => createElement("div"),
  useVideoPlayer: (_source: unknown, setup: (player: any) => void) => {
    const ref = useRef<any>(null);
    if (!ref.current) {
      const listeners = new Map<string, Set<(event: any) => void>>();
      ref.current = {
        currentTime: 0,
        duration: 60,
        status: "readyToPlay",
        playing: false,
        addListener(name: string, callback: (event: any) => void) {
          if (!listeners.has(name)) listeners.set(name, new Set());
          listeners.get(name)!.add(callback);
          return { remove: () => listeners.get(name)!.delete(callback) };
        },
        play() {
          this.playing = true;
          queueMicrotask(() => this.emit("playingChange", { isPlaying: true }));
        },
        pause() {
          this.playing = false;
          queueMicrotask(() =>
            this.emit("playingChange", { isPlaying: false }),
          );
        },
        emit(name: string, event: any) {
          listeners.get(name)?.forEach((callback) => callback(event));
        },
      };
      native.player = ref.current;
      setup(ref.current);
    }
    return ref.current;
  },
}));
vi.mock("react-native", () => ({ Linking: {}, Platform: { OS: "ios" } }));
vi.mock("react-native-webrtc", () => ({}));
vi.mock("lucide-react-native", () => ({
  ArrowRight: () => null,
  Pause: () => null,
  Play: () => null,
  RotateCcw: () => null,
}));
vi.mock("../src/components/ui", () => ({
  View: ({ children }: any) => createElement("div", null, children),
  Text: ({ children }: any) => createElement("span", null, children),
  IconButton: ({ children, accessibilityLabel, onPress }: any) =>
    createElement(
      "button",
      { "aria-label": accessibilityLabel, onClick: onPress },
      children,
    ),
}));
vi.mock("../src/player-store", async () => ({
  ...(await import("../src/player-store/player-state")),
  ...(await import("../src/player-store/player-store")),
}));
vi.mock("../src/components/mobile-player/use-webrtc", () => ({}));
vi.mock("../src/components/mobile-player/webrtc-primitives.native", () => ({}));
vi.mock("../src/components/mobile-player/shared", () => ({
  srcToUrl: () => ({ url: "https://media.example/recording.m3u8" }),
}));
vi.mock("../src/livestream-store", () => ({
  useLivestreamStoreOptional: () => undefined,
}));
vi.mock("../src/components/captions/use-native-subtitles", () => ({
  useNativeSubtitles: () => {},
}));
vi.mock("../src/streamplace-store", () => ({}));
vi.mock("../src/storage", () => ({
  default: { getItem: async () => null, setItem: async () => {} },
}));
vi.mock("../src", async () => ({
  ...(await import("../src/player-store/player-state")),
  ...(await import("../src/player-store/player-store")),
  useMuted: () => false,
  useEffectiveVolume: () => 1,
  useStreamplaceStore: () => "https://node.example",
}));

let root: ReturnType<typeof createRoot>;
let container: HTMLDivElement;
let store: ReturnType<typeof makePlayerStore>;
beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.spyOn(console, "log").mockImplementation(() => {});
  container = document.createElement("div");
  root = createRoot(container);
  store = makePlayerStore("recording");
  store.setState({ mode: "vod", playerEvent: () => {} });
});
afterEach(async () => {
  await act(async () => root.unmount());
  vi.restoreAllMocks();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});
async function render(children?: ReactNode) {
  await act(async () =>
    root.render(
      <PlayerContext.Provider
        value={{
          players: { recording: store },
          createPlayer: () => "recording",
          removePlayer() {},
        }}
      >
        <NativeVideo />
        {children}
      </PlayerContext.Provider>,
    ),
  );
}

it("keeps an intentional recording pause distinct from buffering and resumes", async () => {
  vi.useFakeTimers();
  await render();
  expect(store.getState().status).toBe("playing");
  expect(store.getState().duration).toBe(60);
  native.player.currentTime = 12.125;
  await act(async () => store.getState().togglePlayPause());
  expect(native.player.playing).toBe(false);
  expect(store.getState().status).toBe("pause");
  expect(store.getState().playTime).toBe(12.125);
  await act(async () => store.getState().togglePlayPause());
  expect(native.player.playing).toBe(true);
  expect(store.getState().status).toBe("playing");
});

it("reports the native playhead immediately and between store updates", async () => {
  vi.useFakeTimers();
  await render();
  native.player.currentTime = 0.025;
  const positions: number[] = [];
  const unsubscribe = store.getState().observePlayhead!((time) =>
    positions.push(time),
  );
  try {
    native.player.emit("timeUpdate", { currentTime: 0.05 });
    native.player.emit("timeUpdate", { currentTime: 0.075 });
    expect(positions).toEqual([0.025, 0.05, 0.075]);
  } finally {
    unsubscribe();
  }
});

it("keeps live playback waiting when the native player stops", async () => {
  store.setState({ mode: "live" });
  await render();
  await act(async () => native.player.pause());
  expect(store.getState().status).toBe("waiting");
});

it("does not treat a reported playback position as a seek request", async () => {
  await render();
  native.player.currentTime = 26;
  await act(async () => store.getState().setPlayTime(24));
  expect(native.player.currentTime).toBe(26);
});

it("keeps a buffering recording distinct from an intentional pause", async () => {
  await render();
  native.player.status = "loading";
  await act(async () =>
    native.player.emit("playingChange", { isPlaying: false }),
  );
  expect(store.getState().status).toBe("waiting");
});

it.each([
  [60, "readyToPlay"],
  [59.98, "loading"],
] as const)(
  "replays from zero after playback finishes at %s seconds (%s)",
  async (endTime, nativeStatus) => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    await render(<VodControls />);
    await act(async () => {
      native.player.currentTime = endTime;
      native.player.status = nativeStatus;
      native.player.pause();
      native.player.emit("playToEnd", {});
      vi.advanceTimersByTime(500);
    });
    expect(store.getState().status).toBe("pause");
    const replay = container.querySelector<HTMLButtonElement>(
      '[aria-label="Replay"]',
    );
    expect(replay).not.toBeNull();
    await act(async () => replay!.click());
    expect(native.player.currentTime).toBe(0);
    expect(native.player.playing).toBe(true);
    expect(store.getState().playTime).toBe(0);
    expect(store.getState().status).toBe("playing");
    expect(container.querySelector('[aria-label="Pause"]')).not.toBeNull();
  },
);

it.each([20, 59.9])(
  "allows seeking to %s in a finished recording before resuming",
  async (time) => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    await render(<VodControls />);
    await act(async () => {
      native.player.currentTime = 59.98;
      native.player.pause();
      native.player.emit("playToEnd", {});
      vi.advanceTimersByTime(500);
    });
    expect(container.querySelector('[aria-label="Replay"]')).not.toBeNull();
    await act(async () => store.getState().seekTo(time));
    await act(async () => vi.advanceTimersByTime(500));
    expect(native.player.currentTime).toBe(time);
    expect(store.getState().playTime).toBe(time);
    expect(container.querySelector('[aria-label="Replay"]')).toBeNull();
    await act(async () =>
      container
        .querySelector<HTMLButtonElement>('[aria-label="Play"]')!
        .click(),
    );
    expect(native.player.playing).toBe(true);
    expect(native.player.currentTime).toBe(time);
  },
);

it.each([
  [59.9, 60],
  [0, 0],
])(
  "resumes at %s seconds with duration %s without offering replay",
  async (time, duration) => {
    await render(<VodControls />);
    await act(async () => {
      native.player.currentTime = time;
      native.player.duration = duration;
      native.player.pause();
      store.setState({ duration, playTime: time });
    });
    expect(container.querySelector('[aria-label="Replay"]')).toBeNull();
    const play = container.querySelector<HTMLButtonElement>(
      '[aria-label="Play"]',
    );
    expect(play).not.toBeNull();
    await act(async () => play!.click());
    expect(native.player.currentTime).toBe(time);
    expect(native.player.playing).toBe(true);
  },
);

it("resumes a live stream at its current position", async () => {
  store.setState({ mode: "live" });
  await render();
  await act(async () => {
    native.player.currentTime = 60;
    native.player.pause();
  });
  await act(async () => store.getState().togglePlayPause());
  expect(native.player.currentTime).toBe(60);
  expect(native.player.playing).toBe(true);
});

it("caps native HLS maxResolution to 1080p by default and clears it when high quality is allowed or source is picked", async () => {
  store.setState({ mode: "live", selectedRendition: "auto" });
  await render();
  expect(native.player.maxResolution).toEqual({ width: 1920, height: 1920 });

  await act(async () => store.getState().setAllowHighQuality(true));
  expect(native.player.maxResolution).toBeNull();

  await act(async () => store.getState().setAllowHighQuality(false));
  expect(native.player.maxResolution).toEqual({ width: 1920, height: 1920 });

  await act(async () => store.getState().setSelectedRendition("source"));
  expect(native.player.maxResolution).toBeNull();
});

it("respects native track frame rates in auto mode and caps named >1080p selections", async () => {
  store.setState({ mode: "vod", selectedRendition: "auto" });
  await render();
  await act(async () => {
    native.player.emit("sourceLoad", {
      availableVideoTracks: [
        { size: { width: 1280, height: 720 }, frameRate: 60 },
        { size: { width: 1920, height: 1080 }, frameRate: 120 },
        { size: { width: 2560, height: 1440 }, frameRate: 60 },
        { size: { width: 3840, height: 2160 }, frameRate: 120 },
      ],
    });
  });
  // Auto avoids 1080p120 and caps to 720p60.
  expect(native.player.maxResolution).toEqual({ width: 1280, height: 720 });

  // Manually picking 1440p caps to 1440p instead of allowing 2160p.
  await act(async () => {
    store.getState().setAllowHighQuality(true);
    store.getState().setSelectedRendition("1440p");
  });
  expect(native.player.maxResolution).toEqual({ width: 2560, height: 1440 });
});

it("keeps an intentional live DVR pause paused across VideoRetry timers and resumes on toggle", async () => {
  vi.useFakeTimers();
  store.setState({ mode: "live", protocol: PlayerProtocol.HLS });
  await act(async () =>
    root.render(
      <PlayerContext.Provider
        value={{
          players: { recording: store },
          createPlayer: () => "recording",
          removePlayer() {},
        }}
      >
        <VideoRetry>
          <NativeVideo />
        </VideoRetry>
      </PlayerContext.Provider>,
    ),
  );
  const firstPlayer = native.player;
  expect(store.getState().status).toBe("playing");

  await act(async () => store.getState().togglePlayPause());
  expect(store.getState().status).toBe("pause");
  expect(firstPlayer.playing).toBe(false);

  // Neither the 2-3.5s jitter retry nor the 5s stall watchdog may remount a paused DVR player.
  await act(async () => {
    await vi.advanceTimersByTimeAsync(10_000);
  });
  expect(native.player).toBe(firstPlayer);
  expect(store.getState().status).toBe("pause");
  expect(firstPlayer.playing).toBe(false);

  await act(async () => store.getState().togglePlayPause());
  expect(store.getState().status).toBe("playing");
  expect(firstPlayer.playing).toBe(true);
});
