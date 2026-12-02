import { Client, type SetActivity } from "@xhayper/discord-rpc";
import { WebSocket } from "ws";

// Streamplace's Discord application; forks can point at their own.
const CLIENT_ID =
  process.env.AQD_DISCORD_CLIENT_ID?.trim() || "1577498632830062622";
const RETRY_MS = 15_000;
const SOCKET_RETRY_MS = 3_000;
const STALE_CHECK_MS = 15_000;
// Some Discord builds drop an activity that is never refreshed.
const REFRESH_MS = 45_000;
// The station refreshes lastSeenAt every 30s while live.
const LIVE_STALE_MS = 90_000;
const PUBLIC_STREAM_HOST = "https://stream.place";
// Watching shows "Watching" beside the custom activity name.
const ACTIVITY_WATCHING = 3 as SetActivity["type"];

export interface DiscordPresence {
  enabled: boolean;
  did?: string;
}

interface LivestreamView {
  author?: { did?: string; handle?: string };
  record?: {
    canonicalUrl?: string;
    lastSeenAt?: string;
    createdAt?: string;
    title?: string;
    endedAt?: string;
  };
}

let nodeURL: string | undefined;
let enabled = false;
let did: string | undefined;
let socket: WebSocket | undefined;
let socketRetry: NodeJS.Timeout | undefined;
let staleTimer: NodeJS.Timeout | undefined;
let livestream: LivestreamView | undefined;
let wantedURL: string | undefined;
let client: Client | undefined;
let shownURL: string | undefined;
let shownAt = 0;
let connecting = false;
let retry: NodeJS.Timeout | undefined;
let reportedFailure = false;

// The node's websocket carries the latest livestream record for this account,
// including one that is live on another node.
export const initDiscordPresence = (url: string): void => {
  nodeURL = url;
  if (enabled) {
    connectSocket();
  }
};

const webURL = (value: unknown): string | undefined => {
  if (typeof value !== "string") {
    return undefined;
  }
  try {
    const url = new URL(value);
    return url.protocol === "http:" || url.protocol === "https:"
      ? url.toString()
      : undefined;
  } catch {
    return undefined;
  }
};

const truncate = (value: string, max: number): string => {
  const chars = Array.from(value);
  if (chars.length <= max) {
    return value;
  }
  return `${chars
    .slice(0, max - 1)
    .join("")
    .trimEnd()}…`;
};

const isLivestreamView = (value: unknown): value is LivestreamView => {
  if (typeof value !== "object" || value === null || !("$type" in value)) {
    return false;
  }
  return value.$type === "place.stream.livestream#livestreamView";
};

const currentURL = (): string | undefined => {
  const record = livestream?.record;
  if (!record || record.endedAt) {
    return undefined;
  }
  const lastSeen = Date.parse(record.lastSeenAt ?? record.createdAt ?? "");
  if (!Number.isFinite(lastSeen) || Date.now() - lastSeen >= LIVE_STALE_MS) {
    return undefined;
  }
  const canonical = webURL(record.canonicalUrl);
  if (canonical) {
    return canonical;
  }
  const author = livestream?.author?.handle ?? livestream?.author?.did ?? did;
  return author ? `${PUBLIC_STREAM_HOST}/${author}` : undefined;
};

const closeSocket = (): void => {
  if (socketRetry) {
    clearTimeout(socketRetry);
    socketRetry = undefined;
  }
  const current = socket;
  socket = undefined;
  livestream = undefined;
  current?.close();
};

const scheduleSocketReconnect = (): void => {
  if (!enabled || !did || socketRetry) {
    return;
  }
  socketRetry = setTimeout(() => {
    socketRetry = undefined;
    connectSocket();
  }, SOCKET_RETRY_MS);
  socketRetry.unref?.();
};

const connectSocket = (): void => {
  if (!enabled || !did || !nodeURL || socket) {
    return;
  }
  const wsURL = `${nodeURL
    .replace(/^http:/, "ws:")
    .replace(/^https:/, "wss:")}/api/websocket/${encodeURIComponent(did)}`;
  const next = new WebSocket(wsURL);
  socket = next;
  next.on("message", (data) => {
    if (socket !== next) {
      return;
    }
    let parsed: unknown;
    try {
      parsed = JSON.parse(data.toString());
    } catch {
      return;
    }
    const messages = Array.isArray(parsed) ? parsed : [parsed];
    for (const message of messages) {
      if (isLivestreamView(message)) {
        livestream = message;
        void apply();
      }
    }
  });
  next.on("close", () => {
    if (socket !== next) {
      return;
    }
    socket = undefined;
    livestream = undefined;
    void apply();
    scheduleSocketReconnect();
  });
  next.on("error", (error) => {
    console.error("Discord presence websocket error", error.message);
  });
};

