const message = "place.stream.chat.message";
const pin = "place.stream.chat.pinnedRecord";
const xrpc = `${PDS_HTTP_URL}/xrpc/com.atproto`;
const repo = ACCOUNT_DID;

function post(method, data, token) {
  const headers = { "Content-Type": "application/json" };
  if (token) headers.Authorization = `Bearer ${token}`;
  const response = http.post(`${xrpc}.${method}`, {
    headers,
    body: JSON.stringify(data),
  });
  if (!response.ok)
    throw new Error(`${method}: ${response.status}: ${response.body}`);
  return json(response.body);
}

const { accessJwt } = post("server.createSession", {
  identifier: repo,
  password: ACCOUNT_PASSWORD,
});
const remove = (collection, uri) => {
  if (uri) {
    post(
      "repo.deleteRecord",
      { repo, collection, rkey: uri.split("/").pop() },
      accessJwt,
    );
  }
};
const create = (collection, record) =>
  post(
    "repo.createRecord",
    { repo, collection, record: { $type: collection, ...record } },
    accessJwt,
  ).uri;

if (CHAT_PIN_STEP === "pin") {
  const now = Date.now();
  output.chatPinOlderMessage = create(message, {
    text: "older pin from chat-pin",
    createdAt: new Date(now - 1000).toISOString(),
    streamer: repo,
  });
  output.chatPinNewerMessage = create(message, {
    text: "newer pin from chat-pin",
    createdAt: new Date(now).toISOString(),
    streamer: repo,
  });
  output.chatPinOlder = create(pin, {
    pinnedMessage: output.chatPinOlderMessage,
    createdAt: new Date(now - 1000).toISOString(),
  });
  output.chatPinNewer = create(pin, {
    pinnedMessage: output.chatPinNewerMessage,
    createdAt: new Date(now).toISOString(),
  });
} else if (CHAT_PIN_STEP === "delete") {
  remove(pin, output.chatPinNewer);
  output.chatPinNewer = null;
} else if (CHAT_PIN_STEP === "cleanup") {
  remove(pin, output.chatPinNewer);
  remove(pin, output.chatPinOlder);
  remove(message, output.chatPinNewerMessage);
  remove(message, output.chatPinOlderMessage);
} else {
  throw new Error(`Unknown CHAT_PIN_STEP: ${CHAT_PIN_STEP}`);
}
