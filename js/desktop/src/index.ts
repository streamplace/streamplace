import { app, BrowserWindow, dialog, ipcMain, shell, Tray } from "electron";
import { readFileSync } from "node:fs";
import { homedir } from "node:os";
import { join } from "node:path";
import { parseArgs } from "node:util";
import "source-map-support/register";
import { generatePrivateKey } from "viem/accounts";
import {
  initDiscordPresence,
  shutdownDiscordPresence,
  updateDiscordPresence,
  type DiscordPresence,
} from "./discord";
import getEnv from "./env";
import makeNode, { getHTTPAddr, getInternalAddr, getLogDir } from "./node";
import { configureStream, installPlugin, status as obsStatus } from "./obs";
import {
  getStartOnBoot,
  initStartOnBoot,
  setStartOnBoot,
  writeDesktopLaunchConfig,
} from "./startup";
import {
  configureStreamWebsiteSwitches,
  runStreamWebsite,
} from "./stream-website";
import {
  DEFAULT_BITRATE_KBPS,
  DEFAULT_FPS,
  DEFAULT_HEIGHT,
  DEFAULT_PARTITION,
  DEFAULT_WHIP_ENDPOINT,
  DEFAULT_WIDTH,
  parseStreamWebsiteConfig,
  redactArgsForLog,
} from "./stream-website-config";
import runTests, { allTestNames } from "./tests/test-runner";
import { createTray, showWindow } from "./tray";
import initUpdater from "./updater";
import {
  applyTitleBarOverlay,
  makeWindow,
  type TitleBarOverlayConfig,
} from "./window";

const openLogFolder = async (): Promise<void> => {
  const error = await shell.openPath(getLogDir());
  if (error) throw new Error(error);
};

