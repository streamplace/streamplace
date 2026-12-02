import { Client, ClientUser, type SetActivity } from "@xhayper/discord-rpc";
import assert from "node:assert/strict";
import { EventEmitter, once } from "node:events";
import { test } from "node:test";
import { WebSocketServer } from "ws";
import { initDiscordPresence, updateDiscordPresence } from "./discord";

for (const end of ["stream ending", "logout"]) {
  const name = `clears Discord after ${end} during an in-flight publish`;
  test(name, { timeout: 2_000 }, async (t) => {
    const rpc = new EventEmitter();
    const published = once(rpc, "publish");
    const acknowledge = once(rpc, "acknowledge");
    const cleared = once(rpc, "clear");
    const calls: string[] = [];
    t.mock.method(Client.prototype, "login", async function (this: Client) {
      Object.defineProperty(this, "user", { value: new ClientUser(this, {}) });
    });
    t.mock.method(Client.prototype, "destroy", async () => {});
    t.mock.method(
      ClientUser.prototype,
      "setActivity",
      async (activity: SetActivity) => {
        calls.push(`publish ${activity.stateUrl}`);
        rpc.emit("publish");
        await acknowledge;
        calls.push("acknowledge");
      },
    );
    t.mock.method(ClientUser.prototype, "clearActivity", async () => {
      calls.push("clear");
      rpc.emit("clear");
    });

    const server = new WebSocketServer({ host: "127.0.0.1", port: 0 });
    t.after(async () => {
      rpc.emit("acknowledge");
      updateDiscordPresence({ enabled: false });
      for (const peer of server.clients) peer.terminate();
      const closed = once(server, "close");
      server.close();
      await closed;
    });
    await once(server, "listening");
    const address = server.address();
    assert(address && typeof address === "object");
    initDiscordPresence(`http://127.0.0.1:${address.port}`);
    const connecting = once(server, "connection");
    updateDiscordPresence({ enabled: true, did: "did:plc:streamer" });
    const [peer] = await connecting;
    const canonicalUrl = "https://stream.place/streamer.test";
    const live = {
      $type: "place.stream.livestream#livestreamView",
      record: { canonicalUrl, createdAt: new Date().toISOString() },
    };
    peer.send(JSON.stringify(live));
    await published;

    if (end === "logout") {
      updateDiscordPresence({ enabled: false });
    } else {
      peer.send(
        JSON.stringify({
          ...live,
          record: { ...live.record, endedAt: new Date().toISOString() },
        }),
      );
      // Wait for the client to read the ended record before acknowledging Discord.
      const processed = once(peer, "pong");
      peer.ping();
      await processed;
    }

    rpc.emit("acknowledge");
    await cleared;
    assert.deepEqual(calls, [
      `publish ${canonicalUrl}`,
      "acknowledge",
      "clear",
    ]);
  });
}
