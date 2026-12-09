import { execFile } from "child_process";
import {
  access,
  cp,
  mkdir,
  mkdtemp,
  readFile,
  rename,
  rm,
  writeFile,
} from "fs/promises";
import os from "os";
import { basename, delimiter, join, resolve } from "path";
import { promisify } from "util";
import getEnv from "./env";

const run = promisify(execFile);

export type ObsStatus = {
  obs: "absent" | "installed" | "flatpak";
  plugin: "absent" | "outdated" | "current" | "unbundled";
  obsRunning: boolean;
  bundledVersion: string;
  installedVersion?: string;
  connected: boolean;
};

// Flatpak OBS only loads plugins packaged as Flatpak extensions.
const FLATPAK_ERROR =
  "OBS is installed as a Flatpak, which can't load the Streamplace plugin. Install OBS from your distribution or obsproject.com instead.";

const exists = (path: string) =>
  access(path).then(
    () => true,
    () => false,
  );

// Where OBS keeps its settings and profiles.
export const obsConfigDir = () => {
  const home = os.homedir();
  if (process.platform === "win32") {
    return join(
      process.env.APPDATA ?? join(home, "AppData", "Roaming"),
      "obs-studio",
    );
  }
  if (process.platform === "darwin") {
    return join(home, "Library", "Application Support", "obs-studio");
  }
  return join(
    process.env.XDG_CONFIG_HOME || join(home, ".config"),
    "obs-studio",
  );
};

// Where OBS 30.2+ loads third-party plugins from; machine-wide on Windows.
const pluginRoot = () => {
  if (process.platform === "win32") {
    return join(
      process.env.ProgramData ?? "C:\\ProgramData",
      "obs-studio",
      "plugins",
    );
  }
  return join(obsConfigDir(), "plugins");
};

// The plugin forge.config.ts unpacks into the app's resources.
const bundledPlugin = () => {
  const name =
    process.platform === "darwin"
      ? "obs-streamplace.plugin"
      : "obs-streamplace";
  if (getEnv().isDev) {
    const platform =
      process.platform === "win32" ? "windows" : process.platform;
    const arch = process.arch === "x64" ? "amd64" : process.arch;
    return resolve(
      process.cwd(),
      "out",
      "obs-plugin",
      `${platform}-${arch}`,
      name,
    );
  }
  return resolve(process.resourcesPath, name);
};

type PluginManifest = {
  version: string;
  build_time: number;
  source_hash?: string;
};

// Written by obs-plugin/package.sh.
const readManifest = async (
  plugin: string,
): Promise<PluginManifest | undefined> => {
  const file = plugin.endsWith(".plugin")
    ? join(plugin, "Contents", "Resources", "manifest.json")
    : join(plugin, "data", "manifest.json");
  try {
    return JSON.parse(await readFile(file, "utf8"));
  } catch {
    return undefined;
  }
};

const isPluginCurrent = (
  have: PluginManifest | undefined,
  want: PluginManifest,
): boolean => {
  if (!have) return false;
  if (want.source_hash && have.source_hash) {
    if (have.source_hash === want.source_hash) return true;
    return have.build_time > want.build_time;
  }
  return have.build_time >= want.build_time;
};

// How the plugin installed under root compares to the bundled one. A copy
// without a manifest predates them, so it's outdated.
export const pluginState = async (bundled: string, root: string) => {
  const want = await readManifest(bundled);
  if (!want) {
    return { plugin: "unbundled" as const, bundledVersion: "" };
  }
  const installed = join(root, basename(bundled));
  if (!(await exists(installed))) {
    return { plugin: "absent" as const, bundledVersion: want.version };
  }
  const have = await readManifest(installed);
  return {
    plugin: isPluginCurrent(have, want)
      ? ("current" as const)
      : ("outdated" as const),
    bundledVersion: want.version,
    installedVersion: have?.version,
  };
};

// Copies the bundled plugin into root unless it's already current, replacing
// an older copy. Returns whether it installed anything.
export const installPluginDir = async (
  bundled: string,
  root: string,
): Promise<boolean> => {
  const state = await pluginState(bundled, root);
  if (state.plugin === "current") {
    return false;
  }
  if (state.plugin === "unbundled") {
    throw new Error(`no OBS plugin bundled at ${bundled}`);
  }
  await mkdir(root, { recursive: true });
  // Staged inside root, so swapping it in is a rename on one filesystem. OBS
  // doesn't load from here: the module sits one directory too deep.
  const stage = await mkdtemp(join(root, ".obs-streamplace-"));
  const target = join(root, basename(bundled));
  const old = join(stage, "old");
  let movedOld = false;
  try {
    await cp(bundled, join(stage, "new"), { recursive: true });
    // On Windows this fails while OBS has the DLL loaded, before anything changes.
    await rename(target, old).then(
      () => (movedOld = true),
      (e) => {
        if (e.code !== "ENOENT") throw e;
      },
    );
    await rename(join(stage, "new"), target).catch(async (e) => {
      // Put the working copy back rather than leave OBS without one.
      if (movedOld) await rename(old, target);
      throw e;
    });
  } finally {
    await rm(stage, { recursive: true, force: true });
  }
  return true;
};

