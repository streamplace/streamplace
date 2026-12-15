import { expect, test, type Page } from "@playwright/test";
import { loginThroughPds } from "./login";

const HTTPS_URL = process.env.SERVER_HTTPS_URL;
const HANDLE = process.env.ACCOUNT_HANDLE;
const ACCOUNT_DID = process.env.ACCOUNT_DID;

test.skip(
  !HTTPS_URL || !HANDLE || !ACCOUNT_DID,
  "harness started without HTTPS OAuth hostnames",
);

// Revoke the browser's current OAuth session directly on the server using the
// DPoP key stored in IndexedDB, leaving localStorage and IndexedDB untouched.
// This reproduces the state where the server revoked a session (e.g. upstream
// refresh failed or another device logged out) while the client still holds an
// unexpired access token.
async function revokeSessionServerSide(
  page: Page,
  did: string,
): Promise<{
  getSegmentsStatus: number;
  getProfileStatus: number;
  getProfileWwwAuth: string | null;
  refreshStatus: number;
  refreshError: string | null;
}> {
  return await page.evaluate(async (sub) => {
    const b64url = (bytes: Uint8Array) => {
      let str = "";
      for (const b of bytes) str += String.fromCharCode(b);
      return btoa(str)
        .replace(/\+/g, "-")
        .replace(/\//g, "_")
        .replace(/=+$/, "");
    };
    type StoredOAuthSession = {
      value?: {
        dpopKey?: {
          keyPair?: { publicKey: CryptoKey; privateKey: CryptoKey };
        };
        tokenSet?: { access_token: string; refresh_token: string };
      };
    };
    const idbReq = <T>(req: IDBRequest<T>) => {
      const { promise, resolve, reject } = Promise.withResolvers<T>();
      req.onsuccess = () => resolve(req.result);
      req.onerror = () => reject(req.error);
      return promise;
    };

    const db = await idbReq(indexedDB.open("@atproto-oauth-client"));
    const record = await idbReq(
      db.transaction(["session"], "readonly").objectStore("session").get(sub),
    );
    db.close();
    const typed = record as StoredOAuthSession | undefined;
    if (!typed?.value?.dpopKey?.keyPair || !typed?.value?.tokenSet) {
      throw new Error("OAuth session not found in IndexedDB");
    }

    const { publicKey, privateKey } = typed.value.dpopKey.keyPair;
    const { access_token: accessToken, refresh_token: refreshToken } =
      typed.value.tokenSet;
    const exported = await crypto.subtle.exportKey("jwk", publicKey);
    const pubJwk = {
      kty: exported.kty,
      crv: exported.crv,
      x: exported.x,
      y: exported.y,
    };

    const signProof = async (
      htm: string,
      htu: string,
      nonce?: string,
      ath?: string,
    ) => {
      const header = { alg: "ES256", typ: "dpop+jwt", jwk: pubJwk };
      const payload: Record<string, unknown> = {
        jti: `${Date.now()}-${Math.random().toString(36).slice(2)}`,
        htm,
        htu,
        iat: Math.floor(Date.now() / 1000),
      };
      if (nonce) payload.nonce = nonce;
      if (ath) payload.ath = ath;
      const input = `${b64url(new TextEncoder().encode(JSON.stringify(header)))}.${b64url(new TextEncoder().encode(JSON.stringify(payload)))}`;
      const sig = new Uint8Array(
        await crypto.subtle.sign(
          { name: "ECDSA", hash: "SHA-256" },
          privateKey,
          new TextEncoder().encode(input),
        ),
      );
      return `${input}.${b64url(sig)}`;
    };

    const origin = window.location.origin;
    const metaRes = await fetch(
      `${origin}/oauth/downstream/client-metadata.json?redirect_uri=${encodeURIComponent(`${origin}/login`)}`,
    );
    const meta = (await metaRes.json()) as { client_id: string };

    const dpopPostForm = async (path: string, body: URLSearchParams) => {
      const htu = `${origin}${path}`;
      let proof = await signProof("POST", htu);
      let res = await fetch(htu, {
        method: "POST",
        headers: {
          "Content-Type": "application/x-www-form-urlencoded",
          DPoP: proof,
        },
        body: body.toString(),
      });
      const nonce = res.headers.get("DPoP-Nonce");
      if (nonce && (res.status === 400 || res.status === 401)) {
        proof = await signProof("POST", htu, nonce);
        res = await fetch(htu, {
          method: "POST",
          headers: {
            "Content-Type": "application/x-www-form-urlencoded",
            DPoP: proof,
          },
          body: body.toString(),
        });
      }
      return res;
    };

    // 1. Revoke the session on the server without clearing browser storage.
    const revokeRes = await dpopPostForm(
      "/oauth/revoke",
      new URLSearchParams({
        token: refreshToken,
        client_id: meta.client_id,
      }),
    );
    if (!revokeRes.ok) {
      throw new Error(
        `revoke failed: ${revokeRes.status} ${await revokeRes.text()}`,
      );
    }

    // 2. Verify server contract directly with the now-revoked access token.
    const athBytes = new Uint8Array(
      await crypto.subtle.digest(
        "SHA-256",
        new TextEncoder().encode(accessToken),
      ),
    );
    const ath = b64url(athBytes);

    const dpopGet = async (pathWithQuery: string) => {
      const url = new URL(pathWithQuery, origin);
      const htu = `${url.origin}${url.pathname}`;
      const proof = await signProof("GET", htu, undefined, ath);
      return await fetch(url.toString(), {
        headers: {
          Authorization: `DPoP ${accessToken}`,
          DPoP: proof,
        },
      });
    };

    const segRes = await dpopGet(
      `/xrpc/place.stream.live.getSegments?userDID=${encodeURIComponent(sub)}`,
    );
    const profRes = await dpopGet(
      `/xrpc/app.bsky.actor.getProfile?actor=${encodeURIComponent(sub)}`,
    );
    const refreshRes = await dpopPostForm(
      "/oauth/token",
      new URLSearchParams({
        grant_type: "refresh_token",
        refresh_token: refreshToken,
        client_id: meta.client_id,
      }),
    );
    let refreshError: string | null = null;
    try {
      const body = (await refreshRes.json()) as { error?: string };
      refreshError = body.error ?? null;
    } catch {
      refreshError = null;
    }

    return {
      getSegmentsStatus: segRes.status,
      getProfileStatus: profRes.status,
      getProfileWwwAuth: profRes.headers.get("WWW-Authenticate"),
      refreshStatus: refreshRes.status,
      refreshError,
    };
  }, did);
}

test("oauth-session-recovery: revoked session drops cleanly and never 401s public playback", async ({
  page,
}) => {
  await loginThroughPds(page);

  const probe = await revokeSessionServerSide(page, ACCOUNT_DID!);
  // Public endpoints must still serve public data instead of failing with 401.
  expect(probe.getSegmentsStatus).toBe(200);
  // Auth-required endpoints must challenge with invalid_token, and refresh must
  // return RFC 6749 invalid_grant so @atproto/oauth-client drops the session.
  expect(probe.getProfileStatus).toBe(401);
  expect(probe.getProfileWwwAuth).toContain('error="invalid_token"');
  expect(probe.refreshStatus).toBe(400);
  expect(probe.refreshError).toBe("invalid_grant");

  const public401s: string[] = [];
  page.on("response", (res) => {
    const pathname = new URL(res.url()).pathname;
    if (
      res.status() === 401 &&
      (pathname === "/xrpc/place.stream.live.getSegments" ||
        pathname === "/xrpc/place.stream.playback.whep" ||
        pathname === "/xrpc/place.stream.playback.getLivePlaylist" ||
        pathname === "/xrpc/place.stream.media.getVideo")
    ) {
      public401s.push(`${res.status()} ${pathname}`);
    }
  });

  // Reopen the app with the stale IndexedDB/localStorage session still present,
  // and open the public live stream.
  await page.goto(`${HTTPS_URL}/`);
  await expect
    .poll(() =>
      page.evaluate(() => ({
        did: localStorage.getItem("did"),
        sub: localStorage.getItem("@@atproto/oauth-client-browser(sub)"),
      })),
    )
    .toEqual({ did: null, sub: null });

  await page.getByTestId("home-stream-card").first().click();
  await expect(
    page.getByText("Now streaming - e2e test stream").first(),
  ).toBeVisible({ timeout: 30_000 });
  await expect(page.locator("video").first()).toBeVisible({ timeout: 30_000 });
  expect(public401s).toEqual([]);
});

test("oauth-session-recovery: transient 503 on profile/introspect keeps session intact", async ({
  page,
}) => {
  await loginThroughPds(page);

  await page.route(
    "**/xrpc/app.bsky.actor.getProfile**",
    (route) => route.fulfill({ status: 503, body: "upstream unavailable" }),
    { times: 1 },
  );
  await page.route(
    "**/oauth/introspect",
    (route) => route.fulfill({ status: 503, body: "upstream unavailable" }),
    { times: 1 },
  );

  await page.goto(`${HTTPS_URL}/login`);
  // Retry recovers the logged-in session without wiping local credentials.
  await expect(page.getByText(`@${HANDLE}`).first()).toBeVisible({
    timeout: 30_000,
  });
  const storedDid = await page.evaluate(() => localStorage.getItem("did"));
  expect(storedDid).toBe(ACCOUNT_DID);
});
