import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { computeCiPlan, parseDirectives } from "./ci-select.mjs";

const repoRoot = path.resolve(
  path.dirname(fileURLToPath(import.meta.url)),
  "..",
);

test("push to next runs the full matrix across sharded E2E jobs", () => {
  const plan = computeCiPlan({
    eventName: "push",
    changedFiles: ["js/app/src/screens/home.tsx"],
    repoRoot,
  });
  assert.equal(plan.full, true);
  assert.equal(plan.outputs.need_linux_build, "true");
  assert.equal(plan.outputs.run_go_tests, "true");
  assert.equal(plan.outputs.run_web_e2e, "true");
  assert.equal(plan.outputs.run_android_e2e, "true");
  assert.equal(plan.outputs.run_desktop_e2e, "true");
  assert.equal(plan.outputs.run_ios, "true");
  assert.equal(plan.outputs.run_ios_archive, "true");
  assert.equal(plan.outputs.run_safari_e2e, "true");
  assert.equal(plan.outputs.run_darwin_amd64, "true");
  // Main web suite is sharded into 4 balanced legs + variants + upstream + edge = 7 parallel legs.
  assert.equal(plan.webShards.length, 7);
  // Each Android variant gets a clean emulator.
  assert.deepEqual(
    plan.androidShards.map((shard) => shard.mode),
    ["main", "main", "main", "spaces", "av1", "upstream"],
  );
});

function webShardsFor(peerSpecs, totalSpecs) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "ci-select-"));
  const flows = path.join(root, "js/e2e-web/flows");
  fs.mkdirSync(flows, { recursive: true });
  for (let i = 0; i < totalSpecs; i++) {
    const body = i < peerSpecs ? "process.env.SERVER2_URL;\n" : "";
    fs.writeFileSync(path.join(flows, `fixture-${i}.spec.ts`), body);
  }
  const plan = computeCiPlan({
    eventName: "push",
    changedFiles: [],
    repoRoot: root,
  });
  fs.rmSync(root, { recursive: true });
  return plan.webShards.filter((s) => s.mode === "main");
}

test("specs needing peers share one shard while they fit an average shard", () => {
  const shards = webShardsFor(3, 32);
  assert.equal(shards.length, 4);
  assert.equal(shards.filter((s) => s.single_station === "false").length, 1);
  const specs = shards.flatMap((s) => s.specs.split(" "));
  assert.equal(new Set(specs).size, 32);
});

test("specs needing peers spread across shards when they outweigh one", () => {
  const shards = webShardsFor(12, 32);
  assert.equal(shards.length, 4);
  assert.ok(shards.filter((s) => s.single_station === "false").length > 1);
  const specs = shards.flatMap((s) => s.specs.split(" "));
  assert.equal(new Set(specs).size, 32);
});

test("docs-only PR skips heavy builds and E2E while keeping fast linux-amd64 check", () => {
  const plan = computeCiPlan({
    eventName: "pull_request",
    changedFiles: ["docs/architecture.md", "js/docs/src/content/docs/guide.md"],
    repoRoot,
  });
  assert.equal(plan.outputs.need_linux_build, "false");
  assert.equal(plan.outputs.run_go_tests, "false");
  assert.equal(plan.outputs.run_web_e2e, "false");
  assert.equal(plan.outputs.run_android_e2e, "false");
  assert.equal(plan.outputs.run_desktop_e2e, "false");
  assert.equal(plan.outputs.run_ios, "false");
  assert.equal(plan.outputs.run_safari_e2e, "false");
  // Disabled matrices still emit a valid non-empty JSON structure for GitHub Actions fromJson().
  assert.ok(JSON.parse(plan.outputs.web_matrix).include.length === 1);
});

test("desktop-only PR runs desktop E2E + windows build and skips mobile/web suites", () => {
  const plan = computeCiPlan({
    eventName: "pull_request",
    changedFiles: ["js/desktop/src/main.ts"],
    repoRoot,
  });
  assert.equal(plan.outputs.need_linux_build, "true");
  assert.equal(plan.outputs.run_desktop_e2e, "true");
  assert.equal(plan.outputs.run_web_e2e, "false");
  assert.equal(plan.outputs.run_android_e2e, "false");
  assert.equal(plan.outputs.run_ios, "false");
  assert.equal(plan.outputs.run_safari_e2e, "false");
  assert.deepEqual(
    plan.crossJobs.map((j) => j.name),
    ["windows-amd64"],
  );
});

test("edge-worker-only PR runs just the edge leg", () => {
  const plan = computeCiPlan({
    eventName: "pull_request",
    changedFiles: ["js/edge/src/handler.ts"],
    repoRoot,
  });
  assert.deepEqual(
    plan.webShards.map((s) => s.mode),
    ["edge"],
  );
  assert.equal(plan.outputs.run_go_tests, "false");
  assert.equal(plan.outputs.run_android_e2e, "false");
  for (const spec of plan.webShards[0].specs.split(" ")) {
    assert.ok(fs.existsSync(path.join(repoRoot, "js/e2e-web", spec)), spec);
  }
});

