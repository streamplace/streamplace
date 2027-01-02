import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { useStore } from "zustand";
import { LiveBubble } from "../../app/components/mobile/desktop-ui/live-bubble";
import { LiveStats } from "../../app/components/mobile/live-stats";
import { makeLivestreamStore } from "../../core/src/livestream-store/store";
import { spacing, typeScale } from "../src/lib/theme/tokens";

const fixture = vi.hoisted(() => ({
  store: null as ReturnType<typeof makeLivestreamStore> | null,
  mode: "live",
  player: {} as Record<string, any>,
}));
function View({ children, accessibilityLabel, style }: any) {
  return (
    <div
      aria-label={accessibilityLabel}
      style={Object.assign({}, ...[style].flat(Infinity))}
    >
      {children}
    </div>
  );
}
function Text({ children, accessibilityLabel }: any) {
  return <span aria-label={accessibilityLabel}>{children}</span>;
}
vi.mock("react-native", () => ({
  View,
  Text,
  Pressable: ({ children, testID, onPress }: any) => (
    <button data-testid={testID} onClick={onPress}>
      {children}
    </button>
  ),
  StyleSheet: { create: (styles: unknown) => styles },
  Platform: { OS: "web", select: () => null },
}));
vi.mock("lucide-react-native", () => ({
  UsersRound: () => null,
  Pause: () => null,
  Play: () => null,
}));
vi.mock("@streamplace/components", async () => {
  const atoms = await import("../src/lib/theme/atoms");
  return {
    Text,
    View,
    IconButton: ({ children, testID, onPress }: any) => (
      <button data-testid={testID} onClick={onPress}>
        {children}
      </button>
    ),
    Badge: ({ children }: any) => (
      <span data-testid="live-status">{children}</span>
    ),
    LiveBadge: () => <span data-testid="live-status">LIVE</span>,
    zero: atoms,
    useLivestreamStore: (select: any) => useStore(fixture.store!, select),
    usePlayerStore: (select: any) =>
      select({ mode: fixture.mode, ...fixture.player }),
    useViews: () => useStore(fixture.store!, (state) => state.viewers),
    useTranslation: () => ({
      t: (_key: string, values: any) => `${values.count} watching`,
    }),
  };
});
vi.mock("../src/components/ui", () => ({
  useTheme: () => ({ theme: { colors: { live: "red" }, spacing, typeScale } }),
}));
vi.mock("../src/components/ui/text", () => ({ Text }));

let root: ReturnType<typeof createRoot>;
let container: HTMLDivElement;
beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.useFakeTimers();
  vi.setSystemTime(new Date("2026-10-30T12:00:00Z"));
  fixture.mode = "live";
  fixture.player = {};
  fixture.store = makeLivestreamStore();
  fixture.store.setState({
    viewers: 12,
    livestream: {
      record: {
        createdAt: "2026-10-30T10:46:45Z",
        lastSeenAt: new Date().toISOString(),
      },
    } as any,
    segment: {
      startTime: new Date().toISOString(),
      distributionPolicy: { dvrEnabled: true },
    } as any,
  });
  container = document.createElement("div");
  root = createRoot(container);
});
afterEach(async () => {
  await act(async () => root.unmount());
  expect(vi.getTimerCount()).toBe(0);
  vi.useRealTimers();
  vi.unstubAllGlobals();
});
async function render() {
  await act(async () => root.render(createElement(LiveStats)));
}

it("shows only the viewer count and keeps it current", async () => {
  await render();
  expect(container.textContent).toBe("12");
  expect(container.querySelector('[aria-label="12 watching"]')).not.toBeNull();
  await act(async () => {
    vi.advanceTimersByTime(1000);
    fixture.store!.setState({ viewers: 24 });
  });
  expect(container.textContent).toBe("24");
  expect(container.querySelector('[aria-label="24 watching"]')).not.toBeNull();
});

it.each([0, null])(
  "preserves zero viewers and hides an unknown count (%s)",
  async (viewers) => {
    fixture.store!.setState({ viewers });
    await render();
    expect(container.textContent).toBe(viewers === 0 ? "0" : "");
    expect(container.querySelector('[aria-label="0 watching"]') !== null).toBe(
      viewers === 0,
    );
  },
);

