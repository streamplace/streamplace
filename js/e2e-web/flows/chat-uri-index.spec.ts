import { expect, request, test } from "@playwright/test";

const PDS = process.env.PDS_HTTPS_URL;
const DID = process.env.ACCOUNT_DID!;
const COLLECTION = "place.stream.chat.message";

test.skip(!PDS, "harness started without its HTTPS hostnames");

test("chat distinguishes identical records and hydrates only the current version", async ({
  page,
}) => {
  test.setTimeout(60_000);
  const pds = await request.newContext({ ignoreHTTPSErrors: true });
  try {
    const session = await pds.post(
      `${PDS}/xrpc/com.atproto.server.createSession`,
      {
        data: { identifier: DID, password: process.env.ACCOUNT_PASSWORD },
      },
    );
    expect(session.ok(), `createSession: ${session.status()}`).toBe(true);
    const { accessJwt } = await session.json();
    const keys: string[] = [];
    const post = async (method: string, data: object) => {
      const res = await pds.post(`${PDS}/xrpc/com.atproto.repo.${method}`, {
        headers: { Authorization: `Bearer ${accessJwt}` },
        data: { repo: DID, collection: COLLECTION, ...data },
      });
      expect(res.ok(), `${method}: ${res.status()}`).toBe(true);
      return res;
    };
    const create = async (record: object) => {
      const { uri, cid }: { uri: string; cid: string } = await (
        await post("createRecord", { record })
      ).json();
      keys.push(uri.split("/").pop()!);
      return { uri, cid };
    };

    const run = Date.now();
    const original = `same chat content ${run}`;
    const edited = `edited chat content ${run}`;
    const reply = `reply to chat content ${run}`;
    const record = {
      $type: COLLECTION,
      streamer: DID,
      createdAt: new Date().toISOString(),
      text: original,
    };
    try {
      const parent = await create(record);
      const sibling = await create(record);
      expect(sibling.cid).toBe(parent.cid);
      expect(sibling.uri).not.toBe(parent.uri);

      await page.goto(process.env.SERVER_URL!);
      const connected = page.waitForEvent("websocket", (socket) =>
        socket.url().includes("/api/websocket/"),
      );
      await page.getByTestId("home-stream-card").first().click();
      const socket = await connected;
      const chat = page.getByTestId("chat-list").first();
      const originalText = chat.getByText(original, { exact: true });
      const editedText = chat.getByText(edited, { exact: true });
      const replyText = chat.getByText(reply, { exact: true });
      await expect(originalText).toHaveCount(2);

      await create({
        ...record,
        text: reply,
        reply: { root: parent, parent },
      });
      await expect(replyText).toBeVisible();
      await expect(originalText).toHaveCount(3); // two messages and the quote

      const parentKey = parent.uri.split("/").pop()!;
      await Promise.all([
        socket.waitForEvent("framereceived", {
          predicate: ({ payload }) => payload.toString().includes(edited),
          timeout: 15_000,
        }),
        post("putRecord", {
          rkey: parentKey,
          record: { ...record, text: edited },
        }),
      ]);
      // Reconnect to read the indexed versions, not the chat currently on screen.
      await page.reload();
      await expect(editedText).toHaveCount(1, { timeout: 30_000 });
      await expect(replyText).toBeVisible();
      await expect(originalText).toHaveCount(1); // only the sibling, not the quote

      const lateReply = `late reply to old chat version ${run}`;
      await create({
        ...record,
        text: lateReply,
        reply: { root: parent, parent },
      });
      await expect(chat.getByText(lateReply, { exact: true })).toBeVisible();
      await expect(editedText).toHaveCount(1); // no local quote of the wrong CID

      await post("deleteRecord", { rkey: parentKey });
      keys.splice(keys.indexOf(parentKey), 1);
      await expect(editedText).toHaveCount(0);
      await expect(originalText).toHaveCount(1);
    } finally {
      for (const rkey of keys) await post("deleteRecord", { rkey });
    }
  } finally {
    await pds.dispose();
  }
});
