import assert from "node:assert/strict";
import { EventEmitter, once } from "node:events";
import { createServer } from "node:http";
import type { AddressInfo } from "node:net";
import { test } from "node:test";
import {
  extractDidFromTxtRecords,
  extractPdsUrlFromDidDoc,
  simulateAtprotoOAuth,
  type CdpSession,
  type PausedRequest,
} from "./stream-website-atproto";

test("extractDidFromTxtRecords finds valid ATProto DID", () => {
  assert.equal(
    extractDidFromTxtRecords([
      ["v=spf1 -all"],
      ["did=did:plc:gsxofx6f2qj5ezxwcfoykods"],
    ]),
    "did:plc:gsxofx6f2qj5ezxwcfoykods",
  );
  assert.equal(
    extractDidFromTxtRecords([["did=", "did:web:example.com"]]),
    "did:web:example.com",
  );
  assert.equal(extractDidFromTxtRecords([["did=not-a-did"]]), undefined);
  assert.equal(extractDidFromTxtRecords([]), undefined);
});

test("extractPdsUrlFromDidDoc extracts normalized PDS origin", () => {
  assert.equal(
    extractPdsUrlFromDidDoc({
      id: "did:plc:gsxofx6f2qj5ezxwcfoykods",
      service: [
        {
          id: "#atproto_pds",
          type: "AtprotoPersonalDataServer",
          serviceEndpoint: "https://streamplace.com/",
        },
      ],
    }),
    "https://streamplace.com",
  );
  assert.equal(extractPdsUrlFromDidDoc({ service: [] }), undefined);
  assert.equal(extractPdsUrlFromDidDoc(null), undefined);
});

test("simulated tokens are swapped for app-password or service-auth credentials", async (t) => {
  const exp = Math.floor(Date.now() / 1000) + 3600;
  const jwt = (claims: object) =>
    `e30.${Buffer.from(JSON.stringify({ exp, ...claims })).toString("base64url")}.sig`;
  const accessJwt = jwt({ sub: "did:plc:alice" });
  const pds = createServer((req, res) => {
    const url = new URL(req.url!, "http://pds");
    res.setHeader("Content-Type", "application/json");
    if (url.pathname.endsWith("createSession")) {
      res.end(
        JSON.stringify({
          did: "did:plc:alice",
          handle: "alice.test",
          accessJwt,
          refreshJwt: jwt({}),
        }),
      );
    } else {
      assert.equal(req.headers.authorization, `Bearer ${accessJwt}`);
      res.end(
        JSON.stringify({ token: jwt(Object.fromEntries(url.searchParams)) }),
      );
    }
  });
  pds.listen(0, "127.0.0.1");
  await once(pds, "listening");
  t.after(() => pds.close());
  const pdsUrl = `http://127.0.0.1:${(pds.address() as AddressInfo).port}`;

  const events = new EventEmitter();
  const sent: { method: string; params: any }[] = [];
  const cdp: CdpSession = {
    async send(method, params) {
      sent.push({ method, params });
      return {};
    },
    on: (event, listener) => events.on(event, listener),
  };
  await simulateAtprotoOAuth(cdp, {
    pdsUrl,
    identifier: "alice.test",
    password: "app-password",
  });

  const forward = async (url: string) => {
    sent.length = 0;
    events.emit("Fetch.requestPaused", {
      requestId: "1",
      request: {
        url,
        method: "GET",
        headers: {
          Authorization: "DPoP atproto-oauth-sim.token",
          DPoP: "proof",
          Accept: "application/json",
        },
      },
    } satisfies PausedRequest);
    await new Promise((resolve) => setTimeout(resolve, 100));
    const [{ method, params }] = sent;
    assert.equal(method, "Fetch.continueRequest");
    return params as {
      url: string;
      headers: { name: string; value: string }[];
    };
  };
  const bearer = (token: string) => [
    { name: "Accept", value: "application/json" },
    { name: "Authorization", value: `Bearer ${token}` },
  ];

  const toPds = await forward(`${pdsUrl}/xrpc/com.atproto.server.getSession`);
  assert.equal(toPds.url, `${pdsUrl}/xrpc/com.atproto.server.getSession`);
  assert.deepEqual(toPds.headers, bearer(accessJwt));

  const repoViaApp = await forward(
    "https://app.example/xrpc/com.atproto.repo.listRecords?repo=x",
  );
  assert.equal(
    repoViaApp.url,
    `${pdsUrl}/xrpc/com.atproto.repo.listRecords?repo=x`,
  );
  assert.deepEqual(repoViaApp.headers, bearer(accessJwt));

  const appMethod = await forward(
    "https://app.example:8443/xrpc/place.stream.server.getSettings",
  );
  assert.equal(
    appMethod.url,
    "https://app.example:8443/xrpc/place.stream.server.getSettings",
  );
  assert.deepEqual(
    appMethod.headers,
    bearer(
      jwt({
        aud: "did:web:app.example%3A8443",
        lxm: "place.stream.server.getSettings",
      }),
    ),
  );
});
