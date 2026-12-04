// Temporarily announce the harness's second, already-ingesting channel.
if (PRELIVE_ACCOUNT_DID) {
  function post(method, body, token) {
    const headers = { "Content-Type": "application/json" };
    if (token) headers.Authorization = `Bearer ${token}`;
    const res = http.post(`${PDS_HTTP_URL}/xrpc/${method}`, {
      headers,
      body: JSON.stringify(body),
    });
    if (!res.ok) throw new Error(`${method}: HTTP ${res.status}: ${res.body}`);
    return json(res.body);
  }

  const { accessJwt } = post("com.atproto.server.createSession", {
    identifier: PRELIVE_ACCOUNT_DID,
    password: PRELIVE_ACCOUNT_PASSWORD,
  });
  const collection = "place.stream.livestream";
  const now = new Date().toISOString();
  post(
    "com.atproto.repo.putRecord",
    {
      repo: PRELIVE_ACCOUNT_DID,
      collection,
      rkey: "teleport-dashboard",
      record: {
        $type: collection,
        title: "Teleport dashboard destination",
        createdAt: now,
        lastSeenAt: now,
        ...(TARGET_STATE === "ended" ? { endedAt: now } : {}),
      },
    },
    accessJwt,
  );
}
