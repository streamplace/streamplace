import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { subscribeViewCounts } from "./view-counts";

class FakeWebSocket {
  static all: FakeWebSocket[] = [];
  onmessage?: (event: { data: string }) => void;
  onclose?: () => void;
  constructor(readonly url: string) {
    FakeWebSocket.all.push(this);
  }
  close() {
    this.onclose?.();
  }
  send(count: number, $type = "viewCounts") {
    this.onmessage?.({
      data: JSON.stringify({
        $type: `place.stream.media.subscribeViewCounts#${$type}`,
        uri: "at://did:plc:a/place.stream.video/v",
        viewCounts: { count, bytes: 0, durationMs: 0, reporters: 1 },
      }),
    });
  }
}

beforeEach(() => {
  vi.useFakeTimers();
  FakeWebSocket.all = [];
  vi.stubGlobal("WebSocket", FakeWebSocket);
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

it("reports counts, survives a dropped socket and stops when told", () => {
  const counts: number[] = [];
  const stop = subscribeViewCounts(
    "https://node.example",
    "at://did:plc:a/place.stream.video/v",
    (v) => counts.push(v.count),
  );
  const [first] = FakeWebSocket.all;
  expect(first.url).toBe(
    "wss://node.example/xrpc/place.stream.media.subscribeViewCounts?uri=at%3A%2F%2Fdid%3Aplc%3Aa%2Fplace.stream.video%2Fv",
  );
  first.send(1);
  first.send(9, "somethingNewer");
  first.close();
  vi.runOnlyPendingTimers();
  expect(FakeWebSocket.all).toHaveLength(2);
  FakeWebSocket.all[1].send(2);
  expect(counts).toEqual([1, 2]);

  stop();
  vi.runOnlyPendingTimers();
  expect(FakeWebSocket.all).toHaveLength(2);
});
