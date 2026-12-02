import {
  DEFAULT_DID,
  readSchemaDocs,
  SCHEMA,
  SCHEMA_NAMESPACE,
} from "../js/streamplace/scripts/release-schema.mjs";

const ZONE = "stream.place";
const CONTENT = `did=${DEFAULT_DID}`;
const TXT = JSON.stringify(CONTENT);
const CF_API = "https://api.cloudflare.com/client/v4";
const PDS = "https://streamplace.com";
const NSID =
  /^place\.stream(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*\.[a-z][a-z0-9]{0,62}$/i;

async function request(url, options) {
  const response = await fetch(url, {
    ...options,
    redirect: "error",
    signal: AbortSignal.timeout(30_000),
  });
  if (!response.ok) throw new Error(`${url}: HTTP ${response.status}`);
  return response.json();
}

function recordName(id) {
  if (!NSID.test(id))
    throw new Error(`Invalid Streamplace lexicon NSID: ${id}`);
  const labels = id.toLowerCase().split(".");
  labels.pop();
  const name = `_lexicon.${labels.reverse().join(".")}`;
  if (name.length > 253) throw new Error(`DNS name is too long: ${name}`);
  return name;
}

async function desiredNames(docs) {
  // The tag covers new namespaces; the PDS also covers old schemas that are
  // still resolvable but no longer distributed in the checkout.
  const names = new Set();
  for (const { id } of docs) names.add(recordName(id));
  const url = new URL("/xrpc/com.atproto.repo.listRecords", PDS);
  url.search = new URLSearchParams({
    repo: DEFAULT_DID,
    collection: SCHEMA,
    limit: 100,
    reverse: false,
  });
  for (;;) {
    const { records, cursor } = await request(url);
    for (const { value } of records) {
      const { id } = value;
      if (id.toLowerCase().startsWith(SCHEMA_NAMESPACE))
        names.add(recordName(id));
    }
    if (!cursor) return names;
    url.searchParams.set("cursor", cursor);
  }
}

function txtContent(content) {
  // Cloudflare can return TXT data with or without the presentation quotes.
  return content.replace(/^"(.*)"$/, "$1");
}

export async function syncLexiconDns(token, docs = readSchemaDocs()) {
  const cloudflare = async (path, body) => {
    const response = await request(`${CF_API}${path}`, {
      headers: {
        Authorization: `Bearer ${token}`,
        ...(body && { "Content-Type": "application/json" }),
      },
      ...(body && { method: "POST", body: JSON.stringify(body) }),
    });
    if (!response.success) {
      throw new Error(`Cloudflare ${path}: ${JSON.stringify(response.errors)}`);
    }
    return response;
  };

  const names = await desiredNames(docs);
  const { result: zones } = await cloudflare(
    `/zones?name=${ZONE}&status=active`,
  );
  if (zones.length !== 1 || zones[0].name !== ZONE) {
    throw new Error(`Expected one active Cloudflare zone for ${ZONE}`);
  }
  const path = `/zones/${zones[0].id}/dns_records`;
  const byName = new Map();
  for (let page = 1; ; page++) {
    const { result, result_info: info } = await cloudflare(
      `${path}?type=TXT&name.startswith=_lexicon.&match=all&per_page=100&page=${page}`,
    );
    for (const record of result) {
      const name = record.name.toLowerCase();
      if (!names.has(name) || !txtContent(record.content).startsWith("did="))
        continue;
      if (!byName.has(name)) byName.set(name, []);
      byName.get(name).push(record);
    }
    if (page >= info.total_pages) break;
  }

  const posts = [];
  const patches = [];
  const deletes = [];
  for (const name of names) {
    const existing = byName.get(name);
    if (!existing) {
      posts.push({ name, type: "TXT", content: TXT, ttl: 300 });
      continue;
    }
    const correct = existing.find(
      ({ content }) => txtContent(content) === CONTENT,
    );
    const keep = correct ?? existing[0];
    if (!correct) patches.push({ id: keep.id, type: "TXT", content: TXT });
    // Keep unrelated TXT data, but publish exactly one authority DID per name.
    for (const { id } of existing) {
      if (id !== keep.id) deletes.push({ id });
    }
  }
  if (posts.length || patches.length || deletes.length) {
    await cloudflare(`${path}/batch`, { posts, patches, deletes });
  }
  return `${names.size} lexicon authorities: ${posts.length} created, ${patches.length} updated, ${deletes.length} duplicate DID records removed`;
}

if (import.meta.main) {
  try {
    const { SP_LEXICON_DNS_CLOUDFLARE_TOKEN: token, SP_RELEASE_DID } =
      process.env;
    if (!token) throw new Error("SP_LEXICON_DNS_CLOUDFLARE_TOKEN is required");
    if (SP_RELEASE_DID && SP_RELEASE_DID !== DEFAULT_DID) {
      throw new Error(
        `Production lexicons must be published to ${DEFAULT_DID}`,
      );
    }
    console.log(await syncLexiconDns(token));
  } catch (error) {
    console.error(`lexicon-dns: ${error.message}`);
    process.exitCode = 1;
  }
}
