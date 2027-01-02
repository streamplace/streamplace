#!/usr/bin/env node
// Compute the CI build & E2E execution plan from git diff and optional PR directives.
// Zero external dependencies so the GitHub Actions `plan` job runs in seconds before pnpm install.
//
// PR descriptions (or commit messages) may include an optional directive block:
//   <!-- sp-e2e: focused -->
//   <!-- sp-e2e: full -->
//   <!-- sp-e2e: web=flows/chat-facets.spec.ts,flows/smoke.spec.ts maestro=logged-in/chat-facets.yaml -->
// Supported flags inside <!-- sp-e2e: ... -->:
//   full, focused, av1, no-av1, fmp4, no-fmp4, alt-pds, no-alt-pds, upstream, no-upstream, edge, no-edge,
//   web, no-web, android, no-android, desktop, no-desktop, ios, no-ios, safari, no-safari, cross, no-cross.

import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

// Empirical standalone CI durations (seconds) used for LPT shard bin-packing.
// Unlisted or newly added spec/flow files default to DEFAULT_WEB_WEIGHT / DEFAULT_MAESTRO_WEIGHT.
const WEB_SPEC_WEIGHTS = {
  "flows/dvr-redaction.spec.ts": 230,
  "flows/service-worker.spec.ts": 165,
  "flows/header-user-search.spec.ts": 160,
  "flows/invalid-handle.spec.ts": 125,
  "flows/not-found.spec.ts": 100,
  "flows/player-breakpoints.spec.ts": 80,
  "flows/player-viewport.spec.ts": 75,
  "flows/lazy-navigation.spec.ts": 70,
  "flows/prelive-playback.spec.ts": 55,
  "flows/clipping.spec.ts": 55,
  "flows/captions.spec.ts": 55,
  "flows/vod-start-time.spec.ts": 50,
  "flows/stream.spec.ts": 46,
  "flows/best-effort-recording.spec.ts": 45,
  "flows/pronouns.spec.ts": 41,
  "flows/user-search.spec.ts": 35,
  "flows/chat-timezone.spec.ts": 34,
  "flows/bootstrap.spec.ts": 33,
  "flows/chat-wheel-scroll.spec.ts": 27,
  "flows/auto-publish-vods.spec.ts": 27,
  "flows/player-volume.spec.ts": 26,
  "flows/vod-transfer.spec.ts": 26,
  "flows/about-link.spec.ts": 23,
  "flows/private-space.spec.ts": 22,
  "flows/desktop.spec.ts": 20,
  "flows/chat-long-handle.spec.ts": 19,
  "flows/chat-select.spec.ts": 18,
  "flows/branding-favicons.spec.ts": 17,
  "flows/chat-popout.spec.ts": 17,
  "flows/syndication.spec.ts": 17,
  "flows/push.spec.ts": 17,
  "flows/oauth-login.spec.ts": 13,
  "flows/oauth-scopes.spec.ts": 14,
  "flows/vod-multitrack.spec.ts": 11,
  "flows/bootstrap-branding.spec.ts": 11,
  "flows/autoplay-blocked.spec.ts": 10,
  "flows/stream-reconnect.spec.ts": 10,
  "flows/chat-facets.spec.ts": 10,
  "flows/follow-control.spec.ts": 9,
  "flows/tabs.spec.ts": 9,
  "flows/vod.spec.ts": 90,
  "flows/live-clip.spec.ts": 8,
  "flows/smoke.spec.ts": 8,
  "flows/go-live.spec.ts": 8,
  "flows/login-typeahead.spec.ts": 4,
  "flows/websocket-authors.spec.ts": 3,
  "flows/atproto-did.spec.ts": 2,
};
const DEFAULT_WEB_WEIGHT = 18;

// Specs skipped during default H.264 single-station/multi-station WHIP runs;
// they run in dedicated variant/upstream passes.
const VARIANT_ONLY_WEB_SPECS = new Set([
  "flows/audio-stems.spec.ts",
  "flows/av1.spec.ts",
  "flows/upstream-station.spec.ts",
]);

// Specs run through js/edge's worker: shell and assets, load sequence, chunks,
// proxied websockets, shell updates, page heads and playback.
const EDGE_WEB_SPECS = [
  "flows/smoke.spec.ts",
  "flows/bootstrap.spec.ts",
  "flows/tabs.spec.ts",
  "flows/lazy-navigation.spec.ts",
  "flows/websocket-authors.spec.ts",
  "flows/stream-reconnect.spec.ts",
  "flows/service-worker.spec.ts",
  "flows/link-card.spec.ts",
  "flows/vod.spec.ts",
];

const MAESTRO_FLOW_WEIGHTS = {
  "logged-out/user-search.yaml": 70,
  "logged-out/audio-stems.yaml": 68,
  "logged-out/invalid-handle.yaml": 60,
  "logged-out/follow-control.yaml": 38,
  "logged-out/prelive-hidden.yaml": 37,
  "logged-out/vod.yaml": 55,
  "logged-out/tabs.yaml": 22,
  "logged-out/not-found.yaml": 21,
  "logged-out/best-effort-recording.yaml": 20,
  "logged-out/lazy-navigation.yaml": 20,
  "logged-out/profile-pronouns.yaml": 18,
  "logged-out/stream.yaml": 16,
  "logged-out/smoke.yaml": 10,
  "logged-in/prelive-elsewhere.yaml": 137,
  "logged-in/chat-submit.yaml": 100,
  "logged-in/chat-profile.yaml": 99,
  "logged-in/private-space.yaml": 79,
  "logged-in/chat-reply.yaml": 75,
  "logged-in/chat-timezone.yaml": 63,
  "logged-in/auto-publish-vods.yaml": 57,
  "logged-in/chat-facets.yaml": 55,
};
const DEFAULT_MAESTRO_WEIGHT = 45;

