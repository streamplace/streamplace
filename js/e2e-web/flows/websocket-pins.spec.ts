import { expect, test } from "@playwright/test";
import { signIn } from "./pds";
import { openSocket, type Frame } from "./websocket";

// The live deletion is not enough: a reconnecting viewer gets pins from the index.
const DID = process.env.ACCOUNT_DID!;
const MESSAGE = "place.stream.chat.message";
const PIN = "place.stream.chat.pinnedRecord";

const isPinView = (frame: Frame) =>
  frame.$type === "place.stream.chat.defs#pinnedRecordView";
const isPinOf = (text: string) => (frame: Frame) =>
  isPinView(frame) && frame.message?.record?.text === text;
const isPinDeleted = (uri: string) => (frame: Frame) =>
  frame.$type === PIN &&
  frame.deleted === true &&
  frame.rkey === uri.split("/").pop();

test("websocket-pins: deleting the newest pin brings back the previous one on reconnect", async ({
  request,
}) => {
  test.setTimeout(90_000);
  const account = await signIn(request);
  try {
    const stamp = Date.now();
    const older = `older pin ${stamp}`;
    const newer = `newer pin ${stamp}`;
    const message = (text: string) =>
      account.create(MESSAGE, {
        text,
        createdAt: new Date().toISOString(),
        streamer: DID,
      });
    const olderMessage = await message(older);
    const newerMessage = await message(newer);

    const live = await openSocket();
    try {
      await account.create(PIN, {
        pinnedMessage: olderMessage.uri,
        pinnedBy: DID,
        createdAt: new Date(stamp - 60_000).toISOString(),
      });
      await live.frame("older pin", isPinOf(older));
      const newestPin = await account.create(PIN, {
        pinnedMessage: newerMessage.uri,
        pinnedBy: DID,
        createdAt: new Date().toISOString(),
      });
      await live.frame("newer pin", isPinOf(newer));

      await account.remove(PIN, newestPin.uri);
      await live.frame("pin deletion", isPinDeleted(newestPin.uri));
    } finally {
      live.close();
    }

    // The previous pin is the positive boundary: the replay can only show it
    // once the index has dropped the deleted one.
    const reconnected = await openSocket();
    try {
      const pin = await reconnected.frame("replayed pin", isPinView);
      expect(pin.message?.record?.text).toBe(older);
    } finally {
      reconnected.close();
    }
  } finally {
    await account.cleanup();
  }
});
