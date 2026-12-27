#!/usr/bin/env node
// Stages exact-version release deliverables and invokes js/streamplace/scripts/release.mjs.
import { spawn } from "node:child_process";
import { createHash } from "node:crypto";
import { createReadStream, readFileSync } from "node:fs";
import {
  copyFile,
  lstat,
  mkdir,
  mkdtemp,
  readdir,
  readFile,
  rm,
} from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import {
  isReleaseBuildHelper,
  releaseProjectForFile,
} from "../js/streamplace/scripts/release-lib.mjs";

const [
  mode,
  directory,
  version,
  commit,
  channel,
  changelog,
  dryRun,
  macHost,
  notesFile,
] = process.argv.slice(2);
const nodePrefix = `streamplace-${version}-`;
const desktopPrefix = `streamplace-desktop-${version}-`;
const required = [
  ...["linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64"].map(
    (target) => `${nodePrefix}${target}.tar.gz`,
  ),
  `${nodePrefix}windows-amd64.zip`,
  ...["amd64", "arm64"].map((arch) => `${nodePrefix}linux-${arch}.deb`),
  ...["debug", "release"].flatMap((flavor) =>
    ["apk", "aab"].map((ext) => `${nodePrefix}android-${flavor}.${ext}`),
  ),
  ...["amd64", "arm64"].flatMap((arch) =>
    ["AppImage", "deb"].map((ext) => `${desktopPrefix}linux-${arch}.${ext}`),
  ),
  `${desktopPrefix}windows-amd64.exe`,
  ...["amd64", "arm64"].flatMap((arch) =>
    ["zip", "dmg"].map((ext) => `${desktopPrefix}darwin-${arch}.${ext}`),
  ),
];
const ios = `${nodePrefix}ios-release.xcarchive.tar.gz`;
const sidecar = `${desktopPrefix}windows-amd64.nupkg.sha1`;
const known = new Set([...required, ios]);
const isNupkg = (name) =>
  name.startsWith(`${desktopPrefix}windows-amd64.`) &&
  /^[0-9a-f]{40}\.nupkg$/.test(
    name.slice(`${desktopPrefix}windows-amd64.`.length),
  );
const isHelper = (name) => isReleaseBuildHelper(name, version);
const isMatching = (name) => Boolean(releaseProjectForFile(name, version));
const fail = (message) => {
  throw new Error(message);
};

async function digest(file, algorithm) {
  const hash = createHash(algorithm);
  for await (const chunk of createReadStream(file)) hash.update(chunk);
  return hash.digest("hex");
}

function isDeliverable(name) {
  if (typeof name !== "string" || path.basename(name) !== name)
    fail(`invalid package filename: ${JSON.stringify(name)}`);
  if (isHelper(name)) return false;
  if (!isMatching(name))
    fail(`unexpected file in release package: ${JSON.stringify(name)}`);
  if (!known.has(name) && !isNupkg(name))
    fail(`unknown release deliverable: ${name}`);
  return true;
}

async function stage(source, destination) {
  const names = (await readdir(source)).sort();
  let selectedNupkg;
  if (names.includes(sidecar)) {
    const sum = (await readFile(path.join(source, sidecar), "utf8")).trim();
    if (!/^[0-9a-f]{40}$/.test(sum))
      fail("invalid Windows nupkg SHA-1 sidecar");
    selectedNupkg = `${desktopPrefix}windows-amd64.${sum}.nupkg`;
    if (!names.includes(selectedNupkg))
      fail("Windows nupkg named by sidecar is missing");
    if ((await digest(path.join(source, selectedNupkg), "sha1")) !== sum)
      fail("Windows nupkg does not match its SHA-1 sidecar");
  }
  const staged = new Set();
  for (const name of names) {
    if (!isMatching(name) || isHelper(name)) continue;
    if (!known.has(name) && !isNupkg(name))
      fail(`unknown release deliverable: ${name}`);
    if (isNupkg(name) && selectedNupkg && name !== selectedNupkg) continue;
    if (mode === "build" && name === ios && !macHost) continue;
    const file = path.join(source, name);
    const stat = await lstat(file);
    if (!stat.isFile() || stat.size === 0)
      fail(`release deliverable is not a nonempty regular file: ${name}`);
    await copyFile(file, path.join(destination, name));
    staged.add(name);
  }
  validateDeliverables(staged, mode === "build" && Boolean(macHost));
  if (!staged.has(ios))
    console.error("iOS skipped: no iOS archive present in artifacts.");
}

function validateDeliverables(names, requireIos = false) {
  const missing = required.filter((name) => !names.has(name));
  if (requireIos && !names.has(ios)) missing.push(ios);
  if (missing.length)
    fail(`missing required release deliverables:\n  ${missing.join("\n  ")}`);
  if ([...names.keys()].filter(isNupkg).length !== 1)
    fail("expected exactly one current Windows nupkg");
}

let temporary;
async function main() {
  if (mode === "check") {
    const names = readFileSync(0, "utf8").replace(/\n$/, "").split("\n");
    const files = new Set(names.filter(isDeliverable));
    validateDeliverables(files);
    console.log(`Release package: ${files.size} deliverables`);
    return;
  }
  temporary = await mkdtemp(path.join(tmpdir(), "streamplace-release-"));
  const source = path.resolve(directory);
  const artifacts = path.join(temporary, "artifacts");
  await mkdir(artifacts);
  await stage(source, artifacts);
  const args = [
    "js/streamplace/scripts/release.mjs",
    "--artifacts",
    artifacts,
    "--version",
    version,
    "--commit",
    commit,
    "--channel",
    channel,
  ];
  if (changelog) args.push("--changelog", changelog);
  if (notesFile) args.push("--notes-file", notesFile);
  if (dryRun === "1") args.push("--dry-run");
  const child = spawn(process.execPath, args, { stdio: "inherit" });
  const code = await new Promise((resolve, reject) => {
    child.on("error", reject);
    child.on("exit", (status, signal) => resolve(signal ? 1 : status));
  });
  process.exitCode = code;
}

try {
  await main();
} catch (error) {
  console.error(`release-atproto: ${error.message}`);
  process.exitCode = 1;
} finally {
  if (temporary) await rm(temporary, { recursive: true, force: true });
}
