import assert from "node:assert/strict";
import { existsSync } from "node:fs";
import { mkdir, mkdtemp, readdir, readFile, writeFile } from "node:fs/promises";
import os from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { installPluginDir, pluginState, writeStreamConfig } from "./obs";

// A plugin directory in the Linux/Windows layout package.sh produces.
const makePlugin = async (
  dir: string,
  build_time: number,
  source_hash?: string,
  version = `v${build_time}`,
) => {
  await mkdir(join(dir, "data"), { recursive: true });
  await mkdir(join(dir, "bin", "64bit"), { recursive: true });
  await writeFile(
    join(dir, "data", "manifest.json"),
    JSON.stringify({
      version,
      build_time,
      ...(source_hash !== undefined && { source_hash }),
    }),
  );
  await writeFile(join(dir, "bin", "64bit", "obs-streamplace.so"), "");
};

const setup = async () => {
  const tmp = await mkdtemp(join(os.tmpdir(), "obs-test-"));
  const bundled = join(tmp, "resources", "obs-streamplace");
  await makePlugin(bundled, 2);
  return { bundled, root: join(tmp, "plugins") };
};

test("installs into an empty plugin root", async () => {
  const { bundled, root } = await setup();
  assert.equal((await pluginState(bundled, root)).plugin, "absent");
  assert.equal(await installPluginDir(bundled, root), true);
  assert.deepEqual(await pluginState(bundled, root), {
    plugin: "current",
    bundledVersion: "v2",
    installedVersion: "v2",
  });
  assert.deepEqual(await readdir(root), ["obs-streamplace"]);
});

test("replaces an outdated plugin", async () => {
  const { bundled, root } = await setup();
  const installed = join(root, "obs-streamplace");
  await makePlugin(installed, 1);
  await writeFile(join(installed, "stale"), "");
  assert.equal((await pluginState(bundled, root)).plugin, "outdated");
  assert.equal(await installPluginDir(bundled, root), true);
  assert.equal((await pluginState(bundled, root)).plugin, "current");
  assert.equal(existsSync(join(installed, "stale")), false);
  assert.deepEqual(await readdir(root), ["obs-streamplace"]);
});

test("treats a plugin without a manifest as outdated", async () => {
  const { bundled, root } = await setup();
  await mkdir(join(root, "obs-streamplace", "bin"), { recursive: true });
  assert.deepEqual(await pluginState(bundled, root), {
    plugin: "outdated",
    bundledVersion: "v2",
    installedVersion: undefined,
  });
});

test("reports an unbundled plugin instead of throwing", async () => {
  const { root } = await setup();
  const missing = join(root, "..", "missing", "obs-streamplace");
  assert.deepEqual(await pluginState(missing, root), {
    plugin: "unbundled",
    bundledVersion: "",
  });
  await assert.rejects(
    installPluginDir(missing, root),
    /no OBS plugin bundled/,
  );
});

test("leaves a current plugin alone", async () => {
  const { bundled, root } = await setup();
  const installed = join(root, "obs-streamplace");
  await makePlugin(installed, 2);
  await writeFile(join(installed, "marker"), "");
  assert.equal(await installPluginDir(bundled, root), false);
  assert.equal(existsSync(join(installed, "marker")), true);
});

test("treats identical source_hash as current even across app versions", async () => {
  const tmp = await mkdtemp(join(os.tmpdir(), "obs-test-"));
  const bundled = join(tmp, "resources", "obs-streamplace");
  const root = join(tmp, "plugins");
  await makePlugin(bundled, 200, "abc123", "v0.13.9");
  await makePlugin(join(root, "obs-streamplace"), 100, "abc123", "v0.13.8");
  assert.deepEqual(await pluginState(bundled, root), {
    plugin: "current",
    bundledVersion: "v0.13.9",
    installedVersion: "v0.13.8",
  });
  assert.equal(await installPluginDir(bundled, root), false);
});

test("updates when source_hash changed at the same or newer build_time", async () => {
  const tmp = await mkdtemp(join(os.tmpdir(), "obs-test-"));
  const bundled = join(tmp, "resources", "obs-streamplace");
  const root = join(tmp, "plugins");
  await makePlugin(bundled, 200, "def456", "v0.13.9");
  await makePlugin(join(root, "obs-streamplace"), 200, "abc123", "v0.13.8");
  assert.equal((await pluginState(bundled, root)).plugin, "outdated");
  assert.equal(await installPluginDir(bundled, root), true);
  assert.equal((await pluginState(bundled, root)).plugin, "current");
});

test("does not downgrade a newer installed plugin with a different source_hash", async () => {
  const tmp = await mkdtemp(join(os.tmpdir(), "obs-test-"));
  const bundled = join(tmp, "resources", "obs-streamplace");
  const root = join(tmp, "plugins");
  await makePlugin(bundled, 100, "abc123", "v0.13.8");
  await makePlugin(join(root, "obs-streamplace"), 200, "def456", "v0.13.9");
  assert.equal((await pluginState(bundled, root)).plugin, "current");
});

const makeProfiles = async (ini: string, iniBody: string) => {
  const config = await mkdtemp(join(os.tmpdir(), "obs-config-"));
  for (const name of ["Mine", "Other"]) {
    await mkdir(join(config, "basic", "profiles", name), { recursive: true });
    await writeFile(
      join(config, "basic", "profiles", name, "basic.ini"),
      `[General]\nName=${name}\n`,
    );
  }
  await writeFile(
    join(config, "basic", "profiles", "Mine", "service.json"),
    '{"type":"rtmp_custom","settings":{"server":"rtmp://old","key":"old"}}',
  );
  await writeFile(join(config, ini), iniBody);
  return config;
};

const service = async (config: string, profile: string) =>
  JSON.parse(
    await readFile(
      join(config, "basic", "profiles", profile, "service.json"),
      "utf8",
    ),
  );

test("points the current profile at Desktop's internal ingest with a placeholder", async () => {
  // OBS 31+ keeps the current profile in user.ini, written with a BOM and CRLF.
  const config = await makeProfiles(
    "user.ini",
    "\uFEFF[General]\r\nProfileDir=Other\r\n[Basic]\r\nProfile=Mine\r\nProfileDir=Mine\r\n",
  );
  await writeStreamConfig(config, "http://127.0.0.1:39090");
  assert.deepEqual(await service(config, "Mine"), {
    type: "rtmp_common",
    settings: {
      service: "Streamplace",
      server: "http://127.0.0.1:39090",
      key: "streamplace-desktop",
    },
  });
  assert.equal(
    await readFile(
      join(config, "basic", "profiles", "Mine", "basic.ini"),
      "utf8",
    ),
    "[General]\nName=Mine\n",
  );
  assert.equal(
    existsSync(join(config, "basic", "profiles", "Other", "service.json")),
    false,
  );
});

test("reads the current profile from global.ini before OBS 31", async () => {
  const config = await makeProfiles(
    "global.ini",
    "[Basic]\nProfileDir=Other\n",
  );
  await writeStreamConfig(config, "http://127.0.0.1:39123");
  assert.deepEqual((await service(config, "Other")).settings, {
    service: "Streamplace",
    server: "http://127.0.0.1:39123",
    key: "streamplace-desktop",
  });
});

test("refuses without a profile", async () => {
  const config = await mkdtemp(join(os.tmpdir(), "obs-config-"));
  await assert.rejects(
    writeStreamConfig(config, "http://127.0.0.1:39090"),
    /no profile/,
  );
});
