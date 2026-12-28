import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { PlayerKeyboardShortcuts } from "../src/components/mobile-player/ui/player-keyboard-shortcuts";
import {
  HLSPlayer,
  ProgressiveMP4Player,
} from "../src/components/mobile-player/video";
import { LivestreamContext } from "../src/livestream-store/context";
import { makeLivestreamStore } from "../src/livestream-store/use-store";
import { PlayerContext } from "../src/player-store/context";
import { PlayerStatus } from "../src/player-store/player-state";
import { makePlayerStore } from "../src/player-store/player-store";

vi.mock("../src/components/captions/use-text-track-captions", () => ({
  useTextTrackCaptions: () => {},
}));
const hlsMock = vi.hoisted(() => {
  type Listener = (...args: unknown[]) => void;
  class FakeAbrController {
    nextAutoLevel = 0;
    firstAutoLevel = 0;
    constructor(_hls: unknown) {}
  }
  class FakeHls {
    static isSupported = () => true;
    static DefaultConfig = { abrController: FakeAbrController };
    static Events = {
      MANIFEST_PARSED: "hlsManifestParsed",
      LEVEL_SWITCHED: "hlsLevelSwitched",
      ERROR: "hlsError",
    };
    static ErrorTypes = {
      NETWORK_ERROR: "networkError",
      MEDIA_ERROR: "mediaError",
    };
    levels: {
      width: number;
      height: number;
      frameRate?: number;
      videoCodec?: string;
    }[] = [
      { width: 1280, height: 720, frameRate: 60, videoCodec: "avc1.64001f" },
      { width: 1920, height: 1080, videoCodec: "avc1.64002a" },
    ];
    autoLevelCapping = -1;
    startLevel = -1;
    manualLevel = -1;
    currentLevelWrites: number[] = [];
    loadLevelWrites: number[] = [];
    listeners = new Map<string, Listener[]>();

    constructor(_config?: unknown) {
      hlsMock.instances.push(this);
    }
    set currentLevel(level: number) {
      this.manualLevel = level;
      this.currentLevelWrites.push(level);
    }
    get currentLevel(): number {
      return this.manualLevel;
    }
    set loadLevel(level: number) {
      this.manualLevel = level;
      this.loadLevelWrites.push(level);
    }
    get loadLevel(): number {
      return this.manualLevel;
    }
    loadSource(_url: string) {}
    attachMedia(_video: HTMLVideoElement) {}
    startLoad(_pos?: number) {}
    stopLoad() {}
    destroy() {}
    recoverMediaError() {}
    on(event: string, cb: Listener) {
      const list = this.listeners.get(event) ?? [];
      list.push(cb);
      this.listeners.set(event, list);
    }
    emit(event: string, ...args: unknown[]) {
      for (const cb of this.listeners.get(event) ?? []) {
        cb(...args);
      }
    }
  }
  return {
    FakeHls,
    instances: [] as FakeHls[],
  };
});

vi.mock("hls.js", () => ({ default: hlsMock.FakeHls }));

vi.hoisted(() => {
  const buffer = (globalThis as { Buffer?: typeof Buffer }).Buffer;
  if (!buffer) return;

  const uint8Array = Uint8Array as typeof Uint8Array & {
    fromBase64?: (value: string) => Uint8Array;
  };
  if (!uint8Array.fromBase64) {
    uint8Array.fromBase64 = (value) =>
      new Uint8Array(buffer.from(value, "base64"));
  }
  const uint8ArrayPrototype = Uint8Array.prototype as Uint8Array & {
    toBase64?: () => string;
  };
  if (!uint8ArrayPrototype.toBase64) {
    uint8ArrayPrototype.toBase64 = function () {
      return buffer.from(this).toString("base64");
    };
  }
});

vi.mock("react-native", () => ({ Platform: { OS: "web" } }));
vi.mock("../src/storage", () => ({
  default: { getItem: async () => null, setItem: async () => {} },
}));

vi.mock("../src/components/ui/index", () => ({
  Text: () => null,
  View: () => null,
}));
vi.mock("../src/components/ui/loader", () => ({ Loader: () => null }));
vi.mock("../src/components/mobile-player/use-webrtc", () => ({
  default: () => {},
  useWebRTCIngest: () => {},
}));
vi.mock("../src/components/mobile-player/webrtc-diagnostics", () => ({
  logWebRTCDiagnostics: () => {},
  useWebRTCDiagnostics: () => ({}),
}));
vi.mock("../src/components/mobile-player/webrtc-primitives", () => ({
  checkWebRTCSupport: () => {},
}));

vi.mock("../src", async () => {
  const [{ usePlayerStore }, { PlayerProtocol, PlayerStatus }] =
    await Promise.all([
      vi.importActual<typeof import("../src/player-store/player-store")>(
        "../src/player-store/player-store",
      ),
      vi.importActual<typeof import("../src/player-store/player-state")>(
        "../src/player-store/player-state",
      ),
    ]);

  return {
    PlayerProtocol,
    PlayerStatus,
    usePlayerStore,
    useEffectiveVolume: () => 1,
    useMuted: () => false,
    useSetMuted: () => () => {},
    useStreamplaceStore: (selector: (state: { url: string }) => unknown) =>
      selector({ url: "" }),
  };
});

