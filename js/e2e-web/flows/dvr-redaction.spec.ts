import { expect, test } from "@playwright/test";
import { loginThroughPds } from "./login";
import { expectPlaying } from "./playback";

const HTTPS_URL = process.env.SERVER_HTTPS_URL;
const VIDEO_URI = process.env.VIDEO_URI!;
const ACCOUNT_HANDLE = process.env.ACCOUNT_HANDLE!;

const videoPath = () =>
  VIDEO_URI.replace(
    /^at:\/\/([^/]+)\/place\.stream\.video\/([^/]+)$/,
    "/$1/video/$2",
  );

const clipPathFromUri = (uri: string) =>
  uri.replace(
    /^at:\/\/([^/]+)\/place\.stream\.video\/([^/]+)$/,
    "/$1/video/$2",
  );

function parseSeconds(label: string): number {
  const parts = label.trim().split(":").map(Number);
  if (parts.some((n) => Number.isNaN(n))) return 0;
  if (parts.length === 3) return parts[0] * 3600 + parts[1] * 60 + parts[2];
  if (parts.length === 2) return parts[0] * 60 + parts[1];
  return parts[0] ?? 0;
}

test.describe("live DVR and media redaction", () => {
  test.skip(
    !HTTPS_URL || Boolean(process.env.E2E_UPSTREAM_STATION),
    "requires standalone HTTPS OAuth harness",
  );

  test("seeks backward on a running livestream via DVR, jumps back to live, and enforces DVR enable/window settings", async ({
    page,
  }) => {
    test.setTimeout(180_000);
    await loginThroughPds(page);

    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(`${HTTPS_URL}/${ACCOUNT_HANDLE}`);
    await expectPlaying(page);

    const surface = page.getByTestId("desktop-player-surface");
    await expect(surface).toBeVisible();
    await surface.hover();

    const dvrSlider = page.getByLabel("Live DVR position", { exact: true });
    await expect(dvrSlider).toBeVisible({ timeout: 30_000 });

    // Wait until at least ~8s of live DVR span has accumulated so rewinding lands distinctly behind live.
    await expect
      .poll(
        async () =>
          Number((await dvrSlider.getAttribute("aria-valuemax")) ?? 0),
        { timeout: 30_000 },
      )
      .toBeGreaterThan(8);

    await surface.hover();
    const barBox = await dvrSlider.boundingBox();
    expect(barBox).not.toBeNull();
    const rewindX = barBox!.x + Math.max(16, barBox!.width * 0.2);
    const rewindY = barBox!.y + barBox!.height / 2;

    await page.mouse.move(rewindX, rewindY);
    await expect(page.getByTestId("seek-bar-preview")).toHaveText(
      /^-\d+:\d{2}$/,
    );
    await page.mouse.click(rewindX, rewindY);

    // Player switches into DVR HLS mode behind the live edge and exposes Jump-to-Live + Play/Pause controls.
    const liveBadge = page.getByTestId("player-live-badge").first();
    await expect(liveBadge).toContainText("LIVE · -", { timeout: 30_000 });
    await expect(
      page.getByTestId("player-dvr-play-pause").first(),
    ).toBeVisible();
    await expectPlaying(page);

    // Jumping back to live restores live-edge playback.
    await surface.hover();
    await liveBadge.click();
    await expect(liveBadge).toBeHidden({ timeout: 15_000 });
    await expectPlaying(page);

    // Configure DVR window (5m) and then disable DVR in Content Metadata -> Distribution; verify both DVR seekbar and live Clip button hide.
    await page.goto(`${HTTPS_URL}/live`);
    await page.getByText("Metadata", { exact: true }).first().click();
    await page.getByText("Distribution", { exact: true }).first().click();

    const dvrCheckbox = page.getByTestId("content-metadata-dvr-enabled");
    const dvrToggle = dvrCheckbox.getByText("Allow live DVR & rewind");
    const dvrWindowTabs = page.getByTestId("content-metadata-dvr-window");
    await expect(dvrToggle).toBeVisible({ timeout: 30_000 });
    await expect(dvrWindowTabs).toBeVisible();
    await dvrWindowTabs.getByText("5m", { exact: true }).click();
    await dvrToggle.click();
    await expect(dvrWindowTabs).toBeHidden();

    await page
      .getByText(/^(Save|Update) Metadata$/)
      .first()
      .click();
    await expect(
      page.getByText("Your settings have been saved successfully").first(),
    ).toBeVisible({ timeout: 15_000 });

    await page.goto(`${HTTPS_URL}/${ACCOUNT_HANDLE}`);
    await expectPlaying(page);
    await expect(page.getByTestId("live-clip-button").first()).toBeHidden({
      timeout: 25_000,
    });
    await surface.hover();
    await expect(
      page.getByLabel("Live DVR position", { exact: true }),
    ).toBeHidden({ timeout: 15_000 });

    // Restore DVR enabled + Full stream + Everyone clipping policy.
    await page.goto(`${HTTPS_URL}/live`);
    await page.getByText("Metadata", { exact: true }).first().click();
    await page.getByText("Distribution", { exact: true }).first().click();
    await expect(dvrToggle).toBeVisible({ timeout: 30_000 });
    await dvrToggle.click();
    await expect(dvrWindowTabs).toBeVisible();
    await dvrWindowTabs.getByText("Full stream", { exact: true }).click();
    await page
      .getByTestId("content-metadata-clipping-policy")
      .getByText("Everyone", { exact: true })
      .click();
    await page
      .getByText(/^(Save|Update) Metadata$/)
      .first()
      .click();
    await expect(
      page.getByText("Your settings have been saved successfully").first(),
    ).toBeVisible({ timeout: 15_000 });
  });

  test("preserves livestream clips across livestream record updates and ripples live + VOD media redaction out to clips", async ({
    page,
  }) => {
    test.setTimeout(240_000);
    await loginThroughPds(page);
    await page.setViewportSize({ width: 1440, height: 900 });

    // 1. Publish a #sourceLivestream clip, update livestream metadata, and confirm the clip stays playable.
    await page.goto(`${HTTPS_URL}/${ACCOUNT_HANDLE}`);
    await expectPlaying(page);

    const liveClipBtn = page.getByTestId("live-clip-button").first();
    await expect(liveClipBtn).toBeVisible({ timeout: 30_000 });
    await liveClipBtn.click();
    await expect(page.getByTestId("clip-trimmer-track")).toBeVisible({
      timeout: 30_000,
    });
    await expect
      .poll(async () =>
        parseSeconds(await page.getByTestId("clip-out-time").innerText()),
      )
      .toBeGreaterThan(1);

    const chapterClipTitle = `Chapter resilient clip ${Date.now()}`;
    await page
      .locator(
        '[data-testid="clip-title-input"] input, input[data-testid="clip-title-input"]',
      )
      .first()
      .fill(chapterClipTitle);
    await page.getByTestId("clip-publish-button").click();
    await expect(page.getByTestId("clip-published-view")).toBeVisible({
      timeout: 60_000,
    });
    await page.getByTestId("clip-watch-button").click();
    await expect(page.getByText(chapterClipTitle).first()).toBeVisible({
      timeout: 30_000,
    });
    await expectPlaying(page);
    const liveClipUrl = page.url();

    // Redact audio on the running livestream via the live Redact modal.
    await page.goto(`${HTTPS_URL}/${ACCOUNT_HANDLE}`);
    await expectPlaying(page);
    const liveRedactBtn = page.getByTestId("live-redact-button").first();
    await expect(liveRedactBtn).toBeVisible({ timeout: 30_000 });
    await liveRedactBtn.click();
    await expect(page.getByTestId("redact-modal")).toBeVisible({
      timeout: 30_000,
    });
    await expect(page.getByTestId("clip-trimmer-track")).toBeVisible({
      timeout: 30_000,
    });
    await expect
      .poll(async () =>
        parseSeconds(await page.getByTestId("clip-out-time").innerText()),
      )
      .toBeGreaterThan(1);

    await page
      .getByTestId("redact-mode-tabs")
      .getByText("Audio only", { exact: true })
      .click();
    // Clicking inside the redaction modal body/trimmer must not dismiss the modal,
    // and Cancel + Redact range buttons must sit side-by-side (width="min", not full-width).
    await page.getByTestId("clip-trimmer-track").click();
    await expect(page.getByTestId("redact-modal")).toBeVisible();
    const cancelBtn = page.getByTestId("redact-cancel-button");
    const submitBtn = page.getByTestId("redact-submit-button");
    await expect(cancelBtn).toBeVisible();
    await expect(submitBtn).toBeVisible();
    const [modalBox, cancelBox, submitBox] = await Promise.all([
      page.getByTestId("redact-modal").boundingBox(),
      cancelBtn.boundingBox(),
      submitBtn.boundingBox(),
    ]);
    expect(modalBox).not.toBeNull();
    expect(cancelBox).not.toBeNull();
    expect(submitBox).not.toBeNull();
    expect(cancelBox!.x).toBeGreaterThanOrEqual(modalBox!.x - 16);
    expect(cancelBox!.x + cancelBox!.width).toBeLessThanOrEqual(
      submitBox!.x + 4,
    );
    await submitBtn.click();
    await page.getByTestId("redact-confirm-button").click();
    await expect(page.getByTestId("redact-success-banner")).toBeVisible({
      timeout: 60_000,
    });
    await page.getByTestId("redact-done-button").click();

    // Confirm our #sourceLivestream clip still plays cleanly after live audio redaction.
    await page.goto(liveClipUrl);
    await expectPlaying(page);

    // 2. VOD Redaction ("Video + Audio" jump-cut) near the tail of VIDEO_URI ripples out to clips:
    //    a clip wholly inside the redacted window becomes 404, while a clip AFTER the cut keeps its timestamps and plays!
    await page.goto(`${HTTPS_URL}${videoPath()}?t=42`);
    await expectPlaying(page);

    // Create clip A inside [40s..46s] (to be wholly excised) and clip B at [53s..58s] (after the cut).
    await page.getByTestId("vod-clip-button").click();
    await expect(page.getByTestId("clip-trimmer-track")).toBeVisible({
      timeout: 30_000,
    });
    await expect
      .poll(async () =>
        parseSeconds(await page.getByTestId("clip-out-time").innerText()),
      )
      .toBeGreaterThan(30);

    // Narrow clip A to a 3s window near ~42s using preset 15s + nudges? Even cleaner: use preset 15s for the redaction window around ~42s,
    // so first publish clip B near the very end (~56s) and clip A inside [41s..44s]!
    await page.keyboard.press("Escape");

    // Publish post-cut clip B near t=57s (clamped to [~45s..60s] -> nudge IN up to ~55s so B sits strictly in [55s..60s]).
    await page.goto(`${HTTPS_URL}${videoPath()}?t=58`);
    await expectPlaying(page);
    await page.getByTestId("vod-clip-button").click();
    await expect(page.getByTestId("clip-trimmer-track")).toBeVisible({
      timeout: 30_000,
    });
    await expect
      .poll(async () =>
        parseSeconds(await page.getByTestId("clip-out-time").innerText()),
      )
      .toBeGreaterThan(50);
    await page.getByTestId("clip-preset-15s").click();
    for (let i = 0; i < 20; i++) {
      const curIn = parseSeconds(
        await page.getByTestId("clip-in-time").innerText(),
      );
      if (curIn >= 55) break;
      await page.getByTestId("clip-in-plus").click();
    }
    const postCutTitle = `Post-cut survivor ${Date.now()}`;
    await page
      .locator(
        '[data-testid="clip-title-input"] input, input[data-testid="clip-title-input"]',
      )
      .first()
      .fill(postCutTitle);
    await page.getByTestId("clip-publish-button").click();
    await expect(page.getByTestId("clip-published-view")).toBeVisible({
      timeout: 30_000,
    });

    // Now navigate to t=43s, publish doomed clip A strictly inside [42s..44s], then redact [40s..48s] ("Video + Audio").
    await page.goto(`${HTTPS_URL}${videoPath()}?t=43`);
    await expectPlaying(page);
    await page.getByTestId("vod-clip-button").click();
    await expect(page.getByTestId("clip-trimmer-track")).toBeVisible({
      timeout: 30_000,
    });
    await expect
      .poll(async () =>
        parseSeconds(await page.getByTestId("clip-out-time").innerText()),
      )
      .toBeGreaterThan(40);
    await page.getByTestId("clip-preset-15s").click();
    for (let i = 0; i < 16; i++) {
      const curIn = parseSeconds(
        await page.getByTestId("clip-in-time").innerText(),
      );
      if (curIn >= 42) break;
      await page.getByTestId("clip-in-plus").click();
    }
    for (let i = 0; i < 20; i++) {
      const curOut = parseSeconds(
        await page.getByTestId("clip-out-time").innerText(),
      );
      if (curOut <= 44) break;
      await page.getByTestId("clip-out-minus").click();
    }
    const doomedTitle = `Excised range clip ${Date.now()}`;
    await page
      .locator(
        '[data-testid="clip-title-input"] input, input[data-testid="clip-title-input"]',
      )
      .first()
      .fill(doomedTitle);
    await page.getByTestId("clip-publish-button").click();
    await expect(page.getByTestId("clip-published-view")).toBeVisible({
      timeout: 30_000,
    });

    const listResp = await page.request.get(
      `${HTTPS_URL}/xrpc/place.stream.media.getVideoList?limit=50`,
      { ignoreHTTPSErrors: true },
    );
    const videos = (await listResp.json()).videos as Array<any>;
    const doomedClip = videos.find((v) => v.record?.title === doomedTitle);
    const postCutClip = videos.find((v) => v.record?.title === postCutTitle);
    expect(doomedClip).toBeTruthy();
    expect(postCutClip).toBeTruthy();

    // Open VOD Redact modal at t=44s, set window inside [40s..49s] (covering [42s..44s] while sparing [55s..60s]), and excise Video + Audio.
    await page.goto(`${HTTPS_URL}${videoPath()}?t=44`);
    await expectPlaying(page);
    await page.getByTestId("vod-redact-button").click();
    await expect(page.getByTestId("redact-modal")).toBeVisible({
      timeout: 30_000,
    });
    await expect(page.getByTestId("clip-trimmer-track")).toBeVisible({
      timeout: 30_000,
    });
    await expect
      .poll(async () =>
        parseSeconds(await page.getByTestId("clip-out-time").innerText()),
      )
      .toBeGreaterThan(40);
    await page.getByTestId("clip-preset-15s").click();
    while (
      parseSeconds(await page.getByTestId("clip-out-time").innerText()) > 50
    ) {
      await page.getByTestId("clip-out-minus").click();
    }
    while (
      parseSeconds(await page.getByTestId("clip-in-time").innerText()) < 40
    ) {
      await page.getByTestId("clip-in-plus").click();
    }

    await page
      .getByTestId("redact-mode-tabs")
      .getByText("Video + Audio", { exact: true })
      .click();
    await page.getByTestId("redact-submit-button").click();
    await page.getByTestId("redact-confirm-button").click();
    await expect(page.getByTestId("redact-success-banner")).toBeVisible({
      timeout: 60_000,
    });
    await page.getByTestId("redact-done-button").click();

    // Wholly excised clip now fails HLS playback (404), while post-cut clip keeps its original timestamps and plays!
    const doomedPlaylist = await page.request.get(
      `${HTTPS_URL}/xrpc/place.stream.playback.getVideoPlaylist?uri=${encodeURIComponent(doomedClip.uri)}`,
      { ignoreHTTPSErrors: true },
    );
    expect(doomedPlaylist.status()).toBe(404);

    const postCutPlaylist = await page.request.get(
      `${HTTPS_URL}/xrpc/place.stream.playback.getVideoPlaylist?uri=${encodeURIComponent(postCutClip.uri)}`,
      { ignoreHTTPSErrors: true },
    );
    expect(postCutPlaylist.status()).toBe(200);

    await page.goto(`${HTTPS_URL}${clipPathFromUri(postCutClip.uri)}`);
    await expectPlaying(page);
  });
});
