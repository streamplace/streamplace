import { expect, test } from "@playwright/test";
import { loginThroughPds } from "./login";

// Web-only coverage: native iOS/Android builds hide the Live Dashboard
// (see .maestro/README.md). Verifies that the "Create Bluesky post" permission
// check on /live accepts alternative ATProto OAuth scope syntaxes (such as
// Tranquil PDS's positional repo:<collection> format and reordered/multi-collection
// scopes) while locking the control when post creation is not granted.
const HTTPS_URL = process.env.SERVER_HTTPS_URL;

test.skip(!HTTPS_URL, "harness started without its HTTPS hostnames");

test("oauth-scopes: live dashboard recognizes alternative PDS scope syntaxes", async ({
  page,
}) => {
  await loginThroughPds(page);

  const checkbox = page.getByTestId("live-create-bluesky-post");

  let overriddenScope: string | null = null;
  await page.route("**/oauth/introspect", async (route) => {
    if (overriddenScope === null) {
      await route.continue();
      return;
    }
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({ active: true, scope: overriddenScope }),
    });
  });

  const reloadWithScope = async (scope: string | null) => {
    overriddenScope = scope;
    const introspectDone = page.waitForResponse(
      (res) =>
        res.request().method() === "POST" &&
        new URL(res.url()).pathname === "/oauth/introspect",
    );
    await page.reload();
    await introspectDone;
    await expect(checkbox).toBeVisible({ timeout: 30_000 });
    // Wait for the active harness livestream to hydrate form state so its
    // one-shot useEffect does not overwrite createPost mid-toggle.
    await expect(page.getByText("End Livestream")).toBeVisible({
      timeout: 30_000,
    });
  };

  const expectUnlockedAndToggleable = async () => {
    await expect(checkbox).not.toHaveAttribute("aria-disabled", "true");
    const before = await checkbox.getAttribute("aria-checked");
    await checkbox.click();
    await expect(checkbox).toHaveAttribute(
      "aria-checked",
      before === "true" ? "false" : "true",
    );
  };

  // Default PDS login grants Bluesky post creation
  const initialIntrospect = page.waitForResponse(
    (res) =>
      res.request().method() === "POST" &&
      new URL(res.url()).pathname === "/oauth/introspect",
  );
  await page.goto(`${HTTPS_URL}/live`);
  await initialIntrospect;
  await expect(checkbox).toBeVisible({ timeout: 30_000 });
  await expect(page.getByText("End Livestream")).toBeVisible({
    timeout: 30_000,
  });
  await expectUnlockedAndToggleable();

  // Tranquil PDS positional single-collection syntax
  await reloadWithScope(
    "atproto blob:*/* repo:app.bsky.feed.post?action=create repo:app.bsky.actor.status include:place.stream.authFull",
  );
  await expectUnlockedAndToggleable();

  // Multi-collection scope with reordered query params
  await reloadWithScope(
    "atproto blob:*/* repo?action=create&collection=app.bsky.actor.status&collection=app.bsky.feed.post",
  );
  await expectUnlockedAndToggleable();

  // Wrong action (delete only) must disable and uncheck the control
  await reloadWithScope(
    "atproto blob:*/* repo:app.bsky.feed.post?action=delete include:place.stream.authFull",
  );
  await expect(checkbox).toHaveAttribute("aria-disabled", "true");
  await expect(checkbox).toHaveAttribute("aria-checked", "false");

  // Declined Bluesky scopes must disable and uncheck the control
  await reloadWithScope("atproto blob:*/* include:place.stream.authFull");
  await expect(checkbox).toHaveAttribute("aria-disabled", "true");
  await expect(checkbox).toHaveAttribute("aria-checked", "false");
});
