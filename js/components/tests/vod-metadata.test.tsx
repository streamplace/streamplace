import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import {
  buildParentVideoPath,
  VodDescription,
} from "../src/components/vod/vod-description";
import { VodMobileMetadata } from "../src/components/vod/vod-mobile-metadata";

const fixture = vi.hoisted(() => ({
  width: 390,
  hasAuthor: true,
  branding: undefined as Record<string, { data: string }> | undefined,
  openURL: vi.fn(),
  canClip: true,
  isOwner: false,
  canModClip: false,
  canManageLivestream: false,
  sourceStreamerDid: undefined as string | undefined,
  agentDid: undefined as string | undefined,
  callMock: vi.fn(),
  record: {} as Record<string, unknown>,
  author: {
    did: "did:plc:creator",
    handle: "creator.example",
    displayName: "Creator display name",
  },
}));
vi.mock("@streamplace/core", () => import("../../core/src/lib/format-handle"));
function View({ children }: any) {
  return createElement("div", null, children);
}
vi.mock("react-native", () => ({
  View,
  Linking: { openURL: fixture.openURL },
  Pressable: ({ children, accessibilityLabel, onPress }: any) =>
    createElement(
      "button",
      { "aria-label": accessibilityLabel, onClick: onPress },
      children,
    ),
  Platform: { OS: "ios" },
  useWindowDimensions: () => ({ width: fixture.width, height: 844 }),
}));
vi.mock("lucide-react-native", () => ({
  ArrowUpRight: () => null,
  Eraser: () => null,
  Scissors: () => null,
  Share2: () => null,
  SlidersHorizontal: () => null,
  Trash2: () => null,
}));
vi.mock("../src/hooks/useViews", () => ({ useViews: () => 42 }));
vi.mock("../src/hooks/useAuthor", () => ({
  useAuthor: () => (fixture.hasAuthor ? fixture.author : null),
}));
vi.mock("../src/hooks/useAvatar", () => ({ useAvatar: () => null }));
vi.mock("../src/hooks/useCanClip", () => ({
  useCanClip: () => fixture.canClip,
}));
vi.mock("../src/hooks/useTitle", () => ({ useTitle: () => "Studio notes" }));
vi.mock("../src/streamplace-store", async () => ({
  useUrl: () => "https://stream.place",
  useNetworkProfileUrl: (await import("../src/streamplace-store/branding"))
    .useNetworkProfileUrl,
  useCanModerate: () => ({
    canBan: fixture.isOwner,
    canClip: fixture.isOwner || fixture.canModClip,
    canHide: fixture.isOwner,
    canPin: fixture.isOwner,
    canManageLivestream: fixture.isOwner || fixture.canManageLivestream,
    isOwner: fixture.isOwner,
    isLoading: false,
    error: null,
  }),
}));
vi.mock("../src/streamplace-store/streamplace-store", () => ({
  useStreamplaceStore: (select: any) => select({ branding: fixture.branding }),
}));
vi.mock("../src/streamplace-store/xrpc", () => ({
  usePDSAgent: () =>
    fixture.agentDid
      ? {
          did: fixture.agentDid,
          client: { call: fixture.callMock },
        }
      : undefined,
}));
vi.mock("../src/storage", () => ({ default: {} }));
vi.mock("../src/video-store/video-store", () => ({
  useVideoStore: (select: any) =>
    select({
      aturi: "at://did:plc:creator/place.stream.video/recording-1",
      video: {
        uri: "at://did:plc:creator/place.stream.video/recording-1",
        author: fixture.author,
        record: fixture.record,
        sourceStreamerDid: fixture.sourceStreamerDid,
      },
    }),
}));
vi.mock("../src/ui", async () => {
  const tokens = await import("../src/lib/theme/tokens");
  return {
    ...(await import("../src/lib/theme/atoms")),
    useTheme: () => ({ theme: tokens }),
  };
});
vi.mock("../src/components/ui", () => ({
  Avatar: () => null,
  Button: ({ children, testID, onPress }: any) =>
    createElement(
      "button",
      { "data-testid": testID, onClick: onPress },
      children,
    ),
  Dialog: ({ open, children }: any) =>
    open ? createElement("div", null, children) : null,
  DialogFooter: View,
  ResponsiveDialog: ({ open, children }: any) =>
    open ? createElement("div", null, children) : null,
  SegmentedTabs: () => null,
  useToast: () => ({ show: () => {} }),
}));
vi.mock("../src/components/ui/text", () => ({
  Text: ({ children }: any) => createElement("span", null, children),
}));
vi.mock("../src/components/vod/like-button", () => ({
  LikeButton: () => createElement("button", null, "Like video"),
}));
vi.mock("../src/components/share/sharesheet", () => ({
  ShareSheet: ({ target, children }: any) =>
    createElement("a", { href: target.url }, children ?? "Share"),
}));

