// Check the station's anonymous feed and HLS playlist from the host.
(function () {
  const station = STATION_HTTP_URL;
  const playlistUrl = `${station}/xrpc/place.stream.playback.getLivePlaylist?streamer=${encodeURIComponent(ACCOUNT_DID)}`;

  function listed() {
    const res = http.get(
      `${station}/xrpc/place.stream.live.getLiveUsers?limit=50`,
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
    if (listed()) throw new Error("the unpublished stream is listed publicly");
  } else if (STEP === "public") {
    if (!listed()) throw new Error("the station does not list the livestream");
    const res = http.get(playlistUrl);
    if (!res.ok || !res.body.includes("#EXT-X-STREAM-INF")) {
      throw new Error(
        `the station has no public HLS variants: HTTP ${res.status}`,
      );
    }
  } else {
    throw new Error(`unknown STEP ${STEP}`);
  }
})();
