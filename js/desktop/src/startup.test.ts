import assert from "node:assert/strict";
import { mkdtemp, readFile } from "node:fs/promises";
import os from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import {
  desktopLaunchCommand,
  formatDesktopEntry,
  linuxAutostartPath,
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

test("writes desktop.json in OBS plugin_config directory", async () => {
  const cfg = await mkdtemp(join(os.tmpdir(), "obs-cfg-"));
  const cmd = { executable: "/usr/bin/streamplace", args: ["--hidden"] };
  const file = await writeDesktopLaunchConfig(cfg, cmd);
  assert.equal(
    file,
    join(cfg, "plugin_config", "obs-streamplace", "desktop.json"),
  );
  assert.deepEqual(JSON.parse(await readFile(file, "utf8")), cmd);
});
