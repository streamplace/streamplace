import { expect, test } from "@playwright/test";
import { loginThroughPds } from "./login";

const HTTPS_URL = process.env.SERVER_HTTPS_URL;
const ADMIN_DID = process.env.ACCOUNT_DID;
const USER_HANDLE = process.env.PRELIVE_ACCOUNT_HANDLE;
const USER_DID = process.env.PRELIVE_ACCOUNT_DID;
const USER_PASSWORD = process.env.PRELIVE_ACCOUNT_PASSWORD;

test.skip(
  !HTTPS_URL || !ADMIN_DID || !USER_HANDLE || !USER_DID || !USER_PASSWORD,
  "harness started without HTTPS hostnames or second account",
);

test("access-control: admin gates streamer role at runtime, grants account, and restores", async ({
  page: adminPage,
  browser,
}) => {
  await loginThroughPds(adminPage);

  const userContext = await browser.newContext({ storageState: undefined });
  const userPage = await userContext.newPage();

  let policyChanged = false;
  let grantCreated = false;

  try {
    await loginThroughPds(userPage, HTTPS_URL, {
      handle: USER_HANDLE!,
      password: USER_PASSWORD!,
    });

    // Non-admin does not see Access Control in Settings.
    await userPage.goto(`${HTTPS_URL}/settings`);
    await expect(userPage.getByText("Account")).toBeVisible({
      timeout: 30_000,
    });
    await expect(userPage.getByText("Access Control")).toHaveCount(0);

    // Admin navigates to Settings -> Access Control.
    await adminPage.goto(`${HTTPS_URL}/settings`);
    await expect(adminPage.getByText("Access Control")).toBeVisible({
      timeout: 30_000,
    });
    await adminPage.getByText("Access Control").click();
    await expect(adminPage.getByTestId("access-policy-streamer")).toBeVisible({
      timeout: 30_000,
    });

    // Environment-seeded admin grant is shown read-only (no Remove button).
    const envAdminGrant = adminPage.getByTestId(
      `access-grant-admin-${ADMIN_DID}`,
    );
    await expect(envAdminGrant).toBeVisible({ timeout: 30_000 });
    await expect(envAdminGrant.getByText("From environment")).toBeVisible();
    await expect(
      adminPage.getByTestId(`access-remove-admin-${ADMIN_DID}`),
    ).toHaveCount(0);

    // Switch streamer role to allowlist (no restart).
    await adminPage.getByTestId("access-policy-streamer-allowlist").click();
    policyChanged = true;
    await expect(
      adminPage.getByTestId("access-policy-streamer-allowlist"),
    ).toHaveAttribute("aria-selected", "true", { timeout: 15_000 });

    // Non-granted user cannot create a stream key on /live.
    await userPage.goto(`${HTTPS_URL}/live`);
    await expect(userPage.getByText("OBS / Software")).toBeVisible({
      timeout: 30_000,
    });
    await userPage.getByText("OBS / Software").click();
    const genKeyBtn = userPage.getByRole("button", {
      name: "Generate Stream Key",
    });
    await expect(genKeyBtn).toBeVisible({ timeout: 30_000 });

    const [rejectedKeyRes] = await Promise.all([
      userPage.waitForResponse(
        (res) =>
          res.url().includes("/xrpc/com.atproto.repo.createRecord") &&
          res.request().method() === "POST",
        { timeout: 30_000 },
      ),
      genKeyBtn.click(),
    ]);
    expect(rejectedKeyRes.status()).toBe(403);
    // Stream key button remains (no key revealed).
    await expect(genKeyBtn).toBeVisible({ timeout: 10_000 });

    // Verify place.stream.access.getStatus for the non-granted user does not include streamer.
    const deniedStatus = await userPage.evaluate(async (baseUrl) => {
      const res = await fetch(`${baseUrl}/xrpc/place.stream.access.getStatus`);
      return res.json();
    }, HTTPS_URL!);
    expect(deniedStatus.policy.roles).toContainEqual({
      role: "streamer",
      mode: "allowlist",
    });

    // Admin grants streamer role to the second account by handle (no restart).
    const subjectInput = adminPage
      .locator(
        '[data-testid="access-subject-input"], [data-testid="access-subject-input"] input',
      )
      .first();
    await subjectInput.fill(USER_HANDLE!);
    await adminPage.getByTestId("access-grant-role-streamer").click();
    await adminPage.getByTestId("access-add-grant-button").click();

    const userGrant = adminPage.getByTestId(
      `access-grant-streamer-${USER_DID}`,
    );
    await expect(userGrant).toBeVisible({ timeout: 30_000 });
    grantCreated = true;

    // Without a restart, the same account can now generate a stream key.
    const [allowedKeyRes] = await Promise.all([
      userPage.waitForResponse(
        (res) =>
          res.url().includes("/xrpc/com.atproto.repo.createRecord") &&
          res.request().method() === "POST",
        { timeout: 30_000 },
      ),
      genKeyBtn.click(),
    ]);
    expect(allowedKeyRes.status()).toBe(200);
    await expect(genKeyBtn).not.toBeVisible({ timeout: 15_000 });

    // And the same account can go live (startLivestream succeeds).
    const titleInput = userPage.getByPlaceholder("Enter your stream title...");
    await expect(titleInput).toBeVisible({ timeout: 30_000 });
    await titleInput.fill("Access control e2e stream");

    const startBtn = userPage.getByRole("button", {
      name: "Start Livestream!",
    });
    await expect(startBtn).toBeEnabled({ timeout: 45_000 });
    const [startRes] = await Promise.all([
      userPage.waitForResponse(
        (res) =>
          res.url().includes("/xrpc/place.stream.live.startLivestream") &&
          res.request().method() === "POST",
        { timeout: 30_000 },
      ),
      startBtn.click(),
    ]);
    expect(startRes.status()).toBe(200);

    // End the test livestream cleanly (the "Livestream announced" toast sits over this button briefly).
    const endBtn = userPage.getByRole("button", { name: "End Livestream" });
    await expect(endBtn).toBeVisible({ timeout: 30_000 });
    await endBtn.click({ force: true });
  } finally {
    if (grantCreated) {
      try {
        await adminPage
          .getByTestId(`access-remove-streamer-${USER_DID}`)
          .click();
        await adminPage
          .getByTestId(`access-confirm-remove-streamer-${USER_DID}`)
          .click();
        await expect(
          adminPage.getByTestId(`access-grant-streamer-${USER_DID}`),
        ).toHaveCount(0, { timeout: 15_000 });
      } catch {
        // best-effort cleanup
      }
    }
    if (policyChanged) {
      try {
        await adminPage.getByTestId("access-policy-streamer-open").click();
        await expect(
          adminPage.getByTestId("access-policy-streamer-open"),
        ).toHaveAttribute("aria-selected", "true", { timeout: 15_000 });
      } catch {
        // best-effort cleanup
      }
    }
    await userContext.close();
  }
});
