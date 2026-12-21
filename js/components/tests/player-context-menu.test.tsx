import { act, createElement, useRef } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import {
  buildPlayerShareUrls,
  PlayerContextMenu,
} from "../src/components/mobile-player/ui/player-context-menu";
import { PlayerContext } from "../src/player-store/context";
import { makePlayerStore } from "../src/player-store/player-store";

const env = vi.hoisted(() => ({
  author: { did: "did:plc:abc", handle: "scumb.ag" } as {
    did: string;
    handle: string;
  } | null,
  baseUrl: "https://fairway.iameli.link",
  toastShow: vi.fn(),
}));

vi.mock("react-native", () => ({
  Platform: { OS: "web" },
  Pressable: ({ children, onPress, testID, role }: any) =>
    createElement(
      "button",
      { "data-testid": testID, role, onClick: onPress },
      children,
    ),
  View: ({ children, testID, role, ref }: any) =>
    createElement("div", { "data-testid": testID, role, ref }, children),
}));
vi.mock("react-native-gesture-handler", () => ({}));
vi.mock("../src/livestream-store", () => ({}));
vi.mock("../src/storage", () => ({ default: { getItem: async () => null } }));
vi.mock("lucide-react-native", () => ({
  Clock: () => null,
  Code: () => null,
  Link2: () => null,
}));
vi.mock("../src/hooks/useAuthor", () => ({
  useAuthor: () => env.author,
}));
vi.mock("../src/streamplace-store", () => ({
  useUrl: () => env.baseUrl,
}));
vi.mock("../src/components/ui", () => ({
  Text: ({ children }: any) => createElement("span", null, children),
  toast: { show: (...args: unknown[]) => env.toastShow(...args) },
  useTheme: () => ({
    theme: {
      colors: {
        surface2: "#18181b",
        surface3: "#27272a",
        border: "#3f3f46",
        text2: "#a1a1aa",
        text3: "#71717a",
        focus: "#e955c2",
      },
    },
  }),
}));

let host: HTMLDivElement;
let root: ReturnType<typeof createRoot>;
let store: ReturnType<typeof makePlayerStore>;
let writeText: ReturnType<typeof vi.fn>;

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  env.author = { did: "did:plc:abc", handle: "scumb.ag" };
  env.baseUrl = "https://fairway.iameli.link";
  env.toastShow.mockReset();
  writeText = vi.fn().mockResolvedValue(undefined);
  Object.defineProperty(navigator, "clipboard", {
    configurable: true,
    value: { writeText },
  });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  store = makePlayerStore("ctx-player");
  const video = document.createElement("video");
  Object.defineProperty(video, "currentTime", { value: 4996.4 });
  store.setState({
    mode: "vod",
    src: "at://did:plc:abc/place.stream.video/3mzlyj35dtfri",
    playTime: 10,
    videoRef: { current: video },
  });
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

function Harness() {
  const ref = useRef<HTMLDivElement | null>(null);
  return (
    <PlayerContext.Provider
      value={{
        players: { "ctx-player": store },
        createPlayer: () => "ctx-player",
        removePlayer() {},
      }}
    >
      <div ref={ref} data-testid="player-box" />
      <PlayerContextMenu containerRef={ref} />
    </PlayerContext.Provider>
  );
}

async function render() {
  await act(async () => root.render(<Harness />));
}

function rightClick(init: MouseEventInit = {}) {
  const box = host.querySelector('[data-testid="player-box"]')!;
  const event = new MouseEvent("contextmenu", {
    bubbles: true,
    cancelable: true,
    clientX: 120,
    clientY: 80,
    ...init,
  });
  box.dispatchEvent(event);
  return event;
}

it("builds canonical VOD and live share URLs with ?t=h/m/s syntax", () => {
  expect(
    buildPlayerShareUrls({
      mode: "vod",
      src: "at://did:plc:abc/place.stream.video/3mzlyj35dtfri",
      baseUrl: "https://fairway.iameli.link/",
      handle: "scumb.ag",
      currentTime: 4996,
    }),
  ).toEqual({
    url: "https://fairway.iameli.link/scumb.ag/video/3mzlyj35dtfri",
    urlAtTime:
      "https://fairway.iameli.link/scumb.ag/video/3mzlyj35dtfri?t=1h23m16s",
    embedUrl: "https://fairway.iameli.link/embed/scumb.ag/video/3mzlyj35dtfri",
    embedCode:
      '<iframe src="https://fairway.iameli.link/embed/scumb.ag/video/3mzlyj35dtfri" width="640" height="360" frameborder="0" allowfullscreen></iframe>',
  });

  expect(
    buildPlayerShareUrls({
      mode: "live",
      src: "did:plc:abc",
      baseUrl: "https://fairway.iameli.link",
      handle: "scumb.ag",
    }),
  ).toEqual({
    url: "https://fairway.iameli.link/scumb.ag",
    urlAtTime: null,
    embedUrl: "https://fairway.iameli.link/embed/scumb.ag",
    embedCode:
      '<iframe src="https://fairway.iameli.link/embed/scumb.ag" width="640" height="360" frameborder="0" allowfullscreen></iframe>',
  });
});

it("opens on right-click and copies video URL, timestamped URL, and embed code", async () => {
  await render();
  expect(
    document.body.querySelector('[data-testid="player-context-menu"]'),
  ).toBeNull();

  await act(async () => {
    const ev = rightClick();
    expect(ev.defaultPrevented).toBe(true);
  });

  const copyAtTime = document.body.querySelector(
    '[data-testid="player-context-menu-copy-url-at-time"]',
  ) as HTMLButtonElement;
  expect(copyAtTime.textContent).toContain("1:23:16");
  await act(async () => copyAtTime.click());
  expect(writeText).toHaveBeenCalledWith(
    "https://fairway.iameli.link/scumb.ag/video/3mzlyj35dtfri?t=1h23m16s",
  );
  expect(
    document.body.querySelector('[data-testid="player-context-menu"]'),
  ).toBeNull();

  await act(async () => rightClick());
  await act(async () =>
    (
      document.body.querySelector(
        '[data-testid="player-context-menu-copy-url"]',
      ) as HTMLButtonElement
    ).click(),
  );
  expect(writeText).toHaveBeenCalledWith(
    "https://fairway.iameli.link/scumb.ag/video/3mzlyj35dtfri",
  );

  await act(async () => rightClick());
  await act(async () =>
    (
      document.body.querySelector(
        '[data-testid="player-context-menu-copy-embed"]',
      ) as HTMLButtonElement
    ).click(),
  );
  expect(writeText).toHaveBeenCalledWith(
    '<iframe src="https://fairway.iameli.link/embed/scumb.ag/video/3mzlyj35dtfri" width="640" height="360" frameborder="0" allowfullscreen></iframe>',
  );
});

it("preserves native context menu on Shift+right-click and dismisses on Escape", async () => {
  await render();
  await act(async () => {
    const ev = rightClick({ shiftKey: true });
    expect(ev.defaultPrevented).toBe(false);
  });
  expect(
    document.body.querySelector('[data-testid="player-context-menu"]'),
  ).toBeNull();

  await act(async () => rightClick());
  expect(
    document.body.querySelector('[data-testid="player-context-menu"]'),
  ).not.toBeNull();

  await act(async () => {
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" }));
  });
  expect(
    document.body.querySelector('[data-testid="player-context-menu"]'),
  ).toBeNull();
});
