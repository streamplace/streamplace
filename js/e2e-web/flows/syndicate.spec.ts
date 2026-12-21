import { expect, request, test, type Page } from "@playwright/test";
import { loginThroughPds } from "./login";

// The harness node runs with SP_INDEX_DEPTH=1 and the harness account as its
// admin, so a fresh PDS account nobody follows is one the node does not sync.
const SERVER_URL = process.env.SERVER_URL;
const HTTPS_URL = process.env.SERVER_HTTPS_URL;
const PDS_URL = process.env.PDS_HTTPS_URL;
const PASSWORD = process.env.ACCOUNT_PASSWORD!;

test.skip(!HTTPS_URL, "harness started without its HTTPS hostnames");

// Unique per attempt: retries run against the same PDS, which caps a
// service-domain label at 18 characters.
async function createUnsyncedAccount(): Promise<string> {
  // the PDS's throwaway CA is trusted by the harness's browsers, not by Node
  const pds = await request.newContext({ ignoreHTTPSErrors: true });
  const label = `synd${Date.now().toString(36).slice(-6)}`;
  const handle = `${label}.${new URL(PDS_URL!).hostname}`;
  const created = await pds.post(
    `${PDS_URL}/xrpc/com.atproto.server.createAccount`,
    { data: { handle, email: `${label}@example.com`, password: PASSWORD } },
  );
  expect(
    created.ok(),
    `createAccount: ${created.status()} ${await created.text()}`,
  ).toBe(true);
  await pds.dispose();
  return handle;
}

async function expectOfflineCard(page: Page, handle: string) {
  await expect(page.getByText(`@${handle} is offline`).first()).toBeVisible({
    timeout: 30_000,
  });
}

function xrpcResponse(page: Page, nsid: string) {
  return page.waitForResponse(
    (r) => new URL(r.url()).pathname === `/xrpc/${nsid}`,
    { timeout: 30_000 },
  );
}

test("syndicate: an admin syndicates an account the node is not syncing", async ({
  page,
}) => {
  const handle = await createUnsyncedAccount();
  await loginThroughPds(page);

  const initialState = xrpcResponse(
    page,
    "place.stream.broadcast.getSyndication",
  );
  await page.goto(`${HTTPS_URL}/${handle}`);
  await expectOfflineCard(page, handle);
  expect(await (await initialState).json()).toMatchObject({ syncing: false });

  const button = page.getByTestId("syndicate-button");
  await expect(button).toBeVisible({ timeout: 30_000 });
  const syndicated = xrpcResponse(page, "place.stream.broadcast.syndicate");
  await button.click();
  const response = await syndicated;
  expect(
    response.ok(),
    `syndicate: ${response.status()} ${await response.text()}`,
  ).toBe(true);
  await expect(page.getByTestId("syndicate-status")).toBeVisible();
  await expect(button).toHaveCount(0);

  // Only the server's answer can keep the button away after a reload.
  const reloadedState = xrpcResponse(
    page,
    "place.stream.broadcast.getSyndication",
  );
  await page.reload();
  await expectOfflineCard(page, handle);
  expect(await (await reloadedState).json()).toMatchObject({ syncing: true });
  await expect(button).toHaveCount(0);
});

test("syndicate: a logged-out visitor sees no Syndicate button", async ({
  page,
}) => {
  const handle = await createUnsyncedAccount();
  await page.goto(`${SERVER_URL}/${handle}`);
  await expectOfflineCard(page, handle);
  await expect(page.getByTestId("syndicate-button")).toHaveCount(0);
});
