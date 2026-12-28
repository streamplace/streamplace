import { expect, test } from "@playwright/test";

// Web-only: native installs bundle the app and retain the existing entrypoint.
test("bootstrap: paint loading UI before app downloads, below 1 MB", async ({
  page,
  request,
}) => {
  const html = await (await request.get("/")).text();
  const initialScripts = [...html.matchAll(/<script[^>]*src="([^"]+)"/g)].map(
    (match) => match[1],
  );
  let bytes = Buffer.byteLength(html);
  for (const src of initialScripts) {
    const response = await request.get(src);
    expect(response.ok()).toBe(true);
    bytes += (await response.body()).length;
  }
  // Includes the HTML and every initial script, not just the smallest chunk.
  expect(bytes).toBeLessThan(1_000_000);

  let release!: () => void;
  const held = new Promise<void>((resolve) => {
    release = resolve;
  });
  await page
    .context()
    .route(/\/__expo-metro-runtime-[^/]+\.js$/, async (route) => {
      await held;
      await route.continue();
    });
  try {
    await page.goto("/");
    await expect(page.locator("#bootstrap-status")).toBeHidden();
    await expect(
      page.getByRole("progressbar", { name: "Loading" }),
    ).toBeVisible();
    await expect(page.locator("#web-bootstrap")).toHaveJSProperty(
      "innerText",
      "",
    );
    await expect(page.getByTestId("home-stream-card")).toHaveCount(0);
  } finally {
    release();
  }
  await expect(page.getByTestId("home-stream-card").first()).toBeVisible();
  await expect(page.locator("#web-bootstrap")).toHaveCount(0);
});

test("bootstrap: retry a failed common chunk without replaying Metro", async ({
  page,
}) => {
  let attempts = 0;
  let runtimeRequests = 0;
  page.on("request", (request) => {
    if (/\/__expo-metro-runtime-[^/]+\.js$/.test(request.url()))
      runtimeRequests++;
  });
  await page.context().route(/\/__common-[^/]+\.js$/, async (route) => {
    attempts++;
    if (attempts === 1) {
      await route.fulfill({ status: 503, body: "Temporarily unavailable" });
    } else {
      await route.continue();
    }
  });
  await page.goto("/");
  await expect(page.getByRole("status")).toBeVisible();
  await expect(page.locator("#bootstrap-spinner")).toBeHidden();
  await page.getByRole("button", { name: "Try again" }).click();
  await expect(page.getByTestId("home-stream-card").first()).toBeVisible();
  expect(attempts).toBe(2);
  expect(runtimeRequests).toBe(1);
});

const LIVE_USERS = /\/xrpc\/place\.stream\.live\.getLiveUsers/;

// Native renders the same loading gates, but Maestro cannot delay requests.
test("bootstrap: a spinner stays up until streams appear", async ({ page }) => {
  await page.addInitScript(() => {
    let started = false;
    (window as any).blankFrames = 0;
    const sample = () => {
      const shown = [
        ...document.querySelectorAll(
          '[role="progressbar"], [data-testid="home-stream-card"]',
        ),
      ].some((el) => el.checkVisibility() && el.getBoundingClientRect().width);
      if (shown) started = true;
      else if (started) (window as any).blankFrames++;
      requestAnimationFrame(sample);
    };
    requestAnimationFrame(sample);
  });

  // One delayed request per gate between the HTML spinner and the feed.
  const delayed = new Set<string>();
  for (const [gate, url] of Object.entries({
    translations: /\/locales\/.*\.json/,
    fonts: /Geist-Regular.*\.ttf/,
    session: /\/oauth\/downstream\/client-metadata\.json/,
    streams: LIVE_USERS,
  })) {
    await page.context().route(url, async (route) => {
      delayed.add(gate);
      await new Promise((resolve) => setTimeout(resolve, 1000));
      await route.continue();
    });
  }
  await page.goto("/");
  await expect(page.getByTestId("home-stream-card").first()).toBeVisible();
  await page.context().unrouteAll({ behavior: "ignoreErrors" });

  expect([...delayed].sort()).toEqual([
    "fonts",
    "session",
    "streams",
    "translations",
  ]);
  expect(await page.evaluate(() => (window as any).blankFrames)).toBe(0);
});

test("home: streams stay on screen while a failed refresh retries", async ({
  page,
}) => {
  await page.goto("/");
  const card = page.getByTestId("home-stream-card").first();
  await expect(card).toBeVisible();

  await page
    .context()
    .route(LIVE_USERS, (route) => route.fulfill({ status: 503 }));
  await expect(page.getByText(/error fetching the latest/)).toBeVisible();

  // Hold the next poll so the feed is both failed and loading.
  await page.context().unrouteAll();
  const retrying = Promise.withResolvers<void>();
  await page.context().route(LIVE_USERS, () => retrying.resolve());
  await retrying.promise;
  await expect(page.locator('[role="progressbar"]')).toHaveCount(0);
  expect(await card.isVisible()).toBe(true);
  await page.context().unrouteAll({ behavior: "ignoreErrors" });
});
