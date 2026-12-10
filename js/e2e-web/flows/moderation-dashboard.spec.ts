import { expect, request, test, type Page } from "@playwright/test";
import { loginThroughPds } from "./login";

// The harness account is the node's admin (SP_ADMIN_DIDS in pkg/cmd/e2e.go).
// Native counterparts: .maestro/logged-out/moderation-dashboard-logged-out.yaml
// and .maestro/logged-in/moderation-dashboard.yaml.
const HTTPS_URL = process.env.SERVER_HTTPS_URL;
const PDS_URL = process.env.PDS_HTTPS_URL;
const PASSWORD = process.env.ACCOUNT_PASSWORD!;
const ADMIN_DID = process.env.ACCOUNT_DID;

const sidebarLink = (page: Page, name: string) =>
  page.getByRole("link", { name, exact: true }).first();

async function createNonAdminAccount(): Promise<string> {
  const pds = await request.newContext({ ignoreHTTPSErrors: true });
  const label = `nonmod${Date.now().toString(36).slice(-6)}`;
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

test("moderation-dashboard: logged-out visitors cannot access the moderation dashboard", async ({
  page,
}) => {
  await page.goto("/");
  await expect(page.getByTestId("home-stream-card").first()).toBeVisible({
    timeout: 30_000,
  });
  await expect(sidebarLink(page, "Moderation")).toHaveCount(0);

  await page.goto("/settings/moderation");
  await expect(page.getByTestId("moderation-access-denied")).toBeVisible({
    timeout: 30_000,
  });
  await expect(page.getByText("Admin access required")).toBeVisible();
  await expect(page.getByTestId("moderation-dashboard")).toHaveCount(0);
});

test("moderation-dashboard: non-admin signed-in users are blocked", async ({
  page,
}) => {
  test.skip(
    !HTTPS_URL || !PDS_URL,
    "harness started without its HTTPS hostnames",
  );
  const handle = await createNonAdminAccount();
  await loginThroughPds(page, undefined, { handle, password: PASSWORD });

  await page.goto(`${HTTPS_URL}/settings`);
  await expect(page.getByText("Account", { exact: true }).first()).toBeVisible({
    timeout: 30_000,
  });
  await expect(page.getByTestId("settings-moderation")).toHaveCount(0);
  await expect(sidebarLink(page, "Moderation")).toHaveCount(0);

  await page.goto(`${HTTPS_URL}/settings/moderation`);
  await expect(page.getByTestId("moderation-access-denied")).toBeVisible({
    timeout: 30_000,
  });
  await expect(
    page.getByText(
      "Your account is not listed as an administrator on this Streamplace node.",
    ),
  ).toBeVisible();
  await expect(page.getByTestId("moderation-dashboard")).toHaveCount(0);
});

test("moderation-dashboard: node admins can triage mock queue, log events, and view policy", async ({
  page,
}) => {
  test.skip(!HTTPS_URL, "harness started without its HTTPS hostnames");
  await loginThroughPds(page);

  await page.goto(`${HTTPS_URL}/`);
  await expect(page.getByTestId("home-stream-card").first()).toBeVisible({
    timeout: 30_000,
  });

  // Admin sidebar entry opens the dashboard and highlights only Moderation.
  const modLink = sidebarLink(page, "Moderation");
  await expect(modLink).toBeVisible({ timeout: 30_000 });
  await modLink.click();
  await expect(page).toHaveURL(/\/settings\/moderation$/);
  await expect(page.getByTestId("moderation-dashboard")).toBeVisible({
    timeout: 30_000,
  });
  await expect(modLink).toHaveAttribute("aria-current", "page");
  await expect(sidebarLink(page, "Settings")).not.toHaveAttribute(
    "aria-current",
    "page",
  );

  // Settings menu also exposes the admin Moderation entry.
  await sidebarLink(page, "Settings").click();
  const settingsEntry = page.getByTestId("settings-moderation");
  await expect(settingsEntry).toBeVisible({ timeout: 30_000 });
  await settingsEntry.click();
  await expect(page.getByTestId("moderation-dashboard")).toBeVisible({
    timeout: 30_000,
  });

  // Initial KPI counts and queue filtering.
  const unreviewedStat = page.getByTestId("moderation-stat-unreviewed");
  const escalatedStat = page.getByTestId("moderation-stat-escalated");
  await expect(unreviewedStat).toContainText("3");
  await expect(escalatedStat).toContainText("1");

  // Switching tabs updates the action panel to a matching subject, and empty
  // search results clear the action panel instead of keeping hidden subjects.
  await page.getByTestId("moderation-queue-tab-escalated").click();
  await expect(page.getByTestId("moderation-selected-handle")).toHaveText(
    "@throwaway8842.bsky.social",
  );
  await page.getByTestId("moderation-queue-tab-open").click();

  const search = page.getByTestId("moderation-search");
  await search.fill("no-matching-subject-xyz");
  await expect(page.getByTestId("moderation-empty-panel")).toBeVisible();
  await expect(page.getByTestId("moderation-action-panel")).toHaveCount(0);
  await search.fill("airdrop");
  await expect(page.getByTestId("moderation-queue-item-subj-1")).toBeVisible();
  await expect(page.getByTestId("moderation-queue-item-subj-3")).toHaveCount(0);
  await search.fill("");
  // Select subject and submit an escalation with a team note.
  await page.getByTestId("moderation-queue-item-subj-1").click();
  await expect(page.getByTestId("moderation-selected-handle")).toHaveText(
    "@airdrop-live-official.bsky.social",
  );
  await page.getByTestId("moderation-action-escalate").click();
  await page
    .getByTestId("moderation-action-note")
    .fill("Escalate phishing stream to trust & safety");
  await page.getByTestId("moderation-action-submit").click();

  await expect(unreviewedStat).toContainText("2");
  await expect(escalatedStat).toContainText("2");
  await expect(
    page
      .getByTestId("moderation-action-panel")
      .getByText("Escalate phishing stream to trust & safety"),
  ).toBeVisible();

  // Closing an appealed subject via Label clears the appeal state cleanly.
  const appealsStat = page.getByTestId("moderation-stat-appeals");
  await expect(appealsStat).toContainText("1");
  await page.getByTestId("moderation-queue-tab-appealed").click();
  await expect(page.getByTestId("moderation-selected-handle")).toHaveText(
    "@indie-radio-fm.bsky.social",
  );
  await expect(
    page.getByTestId("moderation-action-resolveAppeal"),
  ).toBeVisible();
  await page.getByTestId("moderation-action-label").click();
  await page.getByTestId("moderation-action-submit").click();
  await expect(appealsStat).toContainText("0");
  await expect(page.getByTestId("moderation-action-resolveAppeal")).toHaveCount(
    0,
  );

  // Global Events tab records the local action.
  await page.getByText("Events", { exact: true }).first().click();
  await expect(page.getByTestId("moderation-events-view")).toBeVisible();
  await expect(
    page
      .getByTestId("moderation-events-view")
      .getByText("Escalate phishing stream to trust & safety"),
  ).toBeVisible();

  // Accounts tab lists channels.
  await page.getByText("Accounts", { exact: true }).first().click();
  await expect(page.getByTestId("moderation-accounts-view")).toBeVisible();
  await expect(
    page
      .getByTestId("moderation-accounts-view")
      .getByText("@indie-radio-fm.bsky.social"),
  ).toBeVisible();

  // Policy tab displays label definitions and active node admin DID.
  await page.getByText("Policy", { exact: true }).first().click();
  await expect(page.getByTestId("moderation-policy-view")).toBeVisible();
  if (ADMIN_DID) {
    await expect(
      page.getByTestId("moderation-policy-view").getByText(ADMIN_DID),
    ).toBeVisible();
  }

  // Resetting demo data restores original counts.
  await page.getByTestId("moderation-reset-demo").click();
  await expect(unreviewedStat).toContainText("3");
  await expect(escalatedStat).toContainText("1");
});
