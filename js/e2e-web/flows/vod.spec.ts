import { expect, test } from "@playwright/test";
import { setTimeout } from "node:timers/promises";

// The harness publishes a VOD titled "e2e test video" for the test account
// (pkg/cmd/e2e.go: the harness fixture, playable) and exports its AT URI as
// VIDEO_URI. A video page's tab is titled after the video, both in the page the
// node serves and once the app has loaded, so open tabs and bookmarks tell
// videos apart.
const VIDEO_URI = process.env.VIDEO_URI!;
const VIDEO_TITLE = "e2e test video";
const STREAMPLACE_PINK = "rgb(233, 85, 194)";
const SEEK_EDGE_SNAP = 8;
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

test("vod: playhead tracks the media clock from zero through pause", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto(`${APP_URL}${videoPath()}`);
  const video = page.locator("video").first();
  const pause = page.getByRole("button", { name: "Pause", exact: true });
  const play = page.getByRole("button", { name: "Play", exact: true });
  await pause.click();
  await expect(play).toBeVisible();
  await page.getByRole("slider", { name: "Playback position" }).press("Home");
  await expect(video).toHaveJSProperty("currentTime", 0);
  await expect(video).toHaveJSProperty("seeking", false);

  const stopSampling = await video.evaluateHandle((el: HTMLVideoElement) => {
    // Keep real playback running but withhold the coarse position events.
    const listeners = new AbortController();
    window.addEventListener(
      "timeupdate",
      (event) => {
        if (event.target === el) event.stopImmediatePropagation();
      },
      { capture: true, signal: listeners.signal },
    );
    const track = document.querySelector('[data-testid="seek-bar-track"]')!;
    const thumb = track.querySelector('[data-testid="seek-bar-thumb"]')!;
    const fill = track.querySelector('[data-testid="seek-bar-progress"]')!;
    const samples: {
      clock: number;
      thumb: number;
      fill: number;
      paused: boolean;
    }[] = [];
    let frame: number;
    const sample = () => {
      const bar = track.getBoundingClientRect();
      const bubble = thumb.getBoundingClientRect();
      samples.push({
        clock: el.currentTime,
        thumb:
          ((bubble.left + bubble.width / 2 - bar.left) / bar.width) *
          el.duration,
        fill: (fill.getBoundingClientRect().width / bar.width) * el.duration,
        paused: el.paused,
      });
      frame = requestAnimationFrame(sample);
    };
    sample();
    return async () => {
      for (let i = 0; i < 3; i++) {
        const { promise, resolve } = Promise.withResolvers<number>();
        requestAnimationFrame(resolve);
        await promise;
      }
      cancelAnimationFrame(frame);
      listeners.abort();
      return samples;
    };
  });

  await play.click();
  await expect
    .poll(() => video.evaluate((el: HTMLVideoElement) => el.currentTime))
    .toBeGreaterThan(0.65);
  await pause.click();
  await expect(play).toBeVisible();
  const samples = await stopSampling.evaluate((stop) => stop());
  await stopSampling.dispose();

  const running = samples.filter(({ clock, paused }) => clock > 0 && !paused);
  expect(running.length).toBeGreaterThan(4);
  expect(
    running.some(
      ({ clock, thumb, fill }) => clock < 0.25 && thumb > 0 && fill > 0,
    ),
  ).toBe(true);
  // The geometry can reflect either this frame or the previous one.
  for (let i = 1; i < running.length; i++) {
    const { clock, thumb, fill } = running[i];
    expect(Math.min(thumb, fill)).toBeGreaterThan(running[i - 1].clock - 0.05);
    expect(Math.max(thumb, fill)).toBeLessThan(clock + 0.05);
  }
  const lastPlaying = running.at(-1)!;
  const settled = samples.at(-1)!;
  expect(settled.paused).toBe(true);
  expect(settled.fill).toBeCloseTo(settled.clock, 1);
  expect(settled.thumb).toBeCloseTo(settled.clock, 1);
  expect(settled.thumb - lastPlaying.thumb).toBeLessThan(
    settled.clock - lastPlaying.clock + 0.06,
  );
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

  // The hidden-controls click is not part of the next double-click.
  await setTimeout(350);
  await page.mouse.dblclick(x, y);
  await expect(fullscreen.getByTestId("desktop-player-surface")).toBeVisible();
  await expect.poll(paused).toBe(true);
  await fullscreen.getByLabel("Exit fullscreen").click();
  await expect(fullscreen).toHaveCount(0);

  await play.click();
  await expect.poll(paused).toBe(false);
  await page.mouse.dblclick(x, y);
  await expect(fullscreen.getByTestId("desktop-player-surface")).toBeVisible();
  await expect.poll(paused).toBe(false);
});