describe("video playback around paused seeks", () => {
  const playerId = "paused-seek-test";
  let root: Root;
  let host: HTMLDivElement;
  let store: ReturnType<typeof makePlayerStore>;
  let video: HTMLVideoElement;
  let paused: boolean;

  beforeEach(async () => {
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
    paused = false;
    store = makePlayerStore(playerId);
    store.getState().setMode("vod");
    store.getState().setStatus(PlayerStatus.PLAYING);
    store.getState().setDuration(120);
    store.getState().setSelectedRendition("1080p");
    store.getState().setVodLevels([{ name: "1080p", frameRate: 60 }]);
    store.setState({ playerEvent: () => {} });

    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    await act(async () => {
      root.render(
        <PlayerContext.Provider
          value={{
            players: { [playerId]: store },
            createPlayer: () => playerId,
            removePlayer: () => {},
          }}
        >
          <>
            <ProgressiveMP4Player url="/video.mp4" />
            <PlayerKeyboardShortcuts />
          </>
        </PlayerContext.Provider>,
      );
    });

    video = host.querySelector("video")!;
    Object.defineProperties(video, {
      duration: { configurable: true, value: 120 },
      paused: { configurable: true, get: () => paused },
    });
    vi.spyOn(video, "play").mockImplementation(async () => {
      paused = false;
    });
    vi.spyOn(video, "pause").mockImplementation(() => {
      paused = true;
      video.dispatchEvent(new Event("pause"));
    });
  });

  afterEach(async () => {
    await act(async () => root.unmount());
    host.remove();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it("does not autoplay after a paused frame seek becomes playable", async () => {
    await act(async () => {
      video.pause();
    });
    expect(store.getState().status).toBe(PlayerStatus.PAUSE);

    const timeBeforeSeek = video.currentTime;
    await act(async () => {
      window.dispatchEvent(
        new KeyboardEvent("keydown", { key: ".", cancelable: true }),
      );
    });
    expect(video.currentTime).toBeGreaterThan(timeBeforeSeek);

    await act(async () => {
      video.dispatchEvent(new Event("canplay"));
      video.dispatchEvent(new Event("canplaythrough"));
    });

    expect(video.paused).toBe(true);
    expect(video.play).not.toHaveBeenCalled();
    expect(store.getState().status).toBe(PlayerStatus.PAUSE);
  });

  it("attempts autoplay once when the video first becomes playable", async () => {
    await act(async () => {
      video.dispatchEvent(new Event("canplay"));
      video.dispatchEvent(new Event("canplaythrough"));
    });

    expect(video.play).toHaveBeenCalledTimes(1);
  });
});

describe("HLSPlayer level application", () => {
  const playerId = "hls-level-test";
  let root: Root;
  let host: HTMLDivElement;
  let store: ReturnType<typeof makePlayerStore>;
  let livestreamStore: ReturnType<typeof makeLivestreamStore>;

  beforeEach(() => {
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
    hlsMock.instances.length = 0;
    store = makePlayerStore(playerId);
    store.setState({ playerEvent: () => {} });
    livestreamStore = makeLivestreamStore();
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    await act(async () => root.unmount());
    host.remove();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  async function mountHlsPlayer() {
    await act(async () => {
      root.render(
        <LivestreamContext.Provider value={{ store: livestreamStore }}>
          <PlayerContext.Provider
            value={{
              players: { [playerId]: store },
              createPlayer: () => playerId,
              removePlayer: () => {},
            }}
          >
            <HLSPlayer url="https://stream.test/live.m3u8" />
          </PlayerContext.Provider>
        </LivestreamContext.Provider>,
      );
      await Promise.resolve();
    });
    expect(hlsMock.instances).toHaveLength(1);
    return hlsMock.instances[0];
  }

  it("does not flush via hls.currentLevel on repeated live segment updates", async () => {
    const hls = await mountHlsPlayer();

    await act(async () => {
      hls.emit(hlsMock.FakeHls.Events.MANIFEST_PARSED);
    });
    expect(hls.currentLevelWrites).toEqual([]);
    expect(hls.autoLevelCapping).toBe(-1);

    // Every ~1s live segment replaces segment.video with a fresh array.
    for (let i = 0; i < 3; i++) {
      await act(async () => {
        livestreamStore.setState({
          segment: {
            video: [
              {
                codec: "h264",
                width: 1920,
                height: 1080,
                framerate: { num: 60, den: 1 },
              },
            ],
          } as any,
        });
      });
    }
    expect(hls.currentLevelWrites).toEqual([]);

    // Late high-fps metadata tightens autoLevelCapping without flushing currentLevel.
    await act(async () => {
      livestreamStore.setState({
        segment: {
          video: [
            {
              codec: "h264",
              width: 1920,
              height: 1080,
              framerate: { num: 120, den: 1 },
            },
          ],
        } as any,
      });
    });
    expect(hls.autoLevelCapping).toBe(0);
    expect(hls.currentLevelWrites).toEqual([]);

    // Manual quality switches write currentLevel once, and subsequent segments stay quiet.
    await act(async () => {
      store.getState().setSelectedRendition("source");
    });
    expect(hls.currentLevelWrites).toEqual([1]);

    await act(async () => {
      livestreamStore.setState({
        segment: {
          video: [
            {
              codec: "h264",
              width: 1920,
              height: 1080,
              framerate: { num: 120, den: 1 },
            },
          ],
        } as any,
      });
    });
    expect(hls.currentLevelWrites).toEqual([1]);

    await act(async () => {
      store.getState().setSelectedRendition("auto");
    });
    expect(hls.currentLevelWrites).toEqual([1, -1]);
  });

  it("pins initial rendition via startLevel and loadLevel without flushing currentLevel", async () => {
    store.getState().setSelectedRendition("source");
    const hls = await mountHlsPlayer();

    await act(async () => {
      hls.emit(hlsMock.FakeHls.Events.MANIFEST_PARSED);
    });
    expect(hls.startLevel).toBe(1);
    expect(hls.loadLevelWrites).toEqual([1]);
    expect(hls.currentLevelWrites).toEqual([]);
  });
});
