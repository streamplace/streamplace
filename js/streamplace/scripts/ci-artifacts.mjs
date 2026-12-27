#!/usr/bin/env node
// Uploads, verifies/downloads, lists, and prunes staged CI artifacts stored as
// ATProto blobs in a dedicated CI repository (e.g. on https://streamplace.com).
import { AtpAgent } from "@atproto/api";
import { CID } from "multiformats/cid";
import * as Digest from "multiformats/hashes/digest";
import { createHash } from "node:crypto";
import { createReadStream, createWriteStream } from "node:fs";
import { lstat, mkdir, rename, rm } from "node:fs/promises";
import path from "node:path";
import { Readable } from "node:stream";
import { pipeline } from "node:stream/promises";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";

export const CI_ARTIFACT_COLLECTION = "place.stream.ci.artifact";
const RAW = 0x55;
const SHA2_256 = 0x12;
const SAFE_NAME = /^[A-Za-z0-9._+-]{1,255}$/;
const SAFE_KEY_PART = /^[A-Za-z0-9._-]{1,64}$/;

export function artifactRkey(version, target) {
  if (!SAFE_KEY_PART.test(version) || !SAFE_KEY_PART.test(target)) {
    throw new Error(`invalid version/target for rkey: ${version} / ${target}`);
  }
  return `${version}.${target}`;
}

export async function hashFile(filePath) {
  const hash = createHash("sha256");
  let size = 0;
  for await (const chunk of createReadStream(filePath)) {
    hash.update(chunk);
    size += chunk.length;
  }
  const digest = hash.digest();
  return {
    size,
    sha256: digest.toString("hex"),
    cid: CID.createV1(RAW, Digest.create(SHA2_256, digest)).toString(),
  };
}

export function selectRecordsToPrune(
  records,
  { maxAgeDays = 14, keepVersions = 5, nowMs = Date.now() } = {},
) {
  const cutoffMs = nowMs - maxAgeDays * 86400 * 1000;
  const latestByVersion = new Map();
  for (const rec of records) {
    const ver = rec.value?.version;
    const ts = Date.parse(rec.value?.createdAt || "") || 0;
    if (!ver) continue;
    if (!latestByVersion.has(ver) || ts > latestByVersion.get(ver)) {
      latestByVersion.set(ver, ts);
    }
  }
  const keepSet = new Set(
    [...latestByVersion.entries()]
      .sort((a, b) => b[1] - a[1])
      .slice(0, keepVersions)
      .map(([ver]) => ver),
  );
  return records.filter((rec) => {
    const ver = rec.value?.version;
    const ts = Date.parse(rec.value?.createdAt || "") || 0;
    if (ver && keepSet.has(ver)) return false;
    return ts < cutoffMs;
  });
}

async function listAllRecords(pds, repo) {
  const out = [];
  let cursor;
  for (;;) {
    const url = new URL("/xrpc/com.atproto.repo.listRecords", pds);
    url.searchParams.set("repo", repo);
    url.searchParams.set("collection", CI_ARTIFACT_COLLECTION);
    url.searchParams.set("limit", "100");
    if (cursor) url.searchParams.set("cursor", cursor);
    const res = await fetch(url);
    if (!res.ok) {
      throw new Error(`listRecords failed: HTTP ${res.status}`);
    }
    const data = await res.json();
    for (const r of data.records || []) out.push(r);
    if (!data.cursor || (data.records || []).length === 0) break;
    cursor = data.cursor;
  }
  return out;
}

async function resolveDid(pds, identifier) {
  if (identifier.startsWith("did:")) return identifier;
  const url = new URL("/xrpc/com.atproto.identity.resolveHandle", pds);
  url.searchParams.set("handle", identifier);
  const res = await fetch(url);
  if (!res.ok) {
    throw new Error(`resolveHandle ${identifier} failed: HTTP ${res.status}`);
  }
  const { did } = await res.json();
  if (!did) throw new Error(`no DID for ${identifier}`);
  return did;
}

async function loginAgent() {
  const pds = process.env.SP_CI_PDS;
  const identifier = process.env.SP_CI_IDENTIFIER;
  const password = process.env.SP_CI_PASSWORD;
  if (!pds || !identifier || !password) {
    throw new Error(
      "SP_CI_PDS, SP_CI_IDENTIFIER, and SP_CI_PASSWORD are required",
    );
  }
  const agent = new AtpAgent({ service: pds });
  await agent.login({ identifier, password });
  return { agent, pds, did: agent.did };
}

