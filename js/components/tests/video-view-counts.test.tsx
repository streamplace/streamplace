import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";

const node = vi.hoisted(() => ({
  call: vi.fn(),
  report: (_counts: { count: number }) => {},
}));
const agent = vi.hoisted(() => ({ client: { call: node.call } }));
vi.mock("../src/streamplace-store", () => ({
  useUrl: () => "https://node.example",
  usePossiblyUnauthedPDSAgent: () => agent,
}));
vi.mock("@streamplace/core", () => ({
  subscribeViewCounts: (
    _url: string,
    _uri: string,
    onViewCounts: typeof node.report,
  ) => {
    node.report = onViewCounts;
    return () => {};
  },
}));

import { VideoProvider } from "../src/video-provider";
import { useVideoStore } from "../src/video-store";

(
  globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }
).IS_REACT_ACT_ENVIRONMENT = true;

afterEach(() => document.body.replaceChildren());

function Views() {
  return <>{useVideoStore((x) => x.video?.viewCounts.count)}</>;
}

it("keeps a count that is reported while the video is still loading", async () => {
  const { promise, resolve } = Promise.withResolvers<unknown>();
  node.call.mockReturnValue(promise);
  const container = document.body.appendChild(document.createElement("div"));
  const root = createRoot(container);
  await act(async () => {
    root.render(
      <VideoProvider aturi="at://did:plc:a/place.stream.video/v">
        <Views />
      </VideoProvider>,
    );
  });
  await act(async () => node.report({ count: 5 }));
  await act(async () => resolve({ viewCounts: { count: 4 } }));
  expect(container.textContent).toBe("5");
  await act(async () => node.report({ count: 6 }));
  expect(container.textContent).toBe("6");
  await act(async () => root.unmount());
});