const VARIANT_ONLY_MAESTRO_FLOWS = new Set([
  "logged-out/av1.yaml",
  "logged-in/upstream-station.yaml",
]);

// Non-empty placeholder so GitHub Actions `fromJson(...)` never sees `{"include": []}`
// even when the job's `if:` condition evaluates to false.
const SKIP_MATRIX = { include: [{ name: "skip", slug: "skip", mode: "skip" }] };

export function parseDirectives(text = "") {
  const result = {
    full: false,
    focused: false,
    webPatterns: null,
    maestroPatterns: null,
    flags: new Set(),
  };
  if (!text) return result;
  if (/\[(?:ci|e2e)[ -]full\]/i.test(text)) {
    result.full = true;
  }
  const commentRe = /<!--\s*sp-e2e\s*:([\s\S]*?)-->/gi;
  let match;
  while ((match = commentRe.exec(text)) !== null) {
    const tokens = match[1].trim().split(/\s+/).filter(Boolean);
    for (const raw of tokens) {
      const lower = raw.toLowerCase();
      if (lower === "full") {
        result.full = true;
      } else if (lower === "focused") {
        result.focused = true;
      } else if (lower === "auto") {
        result.full = false;
        result.focused = false;
      } else if (lower.startsWith("web=")) {
        const val = raw.slice(4).trim();
        if (val.toLowerCase() === "none") {
          result.flags.add("no-web");
        } else {
          result.webPatterns = val
            .split(",")
            .map((s) => s.trim())
            .filter(Boolean);
        }
      } else if (lower.startsWith("maestro=")) {
        const val = raw.slice(8).trim();
        if (val.toLowerCase() === "none") {
          result.flags.add("no-android");
        } else {
          result.maestroPatterns = val
            .split(",")
            .map((s) => s.trim())
            .filter(Boolean);
        }
      } else {
        result.flags.add(lower);
      }
    }
  }
  return result;
}

function globToRegExp(pattern) {
  const escaped = pattern
    .replace(/[.+^${}()|[\]\\]/g, "\\$&")
    .replace(/\*/g, ".*")
    .replace(/\?/g, ".");
  return new RegExp(`^${escaped}$`);
}