let container: HTMLDivElement;
let root: ReturnType<typeof createRoot>;
beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  container = document.createElement("div");
  root = createRoot(container);
  fixture.hasAuthor = true;
  fixture.branding = undefined;
  fixture.canClip = true;
  fixture.isOwner = false;
  fixture.canModClip = false;
  fixture.canManageLivestream = false;
  fixture.sourceStreamerDid = undefined;
  fixture.agentDid = undefined;
  fixture.callMock.mockReset();
  fixture.record = {};
  fixture.openURL.mockClear();
});
afterEach(async () => {
  await act(async () => root.unmount());
  vi.unstubAllGlobals();
});
it.each([390, 844])(
  "uses a single creator handle at %s pixels while retaining the video share target",
  async (width) => {
    fixture.width = width;
    await act(async () => root.render(<VodMobileMetadata />));
    expect(container.textContent).toContain("Studio notes");
    expect(container.textContent).toContain("@creator.example");
    expect(container.textContent).not.toContain("Creator display name");
    expect(container.querySelector("a")!.getAttribute("href")).toBe(
      "https://stream.place/creator.example/video/recording-1",
    );
    const profile = container.querySelector<HTMLButtonElement>(
      '[aria-label="Open profile for creator.example"]',
    );
    expect(profile).not.toBeNull();
    expect(profile!.textContent).toContain("@creator.example");
    await act(async () => profile!.click());
    expect(fixture.openURL).toHaveBeenCalledWith(
      "https://bsky.app/profile/creator.example",
    );
  },
);

it("opens the configured network profile using the recording's fallback author", async () => {
  fixture.hasAuthor = false;
  fixture.branding = {
    networkProfileUrl: { data: "https://profiles.example/{did}/{handle}" },
  };
  await act(async () => root.render(<VodMobileMetadata />));
  const profile = container.querySelector<HTMLButtonElement>(
    '[aria-label="Open profile for creator.example"]',
  );
  expect(profile).not.toBeNull();
  await act(async () => profile!.click());
  expect(fixture.openURL).toHaveBeenCalledWith(
    "https://profiles.example/did%3Aplc%3Acreator/creator.example",
  );
});

it("links valid sourceClip parents and rejects backslash authorities", async () => {
  expect(
    buildParentVideoPath(
      "at://did:plc:creator/place.stream.video/recording-1",
      12_500,
    ),
  ).toBe("/did%3Aplc%3Acreator/video/recording-1?t=12");
  expect(
    buildParentVideoPath(
      "at://\\attacker.example/place.stream.video/recording-1",
      5000,
    ),
  ).toBeNull();

  fixture.record = {
    source: {
      $type: "place.stream.media.defs#sourceClip",
      video: "at://\\attacker.example/place.stream.video/recording-1",
      start: 5000,
      end: 15000,
    },
  };
  await act(async () => root.render(<VodDescription />));
  expect(
    container.querySelector('[aria-label="Watch original video"]'),
  ).toBeNull();
});

it("hides the clip button when clipping is disallowed and lets clip mods gate a clip", async () => {
  fixture.canClip = false;
  fixture.sourceStreamerDid = "did:plc:streamer";
  await act(async () => root.render(<VodMobileMetadata />));
  expect(container.querySelector('[data-testid="vod-clip-button"]')).toBeNull();
  expect(
    container.querySelector('[data-testid="vod-delete-clip-button"]'),
  ).toBeNull();

  fixture.canModClip = true;
  fixture.agentDid = "did:plc:mod";
  fixture.callMock.mockResolvedValue({
    data: {
      uri: "at://did:plc:streamer/place.stream.clip.gate/1",
      cid: "bafy",
    },
  });
  await act(async () => root.render(<VodMobileMetadata />));
  const deleteBtn = container.querySelector<HTMLButtonElement>(
    '[data-testid="vod-delete-clip-button"]',
  );
  expect(deleteBtn).not.toBeNull();
  await act(async () => deleteBtn!.click());
  const confirmBtn = container.querySelector<HTMLButtonElement>(
    '[data-testid="vod-confirm-delete-clip-button"]',
  );
  expect(confirmBtn).not.toBeNull();
  await act(async () => confirmBtn!.click());
  expect(fixture.callMock).toHaveBeenCalledTimes(1);
  expect(container.textContent).toContain("Clip deleted");
});

it("shows vod-redact-button to the streamer and clip moderators on root VODs, and labels sourceLivestream clips", async () => {
  await act(async () => root.render(<VodMobileMetadata />));
  expect(
    container.querySelector('[data-testid="vod-redact-button"]'),
  ).toBeNull();

  fixture.canModClip = true;
  await act(async () => root.render(<VodMobileMetadata />));
  expect(
    container.querySelector('[data-testid="vod-redact-button"]'),
  ).not.toBeNull();

  // Timestamp-referenced livestream clips show the Clipped from livestream pill and do not offer direct redaction.
  fixture.record = {
    source: {
      $type: "place.stream.media.defs#sourceLivestream",
      streamer: "did:plc:creator",
      start: "2026-12-09T00:00:00Z",
      end: "2026-12-09T00:00:15Z",
    },
  };
  await act(async () => root.render(<VodMobileMetadata />));
  expect(
    container.querySelector('[data-testid="vod-redact-button"]'),
  ).toBeNull();

  await act(async () => root.render(<VodDescription />));
  expect(container.textContent).toContain("Clipped from livestream");
});
