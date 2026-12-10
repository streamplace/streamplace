import { describe, expect, it, vi } from "vitest";
import { makePlayerStore } from "../src/player-store/player-store";

vi.mock("../src/livestream-store", () => ({
  useLivestreamStore: () => ({}),
}));
vi.mock("../src/streamplace-store", () => ({
  useStreamplaceStore: () => ({}),
}));
const mockStorage = vi.hoisted(() => ({
  map: new Map<string, string>(),
  getItem: vi.fn(async (key: string) => mockStorage.map.get(key) ?? null),
  setItem: vi.fn(async (key: string, value: string) => {
    mockStorage.map.set(key, value);
  }),
}));
vi.mock("../src/storage", () => ({
  default: mockStorage,
}));

describe("VOD playback controls", () => {
  it("clamps playback speed and resets it when switching to live", () => {
    const store = makePlayerStore();
    const { setMode, setPlaybackRate } = store.getState();

    expect(store.getState().playbackRate).toBe(1);

    setMode("vod");
    setPlaybackRate(1.25);
    expect(store.getState().playbackRate).toBe(1.25);

    setPlaybackRate(3);
    expect(store.getState().playbackRate).toBe(2);

    setMode("live");
    setPlaybackRate(0.5);
    expect(store.getState().playbackRate).toBe(1);
  });

  it("keeps only the latest player feedback action", () => {
    const store = makePlayerStore();
    const { showFeedback } = store.getState();

    showFeedback({ type: "speed", playbackRate: 1.25 });
    showFeedback({ type: "frame", direction: "forward" });

    expect(store.getState().feedback).toEqual({
      type: "frame",
      direction: "forward",
    });
  });
});

describe("ABR high-quality preference", () => {
  it("defaults to auto rendition with high quality capped, persists updates, and hydrates from storage", async () => {
    mockStorage.map.clear();
    mockStorage.getItem.mockClear();
    mockStorage.setItem.mockClear();

    const store = makePlayerStore();
    expect(store.getState().selectedRendition).toBe("auto");
    expect(store.getState().allowHighQuality).toBe(false);

    store.getState().setAllowHighQuality(true);
    expect(store.getState().allowHighQuality).toBe(true);
    expect(mockStorage.setItem).toHaveBeenCalledWith(
      "player-allow-high-quality",
      "true",
    );

    // A new player instance hydrates the saved preference from storage.
    const nextStore = makePlayerStore();
    await new Promise((r) => setTimeout(r, 0));
    expect(nextStore.getState().allowHighQuality).toBe(true);
  });

  it("does not overwrite a user change with a slower storage hydration read", async () => {
    mockStorage.map.set("player-allow-high-quality", "false");
    const pending = Promise.withResolvers<string | null>();
    mockStorage.getItem.mockImplementationOnce(async () => null); // protocol
    mockStorage.getItem.mockImplementationOnce(() => pending.promise);

    const store = makePlayerStore();
    store.getState().setAllowHighQuality(true);
    pending.resolve("false");
    await new Promise((r) => setTimeout(r, 0));
    expect(store.getState().allowHighQuality).toBe(true);
  });
});
