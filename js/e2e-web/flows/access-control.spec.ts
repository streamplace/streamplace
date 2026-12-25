import { expect, test } from "@playwright/test";
import { loginThroughPds } from "./login";

const HTTPS_URL = process.env.SERVER_HTTPS_URL;
const PDS_HTTP_URL = process.env.PDS_HTTP_URL;
const ADMIN_DID = process.env.ACCOUNT_DID;
const USER_HANDLE = process.env.PRELIVE_ACCOUNT_HANDLE;
const USER_DID = process.env.PRELIVE_ACCOUNT_DID;
const USER_PASSWORD = process.env.PRELIVE_ACCOUNT_PASSWORD;

test.skip(
  !HTTPS_URL ||
    !PDS_HTTP_URL ||
    !ADMIN_DID ||
    !USER_HANDLE ||
    !USER_DID ||
    !USER_PASSWORD,
  "harness started without HTTPS hostnames or second account",
);

test("access-control: admin gates streamer role at runtime, grants account, and restores", async ({
  page: adminPage,
  browser,
  request,
}) => {
  test.setTimeout(180_000);
  await loginThroughPds(adminPage);

  const userContext = await browser.newContext({ storageState: undefined });
  const userPage = await userContext.newPage();

  let policyChanged = false;
  let grantCreated = false;
  let startedLivestreamUri: string | null = null;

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

    // Non-granted user opens /live. If segments from before the policy change are
    // still inside the 30s live window, Start Livestream! is active briefly and
    // must be rejected with 403; once the window expires, OBS / Software appears
    // and Generate Stream Key must also be rejected with 403.
    await userPage.goto(`${HTTPS_URL}/live`);
    const obsCard = userPage.getByText("OBS / Software");
    const titleInput = userPage.getByPlaceholder("Enter your stream title...");
    await expect(titleInput).toBeVisible({ timeout: 30_000 });
    await titleInput.fill("Access control e2e stream");

    const startBtn = userPage.getByRole("button", {
      name: "Start Livestream!",
    });
    if (await startBtn.isEnabled().catch(() => false)) {
      const [rejectedStartRes] = await Promise.all([
        userPage.waitForResponse(
          (res) =>
            res.url().includes("/xrpc/place.stream.live.startLivestream") &&
            res.request().method() === "POST",
          { timeout: 15_000 },
        ),
        startBtn.click(),
      ]);
      expect(rejectedStartRes.status()).toBe(403);
    }

    await expect(obsCard).toBeVisible({ timeout: 45_000 });
    await obsCard.click();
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

    // Verify place.stream.access.getStatus reflects streamer=allowlist.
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
    const startBody = await startRes.json();
    startedLivestreamUri = startBody.uri ?? null;

    // Going live announces the stream in both of the station's Bluesky feeds.
    const recordRes = await request.get(
      `${PDS_HTTP_URL}/xrpc/com.atproto.repo.getRecord?repo=${USER_DID}&collection=place.stream.livestream&rkey=${startBody.uri.split("/").pop()}`,
    );
    const { value: livestream } = await recordRes.json();
    for (const feed of ["live-streams", "all-streams"]) {
      await expect
        .poll(
          async () => {
            const res = await request.get(
              `/xrpc/app.bsky.feed.getFeedSkeleton?feed=at://${ADMIN_DID}/app.bsky.feed.generator/${feed}`,
            );
            return (await res.json()).feed;
          },
          { timeout: 30_000 },
        )
        .toContainEqual({ post: livestream.post.uri });
    }
  } finally {
    // End the livestream record on the PDS so PRELIVE_ACCOUNT returns to
    // unpublished pre-live state for subsequent specs in the same shard.
    if (startedLivestreamUri) {
      try {
        const rkey = startedLivestreamUri.split("/").pop()!;
        const pds = `${PDS_HTTP_URL}/xrpc`;
        const sessRes = await request.post(
          `${pds}/com.atproto.server.createSession`,
          {
            data: { identifier: USER_DID, password: USER_PASSWORD },
          },
        );
        if (sessRes.ok()) {
          const { accessJwt } = await sessRes.json();
          const headers = { Authorization: `Bearer ${accessJwt}` };
          const getRes = await request.get(
            `${pds}/com.atproto.repo.getRecord?repo=${encodeURIComponent(USER_DID!)}&collection=place.stream.livestream&rkey=${encodeURIComponent(rkey)}`,
            { headers },
          );
          if (getRes.ok()) {
            const { value } = await getRes.json();
            await request.post(`${pds}/com.atproto.repo.putRecord`, {
              headers,
              data: {
                repo: USER_DID,
                collection: "place.stream.livestream",
                rkey,
                record: { ...value, endedAt: new Date().toISOString() },
              },
            });
          }
        }
        await expect
          .poll(
            async () => {
              const res = await request.get(
                `/xrpc/place.stream.playback.getLivePlaylist?streamer=${encodeURIComponent(USER_DID!)}`,
              );
              return res.status();
            },
            { timeout: 30_000 },
          )
          .toBe(404);
      } catch {
        // best-effort cleanup
      }
    }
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
