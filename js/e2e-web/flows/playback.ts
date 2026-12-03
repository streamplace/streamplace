import { expect, type Page } from "@playwright/test";

// The page's video is playing, not just holding a decoded frame.
export async function expectPlaying(page: Page, timeout = 60_000) {
  const video = page.locator("video").first();
  await expect
    .poll(
      () =>
        video.evaluate(
          (v: HTMLVideoElement) =>
            new Promise<boolean>((resolve) => {
              const start = v.currentTime;
              setTimeout(
                () =>
                  resolve(
                    !v.paused && v.readyState >= 2 && v.currentTime > start,
                  ),
                1500,
              );
            }),
        ),
      { timeout },
    )
    .toBe(true);
}

// Whether the page's video is fed by a WebRTC MediaStream rather than HLS.
export function isWebRtc(page: Page): Promise<boolean> {
  return page
    .locator("video")
    .first()
    .evaluate((v: HTMLVideoElement) => v.srcObject instanceof MediaStream);
}
