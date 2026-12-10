import { expect, test, type Page } from "@playwright/test";

// Verifies the default 1080p60-ish ABR cap in js/app and local persistence
// when the viewer manually chooses a higher rendition (and when they opt back
// down). Mobile mirror: .maestro/logged-out/abr-quality.yaml.
const VIDEO_URI = process.env.VIDEO_URI;

async function openQualityMenu(page: Page) {
  const box = await page.locator("video").first().boundingBox();
  if (!box) throw new Error("player video has no bounding box");
  await page.mouse.move(box.x + box.width / 2, box.y + box.height + 16);
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.locator('[data-testid="player-menu"]:visible').first().click();
  const quality = page.getByRole("menuitem", { name: /^Quality\b/ });
  await quality.focus();
  await page.keyboard.press("ArrowRight");
  await expect(page.getByRole("menuitemradio", { name: "Auto" })).toBeVisible();
}

async function waitForPlayback(page: Page) {
  const video = page.locator("video").first();
  await expect(video).toBeVisible({ timeout: 30_000 });
  await expect
    .poll(() => video.evaluate((v: HTMLVideoElement) => v.currentTime), {
      timeout: 30_000,
    })
    .toBeGreaterThan(0.5);
  const before = await video.evaluate((v: HTMLVideoElement) => v.currentTime);
  await expect
    .poll(() => video.evaluate((v: HTMLVideoElement) => v.currentTime), {
      timeout: 30_000,
    })
    .toBeGreaterThan(before + 0.5);
}

test("abr: live HLS caps default playback at 1080p60 and remembers manual 4K source pick", async ({
  page,
}) => {
  await page.addInitScript(() => {
    localStorage.setItem("player-protocol", "hls");
  });

  const requestedVariants = new Set<string>();
  await page.route(
    "**/xrpc/place.stream.playback.getLivePlaylist*",
    async (route) => {
      const url = new URL(route.request().url());
      const variant = url.searchParams.get("sp_abr_test");
      if (variant) {
        requestedVariants.add(variant);
        await route.continue();
        return;
      }
      if (url.searchParams.has("track")) {
        await route.continue();
        return;
      }
      // Rewrite the live master playlist into a 2-variant ladder (1080p60 + 2160p120)
      // backed by the real live stream's track playlist so hls.js exercises real ABR.
      const response = await route.fetch();
      const body = await response.text();
      const lines = body.split("\n");
      const infIdx = lines.findIndex((l) => l.startsWith("#EXT-X-STREAM-INF:"));
      if (infIdx < 0 || !lines[infIdx + 1]) {
        await route.fulfill({ response, body });
        return;
      }
      const baseInf = lines[infIdx];
      const trackUri = lines[infIdx + 1].trim();
      const codecsMatch = baseInf.match(/CODECS="[^"]*"/);
      const audioMatch = baseInf.match(/AUDIO="[^"]*"/);
      const sharedAttrs = [audioMatch?.[0], codecsMatch?.[0]]
        .filter(Boolean)
        .join(",");
      const sep = trackUri.includes("?") ? "&" : "?";
      const headerLines = lines.slice(0, infIdx);
      const rewritten = [
        ...headerLines,
        `#EXT-X-STREAM-INF:${sharedAttrs ? sharedAttrs + "," : ""}BANDWIDTH=6000000,RESOLUTION=1920x1080,FRAME-RATE=60.000`,
        `${trackUri}${sep}sp_abr_test=1080p`,
        `#EXT-X-STREAM-INF:${sharedAttrs ? sharedAttrs + "," : ""}BANDWIDTH=30000000,RESOLUTION=3840x2160,FRAME-RATE=120.000`,
        `${trackUri}${sep}sp_abr_test=2160p`,
        "",
      ].join("\n");
      await route.fulfill({ response, body: rewritten });
    },
  );

  await page.goto("/");
  const card = page.getByTestId("home-stream-card").first();
  await expect(card).toBeVisible({ timeout: 30_000 });
  await card.click();

  await waitForPlayback(page);
  expect(requestedVariants.has("1080p")).toBe(true);
  expect(requestedVariants.has("2160p")).toBe(false);

  // Manually pick Source (2160p120) -> unlocks and remembers locally.
  await openQualityMenu(page);
  await page
    .getByText(/^Source\b/)
    .first()
    .click();

  await expect
    .poll(() => requestedVariants.has("2160p"), { timeout: 20_000 })
    .toBe(true);
  const stored = await page.evaluate(() =>
    localStorage.getItem("player-allow-high-quality"),
  );
  expect(stored).toBe("true");

  // Reloading returns to Auto, which now remembers the opt-in and selects 2160p.
  requestedVariants.clear();
  await page.reload();
  await waitForPlayback(page);
  await expect
    .poll(() => requestedVariants.has("2160p"), { timeout: 20_000 })
    .toBe(true);
});