for (const mobile of [false, true]) {
  test(`vod: ${mobile ? "mobile web" : "desktop"} seek shows loading without changing playback`, async ({
    page,
  }) => {
    if (!mobile) {
      const response = await page.request.get(
        "/xrpc/place.stream.branding.getBranding",
      );
      expect(response.ok()).toBe(true);
      const { assets } = (await response.json()) as {
        assets: { key: string; data?: string }[];
      };
      expect(
        assets.filter(
          ({ key, data }) =>
            (key === "primaryColor" || key === "accentColor") && data,
        ),
      ).toEqual([]);
    }
    await page.setViewportSize(
      mobile ? { width: 390, height: 844 } : { width: 1440, height: 900 },
    );
    // Keep the real media on HTTP so we can hold its range requests mid-seek.
    await page.addInitScript(() => {
      Object.defineProperty(window, "WebTransport", { value: undefined });
    });
    let holdRanges: Promise<void> | undefined;
    await page.route(
      "**/xrpc/place.stream.playback.getVideoBlob?**",
      async (route) => {
        await holdRanges;
        await route.continue();
      },
    );
    await page.goto(`${APP_URL}${videoPath()}`);
    const video = page.locator("video").first();
    const seekBar = page.getByLabel("Playback position", { exact: true });
    const loading = page.getByTestId("viewer-loading");
    const indicator = page.getByTestId("play-pause-indicator");
    const play = page.getByRole("button", { name: "Play", exact: true });
    const pause = page.getByRole("button", { name: "Pause", exact: true });
    await expect
      .poll(() =>
        video.evaluate(
          (el: HTMLVideoElement) => !el.paused && el.currentTime > 0,
        ),
      )
      .toBe(true);
    await expect(loading).toHaveCount(0);
    await expect(page.getByTestId("seek-bar-progress")).toHaveCSS(
      "background-color",
      STREAMPLACE_PINK,
    );

    for (const paused of [false, true]) {
      await test.step(`seek while ${paused ? "paused" : "playing"}`, async () => {
        const fraction = paused ? 0.75 : 0.4;
        if (paused) await pause.click();
        await expect(paused ? play : pause).toBeVisible();
        if (!mobile) await expect(indicator).toHaveCSS("opacity", "0");
        const { target, bufferedEnd } = await video.evaluate(
          (el: HTMLVideoElement, fraction) => ({
            target: el.duration * fraction,
            bufferedEnd: el.buffered.end(el.buffered.length - 1),
          }),
          fraction,
        );
        expect(target).toBeGreaterThan(bufferedEnd);
        const box = await seekBar.boundingBox();
        if (!box) throw new Error("Playback position has no bounds");
        // Sample rendered opacity, so even a brief overlay flash fails.
        const sampleCue = mobile
          ? undefined
          : await indicator.evaluateHandle((el) => {
              let peak = 0;
              let frame: number;
              const sample = () => {
                peak = Math.max(peak, Number(getComputedStyle(el).opacity));
                frame = requestAnimationFrame(sample);
              };
              sample();
              return () => {
                cancelAnimationFrame(frame);
                return peak;
              };
            });
        const ranges = Promise.withResolvers<void>();
        holdRanges = ranges.promise;
        try {
          const x =
            SEEK_EDGE_SNAP + (box.width - 2 * SEEK_EDGE_SNAP) * fraction;
          const position = { x, y: box.height / 2 };
          // Hovering ahead of the playhead used to steal pointer capture.
          await seekBar.hover({ position });
          await expect(page.getByTestId("seek-bar-preview")).toBeVisible();
          await seekBar.click({ position });
          await expect
            .poll(() =>
              loading.evaluateAll((elements) =>
                elements.some(
                  (el) => Number(getComputedStyle(el).opacity) > 0.9,
                ),
              ),
            )
            .toBe(true);
          await expect(
            loading.getByRole("progressbar").first().locator("circle").last(),
          ).toHaveCSS("stroke", STREAMPLACE_PINK);
          if (paused) await expect(play).toBeVisible();
        } finally {
          holdRanges = undefined;
          ranges.resolve();
        }
        await expect(loading).toHaveCount(0);
        await expect
          .poll(() =>
            video.evaluate(
              (el: HTMLVideoElement, target) => ({
                landed: !el.seeking && Math.abs(el.currentTime - target) < 5,
                paused: el.paused,
              }),
              target,
            ),
          )
          .toEqual({ landed: true, paused });
        await expect(paused ? play : pause).toBeVisible();
        if (sampleCue) {
          expect(await sampleCue.evaluate((stop) => stop())).toBe(0);
          await sampleCue.dispose();
        }
      });
    }
  });
}

