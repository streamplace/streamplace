const collection = "place.stream.metadata.configuration";
const xrpc = `${PDS_HTTP_URL}/xrpc/com.atproto`;
const repo = ACCOUNT_DID;

function get(method, params) {
  const response = http.get(`${xrpc}.${method}?${params}`);
  return response.ok ? json(response.body) : null;
}
function setDvr(dvrEnabled) {
  const post = (method, data, headers) => {
    const response = http.post(`${xrpc}.${method}`, {
      headers: { "Content-Type": "application/json", ...headers },
      body: JSON.stringify(data),
    });
    if (!response.ok)
      throw new Error(`${method}: ${response.status}: ${response.body}`);
    return json(response.body);
  };
  const { accessJwt } = post("server.createSession", {
    identifier: repo,
    password: ACCOUNT_PASSWORD,
  });
  const current = get(
    "repo.getRecord",
    `repo=${encodeURIComponent(repo)}&collection=${collection}&rkey=self`,
  );
  const value = current ? current.value : { $type: collection };
  const record = {
    ...value,
    distributionPolicy: { ...value.distributionPolicy, dvrEnabled },
  };
  post(
    "repo.putRecord",
    { repo, collection, rkey: "self", record },
    { Authorization: `Bearer ${accessJwt}` },
  );
}

if (DVR_STEP === "check") {
  // The stream's tracks are in the streamer's repo while it is live.
  const { records } = get(
    "repo.listRecords",
    `repo=${encodeURIComponent(repo)}&collection=ing.dasl.muxl.track&limit=100`,
  );
  output.dvrPublished = records.length > 0;
} else {
  setDvr(DVR_STEP === "on");
}
