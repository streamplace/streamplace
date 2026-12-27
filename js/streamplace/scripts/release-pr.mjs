#!/usr/bin/env node
// Replicates atmoq's release-plz flow on Knotless:
// - If next's package version is ahead of the latest tag (release PR merged),
//   prints state=ready-to-stage and exits 0.
// - Otherwise, if next has commits since the latest tag, updates/creates a
//   release-plz/next branch on the CI bot's Knotless fork and opens or updates
//   the open dev.knotless.pull targeting stream.place/streamplace:next.
import { AtpAgent } from "@atproto/api";
import { execFileSync } from "node:child_process";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";
import {
  bumpWorkspaceVersions,
  computeNextRelease,
  prependChangelog,
} from "./changelog.mjs";
import { KNOTLESS_PULL, KNOTLESS_REPO } from "./knotless-lib.mjs";

const REPO_ROOT = fileURLToPath(new URL("../../..", import.meta.url));
const RELEASE_BRANCH = "release-plz/next";
const DEFAULT_OWNER = "stream.place";
const DEFAULT_OWNER_DID = "did:plc:rbvrr34edl5ddpuwcubjiost";
const DEFAULT_OWNER_PDS = "https://streamplace.com";
const DEFAULT_REPO = "streamplace";

const { values } = parseArgs({
  options: {
    "base-branch": { type: "string", default: "next" },
    owner: {
      type: "string",
      default: process.env.KNOTLESS_OWNER || DEFAULT_OWNER,
    },
    "owner-did": {
      type: "string",
      default: process.env.KNOTLESS_OWNER_DID || DEFAULT_OWNER_DID,
    },
    "owner-pds": {
      type: "string",
      default: process.env.KNOTLESS_OWNER_PDS || DEFAULT_OWNER_PDS,
    },
    repo: {
      type: "string",
      default: process.env.KNOTLESS_REPO_NAME || DEFAULT_REPO,
    },
    "dry-run": { type: "boolean", default: false },
  },
  strict: true,
});

function run(cmd, args, opts = {}) {
  return execFileSync(cmd, args, {
    cwd: REPO_ROOT,
    encoding: "utf8",
    stdio: ["ignore", "pipe", "inherit"],
    ...opts,
  }).trim();
}

async function getRecord(pds, repo, collection, rkey) {
  const url = new URL("/xrpc/com.atproto.repo.getRecord", pds);
  url.searchParams.set("repo", repo);
  url.searchParams.set("collection", collection);
  url.searchParams.set("rkey", rkey);
  const res = await fetch(url);
  if (res.status === 400 || res.status === 404) return null;
  if (!res.ok)
    throw new Error(`getRecord ${collection}/${rkey}: HTTP ${res.status}`);
  return res.json();
}

async function findOpenReleasePull(
  agent,
  targetDid,
  targetRepoKey,
  baseBranch,
) {
  let cursor;
  for (;;) {
    const { data } = await agent.com.atproto.repo.listRecords({
      repo: agent.did,
      collection: KNOTLESS_PULL,
      limit: 100,
      cursor,
    });
    for (const rec of data.records || []) {
      const v = rec.value;
      if (
        v?.repo?.key === targetRepoKey &&
        v?.repo?.uri?.startsWith(`at://${targetDid}/`) &&
        v?.base === baseBranch &&
        v?.head?.branch === RELEASE_BRANCH
      ) {
        // Check if this pull already has a closed/merged state record in our repo.
        const states = await agent.com.atproto.repo.listRecords({
          repo: agent.did,
          collection: "dev.knotless.state",
          limit: 100,
        });
        const closed = (states.data.records || []).some(
          (s) => s.value?.subject === rec.uri && s.value?.state !== "open",
        );
        if (!closed) return rec;
      }
    }
    if (!data.cursor || (data.records || []).length === 0) return null;
    cursor = data.cursor;
  }
}