for (const storyboard of [true, false]) {
  test(`vod: timeline preview ${storyboard ? "with storyboard" : "without storyboard"}`, async ({
    page,
  }) => {
    const manifest = "/xrpc/place.stream.playback.getVideoStoryboard";
    const sheet = "/vod-storyboard/test-sheet.svg";
    const frameWidth = 160;
    const durationGate = Promise.withResolvers<number>();
    await page.route(`**${manifest}?**`, async (route) => {
      if (!storyboard) {
        await route.fulfill({ status: 404 });
        return;
      }
      await route.fulfill({
        json: {
          interval: Math.ceil((await durationGate.promise) / 3),
          offsetMs: 0,
          width: frameWidth,
          height: 90,
          cols: 3,
          rows: 1,
          count: 3,
          sheets: [sheet],
        },
      });
    });
    await page.route(`**${sheet}`, (route) =>
      route.fulfill({
        contentType: "image/svg+xml",
        body: '<svg xmlns="http://www.w3.org/2000/svg" width="480" height="90"><path fill="red" d="M0 0h160v90H0z"/><path fill="blue" d="M160 0h160v90H160z"/><path fill="green" d="M320 0h160v90H320z"/></svg>',
      }),
    );
    await page.setViewportSize({ width: 1440, height: 900 });
    const fixtureResponse = page.waitForResponse(
      (response) =>
        new URL(response.url()).pathname === (storyboard ? sheet : manifest) &&
        response.status() === (storyboard ? 200 : 404),
    );
    await page.goto(`${APP_URL}${videoPath()}`);
    await page.getByRole("button", { name: "Pause", exact: true }).click();
    const video = page.locator("video").first();
    await expect(video).toHaveJSProperty("paused", true);
    const seekBar = page.getByLabel("Playback position", { exact: true });
    const duration = Number(await seekBar.getAttribute("aria-valuemax"));
    expect(duration).toBeGreaterThan(0);
    durationGate.resolve(duration);
    await fixtureResponse;
    const bar = await seekBar.boundingBox();
    if (!bar) throw new Error("Playback position has no bounds");
    const preview = page.getByTestId("seek-bar-preview");
    const thumb = page.getByTestId("seek-bar-preview-thumb");
    const centerY = bar.y + bar.height / 2;
    const activeWidth = bar.width - 2 * SEEK_EDGE_SNAP;
    const tolerance = 1 + (2 * duration) / activeWidth;
    const move = (fraction: number, dy = 0) =>
      page.mouse.move(
        bar.x + SEEK_EDGE_SNAP + activeWidth * fraction,
        centerY + dy,
        { steps: 5 },
      );
    const expectTime = async (fraction: number) => {
      await expect
        .poll(async () => {
          const timestamp = (await preview.innerText())
            .split(":")
            .reduce((seconds, part) => seconds * 60 + Number(part), 0);
          return Math.abs(timestamp - duration * fraction);
        })
        .toBeLessThanOrEqual(tolerance);
    };
    await move(0.5, 10); // Below the painted track, inside the larger hit target.
    if (!storyboard) {
      await expectTime(0.5);
      await expect(thumb).toHaveCount(0);
      return;
    }

    for (const [fraction, col] of [
      [0.5, 1],
      [0.002, 0],
      [0.998, 2],
    ]) {
      if (col !== 1) await move(fraction);
      await expectTime(fraction);
      await expect
        .poll(() =>
          thumb.evaluate((el) => {
            const frame = el.getBoundingClientRect();
            const sprite = el.firstElementChild!.getBoundingClientRect();
            return Math.round(sprite.x - frame.x - el.clientLeft);
          }),
        )
        .toBe(0 - col * frameWidth);
      const card = await preview.boundingBox();
      if (!card) throw new Error("Storyboard preview has no bounds");
      const expectedAnchor =
        bar.x + (bar.width * col) / 2 + SEEK_EDGE_SNAP * (1 - col);
      const actualAnchor = card.x + (card.width * col) / 2;
      expect(Math.abs(actualAnchor - expectedAnchor)).toBeLessThan(2);
      expect(card.y + card.height).toBeLessThan(centerY);
    }
    // The preview follows a drag, but video only seeks when released.
    const before = await video.evaluate(
      (el: HTMLVideoElement) => el.currentTime,
    );
    await move(0.2);
    await page.mouse.down();
    await move(0.5);
    await expect(page.getByTestId("seek-bar-track")).toHaveCSS(
      "height",
      "16px",
    );
    await expectTime(0.5);
    await move(0.9);
    await expectTime(0.9);
    expect(await video.evaluate((el: HTMLVideoElement) => el.currentTime)).toBe(
      before,
    );
    await page.mouse.up();
    await expect
      .poll(() =>
        video.evaluate(
          (el: HTMLVideoElement, target) => Math.abs(el.currentTime - target),
          duration * 0.9,
        ),
      )
      .toBeLessThanOrEqual(tolerance);
    // Mouseup may leave an active hover; leaving the bar dismisses it.
    await page.mouse.move(bar.x + bar.width / 2, bar.y - 20);
    await expect(preview).toHaveCount(0);
  });
}

