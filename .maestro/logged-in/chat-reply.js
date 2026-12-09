const collection = "place.stream.chat.message";
const xrpc = `${PDS_HTTP_URL}/xrpc/com.atproto`;
const repo = ACCOUNT_DID;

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
const baseMessage = { $type: collection, streamer: repo };
const create = (text, createdAt = new Date().toISOString()) =>
  post(
    "repo.createRecord",
    { repo, collection, record: { ...baseMessage, text, createdAt } },
    accessJwt,
  ).uri;

if (CHAT_REPLY_STEP === "create") {
  output.chatReplyCreatedAt = new Date().toISOString();
  output.chatReplyRkey = create(
    "reply target from chat-reply",
    output.chatReplyCreatedAt,
  )
    .split("/")
    .pop();
} else if (CHAT_REPLY_STEP === "edit") {
  post(
    "repo.putRecord",
    {
      repo,
      collection,
      rkey: output.chatReplyRkey,
      record: {
        ...baseMessage,
        text: "edited target from chat-reply",
        createdAt: output.chatReplyCreatedAt,
      },
    },
    accessJwt,
  );
  // A later commit confirms the edit passed through the firehose.
  create("chat-reply edit received");
} else {
  throw new Error(`Unknown CHAT_REPLY_STEP: ${CHAT_REPLY_STEP}`);
}