function matchPatterns(candidates, patterns, prefixToStrip) {
  const matched = new Set();
  for (const raw of patterns) {
    let norm = raw.replace(/^\.\//, "");
    if (prefixToStrip && norm.startsWith(prefixToStrip)) {
      norm = norm.slice(prefixToStrip.length);
    }
    if (
      prefixToStrip === "js/e2e-web/" &&
      !norm.startsWith("flows/") &&
      !norm.includes("/")
    ) {
      norm = `flows/${norm}`;
    }
    const re = globToRegExp(norm);
    for (const c of candidates) {
      if (re.test(c)) matched.add(c);
    }
  }
  return [...matched].sort();
}

function discoverWebSpecs(repoRoot) {
  const flowsDir = path.join(repoRoot, "js/e2e-web/flows");
  if (!fs.existsSync(flowsDir)) return [];
  return fs
    .readdirSync(flowsDir)
    .filter((f) => f.endsWith(".spec.ts"))
    .sort()
    .map((f) => `flows/${f}`);
}

function discoverMaestroFlows(repoRoot) {
  const out = [];
  for (const phase of ["logged-out", "logged-in"]) {
    const dir = path.join(repoRoot, ".maestro", phase);
    if (!fs.existsSync(dir)) continue;
    for (const f of fs.readdirSync(dir).sort()) {
      if (f.endsWith(".yaml")) out.push(`${phase}/${f}`);
    }
  }
  return out;
}

function packIntoBuckets(items, bucketCount, weightFn, seed = []) {
  const k = Math.max(1, Math.min(bucketCount, items.length + seed.length));
  const buckets = Array.from({ length: k }, (_, i) => ({
    total: (seed[i] ?? []).reduce((acc, item) => acc + weightFn(item), 0),
    items: [...(seed[i] ?? [])],
  }));
  const ordered = [...items].sort((a, b) => {
    const diff = weightFn(b) - weightFn(a);
    return diff !== 0 ? diff : a.localeCompare(b);
  });
  for (const item of ordered) {
    buckets.sort((a, b) => a.total - b.total);
    buckets[0].items.push(item);
    buckets[0].total += weightFn(item);
  }
  return buckets
    .filter((b) => b.items.length > 0)
    .map((b) => ({
      total: b.total,
      items: b.items.sort(),
    }));
}

function inspectWebTopology(repoRoot, specs) {
  let usesPeers = false;
  let usesPrelive = false;
  for (const spec of specs) {
    const fullPath = path.join(repoRoot, "js/e2e-web", spec);
    if (!fs.existsSync(fullPath)) continue;
    const src = fs.readFileSync(fullPath, "utf8");
    if (/SERVER[23]_(?:INTERNAL_)?URL/.test(src)) usesPeers = true;
    if (/PRELIVE_ACCOUNT/.test(src)) usesPrelive = true;
  }
  return {
    singleStation: !usesPeers && !usesPrelive,
    noPeers: !usesPeers && usesPrelive,
  };
}

function isDocOrMeta(f) {
  return (
    f.startsWith("docs/") ||
    f.startsWith("js/docs/") ||
    f.startsWith(".claude/") ||
    f.startsWith(".github/ISSUE_TEMPLATE/") ||
    f.endsWith(".md") ||
    f === "LICENSE"
  );
}

function isCiInfra(f) {
  return (
    f === ".github/workflows/build.yaml" ||
    f === "Makefile" ||
    f === "meson.build" ||
    f.startsWith("docker/build.Dockerfile") ||
    f === "docker/sources.list" ||
    f.startsWith("pkg/cmd/e2e") ||
    f === "hack/lib/e2e-harness.sh" ||
    f.startsWith("hack/ci-") ||
    f === ".ci/dockerfile-hash.yaml"
  );
}

function isNativeOrBackend(f) {
  return (
    f.startsWith("pkg/") ||
    f.startsWith("cmd/") ||
    f.startsWith("rust/") ||
    f.startsWith("subprojects/") ||
    f.startsWith("lexicons/") ||
    f.startsWith("util/") ||
    f === "go.mod" ||
    f === "go.sum" ||
    f === "Cargo.toml" ||
    f === "Cargo.lock"
  );
}

function isSharedFrontend(f) {
  return (
    f.startsWith("js/components/") ||
    f.startsWith("js/streamplace/") ||
    f.startsWith("js/core/") ||
    f.startsWith("js/i18n/") ||
    f.startsWith("js/brand/") ||
    f === "package.json" ||
    f === "pnpm-lock.yaml" ||
    f === "pnpm-workspace.yaml"
  );
}

function isExpoAppShared(f) {
  return (
    f.startsWith("js/app/") &&
    !f.startsWith("js/app/ios/") &&
    !f.startsWith("js/app/android/") &&
    !f.startsWith("js/app/maestro/")
  );
}

function isIosOnly(f) {
  return (
    f.startsWith("js/app/ios/") ||
    f.startsWith("js/app/maestro/") ||
    f === "hack/ios-smoke.sh" ||
    f === "hack/lib/e2e-ios.sh"
  );
}

function isIosNativeConfig(f) {
  return (
    f === "js/app/app.config.ts" ||
    f === "js/app/package.json" ||
    f === "pnpm-lock.yaml" ||
    f.startsWith("js/config-react-native-webrtc/") ||
    f.startsWith("js/app/ios/")
  );
}

function isAndroidOnly(f) {
  return f.startsWith("js/app/android/");
}

function isViteWebOnly(f) {
  return f.startsWith("js/web/");
}

function isEdge(f) {
  return f.startsWith("js/edge/");
}

function isDesktopOrObs(f) {
  return (
    f.startsWith("js/desktop/") ||
    f.startsWith("obs-plugin/") ||
    f.startsWith("js/e2e-web/desktop/") ||
    f === "js/e2e-web/playwright.desktop.config.ts" ||
    f === "hack/e2e-desktop-local.sh"
  );
}

function isVodBenchFile(f) {
  return (
    f.startsWith("js/vod-poc/") ||
    f.startsWith("js/e2e-web/bench/") ||
    f === "js/e2e-web/playwright.bench.config.ts" ||
    f === "hack/vod-poc-local.sh"
  );
}

function isWebE2eFile(f) {
  return (
    (f.startsWith("js/e2e-web/") &&
      !f.startsWith("js/e2e-web/desktop/") &&
      !f.startsWith("js/e2e-web/safari/") &&
      !f.startsWith("js/e2e-web/bench/") &&
      f !== "js/e2e-web/playwright.bench.config.ts") ||
    f === "hack/e2e-web-local.sh"
  );
}

function isMaestroFile(f) {
  return (
    f.startsWith(".maestro/") ||
    f === "hack/e2e-local.sh" ||
    f === "hack/maestro-config.sh"
  );
}

function isSafariFile(f) {
  return (
    f.startsWith("js/e2e-web/safari/") ||
    f === "hack/e2e-safari-local.sh" ||
    f === "hack/e2e-https-macos.sh"
  );
}

export function computeCiPlan({
  eventName = "push",
  prBody = "",
  changedFiles = [],
  repoRoot = process.cwd(),
}) {
  const allWebSpecs = discoverWebSpecs(repoRoot);
  const allMaestroFlows = discoverMaestroFlows(repoRoot);
  const directives = parseDirectives(prBody);

  const isPr = eventName === "pull_request" || eventName === "local";
  let full =
    !isPr ||
    directives.full ||
    changedFiles.length === 0 ||
    changedFiles.some(isCiInfra);

  const codeFiles = changedFiles.filter((f) => !isDocOrMeta(f));

  let runGoTests = true;
  let runLinuxArm64 = true;
  let runWindowsAmd64 = true;
  let runWebE2e = true;
  let runAndroidE2e = true;
  let runDesktopE2e = true;
  let runBenchVod = true;
  let runIos = true;
  let runIosArchive = true;
  let runSafariE2e = true;
  let runDarwinArm64 = true;
  let runDarwinAmd64 = true;
  let runDarwinGoTests = true;

  let runAv1 = true;
  let runFmp4 = true;
  let runAltPds = true;
  let runUpstream = true;
  let webEdge = true;

  let selectedWebSpecs = null; // null => all default specs
  let selectedMaestroFlows = null; // null => all default flows
  let reason = full ? "full suite (push/infra/directive)" : "change-impact";

  if (!full) {
    if (codeFiles.length === 0) {
      // Pure docs / markdown / metadata PR.
      reason = "docs/metadata only";
      runGoTests = false;
      runLinuxArm64 = false;
      runWindowsAmd64 = false;
      runWebE2e = false;
      runAndroidE2e = false;
      runDesktopE2e = false;
      runBenchVod = false;
      runIos = false;
      runIosArchive = false;
      runSafariE2e = false;
      runDarwinArm64 = false;
      runDarwinAmd64 = false;
      runDarwinGoTests = false;
      runAv1 = false;
      runFmp4 = false;
      runAltPds = false;
      runUpstream = false;
      webEdge = false;
    } else if (
      codeFiles.every(
        (f) => f.startsWith("js/e2e-web/flows/") && f.endsWith(".spec.ts"),
      )
    ) {
      // Only Playwright spec files changed: run exactly those specs.
      reason = "web e2e spec files only";
      const specs = codeFiles
        .map((f) => f.slice("js/e2e-web/".length))
        .filter((s) => allWebSpecs.includes(s))
        .sort();
      selectedWebSpecs = specs.filter((s) => !VARIANT_ONLY_WEB_SPECS.has(s));
      runAv1 = specs.includes("flows/av1.spec.ts");
      runFmp4 = specs.includes("flows/audio-stems.spec.ts");
      runAltPds = specs.includes("flows/private-space.spec.ts");
      runUpstream = specs.includes("flows/upstream-station.spec.ts");
      webEdge = false;
      runWebE2e =
        selectedWebSpecs.length > 0 ||
        runAv1 ||
        runFmp4 ||
        runAltPds ||
        runUpstream;
      runGoTests = false;
      runLinuxArm64 = false;
      runWindowsAmd64 = false;
      runAndroidE2e = false;
      runDesktopE2e = false;
      runBenchVod = false;
      runIos = false;
      runIosArchive = false;
      runSafariE2e = false;
      runDarwinArm64 = false;
      runDarwinAmd64 = false;
      runDarwinGoTests = false;
    } else if (codeFiles.every(isMaestroFile)) {
      // Only Maestro scenarios/config changed.
      reason = "mobile Maestro files only";
      const touchedSetup = codeFiles.some(
        (f) => f.startsWith(".maestro/setup/") || !f.startsWith(".maestro/"),
      );
      if (!touchedSetup) {
        const flowSet = new Set();
        for (const f of codeFiles) {
          const rel = f.slice(".maestro/".length).replace(/\.js$/, ".yaml");
          if (allMaestroFlows.includes(rel)) flowSet.add(rel);
        }
        const flows = [...flowSet].sort();
        selectedMaestroFlows = flows.filter(
          (fl) => !VARIANT_ONLY_MAESTRO_FLOWS.has(fl),
        );
        runAv1 = flows.includes("logged-out/av1.yaml");
        runAltPds = flows.includes("logged-in/private-space.yaml");
        runUpstream = flows.includes("logged-in/upstream-station.yaml");
        runFmp4 = false;
      } else {
        runAv1 = true;
        runAltPds = true;
        runUpstream = true;
        runFmp4 = false;
      }
      runAndroidE2e = true;
      runGoTests = false;
      runLinuxArm64 = false;
      runWindowsAmd64 = false;
      runWebE2e = false;
      runDesktopE2e = false;
      runBenchVod = false;
      runIos = false;
      runIosArchive = false;
      runSafariE2e = false;
      runDarwinArm64 = false;
      runDarwinAmd64 = false;
      runDarwinGoTests = false;
    } else {
      const hasBackend = codeFiles.some(isNativeOrBackend);
      const hasSharedJs = codeFiles.some(isSharedFrontend);
      const hasAppShared = codeFiles.some(isExpoAppShared);
      const hasIos = codeFiles.some(isIosOnly);
      const hasIosNative = codeFiles.some(isIosNativeConfig);
      const hasAndroid = codeFiles.some(isAndroidOnly);
      const hasViteWeb = codeFiles.some(isViteWebOnly);
      const hasEdge = codeFiles.some(isEdge);
      const hasDesktop = codeFiles.some(isDesktopOrObs);
      const hasWebE2e = codeFiles.some(isWebE2eFile);
      const hasMaestro = codeFiles.some(isMaestroFile);
      const hasSafari = codeFiles.some(isSafariFile);
      const hasVodBench = codeFiles.some(isVodBenchFile);
      const hasObsPlugin = codeFiles.some((f) => f.startsWith("obs-plugin/"));
      const hasUnknown = codeFiles.some(
        (f) =>
          !isNativeOrBackend(f) &&
          !isSharedFrontend(f) &&
          !isExpoAppShared(f) &&
          !isIosOnly(f) &&
          !isAndroidOnly(f) &&
          !isViteWebOnly(f) &&
          !isEdge(f) &&
          !isDesktopOrObs(f) &&
          !isWebE2eFile(f) &&
          !isMaestroFile(f) &&
          !isSafariFile(f) &&
          !isVodBenchFile(f),
      );

      runGoTests = hasBackend || hasUnknown;
      runLinuxArm64 = hasBackend;
      runWindowsAmd64 = hasBackend || hasDesktop;
      runDarwinAmd64 = hasBackend;
      runDarwinGoTests = hasBackend;

      runWebE2e =
        hasBackend ||
        hasSharedJs ||
        hasAppShared ||
        hasViteWeb ||
        hasEdge ||
        hasWebE2e ||
        hasObsPlugin ||
        hasUnknown;

      // Desktop/OBS-only PRs only need desktop.spec.ts on web (when obs-plugin changed).
      if (
        runWebE2e &&
        hasObsPlugin &&
        !hasBackend &&
        !hasSharedJs &&
        !hasAppShared &&
        !hasViteWeb &&
        !hasWebE2e &&
        !hasUnknown
      ) {
        selectedWebSpecs = ["flows/desktop.spec.ts"];
      }
      if (codeFiles.every(isEdge)) selectedWebSpecs = [];

      runAndroidE2e =
        hasBackend ||
        hasSharedJs ||
        hasAppShared ||
        hasAndroid ||
        hasMaestro ||
        hasUnknown;

      runDesktopE2e =
        hasBackend ||
        hasDesktop ||
        codeFiles.some(
          (f) =>
            f.startsWith("js/streamplace/") ||
            f === "package.json" ||
            f === "pnpm-lock.yaml",
        );
      runBenchVod =
        hasVodBench ||
        codeFiles.some((f) =>
          /(?:vod|player|video|pkg\/media\/|pkg\/api\/|pkg\/blob\/|js\/web\/|js\/app\/|js\/components\/|pnpm-lock\.yaml|go\.mod)/i.test(
            f,
          ),
        );

      runIos =
        hasSharedJs ||
        hasAppShared ||
        hasIos ||
        hasIosNative ||
        codeFiles.some((f) => f.startsWith("lexicons/"));
      runIosArchive = hasIosNative;

      const touchesSafariSurface = codeFiles.some((f) =>
        /(?:chat|oauth|login|websocket|pkg\/api\/|pkg\/atproto\/|js\/web\/|safari|pnpm-lock\.yaml|go\.mod)/i.test(
          f,
        ),
      );
      runSafariE2e =
        hasSafari ||
        ((hasBackend || hasSharedJs || hasAppShared || hasViteWeb) &&
          touchesSafariSurface);
      runDarwinArm64 = hasBackend || runSafariE2e;

      runAv1 = codeFiles.some((f) =>
        /(?:pkg\/media\/|pkg\/gst|pkg\/iroh\/|rust\/|subprojects\/|player|video|webrtc|av1|js\/web\/|go\.mod|pnpm-lock\.yaml)/i.test(
          f,
        ),
      );
      runFmp4 = codeFiles.some((f) =>
        /(?:pkg\/media\/|pkg\/gst|pkg\/api\/|obs-plugin\/|ingest|audio|stem|player|js\/web\/|stream\.spec\.ts|go\.mod)/i.test(
          f,
        ),
      );
      runAltPds = codeFiles.some((f) =>
        /(?:pkg\/spaces\/|pkg\/statedb\/|pkg\/atproto\/|pkg\/spxrpc\/|lexicons\/|js\/dev-env\/|private-space|multistream|oauth|go\.mod|pnpm-lock\.yaml)/i.test(
          f,
        ),
      );
      webEdge = codeFiles.some((f) =>
        /(?:js\/edge\/|js\/app\/public\/|pkg\/api\/|pkg\/linking\/|pkg\/spxrpc\/|e2e-web-local|go\.mod|pnpm-lock\.yaml)/i.test(
          f,
        ),
      );
      runUpstream = codeFiles.some((f) =>
        /(?:pkg\/statedb\/|pkg\/atproto\/|pkg\/api\/|pkg\/iroh\/|pkg\/media\/|rust\/|cmd\/|upstream|oauth|login|syndic|go\.mod|pnpm-lock\.yaml)/i.test(
          f,
        ),
      );
    }
  }

  // Keep Web and Android variant choices independent once overrides apply so
  // `web=...` never clears Android variants (and `maestro=...` never clears Web).
  let webAv1 = runAv1;
  let webFmp4 = runFmp4;
  let webAltPds = runAltPds;
  let webUpstream = runUpstream;
  let androidAv1 = runAv1;
  let androidAltPds = runAltPds;
  let androidUpstream = runUpstream;

  // Apply spfeat / PR-body focused mode: run modified/added specs + baseline smoke.
  if (directives.focused && !directives.full) {
    reason = "sp-e2e: focused";
    const changedWebSpecs = changedFiles
      .filter(
        (f) => f.startsWith("js/e2e-web/flows/") && f.endsWith(".spec.ts"),
      )
      .map((f) => f.slice("js/e2e-web/".length))
      .filter((s) => allWebSpecs.includes(s));
    const changedMaestro = changedFiles
      .filter((f) => f.startsWith(".maestro/"))
      .map((f) => f.slice(".maestro/".length).replace(/\.js$/, ".yaml"))
      .filter((f) => allMaestroFlows.includes(f));

    if (runWebE2e) {
      const baseWeb = new Set([
        "flows/smoke.spec.ts",
        "flows/stream.spec.ts",
        ...changedWebSpecs.filter((s) => !VARIANT_ONLY_WEB_SPECS.has(s)),
      ]);
      selectedWebSpecs = [...baseWeb]
        .filter((s) => allWebSpecs.includes(s))
        .sort();
      webAv1 = changedWebSpecs.includes("flows/av1.spec.ts");
      webFmp4 = changedWebSpecs.includes("flows/audio-stems.spec.ts");
      webAltPds = changedWebSpecs.includes("flows/private-space.spec.ts");
      webUpstream = changedWebSpecs.includes("flows/upstream-station.spec.ts");
      webEdge = changedFiles.some(isEdge);
    }
    if (runAndroidE2e) {
      const baseMaestro = new Set([
        "logged-out/smoke.yaml",
        "logged-out/stream.yaml",
        ...changedMaestro.filter((fl) => !VARIANT_ONLY_MAESTRO_FLOWS.has(fl)),
      ]);
      selectedMaestroFlows = [...baseMaestro]
        .filter((fl) => allMaestroFlows.includes(fl))
        .sort();
      androidAv1 = changedMaestro.includes("logged-out/av1.yaml");
      androidAltPds = changedMaestro.includes("logged-in/private-space.yaml");
      androidUpstream = changedMaestro.includes(
        "logged-in/upstream-station.yaml",
      );
    }
    runLinuxArm64 = false;
    runDarwinAmd64 = false;
    runIosArchive = false;
    runBenchVod = changedFiles.some(isVodBenchFile);
  }

  // Apply explicit spec/flow pattern overrides & boolean flags from <!-- sp-e2e: ... -->
  if (directives.webPatterns) {
    const matched = matchPatterns(
      allWebSpecs,
      directives.webPatterns,
      "js/e2e-web/",
    );
    selectedWebSpecs = matched.filter((s) => !VARIANT_ONLY_WEB_SPECS.has(s));
    webAv1 = matched.includes("flows/av1.spec.ts");
    webFmp4 = matched.includes("flows/audio-stems.spec.ts");
    webAltPds = matched.includes("flows/private-space.spec.ts");
    webUpstream = matched.includes("flows/upstream-station.spec.ts");
    webEdge = false;
    runWebE2e =
      selectedWebSpecs.length > 0 ||
      webAv1 ||
      webFmp4 ||
      webAltPds ||
      webUpstream;
  }
  if (directives.maestroPatterns) {
    const matched = matchPatterns(
      allMaestroFlows,
      directives.maestroPatterns,
      ".maestro/",
    );
    selectedMaestroFlows = matched.filter(
      (fl) => !VARIANT_ONLY_MAESTRO_FLOWS.has(fl),
    );
    androidAv1 = matched.includes("logged-out/av1.yaml");
    androidAltPds = matched.includes("logged-in/private-space.yaml");
    androidUpstream = matched.includes("logged-in/upstream-station.yaml");
    runAndroidE2e =
      selectedMaestroFlows.length > 0 ||
      androidAv1 ||
      androidAltPds ||
      androidUpstream;
  }

  const f = directives.flags;
  if (f.has("av1")) {
    webAv1 = true;
    androidAv1 = true;
  }
  if (f.has("no-av1")) {
    webAv1 = false;
    androidAv1 = false;
  }
  if (f.has("fmp4")) webFmp4 = true;
  if (f.has("no-fmp4")) webFmp4 = false;
  if (f.has("alt-pds") || f.has("spaces") || f.has("vlpds")) {
    webAltPds = true;
    androidAltPds = true;
  }
  if (f.has("no-alt-pds")) {
    webAltPds = false;
    androidAltPds = false;
  }
  if (f.has("upstream")) {
    webUpstream = true;
    androidUpstream = true;
  }
  if (f.has("no-upstream")) {
    webUpstream = false;
    androidUpstream = false;
  }
  if (f.has("edge")) webEdge = true;
  if (f.has("no-edge")) webEdge = false;
  if (f.has("web")) runWebE2e = true;
  if (f.has("no-web")) runWebE2e = false;
  if (f.has("android")) runAndroidE2e = true;
  if (f.has("no-android")) runAndroidE2e = false;
  if (f.has("desktop")) runDesktopE2e = true;
  if (f.has("no-desktop")) runDesktopE2e = false;
  if (f.has("ios")) runIos = true;
  if (f.has("no-ios")) runIos = false;
  if (f.has("bench")) runBenchVod = true;
  if (f.has("no-bench")) runBenchVod = false;
  if (f.has("safari")) {
    runSafariE2e = true;
    runDarwinArm64 = true;
  }
  if (f.has("no-safari")) runSafariE2e = false;
  if (f.has("cross")) {
    runLinuxArm64 = true;
    runWindowsAmd64 = true;
    runDarwinAmd64 = true;
  }
  if (f.has("no-cross")) {
    runLinuxArm64 = false;
    runWindowsAmd64 = false;
    runDarwinAmd64 = false;
  }
  if (!runSafariE2e && !runDarwinGoTests) {
    runDarwinArm64 = false;
  }

  // Build Web E2E dynamic matrix
  const webMatrixItems = [];
  if (runWebE2e) {
    const mainPool =
      selectedWebSpecs !== null
        ? selectedWebSpecs
        : allWebSpecs.filter((s) => !VARIANT_ONLY_WEB_SPECS.has(s));

    if (mainPool.length > 0) {
      const weightOf = (s) => WEB_SPEC_WEIGHTS[s] ?? DEFAULT_WEB_WEIGHT;
      const totalWeight = mainPool.reduce((acc, s) => acc + weightOf(s), 0);
      const shardCount =
        totalWeight < 240 || mainPool.length <= 6
          ? 1
          : totalWeight < 540
            ? 2
            : 4;
      // Keep specs that need peers or pre-live in one shard so the others boot a single station.
      const needsFull = (s) => !inspectWebTopology(repoRoot, [s]).singleStation;
      const full = mainPool.filter(needsFull);
      const fullWeight = full.reduce((acc, s) => acc + weightOf(s), 0);
      const buckets =
        full.length > 0 && fullWeight <= totalWeight / shardCount
          ? packIntoBuckets(
              mainPool.filter((s) => !needsFull(s)),
              shardCount,
              weightOf,
              [full],
            )
          : packIntoBuckets(mainPool, shardCount, weightOf);
      buckets.forEach((b, idx) => {
        const topo = inspectWebTopology(repoRoot, b.items);
        webMatrixItems.push({
          name:
            buckets.length === 1
              ? "main"
              : `shard ${idx + 1}/${buckets.length}`,
          slug: buckets.length === 1 ? "main" : `shard-${idx + 1}`,
          mode: "main",
          specs: b.items.join(" "),
          single_station: topo.singleStation ? "true" : "false",
          no_peers: topo.noPeers ? "true" : "false",
          run_fmp4: "false",
          run_av1: "false",
          run_alt_pds: "false",
        });
      });
    }

    if (webFmp4 || webAv1 || webAltPds) {
      webMatrixItems.push({
        name: "variants",
        slug: "variants",
        mode: "variants",
        specs: "",
        single_station: "true",
        no_peers: "false",
        run_fmp4: webFmp4 ? "true" : "false",
        run_av1: webAv1 ? "true" : "false",
        run_alt_pds: webAltPds ? "true" : "false",
      });
    }

    if (webUpstream) {
      webMatrixItems.push({
        name: "upstream",
        slug: "upstream",
        mode: "upstream",
        specs: "flows/upstream-station.spec.ts",
        single_station: "false",
        no_peers: "true",
        run_fmp4: "false",
        run_av1: "false",
        run_alt_pds: "false",
      });
    }

    if (webEdge) {
      webMatrixItems.push({
        name: "edge",
        slug: "edge",
        mode: "edge",
        specs: EDGE_WEB_SPECS.join(" "),
        single_station: "true",
        no_peers: "false",
        run_fmp4: "false",
        run_av1: "false",
        run_alt_pds: "false",
      });
    }
  }
  if (webMatrixItems.length === 0) {
    runWebE2e = false;
  }

  // Build Android E2E dynamic matrix
  const androidMatrixItems = [];
  if (runAndroidE2e) {
    const maestroPool =
      selectedMaestroFlows !== null
        ? selectedMaestroFlows
        : allMaestroFlows.filter((fl) => !VARIANT_ONLY_MAESTRO_FLOWS.has(fl));

    if (maestroPool.length > 0) {
      const mWeight = (fl) =>
        MAESTRO_FLOW_WEIGHTS[fl] ?? DEFAULT_MAESTRO_WEIGHT;
      if (maestroPool.length <= 4) {
        androidMatrixItems.push({
          name: "focused",
          slug: "focused",
          mode: "main",
          flows: maestroPool.join(" "),
        });
      } else {
        const loggedOut = maestroPool.filter((fl) =>
          fl.startsWith("logged-out/"),
        );
        const loggedIn = maestroPool.filter((fl) =>
          fl.startsWith("logged-in/"),
        );
        if (loggedOut.length > 0) {
          androidMatrixItems.push({
            name: "logged-out",
            slug: "logged-out",
            mode: "main",
            flows: loggedOut.join(" "),
          });
        }
        if (loggedIn.length > 0) {
          const inShards = loggedIn.length <= 3 ? 1 : 2;
          const buckets = packIntoBuckets(loggedIn, inShards, mWeight);
          buckets.forEach((b, idx) => {
            androidMatrixItems.push({
              name:
                buckets.length === 1
                  ? "logged-in"
                  : `logged-in ${idx + 1}/${buckets.length}`,
              slug: buckets.length === 1 ? "logged-in" : `logged-in-${idx + 1}`,
              mode: "main",
              flows: b.items.join(" "),
            });
          });
        }
      }
    }

    for (const [mode, enabled] of [
      ["spaces", androidAltPds],
      ["av1", androidAv1],
      ["upstream", androidUpstream],
    ]) {
      if (enabled) androidMatrixItems.push({ name: mode, slug: mode, mode });
    }
  }
  if (androidMatrixItems.length === 0) {
    runAndroidE2e = false;
  }

  // Build Linux cross-compile matrix (separate from android APK build)
  const crossItems = [];
  if (runLinuxArm64) {
    crossItems.push({
      name: "linux-arm64",
      cmd: "make linux-arm64",
    });
  }
  if (runWindowsAmd64) {
    crossItems.push({
      name: "windows-amd64",
      cmd: "make windows-amd64 && make obs-plugin-windows-amd64 && make desktop-windows-amd64",
    });
  }
  const runCrossLinux = crossItems.length > 0;

  const needLinuxBuild =
    runGoTests || runWebE2e || runDesktopE2e || runAndroidE2e || runBenchVod;

  return {
    reason,
    full,
    changedFileCount: changedFiles.length,
    outputs: {
      need_linux_build: String(needLinuxBuild),
      run_go_tests: String(runGoTests),
      run_cross_linux: String(runCrossLinux),
      cross_matrix: JSON.stringify(
        runCrossLinux ? { include: crossItems } : SKIP_MATRIX,
      ),
      run_android_build: String(runAndroidE2e),
      run_web_e2e: String(runWebE2e),
      web_matrix: JSON.stringify(
        runWebE2e ? { include: webMatrixItems } : SKIP_MATRIX,
      ),
      run_android_e2e: String(runAndroidE2e),
      android_matrix: JSON.stringify(
        runAndroidE2e ? { include: androidMatrixItems } : SKIP_MATRIX,
      ),
      run_desktop_e2e: String(runDesktopE2e),
      run_bench_vod: String(runBenchVod),
      run_darwin_arm64: String(runDarwinArm64),
      run_darwin_go_tests: String(runDarwinGoTests),
      run_darwin_amd64: String(runDarwinAmd64),
      run_ios: String(runIos),
      run_ios_archive: String(runIosArchive),
      run_safari_e2e: String(runSafariE2e),
    },
    webShards: webMatrixItems,
    androidShards: androidMatrixItems,
    crossJobs: crossItems,
  };
}

function collectGitDiffFiles(baseRef, headRef) {
  try {
    if (baseRef) {
      const out = execFileSync(
        "git",
        ["diff", "--name-only", `${baseRef}...${headRef || "HEAD"}`],
        { encoding: "utf8" },
      );
      return out
        .split("\n")
        .map((s) => s.trim())
        .filter(Boolean);
    }
    // Local fallback: diff against origin/next plus working-tree edits.
    const mergeBase = execFileSync(
      "git",
      ["merge-base", "origin/next", "HEAD"],
      {
        encoding: "utf8",
      },
    ).trim();
    const committed = execFileSync(
      "git",
      ["diff", "--name-only", `${mergeBase}...HEAD`],
      { encoding: "utf8" },
    );
    const working = execFileSync("git", ["status", "--porcelain"], {
      encoding: "utf8",
    })
      .split("\n")
      .filter(Boolean)
      .map((line) => line.slice(3).trim().split(" -> ").pop());
    return [
      ...new Set([...committed.split("\n").map((s) => s.trim()), ...working]),
    ].filter(Boolean);
  } catch {
    return [];
  }
}

function formatSummaryMarkdown(plan) {
  const o = plan.outputs;
  const lines = [
    `### CI Plan (${plan.reason})`,
    "",
    "| Surface | Enabled | Details |",
    "| --- | --- | --- |",
    `| Linux node build | \`${o.need_linux_build}\` | Feeds E2E + Go test gate |`,
    `| Go tests & lint (\`linux-amd64\`) | \`${o.run_go_tests}\` | Fast JS/gofmt check when \`false\` |`,
    `| Cross builds | \`${o.run_cross_linux}\` | ${plan.crossJobs.map((j) => j.name).join(", ") || "skipped"} |`,
    `| Web E2E | \`${o.run_web_e2e}\` | ${plan.webShards.map((s) => s.name).join(", ") || "skipped"} |`,
    `| Android E2E | \`${o.run_android_e2e}\` | ${plan.androidShards.map((s) => s.name).join(", ") || "skipped"} |`,
    `| Desktop E2E | \`${o.run_desktop_e2e}\` | Electron + OBS plugin |`,
    `| VOD TTFF bench (\`bench-vod\`) | \`${o.run_bench_vod}\` | App + vod-poc TTFF |`,
    `| iOS Simulator smoke | \`${o.run_ios}\` | Device archive: \`${o.run_ios_archive}\` |`,
    `| macOS arm64 / Safari E2E | \`${o.run_darwin_arm64}\` / \`${o.run_safari_e2e}\` | Darwin Go tests: \`${o.run_darwin_go_tests}\` |`,
    `| macOS Intel (\`darwin-amd64\`) | \`${o.run_darwin_amd64}\` | Native Intel build |`,
    "",
  ];
  return lines.join("\n");
}

function main() {
  const args = process.argv.slice(2);
  let eventName = process.env.GITHUB_EVENT_NAME || "local";
  let baseRef = process.env.CI_BASE_SHA || "";
  let headRef = process.env.CI_HEAD_SHA || "HEAD";
  let prBody = process.env.PR_BODY || "";
  let explicitFiles = null;

  for (let i = 0; i < args.length; i++) {
    if (args[i] === "--event" && args[i + 1]) eventName = args[++i];
    else if (args[i] === "--base" && args[i + 1]) baseRef = args[++i];
    else if (args[i] === "--head" && args[i + 1]) headRef = args[++i];
    else if (args[i] === "--pr-body" && args[i + 1] !== undefined)
      prBody = args[++i];
    else if (args[i] === "--files" && args[i + 1] !== undefined)
      explicitFiles = args[++i]
        .split(/[\n,]/)
        .map((s) => s.trim())
        .filter(Boolean);
  }

  const changedFiles =
    explicitFiles !== null
      ? explicitFiles
      : collectGitDiffFiles(baseRef, headRef);
  const plan = computeCiPlan({ eventName, prBody, changedFiles });
  const summary = formatSummaryMarkdown(plan);
  console.log(summary);

  if (process.env.GITHUB_STEP_SUMMARY) {
    fs.appendFileSync(process.env.GITHUB_STEP_SUMMARY, `${summary}\n`);
  }
  if (process.env.GITHUB_OUTPUT) {
    const outLines = Object.entries(plan.outputs)
      .map(([k, v]) => `${k}=${v}`)
      .join("\n");
    fs.appendFileSync(process.env.GITHUB_OUTPUT, `${outLines}\n`);
  }
}

if (
  process.argv[1] &&
  path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)
) {
  main();
}
