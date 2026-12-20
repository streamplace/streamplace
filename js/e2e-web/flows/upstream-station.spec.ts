import {
  expect,
  test,
  type APIRequestContext,
  type Page,
} from "@playwright/test";
import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { stripVTControlCharacters } from "node:util";
import { pointAppAtNode } from "../server-setup";
import { query } from "../upstream-db";
import { loginThroughPds } from "./login";
import { expectPlaying, isWebRtc } from "./playback";

// Semantic native counterpart: .maestro/logged-in/upstream-station.yaml.
// All three servers and the MoQ bridge are real harness processes. SQLite
// observation is read-only except a renewal timestamp fixture; genuine keys,
// grants and responses are unchanged. No production endpoints or mocks.
test.skip(!process.env.E2E_UPSTREAM_STATION, "requires upstream harness mode");

const LOCAL = process.env.SERVER_URL!;
const STATION = process.env.UPSTREAM_STATION_URL!;
const DID = process.env.ACCOUNT_DID!;
const UNRELATED = process.env.UNRELATED_ACCOUNT_DID!;
const PASSWORD = process.env.ACCOUNT_PASSWORD!;
const PDS = process.env.E2E_PDS_INTERNAL_URL!;
const STREAM_TITLE = "e2e test stream";

type Session = {
  downstream_dpop_jkt: string;
  upstream_dpop_private_jwk: string;
  upstream_access_token: string;
  downstream_refresh_token: string;
  upstream_auth_server_issuer: string;
  pds_url: string;
  downstream_revoked_at: string | null;
};

function sessions(node: "local" | "station", jkt: string): Session[] {
  return query<Session>(
    node,
    "state",
    `SELECT downstream_dpop_jkt, upstream_dpop_private_jwk,
    upstream_access_token, downstream_refresh_token, upstream_auth_server_issuer, pds_url, downstream_revoked_at
    FROM oauth_sessions WHERE repo_did = ? AND revoked_at IS NULL AND downstream_dpop_jkt = ?`,
    [DID, jkt],
  );
}

function thumbprint(jwk: {
  kty: string;
  crv: string;
  x: string;
  y: string;
}): string {
  return createHash("sha256")
    .update(JSON.stringify({ crv: jwk.crv, kty: jwk.kty, x: jwk.x, y: jwk.y }))
    .digest("base64url");
}

type PdsRequest = { method: string; path: string; query: string };
function pdsAudit(): PdsRequest[] {
  return readFileSync(process.env.E2E_LOCAL_PDS_AUDIT!, "utf8")
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line));
}
function repoReads(): number {
  return pdsAudit().filter((entry) =>
    /\/(com\.atproto\.sync\.(getRepo|getLatestCommit)|com\.atproto\.repo\.listRecords)$/.test(
      entry.path,
    ),
  ).length;
}

async function sendChat(
  page: Page,
  message: string,
): Promise<{ uri: string; jkt: string }> {
  const created = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).origin === LOCAL &&
      new URL(response.url()).pathname ===
        "/xrpc/com.atproto.repo.createRecord" &&
      response.request().postData()?.includes(message) === true,
  );
  const input = page.getByPlaceholder("Type a message...");
  await input.fill(message);
  await expect(
    page.getByRole("button", { name: "Send", exact: true }),
  ).toBeEnabled();
  await input.press("Enter");
  const response = await created;
  expect(
    response.ok(),
    `authenticated local write returned ${response.status()}`,
  ).toBe(true);
  const dpop = (await response.request().allHeaders())["dpop"];
  expect(dpop).toBeTruthy();
  const header = JSON.parse(
    Buffer.from(dpop.split(".")[0], "base64url").toString(),
  );
  const payload = JSON.parse(
    Buffer.from(dpop.split(".")[1], "base64url").toString(),
  );
  expect(payload.htu).toBe(`${LOCAL}/xrpc/com.atproto.repo.createRecord`);
  const { uri } = await response.json();
  expect(uri).toMatch(
    new RegExp(`^at://${DID}/place\\.stream\\.chat\\.message/`),
  );
  // Do not accept the optimistic bubble: the exact PDS-created URI must arrive
  // in the local durable index, after the initial OAuth repo sync.
  await expect
    .poll(
      () =>
        query<{ uri: string }>(
          "local",
          "index",
          "SELECT uri FROM chat_messages WHERE uri = ?",
          [uri],
        ).length,
    )
    .toBe(1);
  return { uri, jkt: thumbprint(header.jwk) };
}