test("UI chat PR skips cross-compiles, device archive, and unrelated AV1/fMP4/PDS topologies", () => {
  const plan = computeCiPlan({
    eventName: "pull_request",
    changedFiles: [
      "js/components/src/components/chat/chat-box.tsx",
      "js/e2e-web/flows/chat-facets.spec.ts",
      ".maestro/logged-in/chat-facets.yaml",
    ],
    repoRoot,
  });
  assert.equal(plan.outputs.run_go_tests, "false");
  assert.equal(plan.outputs.run_cross_linux, "false");
  assert.equal(plan.outputs.run_darwin_amd64, "false");
  assert.equal(plan.outputs.run_ios, "true");
  assert.equal(plan.outputs.run_ios_archive, "false");
  assert.equal(plan.outputs.run_web_e2e, "true");
  assert.equal(plan.outputs.run_android_e2e, "true");
  assert.equal(plan.outputs.run_safari_e2e, "true");
  assert.equal(
    plan.webShards.some((s) => s.mode === "variants"),
    false,
  );
  assert.equal(
    plan.webShards.some((s) => s.mode === "upstream"),
    false,
  );
});

test("sp-e2e: focused directive narrows to touched E2E specs + baseline smoke in 1 shard", () => {
  const plan = computeCiPlan({
    eventName: "pull_request",
    prBody: "Implements pronoun chips.\n<!-- sp-e2e: focused no-safari -->",
    changedFiles: [
      "js/app/src/components/pronouns.tsx",
      "js/e2e-web/flows/pronouns.spec.ts",
      ".maestro/logged-out/profile-pronouns.yaml",
    ],
    repoRoot,
  });
  assert.equal(plan.webShards.length, 1);
  assert.equal(
    plan.webShards[0].specs,
    "flows/pronouns.spec.ts flows/smoke.spec.ts flows/stream.spec.ts",
  );
  assert.equal(plan.webShards[0].single_station, "true");
  assert.equal(plan.androidShards.length, 1);
  assert.equal(
    plan.androidShards[0].flows,
    "logged-out/profile-pronouns.yaml logged-out/smoke.yaml logged-out/stream.yaml",
  );
  assert.equal(plan.outputs.run_safari_e2e, "false");
  assert.equal(plan.outputs.run_darwin_arm64, "false");
});

test("explicit web= and maestro= globs in PR body select exact scenarios", () => {
  const d = parseDirectives(
    "<!-- sp-e2e: web=flows/chat-*.spec.ts maestro=logged-in/chat-reply.yaml no-ios -->",
  );
  assert.deepEqual(d.webPatterns, ["flows/chat-*.spec.ts"]);
  const plan = computeCiPlan({
    eventName: "pull_request",
    prBody:
      "<!-- sp-e2e: web=flows/chat-popout.spec.ts,flows/smoke.spec.ts maestro=logged-in/chat-reply.yaml no-ios no-safari -->",
    changedFiles: ["pkg/api/chat.go"],
    repoRoot,
  });
  assert.equal(plan.webShards.length, 1);
  assert.equal(
    plan.webShards[0].specs,
    "flows/chat-popout.spec.ts flows/smoke.spec.ts",
  );
  assert.equal(plan.androidShards.length, 1);
  assert.equal(plan.androidShards[0].flows, "logged-in/chat-reply.yaml");
  assert.equal(plan.outputs.run_ios, "false");
  assert.equal(plan.outputs.run_safari_e2e, "false");
});

test("deleting a web spec file does not schedule a shard with nonexistent paths", () => {
  const plan = computeCiPlan({
    eventName: "pull_request",
    changedFiles: ["js/e2e-web/flows/deleted-does-not-exist.spec.ts"],
    repoRoot,
  });
  assert.equal(plan.outputs.run_web_e2e, "false");
  assert.equal(plan.webShards.length, 0);
});

test("web= directive does not clear Android variant coverage from changed Maestro flows", () => {
  const plan = computeCiPlan({
    eventName: "pull_request",
    prBody: "<!-- sp-e2e: web=flows/smoke.spec.ts -->",
    changedFiles: [".maestro/logged-out/av1.yaml"],
    repoRoot,
  });
  assert.equal(plan.outputs.run_web_e2e, "true");
  assert.equal(plan.webShards.length, 1);
  assert.equal(plan.webShards[0].specs, "flows/smoke.spec.ts");
  assert.equal(plan.outputs.run_android_e2e, "true");
  assert.equal(plan.androidShards.length, 1);
  assert.equal(plan.androidShards[0].mode, "av1");
});