for (const mobile of [false, true]) {
  test(`vod: ${mobile ? "mobile web" : "desktop"} timeline expands across the player and snaps to the ends`, async ({
    page,
  }) => {
    await page.setViewportSize(
      mobile ? { width: 390, height: 844 } : { width: 1440, height: 900 },
    );
    await page.goto(`${APP_URL}${videoPath()}`);
    const video = page.locator("video").first();
    const play = page.getByRole("button", { name: "Play", exact: true });
    const track = page.getByTestId("seek-bar-track");
    const preview = page.getByTestId("seek-bar-preview");
    await expect
      .poll(() => video.evaluate((el: HTMLVideoElement) => el.currentTime))
      .toBeGreaterThan(0);
    await page.getByRole("button", { name: "Pause", exact: true }).click();
    await expect(play).toBeVisible();
    await expect(track).toHaveCSS("height", "4px");
    const frame = await video.boundingBox();
    const bar = await track.boundingBox();
    if (!frame || !bar) throw new Error("Player or timeline has no bounds");
    expect(Math.abs(bar.width - frame.width)).toBeLessThan(1);
    expect(Math.abs(bar.x - frame.x)).toBeLessThan(1);
    const expectThumbAt = async (fraction: number) => {
      await expect
        .poll(() =>
          track.evaluate((el, fraction) => {
            const bar = el.getBoundingClientRect();
            const thumb = el
              .querySelector('[data-testid="seek-bar-thumb"]')!
              .getBoundingClientRect();
            return Math.abs(
              thumb.left + thumb.width / 2 - (bar.left + bar.width * fraction),
            );
          }, fraction),
        )
        .toBeLessThan(0.5);
    };

    const y = bar.y + bar.height / 2;
    await page.mouse.move(bar.x + 4, y);
    await expect(track).toHaveCSS("height", "16px");
    await expect(preview).toHaveText("0:00");
    const card = await preview.boundingBox();
    if (!card) throw new Error("Timeline preview has no bounds");
    expect(card.x).toBeGreaterThanOrEqual(frame.x);
    expect(card.x + card.width).toBeLessThanOrEqual(frame.x + frame.width);
    await page.mouse.move(bar.x + bar.width / 2, y);
    await page.mouse.down();
    await page.mouse.move(bar.x + bar.width - 2, y, { steps: 5 });
    await expectThumbAt(1);
    await page.mouse.move(bar.x + 4, y, { steps: 5 });
    await expectThumbAt(0);
    await page.mouse.up();
    await expect(video).toHaveJSProperty("currentTime", 0);

    await page.mouse.move(
      frame.x + frame.width / 3,
      frame.y + frame.height / 2,
    );
    await expect(track).toHaveCSS("height", "4px");
    await expect(preview).toHaveCount(0);

    // Seeking to the end must retain the duration with the final segment absent.
    await play.click();
    await expect(video).toHaveJSProperty("paused", false);
    const { duration, bufferedEnd } = await video.evaluate(
      (el: HTMLVideoElement) => ({
        duration: el.duration,
        bufferedEnd: el.buffered.end(el.buffered.length - 1),
      }),
    );
    expect(bufferedEnd).toBeLessThan(duration - 1);
    await page.mouse.click(bar.x + bar.width - 2, y);
    await expect
      .poll(() =>
        video.evaluate(
          (el: HTMLVideoElement, end) => ({
            ended: el.ended,
            durationPreserved: Math.abs(el.duration - end) < 0.001,
            landed: Math.abs(el.currentTime - end) < 0.1,
          }),
          duration,
        ),
      )
      .toEqual({ ended: true, durationPreserved: true, landed: true });
    await expectThumbAt(1);
  });
}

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
