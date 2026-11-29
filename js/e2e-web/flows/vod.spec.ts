import { expect, test } from "@playwright/test";

// The harness publishes a VOD titled "e2e test video" for the test account
// (pkg/cmd/e2e.go: the harness fixture, playable) and exports its AT URI as
// VIDEO_URI. A video page's tab is titled after the video, both in the page the
// node serves and once the app has loaded, so open tabs and bookmarks tell
// videos apart.
const VIDEO_URI = process.env.VIDEO_URI!;
const VIDEO_TITLE = "e2e test video";
// The HTTPS harness only permits HTTPS OAuth redirects during app initialization.
const APP_URL = process.env.SERVER_HTTPS_URL ?? process.env.SERVER_URL;
const videoPath = () =>
  VIDEO_URI.replace(
    /^at:\/\/([^/]+)\/place\.stream\.video\/([^/]+)$/,
    "/$1/video/$2",
  );

test("vod: the node serves the video page titled after the video", async ({
  request,
}) => {
  // The node indexes the record off the firehose, shortly after the harness
  // writes it.
  await expect
    .poll(async () => (await request.get(videoPath())).text())
    .toContain(`<title>${VIDEO_TITLE}</title>`);
});

test("vod: the app titles the tab after the video", async ({ page }) => {
  await page.goto(`${APP_URL}${videoPath()}`);
  // The node's page already carries the title; wait for the app to load the
  // video (it shows the title) so the check below sees the app's own title.
  await expect(page.getByText(VIDEO_TITLE).first()).toBeVisible();
  await expect(page).toHaveTitle(VIDEO_TITLE);
});

test("vod: the video page plays", async ({ page }) => {
  await page.goto(`${APP_URL}${videoPath()}`);
  const video = page.locator("video").first();
  await expect(video).toBeVisible();
  // Re-resolved on every poll: the app adopts the page's own <video> into its
  // player once it has loaded.
  await expect
    .poll(
      () => video.evaluate((element: HTMLVideoElement) => element.currentTime),
      { timeout: 60_000 },
    )
    .toBeGreaterThan(2);
  await expect(page.locator("#sp-vod-boot")).toHaveCount(0);
  await expect(video).toHaveAttribute("src", /^blob:/);
  await expect(page.getByTestId("viewer-loading")).toHaveCount(0);
});

test("vod: playback recovers after the HLS chunk fails", async ({ page }) => {
  // Fail the fresh engine's manifest so the lazy-chunk retry covers HLSPlayer.
  await page.route(
    "**/xrpc/place.stream.playback.getVideoManifest?**",
    (route) => route.fulfill({ status: 503, body: "Engine unavailable" }),
  );
  // Chromium may advertise native HLS. Exercise browsers that need hls.js,
  // while still decoding and playing the real harness media.
  await page.addInitScript(() => {
    const canPlayType = HTMLMediaElement.prototype.canPlayType;
    HTMLMediaElement.prototype.canPlayType = function (type: string) {
      return type === "application/vnd.apple.mpegurl"
        ? ""
        : canPlayType.call(this, type);
    };
  });

  let attempts = 0;
  await page.context().route(/\/hls-[^/]+\.js$/, async (route) => {
    attempts++;
    if (attempts === 1) {
      await route.fulfill({ status: 503, body: "Temporarily unavailable" });
    } else {
      await route.continue();
    }
  });

  const startSeconds = 5;
  await page.goto(`${APP_URL}${videoPath()}?t=${startSeconds}`);
  const video = page.locator("video").first();
  await expect(video).toBeVisible({ timeout: 30_000 });
  await expect.poll(() => attempts, { timeout: 30_000 }).toBeGreaterThan(1);
  await expect
    .poll(
      () =>
        video.evaluate(
          (element: HTMLVideoElement, startSeconds: number) => ({
            paused: element.paused,
            progressed: element.currentTime > startSeconds + 1,
          }),
          startSeconds,
        ),
      { timeout: 60_000 },
    )
    .toEqual({ paused: false, progressed: true });
});

test("vod: hovering the seek bar previews the storyboard frame", async ({
  page,
  request,
}) => {
  test.setTimeout(180_000);
  // The harness imports its VOD outside the upload queue, so the first
  // request is what schedules the storyboard.
  const storyboard = `/xrpc/place.stream.playback.getVideoStoryboard?uri=${encodeURIComponent(VIDEO_URI)}`;
  await expect
    .poll(async () => (await request.get(storyboard)).status(), {
      timeout: 120_000,
    })
    .toBe(200);
  const { sheets } = await (await request.get(storyboard)).json();
  const sheet = await request.get(sheets[0]);
  expect(sheet.headers()["content-type"]).toBe("image/jpeg");

  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto(`${APP_URL}${videoPath()}`);
  const surface = page.getByTestId("desktop-player-surface");
  await expect(surface).toBeVisible();
  await surface.hover();
  const bar = page.getByRole("slider", { name: "Playback position" });
  await expect(bar).toBeVisible();
  const box = await bar.boundingBox();
  if (!box) throw new Error("seek bar has no bounds");
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  const thumb = page.getByTestId("seek-bar-preview-thumb");
  await expect(thumb).toBeVisible();
  // The frame's sheet has loaded into the card.
  await expect
    .poll(() =>
      thumb
        .locator("img")
        .evaluate((img: HTMLImageElement) =>
          img.complete && img.src.includes("getVideoStoryboardSheet")
            ? img.naturalWidth
            : 0,
        ),
    )
    .toBeGreaterThan(0);
});

test("vod: the page's own video shows a frame without the app bundle", async ({
  page,
}) => {
  // Block the app bootstrap, not the standalone engine the inline boot imports.
  await page.route(/\/bootstrap-[^/]+\.js$/, (route) => route.abort());
  await page.goto(videoPath(), { waitUntil: "domcontentloaded" });
  await expect
    .poll(
      () =>
        page.evaluate(() => {
          const video =
            document.querySelector<HTMLVideoElement>("#sp-vod-boot video");
          return !!video && video.readyState >= 2 && video.videoWidth > 0;
        }),
      { timeout: 30_000 },
    )
    .toBe(true);
});

test("vod: the video doesn't move when the app takes over", async ({
  page,
}) => {
  test.setTimeout(180_000);
  for (const viewport of [
    { width: 1440, height: 900 },
    { width: 900, height: 1100 },
    { width: 390, height: 844 },
  ]) {
    await page.setViewportSize(viewport);
    const bootstrap = /\/bootstrap-[^/]+\.js$/;
    await page.route(bootstrap, (route) => route.abort());
    await page.goto(`${APP_URL}${videoPath()}`, {
      waitUntil: "domcontentloaded",
    });
    const bootVideo = page.locator("#sp-vod-boot video");
    await expect
      .poll(() =>
        bootVideo.evaluate((video: HTMLVideoElement) => video.readyState),
      )
      .toBeGreaterThanOrEqual(2);
    const bootBox = await bootVideo.boundingBox();
    expect(bootBox).not.toBeNull();

    await page.unroute(bootstrap);
    await page.goto(`${APP_URL}${videoPath()}`);
    await expect(page.locator("#sp-vod-boot")).toHaveCount(0, {
      timeout: 60_000,
    });
    const video = page.locator("video").first();
    await expect(video).toBeVisible();
    await expect
      .poll(async () => {
        const appBox = await video.boundingBox();
        if (!appBox) return Infinity;
        return Math.max(
          ...(["x", "y", "width", "height"] as const).map((key) =>
            Math.abs(appBox[key] - bootBox![key]),
          ),
        );
      })
      .toBeLessThanOrEqual(1);
  }
});
