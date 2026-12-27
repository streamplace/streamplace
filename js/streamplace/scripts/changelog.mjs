#!/usr/bin/env node
// Terse Conventional Commits changelog generator and workspace version bumper.
import { execFileSync } from "node:child_process";
import { existsSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";

const REPO_ROOT = fileURLToPath(new URL("../../..", import.meta.url));
const SEMVER_TAG_RE = /^v(\d+)\.(\d+)\.(\d+)$/;
const COMMIT_RE = /^([a-z]+)(?:\(([^)]+)\))?(!)?:\s*(.+)$/;
const SECTION_ORDER = [
  ["breaking", "Breaking"],
  ["added", "Added"],
  ["fixed", "Fixed"],
  ["changed", "Changed"],
];

function git(repoRoot, args) {
  return execFileSync("git", ["-C", repoRoot, ...args], {
    encoding: "utf8",
    stdio: ["ignore", "pipe", "pipe"],
  }).trim();
}

export function parseSemver(version) {
  const m = SEMVER_TAG_RE.exec(
    version.startsWith("v") ? version : `v${version}`,
  );
  if (!m) throw new Error(`invalid semver: ${JSON.stringify(version)}`);
  return [Number(m[1]), Number(m[2]), Number(m[3])];
}

export function compareSemver(a, b) {
  const [a0, a1, a2] = parseSemver(a);
  const [b0, b1, b2] = parseSemver(b);
  return a0 - b0 || a1 - b1 || a2 - b2;
}

export function readCurrentVersion(repoRoot = REPO_ROOT) {
  const lerna = JSON.parse(
    readFileSync(path.join(repoRoot, "lerna.json"), "utf8"),
  );
  if (!lerna.version) throw new Error("lerna.json missing version");
  return `v${lerna.version.replace(/^v/, "")}`;
}

export function latestReleaseTag(repoRoot = REPO_ROOT, ref = "HEAD") {
  const raw = git(repoRoot, ["tag", "--merged", ref, "--list", "v*"]);
  const tags = raw
    .split("\n")
    .map((t) => t.trim())
    .filter((t) => SEMVER_TAG_RE.test(t))
    .sort((a, b) => compareSemver(b, a));
  return tags[0];
}

export function listCommitsSince(repoRoot = REPO_ROOT, sinceTag, ref = "HEAD") {
  const range = sinceTag ? `${sinceTag}..${ref}` : ref;
  const raw = git(repoRoot, [
    "log",
    range,
    "--no-merges",
    "--format=%H%x1f%s%x1f%b%x1e",
  ]);
  if (!raw) return [];
  return raw
    .split("\x1e")
    .map((entry) => entry.trim())
    .filter(Boolean)
    .map((entry) => {
      const [sha, subject = "", body = ""] = entry.split("\x1f");
      return { sha: sha.trim(), subject: subject.trim(), body: body.trim() };
    });
}

export function classifyCommit({ sha, subject, body }) {
  if (/^chore:\s*release\s+v?\d+\.\d+\.\d+/i.test(subject)) return null;
  if (/^v\d+\.\d+\.\d+$/.test(subject)) return null;

  const breakingBody = /^BREAKING[ -]CHANGE:/m.test(body);
  const m = COMMIT_RE.exec(subject);
  if (!m) {
    return {
      section: breakingBody ? "breaking" : "changed",
      breaking: breakingBody,
      scope: undefined,
      summary: subject,
      sha,
    };
  }
  const [, type, scope, bang, desc] = m;
  const breaking = Boolean(bang) || breakingBody;
  if (breaking) {
    return { section: "breaking", breaking: true, scope, summary: desc, sha };
  }
  if (type === "feat") {
    return { section: "added", breaking: false, scope, summary: desc, sha };
  }
  if (type === "fix") {
    return { section: "fixed", breaking: false, scope, summary: desc, sha };
  }
  if (type === "perf" || type === "refactor" || type === "revert") {
    return { section: "changed", breaking: false, scope, summary: desc, sha };
  }
  // Skip internal chore/ci/docs/test/build/style unless breaking.
  return null;
}

export function nextVersionFrom(baseVersion, entries) {
  const [major, minor, patch] = parseSemver(baseVersion);
  const hasBreaking = entries.some((e) => e.breaking);
  if (hasBreaking) {
    return major === 0 ? `v0.${minor + 1}.0` : `v${major + 1}.0.0`;
  }
  return `v${major}.${minor}.${patch + 1}`;
}

export function formatReleaseNotes(entries) {
  const groups = new Map(SECTION_ORDER.map(([key]) => [key, []]));
  const seen = new Set();
  for (const entry of entries) {
    if (!entry) continue;
    const prefix = entry.scope ? `**${entry.scope}:** ` : "";
    const line = `- ${prefix}${entry.summary.replace(/\s+/g, " ").trim()}`;
    if (seen.has(line)) continue;
    seen.add(line);
    groups.get(entry.section)?.push(line);
  }
  const parts = [];
  for (const [key, title] of SECTION_ORDER) {
    const items = groups.get(key);
    if (!items || items.length === 0) continue;
    parts.push(`### ${title}\n\n${items.join("\n")}`);
  }
  if (parts.length === 0) {
    return "### Changed\n\n- Maintenance and internal updates.";
  }
  return parts.join("\n\n");
}

