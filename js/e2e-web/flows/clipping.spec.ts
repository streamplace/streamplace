import { expect, test, type Page } from "@playwright/test";
import { readFile } from "node:fs/promises";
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

function parseSeconds(label: string): number {
  const parts = label.trim().split(":").map(Number);
  if (parts.some((n) => Number.isNaN(n))) return 0;
  if (parts.length === 3) return parts[0] * 3600 + parts[1] * 60 + parts[2];
  if (parts.length === 2) return parts[0] * 60 + parts[1];
  return parts[0] ?? 0;
}

async function dragHandleHorizontally(
  page: Page,
  testId: string,
  deltaPx: number,
) {
  const handle = page.getByTestId(testId);
  await expect(handle).toBeVisible();
  const box = await handle.boundingBox();
  expect(box).not.toBeNull();
  const startX = box!.x + box!.width / 2;
  const startY = box!.y + box!.height / 2;
  await page.mouse.move(startX, startY);
  await page.mouse.down();
  await page.mouse.move(startX + deltaPx, startY, { steps: 8 });
  await page.mouse.up();
}

test.describe("clipping", () => {
  test.skip(
    !HTTPS_URL || Boolean(process.env.E2E_UPSTREAM_STATION),
    "requires standalone HTTPS OAuth harness",
  );

  test("signed-out viewer clicking Clip is prompted to log in", async ({
    page,
  }) => {
    await page.goto(`${HTTPS_URL}${videoPath()}`);
    const clipBtn = page.getByTestId("vod-clip-button");
    await expect(clipBtn).toBeVisible({ timeout: 30_000 });
    await clipBtn.click();

    await expect(page.getByTestId("clip-login-prompt")).toBeVisible();
    await page.getByTestId("clip-login-button").click();
    await expect(page).toHaveURL(/\/login/);
  });

  test("clips a VOD with dragged in/out points, exports MP4, publishes, and re-clips the resulting clip", async ({
    page,
  }) => {
    test.setTimeout(180_000);
    await loginThroughPds(page);

    await page.goto(`${HTTPS_URL}${videoPath()}?t=40`);
    await expectPlaying(page);

    await page.getByTestId("vod-clip-button").click();
    await expect(page.getByTestId("clip-editor")).toBeVisible({
      timeout: 30_000,
    });
    await expect(page.getByTestId("clip-trimmer-track")).toBeVisible({
      timeout: 30_000,
    });

    // Wait for preview metadata so duration and initial bounds are ready.
    await expect
      .poll(async () => {
        const text = await page.getByTestId("clip-out-time").innerText();
        return parseSeconds(text);
      })
      .toBeGreaterThan(20);

    const initialIn = parseSeconds(
      await page.getByTestId("clip-in-time").innerText(),
    );
    const initialOut = parseSeconds(
      await page.getByTestId("clip-out-time").innerText(),
    );

    // Drag IN handle right and OUT handle left, then fine-tune IN with keyboard ArrowRight.
    await dragHandleHorizontally(page, "clip-handle-in", 32);
    await dragHandleHorizontally(page, "clip-handle-out", -32);

    const draggedIn = parseSeconds(
      await page.getByTestId("clip-in-time").innerText(),
    );
    const draggedOut = parseSeconds(
      await page.getByTestId("clip-out-time").innerText(),
    );
    expect(draggedIn).toBeGreaterThan(initialIn);
    expect(draggedOut).toBeLessThan(initialOut);
    expect(draggedOut).toBeGreaterThan(draggedIn);

    const inSlider = page.getByTestId("clip-handle-in");
    await inSlider.focus();
    await page.keyboard.press("ArrowRight");
    const nudgedIn = parseSeconds(
      await page.getByTestId("clip-in-time").innerText(),
    );
    expect(nudgedIn).toBeGreaterThan(draggedIn);

    // Export standalone MP4 and verify faststart ftyp box.
    const titleInput = page
      .locator(
        '[data-testid="clip-title-input"] input, input[data-testid="clip-title-input"]',
      )
      .first();
    const vodClipTitle = `Vod highlight ${Date.now()}`;
    await titleInput.fill(vodClipTitle);

    const downloadPromise = page.waitForEvent("download", { timeout: 60_000 });
    await page.getByTestId("clip-download-button").click();
    const download = await downloadPromise;
    expect(download.suggestedFilename()).toMatch(/\.mp4$/);
    const downloadedPath = await download.path();
    expect(downloadedPath).toBeTruthy();
    const mp4Bytes = await readFile(downloadedPath!);
    expect(mp4Bytes.subarray(4, 8).toString("utf8")).toBe("ftyp");

    // Publish the VOD clip and watch it.
    await page.getByTestId("clip-publish-button").click();
    await expect(page.getByTestId("clip-published-view")).toBeVisible({
      timeout: 30_000,
    });
    await page.getByTestId("clip-watch-button").click();

    await expect(page.getByText(vodClipTitle).first()).toBeVisible({
      timeout: 30_000,
    });
    await expect(page.getByTestId("clip-source-link")).toBeVisible();
    await expectPlaying(page);

    // Now re-clip this newly created clip ("other clips")!
    await page.getByTestId("vod-clip-button").click();
    await expect(page.getByTestId("clip-editor")).toBeVisible({
      timeout: 30_000,
    });
    await expect(page.getByTestId("clip-source-badge")).toContainText("Clip");
    await expect(page.getByTestId("clip-trimmer-track")).toBeVisible({
      timeout: 30_000,
    });

    await page.getByTestId("clip-in-plus").click();
    const subClipTitle = `Nested subclip ${Date.now()}`;
    const subTitleInput = page
      .locator(
        '[data-testid="clip-title-input"] input, input[data-testid="clip-title-input"]',
      )
      .first();
    await subTitleInput.fill(subClipTitle);

    await page.getByTestId("clip-publish-button").click();
    await expect(page.getByTestId("clip-published-view")).toBeVisible({
      timeout: 30_000,
    });
    await page.getByTestId("clip-watch-button").click();

    await expect(page.getByText(subClipTitle).first()).toBeVisible({
      timeout: 30_000,
    });
    await expect(page.getByTestId("clip-source-link")).toBeVisible();
    await expectPlaying(page);
  });

  test("clips an active livestream, exports MP4, and publishes a playable clip", async ({
    page,
  }) => {
    test.setTimeout(180_000);
    await loginThroughPds(page);

    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(`${HTTPS_URL}/${ACCOUNT_HANDLE}`);
    await expectPlaying(page);

    const liveClipBtn = page.getByTestId("live-clip-button").first();
    await expect(liveClipBtn).toBeVisible({ timeout: 30_000 });
    await liveClipBtn.click();

    await expect(page.getByTestId("clip-editor")).toBeVisible({
      timeout: 30_000,
    });
    await expect(page.getByTestId("clip-source-badge")).toContainText("Live");
    await expect(page.getByTestId("clip-trimmer-track")).toBeVisible({
      timeout: 30_000,
    });

    await expect
      .poll(async () => {
        const text = await page.getByTestId("clip-out-time").innerText();
        return parseSeconds(text);
      })
      .toBeGreaterThan(1);

    const liveClipTitle = `Live moment ${Date.now()}`;
    const titleInput = page
      .locator(
        '[data-testid="clip-title-input"] input, input[data-testid="clip-title-input"]',
      )
      .first();
    await titleInput.fill(liveClipTitle);

    const downloadPromise = page.waitForEvent("download", { timeout: 60_000 });
    await page.getByTestId("clip-download-button").click();
    const download = await downloadPromise;
    const downloadedPath = await download.path();
    expect(downloadedPath).toBeTruthy();
    const mp4Bytes = await readFile(downloadedPath!);
    expect(mp4Bytes.subarray(4, 8).toString("utf8")).toBe("ftyp");

    await page.getByTestId("clip-publish-button").click();
    await expect(page.getByTestId("clip-published-view")).toBeVisible({
      timeout: 60_000,
    });
    await page.getByTestId("clip-watch-button").click();

    await expect(page.getByText(liveClipTitle).first()).toBeVisible({
      timeout: 30_000,
    });
    await expectPlaying(page);
  });
});
