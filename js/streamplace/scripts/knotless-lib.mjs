// Knotless ATProto record key and payload helpers (matches crates/knotless/src/keys.rs).
import { createHash } from "node:crypto";

export const KNOTLESS_REPO = "dev.knotless.repo";
export const KNOTLESS_CHECK = "dev.knotless.check";
export const KNOTLESS_PULL = "dev.knotless.pull";
export const KNOTLESS_RELEASE = "dev.knotless.release";

const RFC4648_LOWER = "abcdefghijklmnopqrstuvwxyz234567";

/** Encodes bytes with lowercase unpadded RFC 4648 base32. */
export function encodeBase32Lower(bytes) {
  let bits = 0;
  let value = 0;
  let out = "";
  for (const byte of bytes) {
    value = (value << 8) | byte;
    bits += 8;
    while (bits >= 5) {
      bits -= 5;
      out += RFC4648_LOWER[(value >>> bits) & 31];
    }
  }
  if (bits > 0) {
    out += RFC4648_LOWER[(value << (5 - bits)) & 31];
  }
  return out;
}

/** First 26 lowercase base32 chars of SHA-256 (Knotless keys::ref_hash). */
export function refHash(input) {
  const digest = createHash("sha256").update(input, "utf8").digest();
  return encodeBase32Lower(digest).slice(0, 26);
}

/** Normalizes spaced AT-URIs into canonical at://did/collection/rkey form. */
export function shortAtUri(uri) {
  const spaceMatch =
    /^at:(?:\/\/)?(?:space\/)?[^/]+\/(?:space\/)?[^/]+\/r\/(did:[^/]+\/[^/]+\/[^/]+)$/.exec(
      uri,
    );
  return spaceMatch ? `at://${spaceMatch[1]}` : uri;
}

/** Record key for dev.knotless.check (matches keys::check_rkey). */
export function checkRkey({
  ownerDid,
  repoKey,
  refOrPull,
  commit,
  baseCommit,
  workflow,
}) {
  const subject = shortAtUri(refOrPull);
  const prefix = `${refHash(ownerDid)}.${repoKey}.${refHash(subject)}`;
  return baseCommit
    ? `${prefix}.${commit}.${baseCommit}.${workflow}`
    : `${prefix}.${commit}.${workflow}`;
}

/** Record key for dev.knotless.release (matches keys::release_rkey). */
export function releaseRkey({ repoKey, pkg, version }) {
  const bareVersion = version.replace(/^v/, "");
  return `${repoKey}.${refHash(pkg)}.${refHash(bareVersion)}`;
}

/** Builds a dev.knotless.check record body. */
export function buildCheckRecord({
  ownerDid,
  repoName,
  repoKey,
  ref,
  pull,
  commit,
  baseCommit,
  workflow,
  status,
  startedAt,
  finishedAt,
  steps,
  error,
  logText,
}) {
  const record = {
    $type: KNOTLESS_CHECK,
    repo: {
      uri: `at://${ownerDid}/${KNOTLESS_REPO}/${repoName}`,
      key: repoKey,
    },
    ref,
    commit,
    workflow,
    status,
    startedAt,
  };
  if (pull) record.pull = pull;
  if (baseCommit) record.baseCommit = baseCommit;
  if (finishedAt) record.finishedAt = finishedAt;
  if (steps && steps.length > 0) record.steps = steps;
  if (error) record.error = error.slice(0, 4096);
  if (logText) record.logText = logText.slice(0, 16384);
  return record;
}

/** Builds a dev.knotless.release record reusing already-uploaded PDS blob refs. */
export function buildKnotlessReleaseRecord({
  repoKey,
  pkg,
  version,
  commit,
  check,
  notes,
  files,
  createdAt = new Date().toISOString(),
}) {
  const bareVersion = version.replace(/^v/, "");
  const record = {
    $type: KNOTLESS_RELEASE,
    repo: repoKey,
    package: pkg,
    version: bareVersion,
    files: files.map((f) => ({
      name: f.fileName,
      size: f.size,
      sha256: f.sha256,
      parts: [{ blob: f.blob }],
    })),
    createdAt,
  };
  if (commit) record.commit = commit;
  if (check) record.check = check;
  if (notes) record.notes = notes.slice(0, 20000);
  return record;
}