const clearActivity = async (target: Client): Promise<void> => {
  try {
    await target.user?.clearActivity();
  } catch (error) {
    console.error("Discord clearActivity failed", error);
  }
};

const apply = async (): Promise<void> => {
  const current = client;
  wantedURL = enabled ? currentURL() : undefined;
  const started = Date.parse(livestream?.record?.createdAt ?? "");
  const title = livestream?.record?.title?.trim();
  if (!current?.user) {
    return;
  }
  if (!wantedURL) {
    if (shownURL !== undefined) {
      shownURL = undefined;
      await clearActivity(current);
    }
    return;
  }
  if (shownURL === wantedURL && Date.now() - shownAt < REFRESH_MS) {
    return;
  }
  try {
    await current.user.setActivity({
      type: ACTIVITY_WATCHING,
      name: "🔴 LIVE on stream.place",
      details: title ? truncate(title, 100) : "🔴LIVE",
      state: wantedURL,
      stateUrl: wantedURL,
      startTimestamp: Number.isFinite(started) ? started : undefined,
      largeImageUrl: "https://stream.place/favicon.png",
      largeImageText: "Streamplace",
      buttons: [{ label: "Watch Stream", url: wantedURL }],
    });
    shownURL = wantedURL;
    shownAt = Date.now();
    console.log("Discord rich presence set", wantedURL);
  } catch (error) {
    console.error("Discord setActivity failed", error);
  }
};

const startStaleTimer = (): void => {
  if (staleTimer) {
    return;
  }
  staleTimer = setInterval(() => void apply(), STALE_CHECK_MS);
  staleTimer.unref?.();
};

const stopStaleTimer = (): void => {
  if (staleTimer) {
    clearInterval(staleTimer);
    staleTimer = undefined;
  }
};

const scheduleRetry = (): void => {
  if (!enabled || retry) {
    return;
  }
  retry = setTimeout(() => {
    retry = undefined;
    void connect();
  }, RETRY_MS);
  retry.unref?.();
};

const connect = async (): Promise<void> => {
  if (!enabled || client || connecting) {
    return;
  }
  connecting = true;
  const next = new Client({ clientId: CLIENT_ID });
  next.on("disconnected", () => {
    if (client !== next) {
      return;
    }
    client = undefined;
    shownURL = undefined;
    scheduleRetry();
  });
  try {
    await next.login();
  } catch (error) {
    connecting = false;
    void next.destroy().catch(() => {});
    if (!reportedFailure) {
      reportedFailure = true;
      console.error(
        "Discord rich presence unavailable; will retry",
        error instanceof Error ? error.message : error,
      );
    }
    scheduleRetry();
    return;
  }
  connecting = false;
  if (!enabled) {
    void next.destroy().catch(() => {});
    return;
  }
  reportedFailure = false;
  console.log("Discord rich presence connected");
  client = next;
  await apply();
};

export const updateDiscordPresence = (
  presence?: DiscordPresence | null,
): void => {
  const nextEnabled = presence?.enabled === true;
  const nextDID =
    typeof presence?.did === "string" && presence.did
      ? presence.did
      : undefined;
  const changedDID = nextDID !== did;
  enabled = nextEnabled;
  did = nextDID;
  if (!enabled) {
    stopStaleTimer();
    closeSocket();
    if (retry) {
      clearTimeout(retry);
      retry = undefined;
    }
    const previous = client;
    client = undefined;
    shownURL = undefined;
    if (previous) {
      void (async () => {
        await clearActivity(previous);
        await previous
          .destroy()
          .catch((error) => console.error("Discord disconnect failed", error));
      })();
    }
    return;
  }
  startStaleTimer();
  if (changedDID) {
    closeSocket();
  }
  connectSocket();
  if (client) {
    void apply();
    return;
  }
  void connect();
};

export const shutdownDiscordPresence = (): void => {
  updateDiscordPresence({ enabled: false });
};
