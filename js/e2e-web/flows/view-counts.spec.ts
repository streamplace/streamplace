import { expect, test, type APIRequestContext } from "@playwright/test";

const SERVER_URL = process.env.SERVER_URL!;
const APP_URL = process.env.SERVER_HTTPS_URL ?? SERVER_URL;
const VIDEO_URI = process.env.VIDEO_URI!;
const [did, , rkey] = VIDEO_URI.replace("at://", "").split("/");
const XRPC = `${SERVER_URL}/xrpc`;

async function views(request: APIRequestContext): Promise<number> {
  const res = await request.get(`${XRPC}/place.stream.media.getVideo`, {
    params: { uri: VIDEO_URI },
  });
  expect(res.ok(), `getVideo: ${res.status()}`).toBe(true);
  return (await res.json()).viewCounts.count;
}

// What an HLS player asks of the node before its first segment.
async function startHLSPlayback(request: APIRequestContext) {
  const master = await request.get(
    `${XRPC}/place.stream.playback.getVideoPlaylist`,
    { params: { uri: VIDEO_URI } },
  );
  const tracks = (await master.text()).match(/\/xrpc\/[^"\s]+track=[^"\s]+/g)!;
  for (const track of tracks) {
    const playlist = await request.get(`${SERVER_URL}${track}`);
    expect(playlist.ok(), `media playlist: ${playlist.status()}`).toBe(true);
  }
}

test("view-counts: an open video page shows other people's views as they start", async ({
  page,
  request,
}) => {
  // The page's own playback is counted through the node, not by its page load.
  const counted = page.waitForResponse(
    (res) =>
      res.url().includes("place.stream.playback.getVideoPlaylist") &&
      new URL(res.url()).searchParams.get("end") === "1",
  );
  await page.goto(`${APP_URL}/${did}/video/${rkey}`);
  expect((await counted).ok()).toBe(true);

  const label = page.getByText(/^\d+ views?\b/).first();
  const shown = async () => parseInt((await label.textContent())!, 10);
  await expect(label).toBeVisible({ timeout: 30_000 });
  await expect.poll(shown).toBeGreaterThan(0);

  const before = await shown();
  await startHLSPlayback(request);
  await expect
    .poll(shown, { message: "the count rises without a reload" })
    .toBeGreaterThan(before);
  expect(await views(request)).toBeGreaterThan(before);
});

test("view-counts: the node publishes views as one record a day, updated in place", async ({
  request,
}) => {
  const { server } = (await (
    await request.get(`${XRPC}/place.stream.broadcast.getBroadcaster`)
  ).json()) as { server: string };
  // Today's count in the node's repo.
  const reported = async () => {
    const res = await request.get(`${XRPC}/com.atproto.repo.listRecords`, {
      params: {
        repo: server,
        collection: "place.stream.media.viewCount",
        limit: 100,
      },
    });
    const { records } = (await res.json()) as {
      records: {
        uri: string;
        value: { video: string; count: number; windowStart: string };
      }[];
    };
    const reports = records.filter(
      ({ uri, value }) =>
        uri.endsWith("-sessions") && value.video === VIDEO_URI,
    );
    const days = reports.map(({ value }) => value.windowStart);
    expect(new Set(days).size, "one record per day").toBe(days.length);
    return reports.reduce((sum, { value }) => sum + value.count, 0);
  };
  for (let i = 0; i < 2; i++) {
    const before = await reported();
    await startHLSPlayback(request);
    await expect.poll(reported).toBeGreaterThan(before);
  }
});
