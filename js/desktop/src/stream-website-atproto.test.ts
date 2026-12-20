import assert from "node:assert/strict";
import { test } from "node:test";
import {
  extractDidFromTxtRecords,
  extractPdsUrlFromDidDoc,
  isPdsAuthorizeUrl,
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

test("isPdsAuthorizeUrl matches only the PDS /oauth/authorize origin and path", () => {
  assert.equal(
    isPdsAuthorizeUrl(
      "https://streamplace.com/oauth/authorize?client_id=abc",
      "https://streamplace.com",
    ),
    true,
  );
  assert.equal(
    isPdsAuthorizeUrl(
      "https://streamplace.com/oauth/authorize/consent",
      "https://streamplace.com",
    ),
    true,
  );
  assert.equal(
    isPdsAuthorizeUrl(
      "https://streamplace.com/oauth/account",
      "https://streamplace.com",
    ),
    false,
  );
  assert.equal(
    isPdsAuthorizeUrl(
      "https://evil.example/oauth/authorize",
      "https://streamplace.com",
    ),
    false,
  );
  assert.equal(
    isPdsAuthorizeUrl("not-a-url", "https://streamplace.com"),
    false,
  );
});
