import assert from "node:assert/strict";
import { existsSync } from "node:fs";
import { mkdtemp, readFile, writeFile } from "node:fs/promises";
import os from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import {
  desktopLaunchCommand,
  formatDesktopEntry,
  isLinuxAutostartEnabled,
  linuxAutostartPath,
  refreshLinuxAutostart,
  writeDesktopLaunchConfig,
} from "./startup";

test("uses Squirrel Update.exe on Windows when present", () => {
  const cmd = desktopLaunchCommand(
    "win32",
    "C:\\Users\\eli\\AppData\\Local\\streamplace_desktop\\app-0.13.9\\Streamplace.exe",
    {},
    (p) => p.endsWith("Update.exe"),
  );
  assert.equal(cmd.executable.endsWith("Update.exe"), true);
  assert.deepEqual(cmd.args, [
    "--processStart",
    "Streamplace.exe",
    "--process-start-args",
    "--hidden",
  ]);
});

test("falls back to direct execPath on Windows when Update.exe is absent", () => {
  const cmd = desktopLaunchCommand(
    "win32",
    "C:\\dev\\Streamplace.exe",
    {},
    () => false,
  );
  assert.deepEqual(cmd, {
    executable: "C:\\dev\\Streamplace.exe",
    args: ["--hidden"],
  });
});

test("prefers APPIMAGE over mounted execPath on Linux", () => {
  const cmd = desktopLaunchCommand("linux", "/tmp/.mount_abc/Streamplace", {
    APPIMAGE: "/home/eli/Applications/Streamplace.AppImage",
  });
  assert.deepEqual(cmd, {
    executable: "/home/eli/Applications/Streamplace.AppImage",
    args: ["--hidden"],
  });
});

test("formats XDG autostart desktop entry with escaped executable", () => {
  const entry = formatDesktopEntry('/home/eli/My "Apps"/Streamplace.AppImage');
  assert.match(
    entry,
    /Exec="\/home\/eli\/My \\"Apps\\"\/Streamplace\.AppImage" --hidden/,
  );
  assert.match(entry, /X-GNOME-Autostart-enabled=true/);
  assert.equal(
    linuxAutostartPath("/tmp/xdg-cfg"),
    "/tmp/xdg-cfg/autostart/streamplace-desktop.desktop",
  );
});

test("writes desktop.json in OBS plugin_config directory when packaged", async () => {
  const cfg = await mkdtemp(join(os.tmpdir(), "obs-cfg-"));
  const cmd = { executable: "/usr/bin/streamplace", args: ["--hidden"] };
  const file = await writeDesktopLaunchConfig(cfg, cmd, true);
  assert.equal(
    file,
    join(cfg, "plugin_config", "obs-streamplace", "desktop.json"),
  );
  assert.deepEqual(JSON.parse(await readFile(file!, "utf8")), cmd);
});

test("skips writing desktop.json when unpackaged", async () => {
  const cfg = await mkdtemp(join(os.tmpdir(), "obs-cfg-"));
  const cmd = { executable: "/usr/bin/electron", args: ["--hidden"] };
  const file = await writeDesktopLaunchConfig(cfg, cmd, false);
  assert.equal(file, null);
  assert.equal(
    existsSync(join(cfg, "plugin_config", "obs-streamplace", "desktop.json")),
    false,
  );
});

test("refreshes Linux autostart entry when AppImage path changes", async () => {
  const dir = await mkdtemp(join(os.tmpdir(), "xdg-cfg-"));
  const entry = join(dir, "streamplace-desktop.desktop");
  await writeFile(entry, formatDesktopEntry("/old/Streamplace-1.AppImage"));

  const updated = await refreshLinuxAutostart(
    "/new/Streamplace-2.AppImage",
    entry,
  );
  assert.equal(updated, true);
  assert.equal(
    await readFile(entry, "utf8"),
    formatDesktopEntry("/new/Streamplace-2.AppImage"),
  );
  assert.equal(await isLinuxAutostartEnabled(entry), true);

  // No rewrite when already up to date.
  assert.equal(
    await refreshLinuxAutostart("/new/Streamplace-2.AppImage", entry),
    false,
  );
});

test("does not re-enable user-disabled or deleted Linux autostart entries", async () => {
  const dir = await mkdtemp(join(os.tmpdir(), "xdg-cfg-"));
  const missing = join(dir, "missing.desktop");
  assert.equal(await refreshLinuxAutostart("/new/AppImage", missing), false);
  assert.equal(existsSync(missing), false);

  const disabledGnome = join(dir, "disabled-gnome.desktop");
  const gnomeContent = formatDesktopEntry("/old/AppImage").replace(
    "X-GNOME-Autostart-enabled=true",
    "X-GNOME-Autostart-enabled=false",
  );
  await writeFile(disabledGnome, gnomeContent);
  assert.equal(await isLinuxAutostartEnabled(disabledGnome), false);
  assert.equal(
    await refreshLinuxAutostart("/new/AppImage", disabledGnome),
    false,
  );
  assert.equal(await readFile(disabledGnome, "utf8"), gnomeContent);

  const hiddenEntry = join(dir, "hidden.desktop");
  const hiddenContent = `${formatDesktopEntry("/old/AppImage")}Hidden=true\n`;
  await writeFile(hiddenEntry, hiddenContent);
  assert.equal(await isLinuxAutostartEnabled(hiddenEntry), false);
  assert.equal(
    await refreshLinuxAutostart("/new/AppImage", hiddenEntry),
    false,
  );
  assert.equal(await readFile(hiddenEntry, "utf8"), hiddenContent);
});