// Handle creating/removing shortcuts on Windows when installing/uninstalling.
if (require("electron-squirrel-startup")) {
  app.quit();
} else {
  // Electron leaves Chromium switches and the app entry in process.argv.
  // Keep parsing our own options without rejecting those Electron arguments.
  const { values: args, positionals } = parseArgs({
    strict: false,
    allowPositionals: true,
    options: {
      path: {
        type: "string",
        default: "/desktop",
      },
      hidden: {
        type: "boolean",
        default: false,
      },
      "self-test": {
        type: "boolean",
      },
      "self-test-duration": {
        type: "string",
        default: "300000",
      },
      "tests-to-run": {
        type: "string",
        default: allTestNames.join(","),
      },
      "stream-website": {
        type: "string",
      },
      transport: {
        type: "string",
        default: "fmp4",
      },
      codec: {
        type: "string",
        default: "h264",
      },
      "whip-endpoint": {
        type: "string",
        default: DEFAULT_WHIP_ENDPOINT,
      },
      "fmp4-endpoint": {
        type: "string",
      },
      "stream-key": {
        type: "string",
      },
      width: {
        type: "string",
        default: String(DEFAULT_WIDTH),
      },
      height: {
        type: "string",
        default: String(DEFAULT_HEIGHT),
      },
      fps: {
        type: "string",
        default: String(DEFAULT_FPS),
      },
      bitrate: {
        type: "string",
        default: String(DEFAULT_BITRATE_KBPS),
      },
      "show-window": {
        type: "boolean",
        default: false,
      },
      partition: {
        type: "string",
        default: DEFAULT_PARTITION,
      },
      "atproto-handle": {
        type: "string",
      },
      "atproto-password": {
        type: "string",
      },
      "atproto-password-file": {
        type: "string",
      },
    },
  });
  const path = args.path;
  const hidden = args.hidden;
  const testsToRun = args["tests-to-run"];
  const testDuration = args["self-test-duration"];
  const selfTest = args["self-test"];
  const streamWebsite = args["stream-website"];
  const transport = args.transport;
  const codec = args.codec;
  const whipEndpoint = args["whip-endpoint"];
  const fmp4Endpoint = args["fmp4-endpoint"];
  const streamKey = args["stream-key"];
  const width = args.width;
  const height = args.height;
  const fps = args.fps;
  const bitrate = args.bitrate;
  const showWebsiteWindow = args["show-window"];
  const partition = args.partition;
  const atprotoHandle = args["atproto-handle"];
  const atprotoPassword = args["atproto-password"];
  const atprotoPasswordFile = args["atproto-password-file"];
  if (
    typeof path !== "string" ||
    typeof hidden !== "boolean" ||
    typeof testsToRun !== "string" ||
    typeof testDuration !== "string" ||
    (selfTest !== undefined && typeof selfTest !== "boolean") ||
    (streamWebsite !== undefined && typeof streamWebsite !== "string") ||
    typeof transport !== "string" ||
    typeof codec !== "string" ||
    typeof whipEndpoint !== "string" ||
    (fmp4Endpoint !== undefined && typeof fmp4Endpoint !== "string") ||
    (streamKey !== undefined && typeof streamKey !== "string") ||
    typeof width !== "string" ||
    typeof height !== "string" ||
    typeof fps !== "string" ||
    typeof bitrate !== "string" ||
    typeof showWebsiteWindow !== "boolean" ||
    typeof partition !== "string" ||
    (atprotoHandle !== undefined && typeof atprotoHandle !== "string") ||
    (atprotoPassword !== undefined && typeof atprotoPassword !== "string") ||
    (atprotoPasswordFile !== undefined &&
      typeof atprotoPasswordFile !== "string")
  ) {
    throw new TypeError("Invalid Streamplace Desktop command-line options");
  }
  const env = getEnv();
  console.log(
    "starting with: ",
    JSON.stringify({ args: redactArgsForLog(args), positionals, env }, null, 2),
  );

  if (streamWebsite) {
    configureStreamWebsiteSwitches();
  }

  let mainWindow: BrowserWindow | undefined;
  let tray: Tray | undefined;
  let isQuitting = false;
  let pendingShow = false;
  const prepareQuit = () => {
    isQuitting = true;
    if (tray && !tray.isDestroyed()) {
      tray.destroy();
    }
  };

  const gotLock =
    selfTest || streamWebsite ? true : app.requestSingleInstanceLock();
  if (!gotLock) {
    app.quit();
  } else {
    app.on("second-instance", (_event, argv) => {
      if (argv.includes("--hidden")) return;
      if (mainWindow) {
        showWindow(mainWindow);
      } else {
        pendingShow = true;
      }
    });

    app.on("before-quit", prepareQuit);

    app.on("ready", async () => {
      if (selfTest) {
        // The self-tests stream with a key of their own.
        const privateKey = (process.env.AQD_ADMIN_ACCOUNT_KEY ??
          generatePrivateKey()) as `0x${string}`;
        app.on("window-all-closed", () => {
          // need to override this to prevent the app from quitting
        });
        const success = await runTests(
          testsToRun.split(","),
          testDuration,
          privateKey,
        );
        console.log("tests finished");
        if (!success) {
          app.exit(1);
        } else {
          app.exit(0);
        }
      } else if (streamWebsite) {
        app.on("window-all-closed", () => {
          // Exit is controlled explicitly by runStreamWebsite.
        });
        try {
          const expandedPasswordFile = atprotoPasswordFile
            ? atprotoPasswordFile.startsWith("~/")
              ? join(homedir(), atprotoPasswordFile.slice(2))
              : atprotoPasswordFile
            : undefined;
          const resolvedAtprotoPassword =
            atprotoPassword ??
            (expandedPasswordFile
              ? readFileSync(expandedPasswordFile, "utf8").replace(/\r?\n$/, "")
              : process.env.SP_ATPROTO_PASSWORD);
          const config = parseStreamWebsiteConfig({
            url: streamWebsite,
            transport,
            codec,
            whipEndpoint,
            fmp4Endpoint,
            streamKey: streamKey ?? process.env.SP_STREAM_KEY,
            width,
            height,
            fps,
            bitrate,
            showWindow: showWebsiteWindow,
            partition,
            atprotoHandle: atprotoHandle ?? process.env.SP_ATPROTO_HANDLE,
            atprotoPassword: resolvedAtprotoPassword,
          });
          const exitCode = await runStreamWebsite(config);
          app.exit(exitCode);
        } catch (e) {
          console.error(
            "[stream-website] failed:",
            e instanceof Error ? e.message : String(e),
          );
          app.exit(1);
        }
      } else {
        try {
          await start({});
        } catch (e) {
          console.error(e);
          const dialogOpts: Electron.MessageBoxOptions = {
            type: "info",
            buttons: ["Open log folder", "Quit Streamplace"],
            cancelId: 1,
            title: "Error on Bootup",
            message:
              "Please report to the Streamplace developers at git.stream.place!",
            detail: e instanceof Error ? `${e.message}\n${e.stack}` : String(e),
          };

          try {
            const { response } = await dialog.showMessageBox(dialogOpts);
            if (response === 0) await openLogFolder();
          } catch (error) {
            console.error(error);
          } finally {
            app.quit();
          }
        }
      }
    });
  }

  const start = async (env: { [k: string]: string }): Promise<void> => {
    // Keep running in the system tray when the window is closed/hidden.
    app.on("window-all-closed", () => {
      if (isQuitting) {
        app.quit();
      }
    });
    const { skipNode, noUpdate } = getEnv();
    if (!noUpdate) {
      initUpdater(prepareQuit);
    }
    initStartOnBoot().catch((e) =>
      console.error("Failed to initialize start-on-boot", e),
    );
    writeDesktopLaunchConfig().catch((e) =>
      console.error("Failed to write OBS Desktop launch config", e),
    );
    let loadAddr: string;
    let obsServer = `http://${getInternalAddr(env)}`;
    // An external dev node (AQD_SKIP_NODE) is single-user only if told so.
    let singleUser = !!process.env.SP_UPSTREAM_STATION;
    if (!skipNode) {
      const node = await makeNode({ env, autoQuit: true });
      loadAddr = node.addr;
      obsServer = node.internalAddr;
      singleUser = node.singleUser;
    } else {
      loadAddr = `http://${getHTTPAddr(env)}`;
    }
    initDiscordPresence(loadAddr);
    const startHidden =
      !pendingShow &&
      (hidden ||
        (process.platform === "darwin" &&
          app.getLoginItemSettings().wasOpenedAtLogin));
    const window = await makeWindow({ show: !startHidden });
    mainWindow = window;
    window.on("close", (event) => {
      if (!isQuitting) {
        event.preventDefault();
        window.hide();
      }
    });
    tray = createTray(window, () => app.quit());
    // macOS keeps the app open with no window; don't leave a stale status.
    window.once("closed", shutdownDiscordPresence);

    // The node serves the bundled frontend in production and proxies the dev
    // server in development; either way its own origin has the APIs.
    const startPath = `${loadAddr}${path}`;

    // For the OBS setup screen and system-browser logins, through
    // SP_ELECTRON in preload.ts. Only the app's own pages may call them.
    const appOrigin = new URL(startPath).origin;
    const handleIPC = <A extends unknown[]>(
      channel: string,
      fn: (...args: A) => unknown,
    ) =>
      ipcMain.handle(channel, (e, ...args) => {
        if (e.senderFrame?.origin !== appOrigin) {
          throw new Error(`${channel} is only available to ${appOrigin}`);
        }
        return fn(...(args as A));
      });
    handleIPC("app:openLogFolder", openLogFolder);
    handleIPC("app:focus", () => showWindow(window));
    handleIPC("app:getStartOnBoot", () => getStartOnBoot());
    handleIPC("app:setStartOnBoot", (enabled: boolean) =>
      setStartOnBoot(Boolean(enabled)),
    );
    handleIPC("window:setTitleBarOverlay", (opts: TitleBarOverlayConfig) =>
      applyTitleBarOverlay(window, opts),
    );
    handleIPC("obs:status", () => obsStatus(obsServer));
    handleIPC("obs:installPlugin", async () => {
      const result = await installPlugin();
      if (result.ok) {
        writeDesktopLaunchConfig().catch((e) =>
          console.error("Failed to write OBS Desktop launch config", e),
        );
      }
      return result;
    });
    handleIPC("obs:configureStream", async () =>
      singleUser
        ? configureStream(obsServer)
        : {
            ok: false,
            error:
              "This node has no upstream station, so OBS needs a stream key.",
          },
    );
    handleIPC("obs:stopOnTeleport", async (enabled?: boolean) => {
      if (!singleUser) return undefined;
      if (enabled !== undefined && typeof enabled !== "boolean") {
        throw new TypeError("Expected a boolean OBS stop-on-teleport setting");
      }
      const response = await fetch(
        `${obsServer}/api/desktop/obs-stop-on-teleport`,
        {
          ...(enabled !== undefined && {
            method: "PUT",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify(enabled),
          }),
          signal: AbortSignal.timeout(5000),
        },
      );
      if (!response.ok) {
        throw new Error(
          `OBS stop-on-teleport setting: HTTP ${response.status}`,
        );
      }
      return response.json();
    });
    handleIPC("auth:openLogin", async (url: string) => {
      // The app may point at a custom node, so any web page is allowed here;
      // never hand an arbitrary scheme to the OS.
      const { protocol } = new URL(url);
      if (protocol !== "http:" && protocol !== "https:") {
        throw new Error(`refusing to open ${url}`);
      }
      await shell.openExternal(url);
    });
    handleIPC("discord:update", (presence: DiscordPresence) =>
      updateDiscordPresence(presence),
    );
    app.once("before-quit", shutdownDiscordPresence);

    console.log(`opening ${startPath}`);
    window.loadURL(startPath);

    const checkObsPlugin = () => {
      offerObsPlugin(window, obsServer).catch((e) =>
        console.error("OBS plugin check failed", e),
      );
    };
    if (startHidden) {
      window.once("show", checkObsPlugin);
    } else {
      checkObsPlugin();
    }
  };

  // Offers to install or update the bundled OBS plugin when OBS could load it.
  const offerObsPlugin = async (window: BrowserWindow, obsServer: string) => {
    const { obs, plugin, obsRunning } = await obsStatus(obsServer);
    if (obs !== "installed" || plugin === "current" || plugin === "unbundled") {
      return;
    }
    const verb = plugin === "outdated" ? "Update" : "Install";
    const { response } = await dialog.showMessageBox(window, {
      type: "question",
      buttons: [verb, "Later"],
      title: "Streamplace OBS plugin",
      message: `${verb} the Streamplace plugin for OBS?`,
      detail:
        obsRunning && process.platform === "win32"
          ? `Close OBS first, then choose ${verb}.`
          : "OBS streams to Streamplace through it.",
    });
    if (response !== 0) {
      return;
    }
    const { ok, error, restartObs } = await installPlugin();
    if (!ok) {
      await dialog.showMessageBox(window, {
        type: "error",
        title: "Streamplace OBS plugin",
        message: "Couldn't install the OBS plugin",
        detail: error,
      });
    } else {
      writeDesktopLaunchConfig().catch((e) =>
        console.error("Failed to write OBS Desktop launch config", e),
      );
      if (restartObs) {
        await dialog.showMessageBox(window, {
          type: "info",
          title: "Streamplace OBS plugin",
          message: "Restart OBS to load the new plugin.",
        });
      }
    }
  };

  app.on("activate", () => {
    if (mainWindow) {
      showWindow(mainWindow);
    }
  });
}
