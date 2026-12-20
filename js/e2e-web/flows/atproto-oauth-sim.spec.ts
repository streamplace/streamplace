import { expect, test, type BrowserContext, type Page } from "@playwright/test";
import { once } from "node:events";
import { readFile } from "node:fs/promises";
import { createServer } from "node:http";
import type { AddressInfo } from "node:net";
import { join } from "node:path";
import { simulateAtprotoOAuth } from "../../desktop/src/stream-website-atproto";
import { pointAppAtNode } from "../server-setup";

// Desktop's --stream-website signs captured sites in by simulating their atproto
// OAuth server over CDP. These drive that simulator against a minimal OAuth
// client and against the app's own BrowserOAuthClient, with the harness PDS.
// Desktop-only, so there is no mobile counterpart.
test.skip(
  !process.env.PDS_HTTPS_URL,
  "harness started without its HTTPS authorization server",
);

const handle = process.env.ACCOUNT_HANDLE!;

async function simulate(context: BrowserContext, page: Page) {
  const cdp = await context.newCDPSession(page);
  await simulateAtprotoOAuth(
    {
      send: (method, params) => cdp.send(method as never, params as never),
      on: (event, listener) => cdp.on(event, listener),
    },
    {
      pdsUrl: process.env.PDS_HTTP_URL!,
      identifier: handle,
      // createSession treats app passwords and the account password alike.
      password: process.env.ACCOUNT_PASSWORD!,
    },
  );
}

test("atproto OAuth simulation signs a minimal client in", async ({
  context,
  page,
}) => {
  const html = await readFile(join(__dirname, "atproto-oauth-app.html"));
  const app = createServer((_req, res) => {
    res.setHeader("Content-Type", "text/html");
    res.end(html);
  });
  app.listen(0, "127.0.0.1");
  await once(app, "listening");
  try {
    await simulate(context, page);
    const { port } = app.address() as AddressInfo;
    await page.goto(
      `http://127.0.0.1:${port}/?pds=${encodeURIComponent(process.env.PDS_HTTP_URL!)}`,
    );
    await page.getByRole("button", { name: "Log in" }).click();
    await expect(page.getByText(`Signed in as @${handle}`)).toBeVisible();
  } finally {
    app.close();
  }
});

test("atproto OAuth simulation signs the app's BrowserOAuthClient in", async ({
  context,
  page,
}) => {
  const appUrl = process.env.SERVER_HTTPS_URL;
  test.skip(!appUrl, "upstream topology logs in through its station");
  await simulate(context, page);
  await pointAppAtNode(page, appUrl!);
  await page.goto(`${appUrl}/login`);
  const handleField = page
    .locator('[data-testid="login-handle"], [data-testid="login-handle"] input')
    .first();
  await handleField.fill(handle);
  await page.getByTestId("login-submit").click();
  await expect(handleField).toBeHidden();
  await expect(page.getByText(`@${handle}`).first()).toBeVisible();
});
