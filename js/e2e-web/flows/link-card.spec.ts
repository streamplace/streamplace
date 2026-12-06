import { expect, test } from "@playwright/test";

// A live stream's page links with its livestream record's thumbnail, served
// through the Bluesky image CDN. Link cards are server-rendered HTML for
// crawlers, so there is no native counterpart.
const DID = process.env.ACCOUNT_DID!;
const HANDLE = process.env.ACCOUNT_HANDLE!;
const PDS = process.env.PDS_HTTP_URL!;

test("link-card: a live stream's card shows its thumbnail", async ({
  request,
}) => {
  const records = await request.get(
    `${PDS}/xrpc/com.atproto.repo.listRecords?repo=${DID}&collection=place.stream.livestream&limit=1`,
  );
  expect(records.ok(), await records.text()).toBe(true);
  const thumb = (await records.json()).records[0]?.value.thumb;
  expect(thumb, "the harness livestream record carries a thumb").toBeTruthy();

  const image = `https://cdn.bsky.app/img/feed_thumbnail/plain/${DID}/${thumb.ref.$link}@jpeg`;
  await expect
    .poll(async () => (await request.get(`/${HANDLE}`)).text())
    .toContain(`<meta property="og:image" content="${image}"/>`);
});
