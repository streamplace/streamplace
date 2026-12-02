import assert from "node:assert/strict";
import test from "node:test";
import { syncLexiconDns } from "./lexicon-dns.mjs";

const target = "did=did:plc:rbvrr34edl5ddpuwcubjiost";
const old = '"did=did:web:stream.place"';
const chat = "_lexicon.chat.stream.place";
const root = "_lexicon.stream.place";
const legacy = "_lexicon.legacy.stream.place";
const nested = "_lexicon.new-2.vod.stream.place";
const docs = [
  { id: "place.stream.chat.message" },
  { id: "place.stream.chat.profile" },
  { id: "place.stream.authFull" },
  { id: "place.stream.vod.New-2.getDraft" },
];
const dns = (id, name, content) => ({ id, name, content });
const schema = (id) => ({ value: { id } });

function mockApis(t, records, { rejectBatch = false } = {}) {
  const batches = [];
  t.mock.method(globalThis, "fetch", async (input, options) => {
    const url = new URL(input);
    const params = url.searchParams;
    const reply = (body) => Response.json(body);
    const success = (result, extra) =>
      reply({ success: true, result, ...extra });
    assert.equal(options.redirect, "error");
    if (url.origin === "https://streamplace.com") {
      assert.equal(options.headers, undefined);
      assert.equal(url.pathname, "/xrpc/com.atproto.repo.listRecords");
      assert.equal(params.get("repo"), target.slice(4));
      assert.equal(params.get("collection"), "com.atproto.lexicon.schema");
      if (!params.has("cursor")) {
        return reply({
          records: [
            schema("place.stream.chat.message"),
            schema("app.bsky.feed.post"),
          ],
          cursor: "page+2",
        });
      }
      assert.equal(params.get("cursor"), "page+2");
      return reply({ records: [schema("place.stream.legacy.getOld")] });
    }
    assert.equal(url.origin, "https://api.cloudflare.com");
    assert.equal(options.headers.Authorization, "Bearer example-token");
    if (url.pathname === "/client/v4/zones") {
      assert.equal(params.get("name"), "stream.place");
      return success([{ id: "zone", name: "stream.place" }]);
    }
    if (url.pathname === "/client/v4/zones/zone/dns_records") {
      assert.equal(params.get("type"), "TXT");
      assert.equal(params.get("name.startswith"), "_lexicon.");
      assert.equal(params.get("match"), "all");
      return success(
        params.get("page") === "1" ? records.slice(0, 2) : records.slice(2),
        { result_info: { total_pages: 2 } },
      );
    }
    assert.equal(url.pathname, "/client/v4/zones/zone/dns_records/batch");
    assert.equal(options.method, "POST");
    assert.equal(options.headers["Content-Type"], "application/json");
    batches.push(JSON.parse(options.body));
    return rejectBatch
      ? reply({
          success: false,
          errors: [{ code: 123, message: "batch rejected" }],
        })
      : success({});
  });
  return batches;
}

test("migrates legacy authority, deduplicates, and adds new namespaces", async (t) => {
  const batch = mockApis(t, [
    dns("old-chat", chat, old),
    dns("unrelated-txt", chat, '"unrelated data"'),
    dns("old-legacy", legacy, old),
    dns("current-chat", chat, target),
    dns("unpublished", "_lexicon.unpublished.stream.place", old),
  ]);
  await syncLexiconDns("example-token", docs);
  assert.deepEqual(batch, [
    {
      posts: [root, nested].map((name) => ({
        name,
        type: "TXT",
        content: `"${target}"`,
        ttl: 300,
      })),
      patches: [{ id: "old-legacy", type: "TXT", content: `"${target}"` }],
      deletes: [{ id: "old-chat" }],
    },
  ]);
});

test("already-correct records incur no writes", async (t) => {
  const batch = mockApis(
    t,
    [chat, root, legacy, nested].map((name, index) =>
      dns(name, name, index % 2 === 0 ? `"${target}"` : target),
    ),
  );
  await syncLexiconDns("example-token", docs);
  assert.deepEqual(batch, []);
});

test("adds the authority for a Spaces lexicon only present in the tag", async (t) => {
  const batch = mockApis(t, []);
  await syncLexiconDns("example-token");
  assert.ok(
    batch[0].posts.some(({ name }) => name === "_lexicon.space.stream.place"),
  );
});

test("a rejected DNS batch fails the release prerequisite", async (t) => {
  mockApis(t, [], { rejectBatch: true });
  await assert.rejects(syncLexiconDns("example-token", docs), /batch rejected/);
});
