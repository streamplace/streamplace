import { place } from "streamplace";

export type ViewCounts = place.stream.media.getVideo.ViewCountSummary;

const RECONNECT_MS = 5000;

// Calls onViewCounts with a video's current view counts, then again whenever
// the node reports new ones. Reconnects until the returned function is called.
export function subscribeViewCounts(
  nodeUrl: string,
  uri: string,
  onViewCounts: (viewCounts: ViewCounts) => void,
): () => void {
  const url =
    nodeUrl.replace(/^http/, "ws") +
    `/xrpc/place.stream.media.subscribeViewCounts?uri=${encodeURIComponent(uri)}`;
  let closed = false;
  let ws: WebSocket;
  let retry: ReturnType<typeof setTimeout> | undefined;
  const connect = () => {
    ws = new WebSocket(url);
    ws.onmessage = (event) => {
      if (closed) return;
      const message = JSON.parse(event.data);
      if (place.stream.media.subscribeViewCounts.viewCounts.isTypeOf(message)) {
        onViewCounts(message.viewCounts);
      }
    };
    // A failed connection closes too.
    ws.onclose = () => {
      if (!closed) retry = setTimeout(connect, RECONNECT_MS);
    };
  };
  connect();
  return () => {
    closed = true;
    clearTimeout(retry);
    ws.close();
  };
}
