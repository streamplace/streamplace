// Check the station's anonymous feed and HLS playlist from the host.
(function () {
  const station = STATION_HTTP_URL;
  const playlistUrl = `${station}/xrpc/place.stream.playback.getLivePlaylist?streamer=${encodeURIComponent(ACCOUNT_DID)}`;

  function listed(sort) {
    const res = http.get(
      `${station}/xrpc/place.stream.live.getLiveUsers?limit=10&sort=${sort}`,
    );
    if (!res.ok) throw new Error(`getLiveUsers: HTTP ${res.status}`);
    return res.body.includes(ACCOUNT_DID);
  }

  if (STEP === "hidden") {
    const res = http.get(playlistUrl);
    if (res.status !== 404) {
      throw new Error(
        `${playlistUrl}: expected 404 before publishing, got ${res.status}`,
      );
    }
    if (listed("latest"))
      throw new Error("the unpublished stream is listed publicly");
  } else if (STEP === "public") {
    if (!listed("latest")) throw new Error("missing from the moderation feed");
    if (listed("ranked"))
      throw new Error("new account on the station home feed");
    const res = http.get(playlistUrl);
    if (!res.ok || !res.body.includes("#EXT-X-STREAM-INF")) {
      throw new Error(
        `the station has no public HLS variants: HTTP ${res.status}`,
      );
    }
    const broadcaster = http.get(
      `${station}/xrpc/place.stream.broadcast.getBroadcaster`,
    );
    if (!broadcaster.ok) {
      throw new Error(`getBroadcaster: HTTP ${broadcaster.status}`);
    }
    const host = json(broadcaster.body).broadcaster.slice("did:web:".length);
    const status = http.get(
      `${PDS_HTTP_URL}/xrpc/com.atproto.repo.getRecord?repo=${encodeURIComponent(ACCOUNT_DID)}&collection=app.bsky.actor.status&rkey=self`,
    );
    if (!status.ok) {
      throw new Error(`getRecord actor status: HTTP ${status.status}`);
    }
    const { value } = json(status.body);
    if (
      value.status !== "app.bsky.actor.status#live" ||
      !value.embed.external.uri.startsWith(`https://${host}/`)
    ) {
      throw new Error(`expected Bluesky live status pointing at ${host}`);
    }
  } else {
    throw new Error(`unknown STEP ${STEP}`);
  }
})();
