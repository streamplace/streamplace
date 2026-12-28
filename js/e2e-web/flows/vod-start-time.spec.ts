import { expect, test } from "@playwright/test";
import { uploadFixture } from "./upload-fixture";

// VOD links carry a playback start position as `?t=` (YouTube-style: plain
// seconds, or an `1h2m3s` duration). Point it at a video with real media and
// the player must open there instead of at 0:00.
//
// Upload real media through the HTTPS OAuth flow (see upload-fixture.ts).
const HTTPS_URL = process.env.SERVER_HTTPS_URL;
const ACCOUNT_DID = process.env.ACCOUNT_DID;
const START_SECONDS = 151;

test.skip(!HTTPS_URL, "harness started without its HTTPS hostnames");

test("vod-start-time: ?t= starts playback partway into a VOD", async ({
  page,
}) => {
  // Uploading and transcoding the fixture can outlast the suite's default 90s
  // test timeout on a loaded CI runner.
  test.setTimeout(10 * 60_000);

  const path = await uploadFixture(page);
  expect(path).toContain(ACCOUNT_DID as string);
  // The HLS fallback starts from the master playlist; the engine only asks for
  // a media playlist (with a track), to report its view.
  let masterRequests = 0;
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (
      url.pathname === "/xrpc/place.stream.playback.getVideoPlaylist" &&
      !url.searchParams.has("track")
    ) {
      masterRequests++;
    }
  });

  await page.goto(`${HTTPS_URL}${path}?t=${START_SECONDS}`);
  const video = page.locator("video").first();
  await expect(video).toBeVisible({ timeout: 30_000 });
  await expect(video).toHaveAttribute("src", /^blob:/);

  // The player opens at the requested position (the fragment containing it,
  // so the exact frame is a little after it), not at 0:00.
  await expect
    .poll(
      () => video.evaluate((element: HTMLVideoElement) => element.currentTime),
      { timeout: 60_000 },
    )
    .toBeGreaterThanOrEqual(START_SECONDS);
  expect(masterRequests).toBe(0);
});