async function refreshAtLocal(page: Page): Promise<void> {
  // Expire only the SDK's persisted timestamp, then let the real client renew
  // and persist its rotated tokens. Hand-signing a refresh behind the SDK would
  // leave its logout holding a stale refresh token.
  await page.evaluate(async (did) => {
    const db = await new Promise<IDBDatabase>((resolve, reject) => {
      const opened = indexedDB.open("@atproto-oauth-client");
      opened.onsuccess = () => resolve(opened.result);
      opened.onerror = () => reject(opened.error);
    });
    try {
      await new Promise<void>((resolve, reject) => {
        const transaction = db.transaction("session", "readwrite");
        transaction.oncomplete = () => resolve();
        transaction.onerror = () => reject(transaction.error);
        transaction.onabort = () => reject(transaction.error);
        const cursor = transaction.objectStore("session").openCursor();
        cursor.onsuccess = () => {
          const row = cursor.result;
          if (!row) return;
          const item = row.value;
          if (item.value.tokenSet.sub === did) {
            item.value.tokenSet.expires_at = new Date(0).toISOString();
            row.update(item);
          }
          row.continue();
        };
      });
    } finally {
      db.close();
    }
  }, DID);
  const refreshed = page.waitForResponse(
    (response) =>
      response.url() === `${LOCAL}/oauth/token` &&
      response.request().postData()?.includes("grant_type=refresh_token") ===
        true &&
      response.ok(),
  );
  const restoredProfile = page.waitForResponse(
    (response) =>
      new URL(response.url()).origin === LOCAL &&
      new URL(response.url()).pathname === "/xrpc/app.bsky.actor.getProfile" &&
      response.ok(),
  );
  await page.reload();
  const body = await (await refreshed).json();
  expect(body.sub).toBe(DID);
  expect(body.token_type).toBe("DPoP");
  expect(body.access_token).toBeTruthy();
  expect((await (await restoredProfile).json()).did).toBe(DID);
}

type LivestreamRecord = { uri: string; value: Record<string, unknown> };

// Records go straight to the harness PDS, the account's own repo: where the
// station's startLivestream writes them too.
async function pdsAuth(
  request: APIRequestContext,
): Promise<{ Authorization: string }> {
  const res = await request.post(
    `${PDS}/xrpc/com.atproto.server.createSession`,
    { data: { identifier: DID, password: PASSWORD } },
  );
  expect(res.ok(), `createSession returned ${res.status()}`).toBe(true);
  return { Authorization: `Bearer ${(await res.json()).accessJwt}` };
}

async function livestreams(
  request: APIRequestContext,
  headers: { Authorization: string },
): Promise<LivestreamRecord[]> {
  const res = await request.get(`${PDS}/xrpc/com.atproto.repo.listRecords`, {
    headers,
    params: { repo: DID, collection: "place.stream.livestream", limit: 100 },
  });
  expect(res.ok(), `listRecords returned ${res.status()}`).toBe(true);
  return (await res.json()).records;
}

async function actorStatus(
  request: APIRequestContext,
): Promise<{ cid: string; status: string; host: string } | null> {
  const res = await request.get(`${PDS}/xrpc/com.atproto.repo.getRecord`, {
    params: { repo: DID, collection: "app.bsky.actor.status", rkey: "self" },
  });
  if (!res.ok()) return null;
  const { cid, value } = await res.json();
  return {
    cid,
    status: value.status,
    host: new URL(value.embed.external.uri).hostname,
  };
}

// The account streams pre-live when the harness starts; ending its open
// livestreams puts it back there (a retry's starting point).
async function endLivestreams(request: APIRequestContext): Promise<void> {
  const headers = await pdsAuth(request);
  for (const { uri, value } of await livestreams(request, headers)) {
    if (value.endedAt) continue;
    const res = await request.post(`${PDS}/xrpc/com.atproto.repo.putRecord`, {
      headers,
      data: {
        repo: DID,
        collection: "place.stream.livestream",
        rkey: uri.split("/").pop(),
        record: { ...value, endedAt: new Date().toISOString() },
      },
    });
    expect(res.ok(), `putRecord returned ${res.status()}`).toBe(true);
  }
}

