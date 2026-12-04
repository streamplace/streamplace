// Verify the VOD clip, flattened sub-clip, and materialized live clip records in the PDS.
const res = http.get(
  `${PDS_HTTP_URL}/xrpc/com.atproto.repo.listRecords?repo=${encodeURIComponent(ACCOUNT_DID)}&collection=place.stream.video&limit=50`,
);
if (!res.ok) {
  throw new Error(`listRecords: HTTP ${res.status}: ${res.body}`);
}
const records = json(res.body).records;

const vodTitle = `Vod clip ${output.clipStamp}`;
const subTitle = `Subclip ${output.clipStamp}`;
const liveTitle = `Live clip ${output.clipStamp}`;

const vodClip = records.find((r) => r.value.title === vodTitle);
if (!vodClip) {
  throw new Error(`missing VOD clip record "${vodTitle}"`);
}
if (
  !vodClip.value.source ||
  vodClip.value.source.$type !== "place.stream.media.defs#sourceClip" ||
  vodClip.value.source.video !== VIDEO_URI
) {
  throw new Error(
    `VOD clip source mismatch: ${JSON.stringify(vodClip.value.source)}`,
  );
}

const subClip = records.find((r) => r.value.title === subTitle);
if (!subClip) {
  throw new Error(`missing re-clipped subclip record "${subTitle}"`);
}
if (
  !subClip.value.source ||
  subClip.value.source.$type !== "place.stream.media.defs#sourceClip" ||
  subClip.value.source.video !== VIDEO_URI ||
  !(subClip.value.source.start >= vodClip.value.source.start)
) {
  throw new Error(
    `subclip was not flattened onto root VIDEO_URI: ${JSON.stringify(subClip.value.source)}`,
  );
}

const liveClip = records.find((r) => r.value.title === liveTitle);
if (!liveClip) {
  throw new Error(`missing live clip record "${liveTitle}"`);
}
if (
  !liveClip.value.source ||
  liveClip.value.source.$type !== "place.stream.media.defs#sourceTracks" ||
  !Array.isArray(liveClip.value.source.tracks) ||
  liveClip.value.source.tracks.length === 0
) {
  throw new Error(
    `live clip missing published sourceTracks: ${JSON.stringify(liveClip.value.source)}`,
  );
}