async function uploadBlob(agent, filePath, expectedSize, expectedCid) {
  const res = await agent.sessionManager.fetchHandler(
    "/xrpc/com.atproto.repo.uploadBlob",
    {
      method: "POST",
      headers: {
        "content-type": "application/octet-stream",
        "content-length": String(expectedSize),
      },
      body: Readable.toWeb(createReadStream(filePath)),
      duplex: "half",
    },
  );
  if (!res.ok) {
    throw new Error(
      `uploadBlob ${path.basename(filePath)} failed: HTTP ${res.status}`,
    );
  }
  const { blob } = await res.json();
  if (blob?.ref?.$link !== expectedCid || blob.size !== expectedSize) {
    throw new Error(
      `PDS blob mismatch for ${path.basename(filePath)}: got ${blob?.ref?.$link} (${blob?.size}), expected ${expectedCid} (${expectedSize})`,
    );
  }
  return blob;
}

async function cmdUpload(values, positionals) {
  const { version, commit, target } = values;
  if (!version || !commit || !target || positionals.length === 0) {
    throw new Error(
      "upload requires --version, --commit, --target, and at least one file",
    );
  }
  const { agent, did } = await loginAgent();
  const files = [];
  for (const filePath of positionals) {
    const fileName = path.basename(filePath);
    if (!SAFE_NAME.test(fileName)) {
      throw new Error(`unsafe filename: ${fileName}`);
    }
    const st = await lstat(filePath);
    if (!st.isFile() || st.size === 0) {
      throw new Error(`artifact must be a non-empty regular file: ${filePath}`);
    }
    const { size, sha256, cid } = await hashFile(filePath);
    console.error(
      `uploading ${fileName} (${(size / 1024 / 1024).toFixed(1)} MiB)`,
    );
    const blob = await uploadBlob(agent, filePath, size, cid);
    files.push({ fileName, size, sha256, cid, blob });
  }
  const rkey = artifactRkey(version, target);
  const record = {
    $type: CI_ARTIFACT_COLLECTION,
    version,
    commit,
    target,
    createdAt: new Date().toISOString(),
    ...(values["run-url"] && { runUrl: values["run-url"] }),
    files,
  };
  const { data } = await agent.com.atproto.repo.putRecord({
    repo: did,
    collection: CI_ARTIFACT_COLLECTION,
    rkey,
    record,
  });
  process.stdout.write(
    `${JSON.stringify({ uri: data.uri, cid: data.cid, files: files.length })}\n`,
  );
}

async function cmdDownload(values) {
  const { version, commit, out } = values;
  if (!version || !out) {
    throw new Error("download requires --version and --out");
  }
  const pds = values.pds || process.env.SP_CI_PDS || "https://streamplace.com";
  const identifier = values.repo || process.env.SP_CI_IDENTIFIER;
  if (!identifier) {
    throw new Error("download requires --repo or SP_CI_IDENTIFIER");
  }
  const did = await resolveDid(pds, identifier);
  const all = await listAllRecords(pds, did);
  const matching = all.filter((r) => {
    if (r.value?.version !== version) return false;
    if (commit && r.value?.commit !== commit) return false;
    return true;
  });
  if (matching.length === 0) {
    throw new Error(
      `no staged artifacts found for ${version}${commit ? ` at ${commit}` : ""}`,
    );
  }
  const commits = new Set(matching.map((r) => r.value.commit));
  if (commits.size !== 1) {
    throw new Error(
      `conflicting commits for ${version}: ${[...commits].join(", ")}`,
    );
  }

  await mkdir(out, { recursive: true });
  const downloaded = [];
  for (const rec of matching) {
    for (const file of rec.value.files || []) {
      const name = file.fileName;
      if (!SAFE_NAME.test(name) || path.basename(name) !== name) {
        throw new Error(`unsafe staged filename: ${name}`);
      }
      const cid = file.blob?.ref?.$link || file.cid;
      const dest = path.join(out, name);
      const tmp = `${dest}.tmp.${process.pid}`;
      const blobUrl = new URL("/xrpc/com.atproto.sync.getBlob", pds);
      blobUrl.searchParams.set("did", did);
      blobUrl.searchParams.set("cid", cid);
      console.error(
        `downloading ${name} (${(file.size / 1024 / 1024).toFixed(1)} MiB)`,
      );
      const res = await fetch(blobUrl);
      if (!res.ok) {
        throw new Error(`getBlob ${name} (${cid}) failed: HTTP ${res.status}`);
      }
      try {
        await pipeline(
          Readable.fromWeb(res.body),
          createWriteStream(tmp, { mode: 0o644 }),
        );
        const actual = await hashFile(tmp);
        if (
          actual.size !== file.size ||
          actual.cid !== cid ||
          actual.sha256 !== file.sha256
        ) {
          throw new Error(
            `integrity mismatch for ${name}: got ${actual.cid}, expected ${cid}`,
          );
        }
        await rename(tmp, dest);
      } catch (err) {
        await rm(tmp, { force: true });
        throw err;
      }
      downloaded.push({
        target: rec.value.target,
        fileName: name,
        size: file.size,
        sha256: file.sha256,
      });
    }
  }
  process.stdout.write(
    `${JSON.stringify({ version, commit: [...commits][0], targets: matching.map((r) => r.value.target).sort(), files: downloaded }, null, 2)}\n`,
  );
}

