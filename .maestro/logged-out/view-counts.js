// Starts playing the harness's test VOD as another viewer: the requests an HLS
// player makes of the node before its first segment. The script runs on the
// host, so it reaches the node over its plain-HTTP loopback listener.
function get(url) {
  const res = http.get(url);
  if (!res.ok) {
    throw new Error(`${url}: HTTP ${res.status}: ${res.body}`);
  }
  return res.body;
}

const master = get(
  `${SERVER_HTTP_URL}/xrpc/place.stream.playback.getVideoPlaylist?uri=${encodeURIComponent(VIDEO_URI)}`,
);
get(SERVER_HTTP_URL + master.match(/\/xrpc\/[^"\s]+track=[^"\s]+/)[0]);
