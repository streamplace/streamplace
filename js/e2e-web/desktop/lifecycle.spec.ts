import { existsSync } from "node:fs";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { expect, test } from "./fixture";
import { loginThroughSystemBrowser } from "./login";

test("tray close-to-hide, custom titlebar, start on boot, OBS launch config, and --hidden start", async ({
  desktop,
  request,
}) => {
  await loginThroughSystemBrowser(desktop);
  const { page, nodeURL } = desktop;
  const app = desktop.electronApp();

  // Custom draggable titlebar renders inside Electron.
  const titlebar = page.getByTestId("desktop-titlebar");
  await expect(titlebar).toBeVisible();
  const dragRegion = await titlebar.evaluate((el) =>
    getComputedStyle(el).getPropertyValue("-webkit-app-region"),
  );
  expect(dragRegion.trim()).toBe("drag");

  // OBS plugin launch config points back to Desktop with --hidden.
  const configHome = await app.evaluate(() => process.env.XDG_CONFIG_HOME!);
  const launchCfgPath = join(
    configHome,
    "obs-studio",
    "plugin_config",
    "obs-streamplace",
    "desktop.json",
  );
  await expect
    .poll(async () =>
      JSON.parse(await readFile(launchCfgPath, "utf8").catch(() => "null")),
    )
    .toEqual(
      expect.objectContaining({
        executable: expect.any(String),
        args: ["--hidden"],
      }),
    );

  // Start-on-boot toggle writes and deletes the Linux XDG autostart entry.
  const autostartFile = join(
    configHome,
    "autostart",
    "streamplace-desktop.desktop",
  );
  const toggle = page.getByTestId("desktop-start-on-boot");
  await expect(toggle).toBeVisible();
  await expect(toggle).toHaveAttribute("aria-checked", "false");

  await toggle.click();
  await expect(toggle).toHaveAttribute("aria-checked", "true");
  await expect
    .poll(() => readFile(autostartFile, "utf8").catch(() => ""))
    .toContain("--hidden");

  await toggle.click();
  await expect(toggle).toHaveAttribute("aria-checked", "false");
  await expect.poll(() => existsSync(autostartFile)).toBe(false);

  // Closing the window hides it to the tray without stopping the local node.
  await app.evaluate(({ BrowserWindow }) => {
    BrowserWindow.getAllWindows()[0]?.close();
  });
  await expect
    .poll(() =>
      app.evaluate(({ BrowserWindow }) =>
        BrowserWindow.getAllWindows()[0]?.isVisible(),
      ),
    )
    .toBe(false);
  expect((await request.get(`${nodeURL}/api/healthz`)).ok()).toBe(true);

  // Focusing through the app bridge restores the hidden window.
  await page.evaluate(() => (window as any).SP_ELECTRON.app.focus());
  await expect
    .poll(() =>
      app.evaluate(({ BrowserWindow }) =>
        BrowserWindow.getAllWindows()[0]?.isVisible(),
      ),
    )
    .toBe(true);

  // Relaunching with --hidden starts the node without showing the window.
  await desktop.restart(["--hidden"]);
  const hiddenApp = desktop.electronApp();
  await expect
    .poll(() =>
      hiddenApp.evaluate(({ BrowserWindow }) =>
        BrowserWindow.getAllWindows()[0]?.isVisible(),
      ),
    )
    .toBe(false);
  expect((await request.get(`${nodeURL}/api/healthz`)).ok()).toBe(true);
});
