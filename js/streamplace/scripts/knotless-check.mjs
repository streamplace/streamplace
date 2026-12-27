#!/usr/bin/env node
// Writes a dev.knotless.check record to the CI runner's ATProto repo so GitHub
// Actions runs report their live status natively on Knotless commits and PRs.
import { AtpAgent } from "@atproto/api";
import { parseArgs } from "node:util";
import {
  buildCheckRecord,
  checkRkey,
  KNOTLESS_CHECK,
  KNOTLESS_REPO,
} from "./knotless-lib.mjs";

const DEFAULT_OWNER_DID = "did:plc:rbvrr34edl5ddpuwcubjiost";
const DEFAULT_OWNER_PDS = "https://streamplace.com";
const DEFAULT_REPO_NAME = "streamplace";

const { values } = parseArgs({
  options: {
    workflow: { type: "string" },
    status: { type: "string" },
    ref: { type: "string" },
    commit: { type: "string" },
    pull: { type: "string" },
    "base-commit": { type: "string" },
    "owner-did": {
      type: "string",
      default: process.env.KNOTLESS_OWNER_DID || DEFAULT_OWNER_DID,
    },
    "owner-pds": {
      type: "string",
      default: process.env.KNOTLESS_OWNER_PDS || DEFAULT_OWNER_PDS,
    },
    "repo-name": {
      type: "string",
      default: process.env.KNOTLESS_REPO_NAME || DEFAULT_REPO_NAME,
    },
    "repo-key": { type: "string" },
    "started-at": { type: "string" },
    "finished-at": { type: "string" },
    "run-url": { type: "string" },
    "log-text": { type: "string" },
    error: { type: "string" },
    "dry-run": { type: "boolean", default: false },
  },
  strict: true,
});

for (const req of ["workflow", "status", "ref", "commit"]) {
  if (!values[req]) {
    console.error(`knotless-check: --${req} is required`);
    process.exit(2);
  }
}

async function resolveRepoKey(ownerPds, ownerDid, repoName) {
  const url = new URL("/xrpc/com.atproto.repo.getRecord", ownerPds);
  url.searchParams.set("repo", ownerDid);
  url.searchParams.set("collection", KNOTLESS_REPO);
  url.searchParams.set("rkey", repoName);
  const res = await fetch(url);
  if (!res.ok) {
    throw new Error(
      `failed to resolve ${ownerDid}/${repoName}: HTTP ${res.status}`,
    );
  }
  const { value } = await res.json();
  if (!value?.key) {
    throw new Error(`dev.knotless.repo/${repoName} has no key`);
  }
  return value.key;
}

async function main() {
  const repoKey =
    values["repo-key"] ||
    (await resolveRepoKey(
      values["owner-pds"],
      values["owner-did"],
      values["repo-name"],
    ));

  const now = new Date().toISOString();
  const startedAt = values["started-at"] || now;
  const terminal = ["success", "failure", "error", "cancelled"].includes(
    values.status,
  );
  const finishedAt = values["finished-at"] || (terminal ? now : undefined);

  const lines = [];
  if (values["run-url"]) lines.push(`GitHub Actions: ${values["run-url"]}`);
  if (values["log-text"]) lines.push(values["log-text"]);

  const rkey = checkRkey({
    ownerDid: values["owner-did"],
    repoKey,
    refOrPull: values.pull || values.ref,
    commit: values.commit,
    baseCommit: values["base-commit"],
    workflow: values.workflow,
  });

  const record = buildCheckRecord({
    ownerDid: values["owner-did"],
    repoName: values["repo-name"],
    repoKey,
    ref: values.ref,
    pull: values.pull,
    commit: values.commit,
    baseCommit: values["base-commit"],
    workflow: values.workflow,
    status: values.status,
    startedAt,
    finishedAt,
    error: values.error,
    logText: lines.join("\n") || undefined,
  });

  if (values["dry-run"]) {
    process.stdout.write(`${JSON.stringify({ rkey, record }, null, 2)}\n`);
    return;
  }

  const pds = process.env.SP_CI_PDS;
  const identifier = process.env.SP_CI_IDENTIFIER;
  const password = process.env.SP_CI_PASSWORD;
  if (!pds || !identifier || !password) {
    console.error(
      "knotless-check: SP_CI_PDS, SP_CI_IDENTIFIER, SP_CI_PASSWORD not set; skipping",
    );
    return;
  }

  const agent = new AtpAgent({ service: pds });
  await agent.login({ identifier, password });
  const { data } = await agent.com.atproto.repo.putRecord({
    repo: agent.did,
    collection: KNOTLESS_CHECK,
    rkey,
    record,
  });
  process.stdout.write(`${data.uri}\n`);
}

main().catch((err) => {
  console.error(`knotless-check: ${err.message}`);
  process.exit(1);
});
