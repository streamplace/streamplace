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
  const titleInput = page.getByPlaceholder("Enter your stream title...");
  const endLivestreamButton = page.getByRole("button", {
    name: "End Livestream",
    exact: true,
  });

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

  const loadLiveWithScope = async (
    scope: string | null,
    navigate: () => Promise<unknown>,
  ) => {
    overriddenScope = scope;
    const [introspectRes] = await Promise.all([
      page.waitForResponse(
        (res) =>
          res.request().method() === "POST" &&
          new URL(res.url()).pathname === "/oauth/introspect" &&
          new URL(res.request().frame().url()).pathname === "/live",
      ),
      navigate(),
    ]);
    await introspectRes.finished();
    expect(introspectRes.ok()).toBe(true);
    await expect(checkbox).toBeVisible({ timeout: 30_000 });
    // Wait for the active harness livestream to hydrate form state (End
    // Livestream button visible + title populated by the one-shot useEffect)
    // so hydration cannot overwrite createPost mid-toggle.
    await expect(endLivestreamButton).toBeVisible({ timeout: 30_000 });
    await expect(titleInput).toHaveValue(/\S/, { timeout: 30_000 });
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
  await loadLiveWithScope(null, () => page.goto(`${HTTPS_URL}/live`));
  await expectUnlockedAndToggleable();

  // Tranquil PDS positional single-collection syntax
  await loadLiveWithScope(
    "atproto blob:*/* repo:app.bsky.feed.post?action=create repo:app.bsky.actor.status include:place.stream.authFull",
    () => page.reload(),
  );
  await expectUnlockedAndToggleable();

  // Multi-collection scope with reordered query params
  await loadLiveWithScope(
    "atproto blob:*/* repo?action=create&collection=app.bsky.actor.status&collection=app.bsky.feed.post",
    () => page.reload(),
  );
  await expectUnlockedAndToggleable();

  // Wrong action (delete only) must disable and uncheck the control
  await loadLiveWithScope(
    "atproto blob:*/* repo:app.bsky.feed.post?action=delete include:place.stream.authFull",
    () => page.reload(),
  );
  await expect(checkbox).toHaveAttribute("aria-disabled", "true");
  await expect(checkbox).toHaveAttribute("aria-checked", "false");

  // Declined Bluesky scopes must disable and uncheck the control
  await loadLiveWithScope(
    "atproto blob:*/* include:place.stream.authFull",
    () => page.reload(),
  );
  await expect(checkbox).toHaveAttribute("aria-disabled", "true");
  await expect(checkbox).toHaveAttribute("aria-checked", "false");
});
