import type Electron from "electron";
import { existsSync } from "fs";
import { mkdir, readFile, rm, writeFile } from "fs/promises";
import os from "os";
import { dirname, join, win32 } from "path";
import getEnv from "./env";
import { obsConfigDir } from "./obs";

const electronApp = (): Electron.App =>
  // Lazy require so unit tests outside Electron don't trigger Electron's loader.
  (require("electron") as typeof Electron).app;

export type LaunchCommand = {
  executable: string;
  args: string[];
};

const AUTOSTART_FILE = "streamplace-desktop.desktop";

export const linuxAutostartPath = (
  xdgConfigHome = process.env.XDG_CONFIG_HOME || join(os.homedir(), ".config"),
): string => join(xdgConfigHome, "autostart", AUTOSTART_FILE);

// Escapes an executable path for a quoted Exec= argument per the Desktop Entry spec.
export const formatDesktopEntry = (executable: string): string => {
  const escaped = executable.replace(/(["\\`$])/g, "\\$1");
  return [
    "[Desktop Entry]",
    "Type=Application",
    "Name=Streamplace Desktop",
    `Exec="${escaped}" --hidden`,
    "X-GNOME-Autostart-enabled=true",
    "",
  ].join("\n");
};

export const desktopLaunchCommand = (
  platform: NodeJS.Platform = process.platform,
  execPath: string = process.execPath,
  env: NodeJS.ProcessEnv = process.env,
  hasFile: (p: string) => boolean = existsSync,
): LaunchCommand => {
  if (platform === "win32") {
    const updateExe = win32.resolve(
      win32.dirname(execPath),
      "..",
      "Update.exe",
    );
    if (hasFile(updateExe)) {
      return {
        executable: updateExe,
        args: [
          "--processStart",
          win32.basename(execPath),
          "--process-start-args",
          "--hidden",
        ],
      };
    }
  }
  if (platform === "linux" && env.APPIMAGE) {
    return { executable: env.APPIMAGE, args: ["--hidden"] };
  }
  return { executable: execPath, args: ["--hidden"] };
};

const isPackagedApp = (): boolean =>
  !getEnv().isDev && electronApp().isPackaged;

// Tells obs-streamplace how to launch Desktop hidden when OBS starts first.
export const writeDesktopLaunchConfig = async (
  configDir: string = obsConfigDir(),
  cmd: LaunchCommand = desktopLaunchCommand(),
  packaged: boolean = isPackagedApp(),
): Promise<string | null> => {
  if (!packaged) return null;
  const dir = join(configDir, "plugin_config", "obs-streamplace");
  const file = join(dir, "desktop.json");
  await mkdir(dir, { recursive: true });
  await writeFile(file, JSON.stringify(cmd, null, 2));
  return file;
};

type DesktopSettings = {
  startOnBoot?: boolean;
};

const settingsPath = () =>
  join(electronApp().getPath("userData"), "settings.json");

const readSettings = async (): Promise<DesktopSettings> => {
  try {
    return JSON.parse(await readFile(settingsPath(), "utf8"));
  } catch {
    return {};
  }
};

const writeSettings = async (patch: DesktopSettings): Promise<void> => {
  const current = await readSettings();
  await mkdir(electronApp().getPath("userData"), { recursive: true });
  await writeFile(
    settingsPath(),
    JSON.stringify({ ...current, ...patch }, null, 2),
  );
};

const windowsLoginItemOpts = () => {
  const cmd = desktopLaunchCommand("win32");
  return { path: cmd.executable, args: cmd.args };
};

const isDesktopEntryDisabled = (content: string): boolean =>
  /^\s*(?:Hidden\s*=\s*true|X-GNOME-Autostart-enabled\s*=\s*false)\s*$/im.test(
    content,
  );

export const isLinuxAutostartEnabled = async (
  file: string = linuxAutostartPath(),
): Promise<boolean> => {
  try {
    const content = await readFile(file, "utf8");
    return !isDesktopEntryDisabled(content);
  } catch {
    return false;
  }
};

export const refreshLinuxAutostart = async (
  executable: string,
  file: string = linuxAutostartPath(),
): Promise<boolean> => {
  let existing: string;
  try {
    existing = await readFile(file, "utf8");
  } catch {
    return false;
  }
  if (isDesktopEntryDisabled(existing)) {
    return false;
  }
  const desired = formatDesktopEntry(executable);
  if (existing === desired) {
    return false;
  }
  await writeFile(file, desired);
  return true;
};

export const getStartOnBoot = async (): Promise<boolean> => {
  if (process.platform === "linux") {
    return isLinuxAutostartEnabled();
  }
  if (process.platform === "win32") {
    return electronApp().getLoginItemSettings(windowsLoginItemOpts())
      .openAtLogin;
  }
  if (process.platform === "darwin") {
    return electronApp().getLoginItemSettings().openAtLogin;
  }
  return false;
};

export const setStartOnBoot = async (enabled: boolean): Promise<boolean> => {
  if (process.platform === "linux") {
    const file = linuxAutostartPath();
    if (enabled) {
      await mkdir(dirname(file), { recursive: true });
      const { executable } = desktopLaunchCommand("linux");
      await writeFile(file, formatDesktopEntry(executable));
    } else {
      await rm(file, { force: true });
    }
  } else if (process.platform === "win32") {
    electronApp().setLoginItemSettings({
      openAtLogin: enabled,
      ...windowsLoginItemOpts(),
    });
  } else if (process.platform === "darwin") {
    electronApp().setLoginItemSettings({
      openAtLogin: enabled,
    });
  }
  await writeSettings({ startOnBoot: enabled });
  return getStartOnBoot();
};

// Enables start-on-boot once on first packaged launch; respects user changes
// after, while keeping Linux AppImage paths up to date when still enabled.
export const initStartOnBoot = async (): Promise<void> => {
  if (!isPackagedApp()) return;
  const settings = await readSettings();
  if (settings.startOnBoot === undefined) {
    await setStartOnBoot(true);
    return;
  }
  if (settings.startOnBoot && process.platform === "linux") {
    await refreshLinuxAutostart(desktopLaunchCommand("linux").executable);
  }
};
