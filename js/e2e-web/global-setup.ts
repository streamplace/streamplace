import { chromium, expect, type FullConfig } from "@playwright/test";
import { setTimeout } from "node:timers/promises";
import { loginThroughPds } from "./flows/login";
import { pointAppAtNode } from "./server-setup";
import { STORAGE_STATE } from "./storage";
import { query } from "./upstream-db";

// Web counterpart to .maestro/setup/server-setup.yaml: point the app at the
// harness node once, here (see server-setup.ts), and save the resulting
// localStorage via storageState so every flow starts already pointed at it.
export default async function globalSetup(_config: FullConfig) {
  const SERVER_URL = process.env.SERVER_URL;
  if (!SERVER_URL) {
    throw new Error("SERVER_URL is not set — start the harness first");
  }

  const browser = await chromium.launch({
    args: process.env.E2E_TLS_SPKI
      ? [`--ignore-certificate-errors-spki-list=${process.env.E2E_TLS_SPKI}`]
      : [],
  });
  const page = await browser.newPage({
    ...(process.env.E2E_PROXY_URL
      ? {
          proxy: {
            server: process.env.E2E_PROXY_URL,
            bypass: "127.0.0.1,localhost",
          },
        }
      : {}),
  });
  try {
    await pointAppAtNode(page, SERVER_URL);
    if (process.env.E2E_UPSTREAM_STATION) {
      // Keep scenario browser contexts unauthenticated. The actual completed
      // bootstrap session remains persisted on the local node and authorizes
      // its first repo sync and per-DID MoQ subscription.
      await page.context().storageState({ path: STORAGE_STATE });
      await loginThroughPds(page);
    }

    if (process.env.E2E_UPSTREAM_STATION) {
      // The main account has no livestream record, so nothing is live yet. The
      // initial sync indexes its stream key, which lets the harness encoder
      // connect; the scenarios wait for the pre-live stream themselves.
      await expect
        .poll(
          () =>
            query<{ version: string }>(
              "local",
              "index",
              "SELECT version FROM repos WHERE did = ?",
              [process.env.ACCOUNT_DID],
            )[0]?.version,
          { timeout: 90_000 },
        )
        .toBeTruthy();
    } else {
      // The harness WHIP stream takes a few seconds after boot to ingest its
      // first segments and register as live. The home feed fetches getLiveUsers
      // on mount and doesn't aggressively re-poll, so wait for the stream to be
      // live *before* loading the feed — otherwise the flows race the stream
      // and see an empty "no one is streaming" feed.
      await waitForLiveStream(SERVER_URL);

      // prove the app is now talking to the test node: its isolated firehose
      // only has our looping test stream, so a card must appear on the home feed
      await page.goto(`${SERVER_URL}/`);
      await expect(page.getByTestId("home-stream-card").first()).toBeVisible({
        timeout: 30_000,
      });
    }
    if (process.env.E2E_UPSTREAM_STATION) {
      // Bootstrap grants are not an invisible second authorized local user.
      // Leave scenarios a configured, logged-out browser and no active local
      // subscription, so their final-user revoke actually stops the DID track.
      await page.goto(`${SERVER_URL}/settings/account`);
      const revoked = page.waitForResponse(
        (response) =>
          response.request().method() === "POST" &&
          response.url() === `${SERVER_URL}/oauth/revoke` &&
          response.ok(),
      );
      await page.getByText("Log out", { exact: true }).last().click();
      await revoked;
    }

    if (!process.env.E2E_UPSTREAM_STATION) {
      await page.context().storageState({ path: STORAGE_STATE });
    }
  } finally {
    await browser.close();
  }
}

// Poll getLiveUsers until the harness's looping test stream shows up (it needs
// a few seconds after boot to ingest its first segments).
async function waitForLiveStream(serverUrl: string, timeoutMs = 90_000) {
  const deadline = Date.now() + timeoutMs;
  let delay = Number(process.env.E2E_POLL_START_MS ?? 100);
  let lastErr = "";
  while (Date.now() < deadline) {
    try {
      const res = await fetch(
        `${serverUrl}/xrpc/place.stream.live.getLiveUsers?limit=50`,
        { signal: AbortSignal.timeout(Math.max(1, deadline - Date.now())) },
      );
      if (res.ok) {
        const body = (await res.json()) as { streams?: unknown[] };
        if (Array.isArray(body.streams) && body.streams.length > 0) return;
      } else {
        lastErr = `status ${res.status}`;
      }
    } catch (e) {
      lastErr = (e as Error).message;
    }
    const remaining = deadline - Date.now();
    if (remaining <= 0) break;
    await setTimeout(Math.min(delay, remaining));
    delay = Math.min(delay * 2, 2000);
  }
  throw new Error(
    `timed out waiting for a live stream from ${serverUrl} (last: ${lastErr || "empty feed"})`,
  );
}