test("abr: VOD engine caps auto ABR at 1080p and remembers manual 2160p pick and opt-out", async ({
  page,
}) => {
  test.skip(!VIDEO_URI, "harness did not export VIDEO_URI");
  const videoPath = VIDEO_URI!.replace(
    /^at:\/\/([^/]+)\/place\.stream\.video\/([^/]+)$/,
    "/$1/video/$2",
  );
  const requestedTracks = new Set<string>();

  // Skip the inline SSR boot so VodEnginePlayer fetches our intercepted manifest.
  await page.route(`**${videoPath}*`, async (route) => {
    const response = await route.fetch();
    const contentType = response.headers()["content-type"] ?? "";
    if (!contentType.includes("text/html")) {
      await route.fulfill({ response });
      return;
    }
    const html = (await response.text()).replace(
      /<div id="sp-vod-boot"[\s\S]*?<script>[\s\S]*?<\/script>/,
      "",
    );
    await route.fulfill({ response, body: html });
  });

  await page.route(
    "**/xrpc/place.stream.playback.getVideoManifest*",
    async (route) => {
      const response = await route.fetch();
      type ManifestTrack = {
        id: string;
        type: string;
        url: string;
        width?: number;
        height?: number;
        bandwidth: number;
      };
      const manifest = (await response.json()) as {
        tracks: ManifestTrack[];
        sources: { type: string }[];
      };
      const video = manifest.tracks.find((t) => t.type === "video");
      const audio = manifest.tracks.filter((t) => t.type === "audio");
      if (!video) {
        await route.fulfill({ response });
        return;
      }
      const withTag = (tag: string) =>
        `${video.url}${video.url.includes("?") ? "&" : "?"}sp_abr_vod=${tag}`;
      manifest.tracks = [
        {
          ...video,
          id: "10",
          width: 640,
          height: 360,
          bandwidth: 500_000,
          url: withTag("360p"),
        },
        {
          ...video,
          id: "11",
          width: 1920,
          height: 1080,
          bandwidth: 1_000_000,
          url: withTag("1080p"),
        },
        {
          ...video,
          id: "12",
          width: 3840,
          height: 2160,
          bandwidth: 2_000_000,
          url: withTag("2160p"),
        },
        ...audio,
      ];
      // Force HTTP so our route observes every track segment fetch.
      manifest.sources = [{ type: "http" }];
      await route.fulfill({
        response,
        contentType: "application/json",
        body: JSON.stringify(manifest),
      });
    },
  );

  await page.route("**/*sp_abr_vod=*", async (route) => {
    const tag = new URL(route.request().url()).searchParams.get("sp_abr_vod");
    if (tag) requestedTracks.add(tag);
    await route.continue();
  });

  await page.goto(videoPath);
  await waitForPlayback(page);
  await expect
    .poll(() => requestedTracks.has("1080p"), { timeout: 20_000 })
    .toBe(true);
  expect(requestedTracks.has("2160p")).toBe(false);

  // Manually choose 2160p -> switches and remembers locally.
  await openQualityMenu(page);
  await page.getByText("2160p", { exact: true }).click();
  await expect
    .poll(() => requestedTracks.has("2160p"), { timeout: 20_000 })
    .toBe(true);
  expect(
    await page.evaluate(() =>
      localStorage.getItem("player-allow-high-quality"),
    ),
  ).toBe("true");

  // Reloading stays in Auto and now upgrades all the way to 2160p.
  requestedTracks.clear();
  await page.reload();
  await waitForPlayback(page);
  await expect
    .poll(() => requestedTracks.has("2160p"), { timeout: 20_000 })
    .toBe(true);

  // Manually choosing 1080p resets the preference back to capped.
  await openQualityMenu(page);
  await page.getByText("1080p", { exact: true }).click();
  expect(
    await page.evaluate(() =>
      localStorage.getItem("player-allow-high-quality"),
    ),
  ).toBe("false");

  requestedTracks.clear();
  await page.reload();
  await waitForPlayback(page);
  await expect
    .poll(() => requestedTracks.has("1080p"), { timeout: 20_000 })
    .toBe(true);
  expect(requestedTracks.has("2160p")).toBe(false);
});
