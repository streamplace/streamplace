import { expect, test } from "@playwright/test";
import { setTimeout } from "node:timers/promises";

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
}) => {
  test.setTimeout(180_000);
  // The harness imports its VOD outside the upload queue, so the page's own
  // request schedules the storyboard, and the page asks again until it's done.
  const storyboard = page.waitForResponse(
    (res) =>
      res.url().includes("/xrpc/place.stream.playback.getVideoStoryboard?") &&
      res.status() === 200,
    { timeout: 120_000 },
  );
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto(`${APP_URL}${videoPath()}`);
  await storyboard;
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

// Desktop mouse gestures only; native touch taps toggle the controls instead.
test("vod: desktop click and fullscreen gestures", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto(`${APP_URL}${videoPath()}`);
  const surface = page.getByTestId("desktop-player-surface");
  const controls = page.getByTestId("desktop-player-controls");
  const video = page.locator("video").first();
  const fullscreen = page.locator(":fullscreen");
  const paused = () => video.evaluate((el: HTMLVideoElement) => el.paused);
  await expect(surface).toBeVisible();
  await expect
    .poll(() => video.evaluate((el: HTMLVideoElement) => el.currentTime))
    .toBeGreaterThan(0);
  await expect.poll(paused).toBe(false);

  const box = await surface.boundingBox();
  if (!box) throw new Error("Desktop player surface has no bounds");
  // Stay clear of the center unmute prompt and the control bars.
  const x = box.x + box.width / 4;
  const y = box.y + box.height / 2;
  const clickWithoutMoving = async () => {
    await page.mouse.down();
    await page.mouse.up();
  };
  await page.mouse.move(x, y);
  await clickWithoutMoving();
  // 350ms is outside the new 250ms double-click window but inside the old 500ms.
  const resumeDelay = setTimeout(350);
  await expect.poll(paused, { timeout: 250, intervals: [15] }).toBe(true);
  await expect(fullscreen).toHaveCount(0);
  await resumeDelay;
  await clickWithoutMoving();
  await expect.poll(paused, { timeout: 250, intervals: [15] }).toBe(false);
  await expect(fullscreen).toHaveCount(0);

  // Leave the pointer in place so the click, not a hover, reveals the controls.
  await expect(controls).toHaveAttribute("aria-hidden", "true");
  await expect(fullscreen).toHaveCount(0);
  await expect.poll(paused).toBe(false);
  await clickWithoutMoving();
  await expect.poll(paused, { timeout: 250, intervals: [15] }).toBe(true);
  const play = controls.getByRole("button", { name: "Play", exact: true });
  await expect(play).toBeVisible();

  await play.click();
  await expect.poll(paused).toBe(false);
  await page.mouse.dblclick(x, y);
  await expect(fullscreen.getByTestId("desktop-player-surface")).toBeVisible();
  await expect.poll(paused).toBe(false);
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