it.each(["offline", "ended", "vod"])(
  "hides the live readout when %s",
  async (state) => {
    if (state === "vod") fixture.mode = "vod";
    const livestream = fixture.store!.getState().livestream!;
    if (state === "ended")
      livestream.record.endedAt = new Date().toISOString() as any;
    if (state === "offline") {
      livestream.record.lastSeenAt = "2026-10-30T10:00:00Z" as any;
      fixture.store!.setState({ segment: null });
    }
    await render();
    expect(container.textContent).toBe("");
  },
);

it("hides the viewer count when live activity expires", async () => {
  await render();
  expect(container.textContent).toBe("12");
  await act(async () => vi.advanceTimersByTime(10_000));
  expect(container.textContent).toBe("");
});

it("keeps the player badge and viewer count in sync when activity expires and resumes", async () => {
  await act(async () =>
    root.render(
      <>
        <LiveBubble />
        <LiveStats />
      </>,
    ),
  );
  const status = () =>
    container.querySelector('[data-testid="live-status"]')?.textContent;
  expect(status()).toBe("LIVE");
  await act(async () => vi.advanceTimersByTime(10_000));
  expect(status()).toBe("OFFLINE");
  expect(container.querySelector('[aria-label="12 watching"]')).toBeNull();

  await act(async () => {
    const livestream = fixture.store!.getState().livestream!;
    fixture.store!.setState({
      livestream: {
        ...livestream,
        record: { ...livestream.record, lastSeenAt: new Date().toISOString() },
      },
    });
  });
  expect(status()).toBe("LIVE");
  expect(container.querySelector('[aria-label="12 watching"]')).not.toBeNull();
});

it.each([false, true])(
  "keeps an ended stream offline or connecting (broadcasting=%s)",
  async (broadcasting) => {
    fixture.store!.getState().livestream!.record.endedAt =
      new Date().toISOString() as any;
    await act(async () =>
      root.render(<LiveBubble broadcasting={broadcasting} />),
    );
    expect(container.textContent).toBe(broadcasting ? "CONNECTING" : "OFFLINE");
  },
);

it("does not show a live badge during recorded playback", async () => {
  fixture.mode = "vod";
  await act(async () => root.render(<LiveBubble />));
  expect(container.textContent).toBe("");
});

it("pins the behind-real-time counter during active 1x HLS DVR and counts down once ended", async () => {
  fixture.player = {
    protocol: "hls",
    status: "playing",
    playbackRate: 1,
    duration: 120,
    seekableStart: 0,
    playTime: 55,
    dvrSeekEpoch: 1,
    pendingDvrBehindSec: null,
  };
  await render();
  expect(
    container.querySelector('[data-testid="player-live-badge"]')?.textContent,
  ).toBe("LIVE · -1:05");

  // ±1-2s HLS segment boundary jitter leaves the pinned counter steady at -1:05.
  fixture.player = { ...fixture.player, duration: 121, playTime: 57 };
  await render();
  expect(
    container.querySelector('[data-testid="player-live-badge"]')?.textContent,
  ).toBe("LIVE · -1:05");

  fixture.player = { ...fixture.player, duration: 123, playTime: 57 };
  await render();
  expect(
    container.querySelector('[data-testid="player-live-badge"]')?.textContent,
  ).toBe("LIVE · -1:05");

  // Seeking to a new offset (dvrSeekEpoch increment) pins the new offset.
  fixture.player = {
    ...fixture.player,
    duration: 125,
    playTime: 95,
    dvrSeekEpoch: 2,
  };
  await render();
  expect(
    container.querySelector('[data-testid="player-live-badge"]')?.textContent,
  ).toBe("LIVE · -0:30");

  // Once the livestream ends, the counter smoothly counts back toward zero.
  await act(async () => {
    const ls = fixture.store!.getState().livestream!;
    fixture.store!.setState({
      livestream: {
        ...ls,
        record: { ...ls.record, endedAt: new Date().toISOString() as any },
      },
    });
  });
  fixture.player = { ...fixture.player, duration: 125, playTime: 96 };
  await render();
  expect(
    container.querySelector('[data-testid="player-live-badge"]')?.textContent,
  ).toBe("LIVE · -0:29");
  fixture.player = { ...fixture.player, duration: 125, playTime: 122 };
  await render();
  expect(
    container.querySelector('[data-testid="player-live-badge"]')?.textContent,
  ).toBe("LIVE · -0:03");
});
