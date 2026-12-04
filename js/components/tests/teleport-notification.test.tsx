import { act, useEffect, useRef, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { StreamNotificationProvider } from "../src/components/stream-notification/stream-notification";
import { streamNotificationManager } from "../src/components/stream-notification/stream-notification-manager";
import { TeleportNotification } from "../src/components/stream-notification/teleport-notification";

function View({ children }: { children?: ReactNode }) {
  return <div>{children}</div>;
}

vi.mock("react-native", () => ({
  View,
  Pressable: View,
  StyleSheet: { create: (style: unknown) => style },
  useWindowDimensions: () => ({ width: 400 }),
}));
vi.mock("react-native-reanimated", () => ({
  default: { View },
  Easing: { linear: null, cubic: null, in: () => null, out: () => null },
  useSharedValue: (value: unknown) => useRef({ value }).current,
  useAnimatedStyle: (style: () => unknown) => style(),
  withRepeat: (value: unknown) => value,
  withTiming: (value: unknown) => value,
}));
vi.mock("lucide-react-native", () => ({ X: View }));
vi.mock("../src/index", () => ({
  Button: View,
  Text: View,
  useTheme: () => ({ theme: { colors: {} }, zero: {} }),
  zero: {
    r: {},
    bg: { neutral: {} },
    flex: { shrink: {} },
    layout: { flex: { align: {}, justify: {} } },
    gap: { all: {} },
    px: {},
    py: {},
  },
}));

let root: Root;
let container: HTMLDivElement;

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.useFakeTimers();
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
  for (const notification of streamNotificationManager.getAll()) {
    streamNotificationManager.hide(notification.id);
  }
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

it("shows the departure published in the commit that mounts the dashboard notification host", async () => {
  function PublishDeparture() {
    useEffect(() => {
      streamNotificationManager.show({
        id: "teleport",
        message: "Teleporting to @destination.example",
        duration: 0,
      });
    }, []);
    return null;
  }

  await act(async () => {
    root.render(
      <>
        <PublishDeparture />
        <StreamNotificationProvider notificationId="teleport" />
      </>,
    );
  });
  expect(container.textContent).toContain(
    "Teleporting to @destination.example",
  );
});

it("waits until startsAt even when the target handle resolves during the countdown", async () => {
  const startsAt = Date.now() + 10_000;
  const dismiss = vi.fn();
  const render = (targetHandle?: string) =>
    root.render(
      <TeleportNotification
        targetDID="did:plc:destination"
        targetHandle={targetHandle}
        startsAt={startsAt}
        canCancel={false}
        onDismiss={dismiss}
      />,
    );

  await act(async () => render());
  await act(async () => vi.advanceTimersByTimeAsync(4_000));
  await act(async () => render("destination.example"));
  expect(container.textContent).toContain(
    "Teleporting to @destination.example",
  );
  await act(async () => vi.advanceTimersByTimeAsync(5_999));
  expect(dismiss).not.toHaveBeenCalled();
  await act(async () => vi.advanceTimersByTimeAsync(1));
  expect(dismiss).toHaveBeenCalledExactlyOnceWith("auto");
});