// Scenarios that need the account live open its livestream themselves; the
// harness does not seed one in this topology.
async function ensureLivestream(request: APIRequestContext): Promise<void> {
  const headers = await pdsAuth(request);
  if ((await livestreams(request, headers)).some((r) => !r.value.endedAt)) {
    return;
  }
  const now = new Date().toISOString();
  const res = await request.post(`${PDS}/xrpc/com.atproto.repo.createRecord`, {
    headers,
    data: {
      repo: DID,
      collection: "place.stream.livestream",
      record: {
        $type: "place.stream.livestream",
        title: STREAM_TITLE,
        createdAt: now,
        lastSeenAt: now,
      },
    },
  });
  expect(res.ok(), `createRecord returned ${res.status()}`).toBe(true);
}

// What an anonymous viewer of the station sees; `page` is on its origin.
function publicStatus(
  page: Page,
): Promise<{ playlist: number; listed: boolean }> {
  return page.evaluate(async (did) => {
    const playlist = await fetch(
      `/xrpc/place.stream.playback.getLivePlaylist?streamer=${encodeURIComponent(did)}`,
    );
    const live = await fetch(
      "/xrpc/place.stream.live.getLiveUsers?limit=50&sort=latest",
    );
    if (!live.ok) throw new Error(`getLiveUsers: HTTP ${live.status}`);
    return {
      playlist: playlist.status,
      listed: JSON.stringify(await live.json()).includes(did),
    };
  }, DID);
}

// The harness restarts its encoder whenever the stream ends; it logs each one.
function encoderRestarts(): number {
  return (
    readFileSync(process.env.E2E_LOGFILE!, "utf8").split(
      "test stream ended, restarting",
    ).length - 1
  );
}

// Revokes the local session, ending the node's subscription to the account.
async function logoutLocal(page: Page): Promise<void> {
  await page.goto(`${LOCAL}/settings/account`);
  const revoked = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      response.url() === `${LOCAL}/oauth/revoke` &&
      response.ok(),
  );
  await page.getByText("Log out", { exact: true }).last().click();
  await revoked;
}

