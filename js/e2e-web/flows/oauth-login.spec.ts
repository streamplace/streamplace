import { expect, test } from "@playwright/test";
import { pointAppAtNode } from "../server-setup";
import { completePdsSignIn, loginThroughPds } from "./login";

// Login counterpart to .maestro/setup/oauth-login.yaml, with chat/profile
// coverage corresponding to .maestro/logged-in/chat-profile.yaml.
// Log in the way a user does, then act as that user through chat. See
// flows/login.ts for the OAuth machinery; it needs the harness's HTTPS mode.
const HTTPS_URL = process.env.SERVER_HTTPS_URL;
const HANDLE = process.env.ACCOUNT_HANDLE;

test.skip(!HTTPS_URL, "harness started without its HTTPS hostnames");

test("oauth-login: log in, chat, and reopen a profile", async ({ page }) => {
  await loginThroughPds(page);

  // Now act as the user. A chat message is a record the node writes to the
  // user's PDS through oatproxy's upstream (DPoP-bound) session. Loading the
  // app afresh also restores the session from browser storage.
  await page.goto(`${HTTPS_URL}/`);
  await page.getByTestId("home-stream-card").first().click();
  // chat needs the streamer's profile, which arrives over the stream's
  // websocket along with this system message
  await expect(
    page.getByText("Now streaming - e2e test stream").first(),
  ).toBeVisible({ timeout: 30_000 });
  const chatInput = page.getByPlaceholder("Type a message...");
  const message = `hello from oauth-login ${Date.now()}`;
  const messageCreateResponse = page.waitForResponse((response) => {
    const request = response.request();
    return (
      request.method() === "POST" &&
      new URL(response.url()).pathname ===
        "/xrpc/com.atproto.repo.createRecord" &&
      request.postData()?.includes(message) === true
    );
  });
  await chatInput.fill(message);
  await expect(page.getByTestId("chat-send")).toBeEnabled();
  await chatInput.press("Enter");
  await expect(page.getByText(message).first()).toBeVisible({
    timeout: 15_000,
  });
  await expect(chatInput).toHaveValue("");
  const response = await messageCreateResponse;
  expect(
    response.ok(),
    `chat record creation returned ${response.status()}`,
  ).toBe(true);

  // The box shows sends optimistically, so reload: only the node's chat
  // history can put the message back, and it only has what the firehose
  // brought back from the PDS.
  await page.reload();
  await expect(page.getByText(message).first()).toBeVisible({
    timeout: 30_000,
  });

  // Exercise the real card rendered outside the chat row. Checking its own
  // handle avoids accidentally matching the account settings or chat username.
  const profileTrigger = page
    .getByTestId(`chat-profile-trigger-${HANDLE}`)
    .first();
  const profileCard = page.getByTestId("chat-profile-card");
  for (let opening = 0; opening < 2; opening++) {
    await profileTrigger.click();
    await expect(profileCard).toBeVisible();
    await expect(profileCard.getByTestId("chat-profile-handle")).toHaveText(
      `@${HANDLE}`,
    );
    await page
      .getByTestId("chat-profile-backdrop")
      .click({ position: { x: 10, y: 10 } });
    await expect(profileCard).toBeHidden();
  }

  // Do not reload or retry the send here: closing the profile must leave the
  // existing chat session usable. Reload only afterward to prove persistence.
  const afterProfileMessage = `chat after profile ${Date.now()}`;
  await chatInput.fill(afterProfileMessage);
  await page.getByTestId("chat-send").click();
  await expect(page.getByText(afterProfileMessage).first()).toBeVisible({
    timeout: 15_000,
  });
  await expect(chatInput).toHaveValue("");
  await page.reload();
  await expect(page.getByText(afterProfileMessage).first()).toBeVisible({
    timeout: 30_000,
  });
});

test("oauth-login: stale login error clears on retry", async ({ page }) => {
  const staleError = "This request was already authorized";
  const pdsOrigin = new URL(process.env.PDS_HTTPS_URL!).origin;
  const appOrigin = new URL(HTTPS_URL!).origin;

  await pointAppAtNode(page, HTTPS_URL!);
  await page.goto(
    `${HTTPS_URL}/login?error=access_denied&error_description=${encodeURIComponent(staleError)}&state=stale-state&iss=${encodeURIComponent(HTTPS_URL!)}`,
  );
  await expect(page.getByText(staleError).first()).toBeVisible({
    timeout: 15_000,
  });

  // Hold /oauth/par so we can assert the previous error toast is dismissed in
  // the current SPA page as soon as the retry starts, before leaving for the PDS.
  let releasePar!: () => void;
  const parGate = new Promise<void>((resolve) => {
    releasePar = resolve;
  });
  await page.route(
    "**/oauth/par",
    async (route) => {
      await parGate;
      await route.continue();
    },
    { times: 1 },
  );

  const handleField = page
    .locator('[data-testid="login-handle"], [data-testid="login-handle"] input')
    .first();
  await expect(handleField).toBeVisible({ timeout: 30_000 });
  await handleField.fill(HANDLE!);
  await page.getByTestId("login-submit").click();

  await expect(page.getByText(staleError)).toHaveCount(0);
  releasePar();

  await page.waitForURL((u) => u.origin === pdsOrigin, { timeout: 60_000 });
  await completePdsSignIn(page, appOrigin, process.env.ACCOUNT_PASSWORD!);
  await expect(page.getByText(`@${HANDLE}`).first()).toBeVisible({
    timeout: 30_000,
  });
  await expect(page.getByText(staleError)).toHaveCount(0);
});
