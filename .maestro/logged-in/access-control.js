// Verifies the node's live place.stream.access.getStatus reflects the mode
// just changed in the mobile Access Control screen. Uses SERVER_HTTP_URL
// (plain-HTTP loopback) because the host JVM does not trust the harness CA.
const url = `${SERVER_HTTP_URL}/xrpc/place.stream.access.getStatus`;
let lastBody = "";
for (let i = 0; i < 10; i++) {
  const res = http.get(url);
  if (!res.ok) {
    throw new Error(`getStatus: HTTP ${res.status}: ${res.body}`);
  }
  lastBody = res.body;
  const data = json(res.body);
  const streamer = (data.policy?.roles || []).find(
    (r) => r.role === "streamer",
  );
  if (streamer && streamer.mode === EXPECTED_STREAMER_MODE) {
    break;
  }
  if (i === 9) {
    throw new Error(
      `expected streamer mode ${EXPECTED_STREAMER_MODE}, got ${lastBody}`,
    );
  }
}
