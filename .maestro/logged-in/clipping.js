// Verify the VOD clip, flattened sub-clip, and materialized live clip records in the PDS.
const res = http.get(
  `${PDS_HTTP_URL}/xrpc/com.atproto.repo.listRecords?repo=${encodeURIComponent(ACCOUNT_DID)}&collection=place.stream.video&limit=50`,
);
if (!res.ok) {
  throw new Error(`listRecords: HTTP ${res.status}: ${res.body}`);
}
const records = json(res.body).records;

const vodTitle = `vod-${output.clipStamp}`;
const subTitle = `sub-${output.clipStamp}`;
const liveTitle = `live-${output.clipStamp}`;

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
for (const track of liveClip.value.source.tracks) {
  if (track.uri.indexOf(`at://${ACCOUNT_DID}/ing.dasl.muxl.track/`) !== 0) {
    throw new Error(`live clip track is not the streamer's: ${track.uri}`);
  }
}

// Verify place.stream.clip.gate record was written in the streamer's repo.
const gatesRes = http.get(
  `${PDS_HTTP_URL}/xrpc/com.atproto.repo.listRecords?repo=${encodeURIComponent(ACCOUNT_DID)}&collection=place.stream.clip.gate&limit=50`,
);
if (!gatesRes.ok) {
  throw new Error(
    `listRecords clip.gate: HTTP ${gatesRes.status}: ${gatesRes.body}`,
  );
}
const gateRecords = json(gatesRes.body).records;
const liveGate = gateRecords.find((r) => r.value.hiddenClip === liveClip.uri);
if (!liveGate) {
  throw new Error(`missing place.stream.clip.gate record for ${liveClip.uri}`);
}

// Verify gated clip is hidden from getVideoList and fails HLS playback.
const listRes = http.get(
  `${SERVER_HTTP_URL}/xrpc/place.stream.media.getVideoList?repo=${encodeURIComponent(ACCOUNT_DID)}&limit=50`,
);
if (!listRes.ok) {
  throw new Error(`getVideoList: HTTP ${listRes.status}: ${listRes.body}`);
}
const listedUris = json(listRes.body).videos.map((v) => v.uri);
if (listedUris.indexOf(liveClip.uri) !== -1) {
  throw new Error(`gated clip ${liveClip.uri} still returned by getVideoList`);
}
if (listedUris.indexOf(vodClip.uri) === -1) {
  throw new Error(`ungated VOD clip ${vodClip.uri} missing from getVideoList`);
}

const hlsRes = http.get(
  `${SERVER_HTTP_URL}/xrpc/place.stream.playback.getVideoPlaylist?uri=${encodeURIComponent(liveClip.uri)}`,
);
if (hlsRes.status !== 403) {
  throw new Error(
    `expected HTTP 403 for gated clip HLS playlist, got ${hlsRes.status}`,
  );
}