async function main() {
  const info = computeNextRelease({ repoRoot: REPO_ROOT });
  if (info.readyToStage) {
    process.stdout.write(
      `${JSON.stringify({ state: "ready-to-stage", version: info.currentVersion, latestTag: info.latestTag })}\n`,
    );
    return;
  }
  if (!info.needsReleasePR) {
    process.stdout.write(
      `${JSON.stringify({ state: "up-to-date", version: info.currentVersion, latestTag: info.latestTag })}\n`,
    );
    return;
  }

  const title = `chore: release ${info.nextVersion}`;
  const body = [
    `Bumps workspace versions to \`${info.nextVersion}\` and updates \`CHANGELOG.md\`.`,
    "",
    "Merging this PR stages all unsigned build artifacts to the CI ATProto repo.",
    `Then sign and publish from Jumbotron with \`make jumbotron-release VERSION=${info.nextVersion}\`.`,
    "",
    info.notes,
  ].join("\n");

  if (values["dry-run"]) {
    process.stdout.write(
      `${JSON.stringify({ state: "dry-run-pr", version: info.nextVersion, title, body }, null, 2)}\n`,
    );
    return;
  }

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

  const targetRepo = await getRecord(
    values["owner-pds"],
    values["owner-did"],
    KNOTLESS_REPO,
    values.repo,
  );
  if (!targetRepo?.value?.key) {
    throw new Error(
      `target Knotless repo ${values.owner}/${values.repo} not found`,
    );
  }

  // Ensure CI bot has a Knotless fork repo to push release-plz/next into.
  let forkRepo = await getRecord(pds, agent.did, KNOTLESS_REPO, values.repo);
  if (!forkRepo) {
    run(
      "knotless",
      ["repo", "fork", `knotless://${values.owner}/${values.repo}`],
      {
        env: {
          ...process.env,
          KNOTLESS_IDENTIFIER: identifier,
          KNOTLESS_PASSWORD: password,
        },
      },
    );
    forkRepo = await getRecord(pds, agent.did, KNOTLESS_REPO, values.repo);
  }

  run("git", ["checkout", "-B", RELEASE_BRANCH]);
  bumpWorkspaceVersions(REPO_ROOT, info.nextVersion);
  const changelogPath = path.join(REPO_ROOT, "CHANGELOG.md");
  const existing = existsSync(changelogPath)
    ? readFileSync(changelogPath, "utf8")
    : "";
  writeFileSync(
    changelogPath,
    prependChangelog(existing, {
      version: info.nextVersion,
      notes: info.notes,
    }),
    "utf8",
  );

  run("git", ["config", "user.name", "streamplace-ci"]);
  run("git", ["config", "user.email", "ci@stream.place"]);
  run("git", ["add", "lerna.json", "CHANGELOG.md", "js"]);
  run("git", ["commit", "-m", title]);

  const forkUrl = `knotless://${identifier}/${values.repo}`;
  run(
    "git",
    [
      "push",
      "--force",
      forkUrl,
      `${RELEASE_BRANCH}:refs/heads/${RELEASE_BRANCH}`,
    ],
    {
      env: {
        ...process.env,
        KNOTLESS_IDENTIFIER: identifier,
        KNOTLESS_PASSWORD: password,
      },
    },
  );

  const existingPull = await findOpenReleasePull(
    agent,
    values["owner-did"],
    targetRepo.value.key,
    values["base-branch"],
  );
  const now = new Date().toISOString();
  if (existingPull) {
    const rkey = existingPull.uri.split("/").at(-1);
    await agent.com.atproto.repo.putRecord({
      repo: agent.did,
      collection: KNOTLESS_PULL,
      rkey,
      record: {
        ...existingPull.value,
        title,
        body,
        updatedAt: now,
      },
    });
    process.stdout.write(
      `${JSON.stringify({ state: "pr-updated", version: info.nextVersion, pull: existingPull.uri })}\n`,
    );
    return;
  }

  const { data: created } = await agent.com.atproto.repo.createRecord({
    repo: agent.did,
    collection: KNOTLESS_PULL,
    record: {
      $type: KNOTLESS_PULL,
      repo: {
        uri: `at://${values["owner-did"]}/${KNOTLESS_REPO}/${values.repo}`,
        key: targetRepo.value.key,
      },
      base: values["base-branch"],
      head: {
        repo: {
          uri: `at://${agent.did}/${KNOTLESS_REPO}/${values.repo}`,
          key: forkRepo.value.key,
        },
        branch: RELEASE_BRANCH,
      },
      title,
      body,
      createdAt: now,
    },
  });
  process.stdout.write(
    `${JSON.stringify({ state: "pr-created", version: info.nextVersion, pull: created.uri })}\n`,
  );
}

main().catch((err) => {
  console.error(`release-pr: ${err.message}`);
  process.exit(1);
});
