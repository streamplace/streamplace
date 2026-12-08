const collection = "place.stream.chat.message";
const xrpc = `${PDS_HTTP_URL}/xrpc/com.atproto`;
const repo = ACCOUNT_DID;

const listed = http.get(
  `${xrpc}.repo.listRecords?repo=${encodeURIComponent(repo)}&collection=${collection}&limit=100`,
);
if (!listed.ok)
  throw new Error(`listRecords: ${listed.status}: ${listed.body}`);
const original = json(listed.body).records.find(
  (record) => record.value.text === "reply target from chat-reply",
);
if (!original) throw new Error("Missing the reply target on the PDS");

function post(method, data, token) {
  const headers = { "Content-Type": "application/json" };
  if (token) headers.Authorization = `Bearer ${token}`;
  const res = http.post(`${xrpc}.${method}`, {
    headers,
    body: JSON.stringify(data),
  });
  if (!res.ok) throw new Error(`${method}: ${res.status}: ${res.body}`);
  return json(res.body);
}

const { accessJwt } = post("server.createSession", {
  identifier: repo,
  password: ACCOUNT_PASSWORD,
});
post(
  "repo.putRecord",
  {
    repo,
    collection,
    rkey: original.uri.split("/").pop(),
    record: { ...original.value, text: "edited target from chat-reply" },
  },
  accessJwt,
);
// A later commit from the same repo tells the app the edit passed through the
// firehose before it reconnects and reads the backlog.
post(
  "repo.createRecord",
  {
    repo,
    collection,
    record: {
      ...original.value,
      text: "chat-reply edit received",
      createdAt: new Date().toISOString(),
    },
  },
  accessJwt,
);