// Native counterpart: the pre-live and publication steps of
// .maestro/logged-in/upstream-station.yaml. The harness leaves the account
// with no livestream record while its encoder streams into the local
// (Desktop-mode) node, which signs pre-live and pushes to the station.
test("upstream-station: a pre-live source stays private on the station until the dashboard publishes it", async ({
  page,
  browser,
  request,
}) => {
  test.setTimeout(480_000);
  await endLivestreams(request);

  const anonymous = await browser.newContext(
    process.env.E2E_PROXY_URL
      ? {
          proxy: {
            server: process.env.E2E_PROXY_URL,
            bypass: "127.0.0.1,localhost",
          },
        }
      : {},
  );
  let localLoggedIn = false;
  try {
    // The Desktop user. The local node learns of the record the station
    // creates, and signs published segments, only through this session's
    // subscription to the account.
    await loginThroughPds(page);
    localLoggedIn = true;
    const viewer = await anonymous.newPage();
    await pointAppAtNode(viewer, STATION);
    // A retry begins from the last attempt's published stream: the ended
    // record reaches the local node at login, and its next segments are
    // pre-live again.
    await expect
      .poll(() => publicStatus(viewer), { timeout: 90_000 })
      .toEqual({ playlist: 404, listed: false });

    // The owner's own station dashboard plays the pre-live source over WebRTC.
    const dashboard = await page.context().newPage();
    await loginThroughPds(dashboard, STATION);
    await dashboard.goto(`${STATION}/live`);
    await expectPlaying(dashboard, 120_000);
    expect(await isWebRtc(dashboard)).toBe(true);
    // Everyone else gets nothing while the owner watches.
    expect(await publicStatus(viewer)).toEqual({
      playlist: 404,
      listed: false,
    });

    const restarts = encoderRestarts();
    await dashboard
      .getByPlaceholder("Enter your stream title...")
      .fill(STREAM_TITLE);
    // No heartbeat keeps this record fresh, so it must not idle out mid-suite.
    await dashboard.getByText("End livestream automatically").click();
    const start = dashboard.getByRole("button", {
      name: "Start Livestream!",
      exact: true,
    });
    await expect(start).toBeEnabled();
    const started = dashboard.waitForResponse(
      (response) =>
        new URL(response.url()).pathname ===
        "/xrpc/place.stream.live.startLivestream",
    );
    const priorStatus = (await actorStatus(request))?.cid;
    await start.click();
    const response = await started;
    expect(response.ok(), `startLivestream returned ${response.status()}`).toBe(
      true,
    );
    expect(
      JSON.parse(response.request().postData()!).livestream.idleTimeoutSeconds,
    ).toBe(0);

    // The same encoder session goes public: the record reaches the local
    // node, which signs published segments, and the moderation feed lists them.
    await expect
      .poll(() => publicStatus(viewer), {
        timeout: 120_000,
        intervals: [2_000],
      })
      .toEqual({ playlist: 200, listed: true });
    // The station, where viewers watch a pushed stream, posts the Bluesky live status.
    await expect
      .poll(
        async () => {
          const s = await actorStatus(request);
          // A retry must observe a fresh write, not the previous attempt's status.
          return s && s.cid !== priorStatus
            ? { status: s.status, host: s.host }
            : null;
        },
        { timeout: 90_000 },
      )
      .toEqual({
        status: "app.bsky.actor.status#live",
        host: new URL(STATION).hostname,
      });
    // A different limit avoids the home feed's cached pre-live response.
    const ranked = await viewer.evaluate(async () => {
      const res = await fetch("/xrpc/place.stream.live.getLiveUsers?limit=10");
      if (!res.ok) throw new Error(`getLiveUsers: HTTP ${res.status}`);
      return (await res.json()).streams ?? [];
    });
    expect(ranked).toHaveLength(0);
    await viewer.goto(`${STATION}/`);
    await expect(
      viewer.getByText("No one is streaming right now"),
    ).toBeVisible();
    await expect(viewer.getByTestId("home-stream-card")).toHaveCount(0);
    await viewer.goto(`${STATION}/${DID}`);
    await expectPlaying(viewer);
    expect(await isWebRtc(viewer)).toBe(true);
    await viewer.evaluate(() => localStorage.setItem("player-protocol", "hls"));
    const playlist = viewer.waitForResponse(
      (r) => /getLivePlaylist\?streamer=/.test(r.url()) && r.ok(),
    );
    await viewer.reload();
    expect(await (await playlist).text()).toContain("#EXTM3U");
    await expectPlaying(viewer);
    expect(await isWebRtc(viewer)).toBe(false);
    expect(encoderRestarts(), "publishing must not restart the encoder").toBe(
      restarts,
    );

    // The Desktop node opts out of the age check and lists the same account.
    await page.goto(`${LOCAL}/`);
    await expect(page.getByTestId("home-stream-card").first()).toBeVisible({
      timeout: 90_000,
    });
  } catch (error) {
    if (localLoggedIn) await logoutLocal(page).catch(() => undefined);
    throw error;
  } finally {
    await anonymous.close();
  }
  // Later scenarios expect no leftover local subscription.
  await logoutLocal(page);
});

