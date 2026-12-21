import { expect, test, type APIRequestContext } from "@playwright/test";
import { signIn } from "./pds";

// Protocol-only: public place.stream.vod.getComments on the harness's test
// VOD (VIDEO_URI), fed by records written to the real PDS and indexed from its
// firehose. No UI: the web and native apps render these same views.
const SERVER_URL = process.env.SERVER_URL!;
const VIDEO_URI = process.env.VIDEO_URI!;
const COMMENT = "place.stream.vod.comment";
const GATE = "place.stream.vod.gate";

type CommentView = {
  uri: string;
  cid: string;
  record: { text: string };
  replyTo?: { uri: string; cid: string; record: { text: string } };
};

// Isolate this run's comments from other specs.
async function comments(request: APIRequestContext, stamp: number) {
  const response = await request.get(
    `${SERVER_URL}/xrpc/place.stream.vod.getComments`,
    { params: { video: VIDEO_URI, limit: 100 } },
  );
  expect(response.ok(), `getComments: ${response.status()}`).toBe(true);
  const { comments } = (await response.json()) as { comments: CommentView[] };
  return comments.filter((c) => c.record.text.includes(String(stamp)));
}

const uris = (views: CommentView[]) => views.map((c) => c.uri).sort();

test("vod-comments: identical comments stay distinct and edits replace only their own record", async ({
  request,
}) => {
  test.setTimeout(90_000);
  const account = await signIn(request);
  try {
    const stamp = Date.now();
    const original = `same vod comment ${stamp}`;
    const edited = `edited vod comment ${stamp}`;
    const record = {
      text: original,
      createdAt: new Date().toISOString(),
      video: VIDEO_URI,
    };
    const first = await account.create(COMMENT, record);
    const second = await account.create(COMMENT, record);
    expect(second.cid).toBe(first.cid);
    expect(second.uri).not.toBe(first.uri);

    await expect
      .poll(async () => uris(await comments(request, stamp)), {
        message: "both identical comments are listed",
      })
      .toEqual([first.uri, second.uri].sort());

    const replyText = `reply to vod comment ${stamp}`;
    const reply = await account.create(COMMENT, {
      ...record,
      text: replyText,
      reply: { root: first, parent: first },
    });
    await expect
      .poll(
        async () =>
          (await comments(request, stamp)).find((c) => c.uri === reply.uri)
            ?.replyTo,
        { message: "the reply quotes the exact comment it answers" },
      )
      .toMatchObject({
        uri: first.uri,
        cid: first.cid,
        record: { text: original },
      });

    const updated = await account.put(COMMENT, first.uri, {
      ...record,
      text: edited,
    });
    expect(updated.cid).not.toBe(first.cid);
    await expect
      .poll(
        async () =>
          (await comments(request, stamp)).find((c) => c.uri === first.uri)
            ?.cid,
        { message: "the edit replaces the comment in place" },
      )
      .toBe(updated.cid);

    const listed = await comments(request, stamp);
    expect(uris(listed)).toEqual([first.uri, second.uri, reply.uri].sort());
    expect(listed.find((c) => c.uri === first.uri)!.record.text).toBe(edited);
    expect(listed.find((c) => c.uri === second.uri)!.record.text).toBe(
      original,
    );
    // The reply answered a version that no longer exists: no quote at all,
    // rather than the edited text it never saw.
    expect(listed.find((c) => c.uri === reply.uri)!.replyTo).toBeUndefined();

    await account.remove(COMMENT, first.uri);
    await expect
      .poll(async () => uris(await comments(request, stamp)), {
        message: "deleting one comment leaves its twin",
      })
      .toEqual([second.uri, reply.uri].sort());

    const gate = await account.create(GATE, { hiddenComment: second.uri });
    await expect
      .poll(async () => uris(await comments(request, stamp)))
      .toEqual([reply.uri]);
    await account.remove(GATE, gate.uri);
    await expect
      .poll(async () => uris(await comments(request, stamp)))
      .toEqual([second.uri, reply.uri].sort());
  } finally {
    await account.cleanup();
  }
});