// The profile OBS opens with: user.ini since OBS 31, global.ini before.
const currentProfileDir = async (configDir: string) => {
  for (const file of ["user.ini", "global.ini"]) {
    const text = await readFile(join(configDir, file), "utf8").catch(() => "");
    let section = "";
    for (const line of text.replace(/^\uFEFF/, "").split(/\r?\n/)) {
      const l = line.trim();
      if (l.startsWith("[")) {
        section = l;
      } else if (section === "[Basic]" && l.startsWith("ProfileDir=")) {
        return l.slice("ProfileDir=".length);
      }
    }
  }
  return undefined;
};

// Points OBS's current profile at Desktop, leaving its other settings alone.
export const writeStreamConfig = async (configDir: string, server: string) => {
  const profile = await currentProfileDir(configDir);
  if (!profile) {
    throw new Error(
      "OBS has no profile yet. Open OBS once, close it, and try again.",
    );
  }
  const service = {
    type: "rtmp_common",
    settings: { service: "Streamplace", server, key: "streamplace-desktop" },
  };
  await writeFile(
    join(configDir, "basic", "profiles", profile, "service.json"),
    JSON.stringify(service, null, 4),
  );
};

// OBS reaches this Desktop's node only through its internal server and the placeholder.
const connected = async (server: string): Promise<boolean> => {
  try {
    const config = obsConfigDir();
    const profile = await currentProfileDir(config);
    if (!profile) return false;
    const service = JSON.parse(
      await readFile(
        join(config, "basic", "profiles", profile, "service.json"),
        "utf8",
      ),
    );
    const { settings } = service;
    return (
      settings?.service === "Streamplace" &&
      settings.server === server &&
      settings.key === "streamplace-desktop"
    );
  } catch {
    return false;
  }
};

const detectObs = async (): Promise<ObsStatus["obs"]> => {
  if (process.platform === "win32") {
    if (
      await exists(
        join(process.env.ProgramFiles ?? "C:\\Program Files", "obs-studio"),
      )
    ) {
      return "installed";
    }
    return run(
      "reg",
      [
        "query",
        "HKLM\\SOFTWARE\\Microsoft\\Windows\\CurrentVersion\\Uninstall\\OBS Studio",
      ],
      { windowsHide: true },
    ).then(
      () => "installed",
      () => "absent",
    );
  }
  if (process.platform === "darwin") {
    return (await exists("/Applications/OBS.app")) ? "installed" : "absent";
  }
  for (const dir of (process.env.PATH ?? "").split(delimiter)) {
    if (dir && (await exists(join(dir, "obs")))) {
      return "installed";
    }
  }
  if (
    await exists(join(os.homedir(), ".var", "app", "com.obsproject.Studio"))
  ) {
    return "flatpak";
  }
  return (await exists(obsConfigDir())) ? "installed" : "absent";
};

const isObsRunning = async () => {
  if (process.platform === "win32") {
    const { stdout } = await run(
      "tasklist",
      ["/FI", "IMAGENAME eq obs64.exe", "/NH"],
      { windowsHide: true },
    );
    return stdout.includes("obs64.exe");
  }
  return run("pgrep", [
    "-x",
    process.platform === "darwin" ? "OBS" : "obs",
  ]).then(
    () => true,
    () => false,
  );
};

export const status = async (server: string): Promise<ObsStatus> => {
  const [obs, obsRunning, state, isConnected] = await Promise.all([
    detectObs(),
    isObsRunning(),
    pluginState(bundledPlugin(), pluginRoot()),
    connected(server),
  ]);
  return { obs, obsRunning, ...state, connected: isConnected };
};

export const installPlugin = async (): Promise<{
  ok: boolean;
  error?: string;
  restartObs: boolean;
}> => {
  const [obs, obsRunning] = await Promise.all([detectObs(), isObsRunning()]);
  if (obs !== "installed") {
    const error = obs === "flatpak" ? FLATPAK_ERROR : "OBS isn't installed.";
    return { ok: false, error, restartObs: false };
  }
  if (obsRunning && process.platform === "win32") {
    return {
      ok: false,
      error: "Close OBS, then install the plugin.",
      restartObs: false,
    };
  }
  try {
    const installed = await installPluginDir(bundledPlugin(), pluginRoot());
    return { ok: true, restartObs: installed && obsRunning };
  } catch (e) {
    const error = e instanceof Error ? e.message : String(e);
    return { ok: false, error, restartObs: false };
  }
};

export const configureStream = async (
  server: string,
): Promise<{ ok: boolean; error?: string }> => {
  const [obs, obsRunning] = await Promise.all([detectObs(), isObsRunning()]);
  if (obs !== "installed") {
    return {
      ok: false,
      error: obs === "flatpak" ? FLATPAK_ERROR : "OBS isn't installed.",
    };
  }
  // OBS rewrites its profile on exit; never edit it while OBS is running.
  if (obsRunning) {
    return { ok: false, error: "Close OBS, then connect it." };
  }
  try {
    await writeStreamConfig(obsConfigDir(), server);
    return { ok: true };
  } catch (e) {
    const error = e instanceof Error ? e.message : String(e);
    return { ok: false, error };
  }
};
