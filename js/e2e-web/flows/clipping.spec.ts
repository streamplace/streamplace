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

    // Dragging between the handles moves the whole selection.
    await dragHandleHorizontally(page, "clip-range", 40);
    const movedIn = parseSeconds(
      await page.getByTestId("clip-in-time").innerText(),
    );
    const movedOut = parseSeconds(
      await page.getByTestId("clip-out-time").innerText(),
    );
    expect(movedIn).toBeGreaterThan(draggedIn);
    expect(movedOut - movedIn).toBeCloseTo(draggedOut - draggedIn, 1);

    const inSlider = page.getByTestId("clip-handle-in");
    await inSlider.focus();
    await page.keyboard.press("ArrowRight");
    const nudgedIn = parseSeconds(
      await page.getByTestId("clip-in-time").innerText(),
    );
    expect(nudgedIn).toBeGreaterThan(movedIn);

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
    request,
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
    // DVR is off, so the clip gets tracks of its own, in the streamer's repo.
    const listed = await request.get(
      `${process.env.PDS_HTTP_URL}/xrpc/com.atproto.repo.listRecords`,
      {
        params: {
          repo: process.env.ACCOUNT_DID!,
          collection: "place.stream.video",
          limit: 100,
        },
      },
    );
    const { records } = await listed.json();
    const clip = records.find(
      (r: { value: { title: string } }) => r.value.title === liveClipTitle,
    );
    expect(clip.value.isClip).toBe(true);
    expect(clip.value.source.$type).toBe(
      "place.stream.media.defs#sourceTracks",
    );
    expect(clip.value.source.tracks.length).toBeGreaterThan(1);
    for (const { uri } of clip.value.source.tracks) {
      expect(uri).toContain(`${process.env.ACCOUNT_DID}/ing.dasl.muxl.track/`);
    }

    await page.getByTestId("clip-watch-button").click();

    await expect(page.getByText(liveClipTitle).first()).toBeVisible({
      timeout: 30_000,
    });
    await expectPlaying(page);
  });

  test("enforces clipping policy (off and mods-only) and gates deleted clips from listings and HLS playback", async ({
    page,
    browser,
  }) => {
    test.setTimeout(180_000);
    await loginThroughPds(page);

    // 1. Toggle VOD clipping policy Off -> Mods only -> Everyone and verify viewer enforcement.
    await page.goto(`${HTTPS_URL}${videoPath()}`);
    await expect(page.getByTestId("vod-clip-button")).toBeVisible({
      timeout: 30_000,
    });
    await expect(page.getByTestId("vod-clip-policy-button")).toBeVisible();

    await page.getByTestId("vod-clip-policy-button").click();
    await page.getByText("Off", { exact: true }).click();
    await page.getByTestId("vod-save-clip-policy-button").click();
    await expect(page.getByTestId("vod-clip-button")).toBeHidden();

    // Switch to Mods only: owner still sees Clip, unprivileged viewer does not.
    await page.getByTestId("vod-clip-policy-button").click();
    await page.getByText("Mods only", { exact: true }).click();
    await page.getByTestId("vod-save-clip-policy-button").click();
    await expect(page.getByTestId("vod-clip-button")).toBeVisible();

    const viewerCtx = await browser.newContext({ ignoreHTTPSErrors: true });
    try {
      const viewerPage = await viewerCtx.newPage();
      await viewerPage.goto(`${HTTPS_URL}${videoPath()}`);
      await expect(
        viewerPage.getByText("e2e test video", { exact: false }).first(),
      ).toBeVisible({ timeout: 30_000 });
      await expect(viewerPage.getByTestId("vod-clip-button")).toBeHidden();
    } finally {
      await viewerCtx.close();
    }

    // Restore policy to Everyone.
    await page.getByTestId("vod-clip-policy-button").click();
    await page.getByText("Everyone", { exact: true }).click();
    await page.getByTestId("vod-save-clip-policy-button").click();
    await expect(page.getByTestId("vod-clip-button")).toBeVisible();

    // 2. Create a clip, verify it appears in getVideoList and plays via HLS, then gate ("delete") it.
    await page.getByTestId("vod-clip-button").click();
    await expect(page.getByTestId("clip-trimmer-track")).toBeVisible({
      timeout: 30_000,
    });
    const gatedClipTitle = `Gated clip ${Date.now()}`;
    const titleInput = page
      .locator(
        '[data-testid="clip-title-input"] input, input[data-testid="clip-title-input"]',
      )
      .first();
    await titleInput.fill(gatedClipTitle);
    await page.getByTestId("clip-publish-button").click();
    await expect(page.getByTestId("clip-published-view")).toBeVisible({
      timeout: 30_000,
    });
    await page.getByTestId("clip-watch-button").click();

    await expect(page.getByText(gatedClipTitle).first()).toBeVisible({
      timeout: 30_000,
    });

    const listBeforeResp = await page.request.get(
      `${HTTPS_URL}/xrpc/place.stream.media.getVideoList?limit=50`,
      { ignoreHTTPSErrors: true },
    );
    expect(listBeforeResp.ok()).toBe(true);
    const listBefore = await listBeforeResp.json();
    const createdClip = (listBefore.videos as Array<any>).find(
      (v) => v.record?.title === gatedClipTitle,
    );
    expect(createdClip).toBeTruthy();
    const gatedClipUri = createdClip.uri as string;

    const hlsBefore = await page.request.get(
      `${HTTPS_URL}/xrpc/place.stream.playback.getVideoPlaylist?uri=${encodeURIComponent(gatedClipUri)}`,
      { ignoreHTTPSErrors: true },
    );
    expect(hlsBefore.status()).toBe(200);
    expect(await hlsBefore.text()).toContain("#EXTM3U");

    // Delete (gate) the clip via place.stream.clip.gate.
    await expect(page.getByTestId("vod-delete-clip-button")).toBeVisible();
    await page.getByTestId("vod-delete-clip-button").click();
    await page.getByTestId("vod-confirm-delete-clip-button").click();
    await expect(page.getByTestId("vod-clip-deleted-banner")).toBeVisible({
      timeout: 15_000,
    });

    // Gated clip must disappear from getVideoList AND fail HLS playback.
    const listAfterResp = await page.request.get(
      `${HTTPS_URL}/xrpc/place.stream.media.getVideoList?limit=50`,
      { ignoreHTTPSErrors: true },
    );
    expect(listAfterResp.ok()).toBe(true);
    const listAfter = await listAfterResp.json();
    expect(
      (listAfter.videos as Array<any>).some((v) => v.uri === gatedClipUri),
    ).toBe(false);

    const hlsAfter = await page.request.get(
      `${HTTPS_URL}/xrpc/place.stream.playback.getVideoPlaylist?uri=${encodeURIComponent(gatedClipUri)}`,
      { ignoreHTTPSErrors: true },
    );
    expect(hlsAfter.status()).toBe(403);

    // 3. Turn off clipping in Content Metadata -> Distribution and verify live S2PA segment enforcement.
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(`${HTTPS_URL}/live`);
    await page.getByText("Metadata", { exact: true }).first().click();
    await page.getByText("Distribution", { exact: true }).first().click();
    const policyGroup = page.getByTestId("content-metadata-clipping-policy");
    await expect(policyGroup).toBeVisible({ timeout: 30_000 });
    await policyGroup.getByText("Off", { exact: true }).click();
    await page
      .getByText(/^(Save|Update) Metadata$/)
      .first()
      .click();
    await expect(
      page.getByText("Your settings have been saved successfully").first(),
    ).toBeVisible({ timeout: 15_000 });

    // Wait for newly minted live segments to carry S2PA clippingPolicy="off" and hide the live Clip button.
    await page.goto(`${HTTPS_URL}/${ACCOUNT_HANDLE}`);
    await expectPlaying(page);
    await expect(page.getByTestId("live-clip-button").first()).toBeHidden({
      timeout: 20_000,
    });

    // Restore Content Metadata clippingPolicy to Everyone.
    await page.goto(`${HTTPS_URL}/live`);
    await page.getByText("Metadata", { exact: true }).first().click();
    await page.getByText("Distribution", { exact: true }).first().click();
    await expect(policyGroup).toBeVisible({ timeout: 30_000 });
    await policyGroup.getByText("Everyone", { exact: true }).click();
    await page
      .getByText(/^(Save|Update) Metadata$/)
      .first()
      .click();
    await expect(
      page.getByText("Your settings have been saved successfully").first(),
    ).toBeVisible({ timeout: 15_000 });
  });
});