test("upstream-station: local login, isolated DPoP hops, MoQ indexing, refresh and revoke", async ({
  page,
  request,
}) => {
  test.setTimeout(300_000);
  await ensureLivestream(request);
  await loginThroughPds(page);
  await page.goto(`${LOCAL}/`);
  await page.getByTestId("home-stream-card").first().click();
  await expect(
    page.getByText("Now streaming - e2e test stream").first(),
  ).toBeVisible();
  await expect
    .poll(
      () =>
        query<{ pds: string; version: string }>(
          "local",
          "index",
          "SELECT pds, version FROM repos WHERE did = ?",
          [DID],
        )[0]?.version,
    )
    .toBeTruthy();
  const readsBefore = repoReads();
  const message = `upstream MoQ ${Date.now()}`;
  const { uri, jkt } = await sendChat(page, message);
  expect(
    repoReads(),
    "live MoQ commit must not fall back to a PDS repo scrape",
  ).toBe(readsBefore);
  expect(
    query<{ pds: string }>(
      "local",
      "index",
      "SELECT pds FROM repos WHERE did = ?",
      [DID],
    )[0].pds,
  ).toBe(process.env.PDS_HTTPS_URL);

  const localSession = sessions("local", jkt)[0];
  expect(localSession).toBeDefined();
  expect(localSession.pds_url).toBe(STATION);
  expect(localSession.upstream_auth_server_issuer).toBe(STATION);
  const stationJkt = thumbprint(
    JSON.parse(localSession.upstream_dpop_private_jwk),
  );
  expect(stationJkt).not.toBe(jkt);
  const stationSession = sessions("station", stationJkt)[0];
  expect(stationSession).toBeDefined();
  expect(stationSession.pds_url).toBe(process.env.PDS_HTTPS_URL);
  const pdsJkt = thumbprint(
    JSON.parse(stationSession.upstream_dpop_private_jwk),
  );
  expect(pdsJkt).not.toBe(stationJkt);
  expect(pdsJkt).not.toBe(jkt);
  const localTokenBefore = createHash("sha256")
    .update(localSession.upstream_access_token)
    .digest("hex");
  const stationTokenBefore = createHash("sha256")
    .update(stationSession.upstream_access_token)
    .digest("hex");
  // Deterministic renewal timing only: the proxies still perform genuine,
  // separately DPoP-bound refresh exchanges with the station and the PDS.
  for (const [dir, key] of [
    [process.env.E2E_LOCAL_DATA_DIR!, jkt],
    [process.env.E2E_STATION_DATA_DIR!, stationJkt],
  ]) {
    execFileSync("python3", [
      "-c",
      `
import datetime, sqlite3, sys
conn = sqlite3.connect(sys.argv[1] + '/state.sqlite', timeout=10)
expired = (datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(minutes=1)).isoformat()
# Concurrent nonce persistence can restore an in-flight session's old timestamp.
# Keep this grant expired until its genuine upstream token changes.
token = conn.execute('SELECT upstream_access_token FROM oauth_sessions WHERE downstream_dpop_jkt = ?', (sys.argv[2],)).fetchone()[0]
conn.execute('DROP TRIGGER IF EXISTS e2e_force_renewal')
conn.execute(f"""
CREATE TRIGGER e2e_force_renewal AFTER UPDATE ON oauth_sessions
WHEN NEW.downstream_dpop_jkt = CAST(X'{sys.argv[2].encode().hex()}' AS TEXT)
AND NEW.upstream_access_token = CAST(X'{token.encode().hex()}' AS TEXT)
AND datetime(NEW.upstream_access_token_exp) > datetime('now')
BEGIN
  UPDATE oauth_sessions SET upstream_access_token_exp = '2000-01-01T00:00:00Z'
  WHERE downstream_dpop_jkt = NEW.downstream_dpop_jkt;
END
""")
conn.execute('UPDATE oauth_sessions SET upstream_access_token_exp = ? WHERE downstream_dpop_jkt = ?', (expired, sys.argv[2]))
conn.commit()
`,
      dir,
      key,
    ]);
  }
  await refreshAtLocal(page);
  await sendChat(page, `write after real chained refresh ${Date.now()}`);
  await expect
    .poll(() =>
      createHash("sha256")
        .update(sessions("local", jkt)[0].upstream_access_token)
        .digest("hex"),
    )
    .not.toBe(localTokenBefore);
  await expect
    .poll(() =>
      createHash("sha256")
        .update(sessions("station", stationJkt)[0].upstream_access_token)
        .digest("hex"),
    )
    .not.toBe(stationTokenBefore);

  // Publish an unrelated commit AFTER local OAuth, through its real PDS login.
  const unrelatedResponse = await request.post(
    `${process.env.E2E_PDS_INTERNAL_URL}/xrpc/com.atproto.repo.createRecord`,
    {
      headers: { Authorization: `Bearer ${process.env.UNRELATED_ACCESS_JWT}` },
      data: {
        repo: UNRELATED,
        collection: "place.stream.livestream",
        record: {
          $type: "place.stream.livestream",
          createdAt: new Date().toISOString(),
          title: `unrelated after login ${Date.now()}`,
        },
      },
    },
  );
  expect(unrelatedResponse.ok()).toBe(true);
  // A subsequent selected-user event gives the real bridge time to process
  // both commits, without using a sleep as the indexing assertion.
  await sendChat(page, `selected user after unrelated ${Date.now()}`);
  assertScopedIndex();

  await page.reload();
  await expect(page.getByText(message).first()).toBeVisible();
  expect(
    query<{ uri: string }>(
      "local",
      "index",
      "SELECT uri FROM chat_messages WHERE uri = ?",
      [uri],
    ),
  ).toHaveLength(1);
  await sendChat(page, `upstream write after reload ${Date.now()}`);

  // Restart the actual local Go process, preserving its genuine on-disk
  // sessions. Control belongs to streamplace e2e stdin, not production HTTP.
  const restartFile = join(process.env.E2E_LOCAL_DATA_DIR!, "restart.json");
  const generation = existsSync(restartFile)
    ? JSON.parse(readFileSync(restartFile, "utf8")).generation
    : 0;
  writeFileSync(process.env.E2E_CONTROL_FIFO!, "restart-local\n");
  await expect
    .poll(
      () =>
        existsSync(restartFile)
          ? JSON.parse(readFileSync(restartFile, "utf8")).generation
          : 0,
      { timeout: 120_000 },
    )
    .toBe(generation + 1);
  expect(JSON.parse(readFileSync(restartFile, "utf8")).error).toBeUndefined();
  await page.reload();
  await expect(page.getByText(message).first()).toBeVisible();
  await sendChat(page, `upstream write after node restart ${Date.now()}`);

  // signOut sends a real DPoP-bound /oauth/revoke. Local downstream revocation
  // must not expose or destroy the station's long-lived confidential PDS grant.
  await page.goto(`${LOCAL}/settings/account`);
  const cancellationsBefore = stripVTControlCharacters(
    readFileSync(process.env.E2E_ATMOQ_LOG!, "utf8"),
  )
    .split("\n")
    .filter(
      (line) =>
        line.includes(`track=${DID}`) && line.includes("subscribed cancelled"),
    ).length;
  const revoked = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      response.url() === `${LOCAL}/oauth/revoke` &&
      response.ok(),
  );
  await page.getByText("Log out", { exact: true }).last().click();
  expect((await revoked).ok()).toBe(true);
  await expect
    .poll(() => sessions("local", jkt)[0]?.downstream_revoked_at)
    .toBeTruthy();
  expect(sessions("station", stationJkt)[0]?.downstream_revoked_at).toBeNull();
  await expect
    .poll(
      () =>
        stripVTControlCharacters(
          readFileSync(process.env.E2E_ATMOQ_LOG!, "utf8"),
        )
          .split("\n")
          .filter(
            (line) =>
              line.includes(`track=${DID}`) &&
              line.includes("subscribed cancelled"),
          ).length,
    )
    .toBeGreaterThan(cancellationsBefore);
  assertScopedIndex();
});

function assertScopedIndex(): void {
  expect(
    query("local", "index", "SELECT did FROM repos WHERE did = ?", [UNRELATED]),
  ).toEqual([]);
  for (const entry of pdsAudit()) {
    expect(entry.path, "local node must not enumerate PDS accounts").not.toBe(
      "/xrpc/com.atproto.sync.listRepos",
    );
    expect(
      entry.path,
      "local node must not fall back to PDS WebSocket",
    ).not.toBe("/xrpc/com.atproto.sync.subscribeRepos");
    const values: string[] = [];
    new URLSearchParams(entry.query).forEach((value) => values.push(value));
    expect(values).not.toContain(UNRELATED);
    expect(values).not.toContain(process.env.UNRELATED_ACCOUNT_HANDLE);
  }
  const relayLog = stripVTControlCharacters(
    readFileSync(process.env.E2E_ATMOQ_LOG!, "utf8"),
  );
  expect(relayLog).toContain(`track=${DID}`);
  expect(relayLog).not.toMatch(/\btrack=(?:"atproto"|atproto)(?:\s|$)/);
  expect(relayLog).not.toContain(`track=${UNRELATED}`);
}