export function computeNextRelease({
  repoRoot = REPO_ROOT,
  ref = "HEAD",
  versionOverride,
} = {}) {
  const currentVersion = readCurrentVersion(repoRoot);
  const lastTag = latestReleaseTag(repoRoot, ref);
  const commits = listCommitsSince(repoRoot, lastTag, ref);
  const entries = commits.map(classifyCommit).filter(Boolean);
  const baseVersion =
    lastTag && compareSemver(currentVersion, lastTag) > 0
      ? lastTag
      : currentVersion;
  const nextVersion = versionOverride
    ? versionOverride.startsWith("v")
      ? versionOverride
      : `v${versionOverride}`
    : nextVersionFrom(baseVersion, entries);
  parseSemver(nextVersion);

  const readyToStage = Boolean(
    lastTag && compareSemver(currentVersion, lastTag) > 0,
  );
  const needsReleasePR = !readyToStage && commits.length > 0;

  return {
    currentVersion,
    latestTag: lastTag ?? null,
    commitsSinceTag: commits.length,
    readyToStage,
    needsReleasePR,
    nextVersion: readyToStage ? currentVersion : nextVersion,
    notes: formatReleaseNotes(entries),
  };
}

export function prependChangelog(
  existing,
  { version, date = new Date().toISOString().slice(0, 10), notes },
) {
  const header =
    "# Changelog\n\nTerse user-visible changes per release. See README.md and AGENTS.md.\n";
  const body = (existing || header).trimStart();
  const heading = `## ${version} (${date})`;
  const section = `${heading}\n\n${notes.trim()}\n`;

  // Replace existing section for the same version if re-running on a release branch.
  const escaped = version.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const existingSection = new RegExp(
    `^## ${escaped}(?:\\s*\\([^)]*\\))?\\n[\\s\\S]*?(?=^## |$(?!\\n))`,
    "m",
  );
  if (existingSection.test(body)) {
    return body.replace(existingSection, `${section}\n`).trimEnd() + "\n";
  }

  const firstRelease = body.search(/^## /m);
  if (firstRelease === -1) {
    return `${body.trimEnd()}\n\n${section}`;
  }
  return `${body.slice(0, firstRelease).trimEnd()}\n\n${section}\n${body.slice(firstRelease).trimEnd()}\n`;
}

export function extractVersionNotes(changelogText, version) {
  const v = version.startsWith("v") ? version : `v${version}`;
  const escaped = v.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const re = new RegExp(
    `^## ${escaped}(?:\\s*\\([^)]*\\))?\\n([\\s\\S]*?)(?=^## |$(?!\\n))`,
    "m",
  );
  const m = re.exec(changelogText);
  return m ? m[1].trim() : undefined;
}

export function bumpWorkspaceVersions(repoRoot, version) {
  const bare = version.replace(/^v/, "");
  parseSemver(version);

  const lernaPath = path.join(repoRoot, "lerna.json");
  const lerna = JSON.parse(readFileSync(lernaPath, "utf8"));
  lerna.version = bare;
  writeFileSync(lernaPath, `${JSON.stringify(lerna, null, 2)}\n`, "utf8");

  const jsDir = path.join(repoRoot, "js");
  for (const entry of readdirSync(jsDir).sort()) {
    const pkgPath = path.join(jsDir, entry, "package.json");
    if (!existsSync(pkgPath)) continue;
    const pkg = JSON.parse(readFileSync(pkgPath, "utf8"));
    if (typeof pkg.version === "string") {
      pkg.version = bare;
      writeFileSync(pkgPath, `${JSON.stringify(pkg, null, 2)}\n`, "utf8");
    }
  }
}

function runCli() {
  const { values } = parseArgs({
    options: {
      extract: { type: "string" },
      next: { type: "boolean", default: false },
      apply: { type: "boolean", default: false },
      "check-pending": { type: "boolean", default: false },
      version: { type: "string" },
      ref: { type: "string", default: "HEAD" },
      file: { type: "string", default: path.join(REPO_ROOT, "CHANGELOG.md") },
      "repo-root": { type: "string", default: REPO_ROOT },
    },
    strict: true,
  });

  if (values.extract) {
    if (!existsSync(values.file)) {
      throw new Error(`changelog not found: ${values.file}`);
    }
    const notes = extractVersionNotes(
      readFileSync(values.file, "utf8"),
      values.extract,
    );
    if (!notes) {
      throw new Error(`no changelog section found for ${values.extract}`);
    }
    process.stdout.write(`${notes}\n`);
    return;
  }

  const info = computeNextRelease({
    repoRoot: values["repo-root"],
    ref: values.ref,
    versionOverride: values.version,
  });

  if (values["check-pending"] || values.next) {
    process.stdout.write(`${JSON.stringify(info, null, 2)}\n`);
    return;
  }

  if (values.apply) {
    bumpWorkspaceVersions(values["repo-root"], info.nextVersion);
    const existing = existsSync(values.file)
      ? readFileSync(values.file, "utf8")
      : "";
    const updated = prependChangelog(existing, {
      version: info.nextVersion,
      notes: info.notes,
    });
    writeFileSync(values.file, updated, "utf8");
    process.stdout.write(`${JSON.stringify(info, null, 2)}\n`);
    return;
  }

  throw new Error(
    "specify one of --extract VERSION, --next, --check-pending, or --apply",
  );
}

if (
  process.argv[1] &&
  path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)
) {
  try {
    runCli();
  } catch (err) {
    console.error(`changelog: ${err.message}`);
    process.exit(1);
  }
}