async function cmdList(values) {
  const pds = values.pds || process.env.SP_CI_PDS || "https://streamplace.com";
  const identifier = values.repo || process.env.SP_CI_IDENTIFIER;
  if (!identifier) throw new Error("list requires --repo or SP_CI_IDENTIFIER");
  const did = await resolveDid(pds, identifier);
  const records = (await listAllRecords(pds, did)).filter(
    (r) => !values.version || r.value?.version === values.version,
  );
  const summary = records.map((r) => ({
    rkey: r.uri.split("/").at(-1),
    version: r.value?.version,
    commit: r.value?.commit,
    target: r.value?.target,
    createdAt: r.value?.createdAt,
    files: (r.value?.files || []).map((f) => f.fileName),
  }));
  process.stdout.write(`${JSON.stringify(summary, null, 2)}\n`);
}

async function cmdPrune(values) {
  const maxAgeDays = Number(values["max-age-days"] ?? 14);
  const keepVersions = Number(values["keep-versions"] ?? 5);
  const { agent, pds, did } = await loginAgent();
  const records = await listAllRecords(pds, did);
  const toDelete = selectRecordsToPrune(records, { maxAgeDays, keepVersions });
  if (values["dry-run"]) {
    process.stdout.write(
      `${JSON.stringify({ dryRun: true, total: records.length, deleteCount: toDelete.length, delete: toDelete.map((r) => r.uri) }, null, 2)}\n`,
    );
    return;
  }
  for (let i = 0; i < toDelete.length; i += 200) {
    const batch = toDelete.slice(i, i + 200);
    await agent.com.atproto.repo.applyWrites({
      repo: did,
      writes: batch.map((r) => ({
        $type: "com.atproto.repo.applyWrites#delete",
        collection: CI_ARTIFACT_COLLECTION,
        rkey: r.uri.split("/").at(-1),
      })),
    });
  }
  process.stdout.write(
    `${JSON.stringify({ total: records.length, deleted: toDelete.length })}\n`,
  );
}

async function main() {
  const [command, ...rest] = process.argv.slice(2);
  const { values, positionals } = parseArgs({
    args: rest,
    options: {
      version: { type: "string" },
      commit: { type: "string" },
      target: { type: "string" },
      out: { type: "string" },
      pds: { type: "string" },
      repo: { type: "string" },
      "run-url": { type: "string" },
      "max-age-days": { type: "string" },
      "keep-versions": { type: "string" },
      "dry-run": { type: "boolean", default: false },
    },
    allowPositionals: true,
    strict: true,
  });

  if (command === "upload") return cmdUpload(values, positionals);
  if (command === "download") return cmdDownload(values);
  if (command === "list") return cmdList(values);
  if (command === "prune") return cmdPrune(values);
  throw new Error(
    "usage: ci-artifacts.mjs <upload|download|list|prune> [options]",
  );
}

if (
  process.argv[1] &&
  path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)
) {
  main().catch((err) => {
    console.error(`ci-artifacts: ${err.message}`);
    process.exit(1);
  });
}
