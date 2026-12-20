import { expect, test } from "@playwright/test";
import { once } from "node:events";
import { readFile } from "node:fs/promises";
import { createServer } from "node:http";
import type { AddressInfo } from "node:net";
import { join } from "node:path";
import { simulateAtprotoOAuth } from "../../desktop/src/stream-website-atproto";

// Desktop's --stream-website signs captured sites in by simulating their atproto
// OAuth server over CDP. This drives that simulator against a minimal OAuth
// client and the harness PDS. Desktop-only, so there is no mobile counterpart.
test.skip(
  !process.env.PDS_HTTPS_URL,
  "harness started without its HTTPS authorization server",
);

test("atproto OAuth simulation signs an app in with a password session", async ({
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
    const cdp = await context.newCDPSession(page);
    await simulateAtprotoOAuth(
      {
        send: (method, params) => cdp.send(method as never, params as never),
        on: (event, listener) => cdp.on(event, listener),
      },
      {
        pdsUrl: process.env.PDS_HTTP_URL!,
        identifier: process.env.ACCOUNT_HANDLE!,
        // createSession treats app passwords and the account password alike.
        password: process.env.ACCOUNT_PASSWORD!,
      },
    );
    const { port } = app.address() as AddressInfo;
    await page.goto(
      `http://127.0.0.1:${port}/?pds=${encodeURIComponent(process.env.PDS_HTTP_URL!)}`,
    );
    await page.getByRole("button", { name: "Log in" }).click();
    await expect(
      page.getByText(`Signed in as @${process.env.ACCOUNT_HANDLE}`),
    ).toBeVisible();
  } finally {
    app.close();
  }
});
