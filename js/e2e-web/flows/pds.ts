import { expect, type APIRequestContext } from "@playwright/test";

export type RecordRef = { uri: string; cid: string };

const rkeyOf = (uri: string) => uri.split("/").pop()!;

// A signed-in session on the harness PDS that remembers the records it creates,
// so a spec can leave the shared node as it found it.
export async function signIn(request: APIRequestContext) {
  const pds = process.env.PDS_HTTP_URL!;
  const session = await request.post(
    `${pds}/xrpc/com.atproto.server.createSession`,
    {
      data: {
        identifier: process.env.ACCOUNT_DID!,
        password: process.env.ACCOUNT_PASSWORD!,
      },
    },
  );
  expect(session.ok(), `createSession: ${session.status()}`).toBe(true);
  const { accessJwt, did } = await session.json();
  const created: { collection: string; uri: string }[] = [];

  const call = async (method: string, data: object) => {
    const response = await request.post(
      `${pds}/xrpc/com.atproto.repo.${method}`,
      {
        headers: { Authorization: `Bearer ${accessJwt}` },
        data: { repo: did, ...data },
      },
    );
    expect(response.ok(), `${method}: ${response.status()}`).toBe(true);
    return response.json();
  };
  const remove = async (collection: string, uri: string) => {
    await call("deleteRecord", { collection, rkey: rkeyOf(uri) });
    const index = created.findIndex((record) => record.uri === uri);
    if (index !== -1) created.splice(index, 1);
  };

  return {
    remove,
    async create(collection: string, record: object): Promise<RecordRef> {
      const ref = await call("createRecord", {
        collection,
        record: { $type: collection, ...record },
      });
      created.push({ collection, uri: ref.uri });
      return { uri: ref.uri, cid: ref.cid };
    },
    // Overwrites the record at an existing URI; returns its new version.
    async put(
      collection: string,
      uri: string,
      record: object,
    ): Promise<RecordRef> {
      const ref = await call("putRecord", {
        collection,
        rkey: rkeyOf(uri),
        record: { $type: collection, ...record },
      });
      return { uri: ref.uri, cid: ref.cid };
    },
    // Newest first, so pins and gates go before the records they point at.
    async cleanup() {
      for (const { collection, uri } of created.reverse()) {
        await call("deleteRecord", { collection, rkey: rkeyOf(uri) });
      }
      created.length = 0;
    },
  };
}
