import { app, BrowserWindow, ipcMain, session } from "electron";
import { once } from "events";
import { request, type ClientRequest } from "http";
import { request as httpsRequest } from "https";
import type { CaptureConfig, CaptureLogLevel } from "./capture-bridge";
import getEnv from "./env";
import makeNode from "./node";
import {
  resolveAtprotoIdentity,
  simulateAtprotoOAuth,
} from "./stream-website-atproto";
import type { StreamWebsiteConfig } from "./stream-website-config";

const CAPTURER_PARTITION = "stream-website-capturer";

/**
 * Configure Chromium switches before `app.whenReady()` so hidden target pages
 * render at full FPS and WebAudio/WebRTC audio plays without a user gesture.
 */
export function configureStreamWebsiteSwitches(): void {
  app.commandLine.appendSwitch("autoplay-policy", "no-user-gesture-required");
  app.commandLine.appendSwitch("disable-background-timer-throttling");
  app.commandLine.appendSwitch("disable-renderer-backgrounding");
  app.commandLine.appendSwitch("disable-backgrounding-occluded-windows");
}

async function deleteWhipResource(
  resourceUrl: string,
  streamKey: string,
): Promise<void> {
  try {
    await fetch(resourceUrl, {
      method: "DELETE",
      headers: {
        Authorization: `Bearer ${streamKey}`,
      },
      signal: AbortSignal.timeout(3000),
    });
  } catch {
    // Best-effort WHIP teardown.
  }
}

/**
 * Streams the website. The fMP4 transport pushes to `--fmp4-endpoint`, or else
 * to a bundled node started for this run, which forwards to its station.
 */
export async function runStreamWebsite(
  config: StreamWebsiteConfig,
): Promise<number> {
  const ingestPath = `/api/ingest/fmp4/${encodeURIComponent(config.streamKey)}`;
  if (config.transport === "whip") return captureWebsite(config);
  if (config.fmp4Endpoint) {
    return captureWebsite(config, config.fmp4Endpoint + ingestPath);
  }
  const node = await makeNode({
    env: {},
    autoQuit: false,
    logName: "stream-website-node",
  });
  const exited = once(node.proc, "exit");
  try {
    return await Promise.race([
      captureWebsite(config, node.internalAddr + ingestPath),
      exited.then(() => {
        console.error("[stream-website] node exited, stopping stream");
        return 1;
      }),
    ]);
  } finally {
    if (node.proc.exitCode === null && node.proc.signalCode === null) {
      node.proc.kill("SIGTERM");
      await exited;
    }
  }
}

async function captureWebsite(
  config: StreamWebsiteConfig,
  fmp4Url?: string,
): Promise<number> {
  const { isDev } = getEnv();
  const targetSession = session.fromPartition(config.partition);

  // Deny host device/permission prompts for the arbitrary captured website.
  targetSession.setPermissionRequestHandler(
    (_webContents, _permission, callback) => {
      callback(false);
    },
  );

  const useOffscreen = !config.showWindow;
  const targetWindow = new BrowserWindow({
    width: config.width,
    height: config.height,
    useContentSize: true,
    show: config.showWindow,
    frame: config.showWindow,
    resizable: config.showWindow,
    enableLargerThanScreen: true,
    backgroundColor: "#000000",
    webPreferences: {
      session: targetSession,
      contextIsolation: true,
      sandbox: true,
      nodeIntegration: false,
      backgroundThrottling: false,
      // Hidden OS windows stop receiving compositor BeginFrame callbacks on
      // Wayland/macOS after their first paint; offscreen mode drives Viz with
      // its own frame clock at `config.fps` while remaining invisible.
      ...(useOffscreen && { offscreen: true }),
    },
  });
  targetWindow.removeMenu();
  targetWindow.setContentSize(config.width, config.height);
  if (useOffscreen) {
    targetWindow.webContents.setFrameRate(config.fps);
    targetWindow.webContents.startPainting();
  }

  if (!config.showWindow) {
    targetWindow.webContents.setWindowOpenHandler(() => ({ action: "deny" }));
  }

  targetWindow.webContents.on("console-message", (event) => {
    if (event.level === "error" || event.level === "warning") {
      console.log(`[stream-website:page:${event.level}] ${event.message}`);
    }
  });
  targetWindow.webContents.on("render-process-gone", (_event, details) => {
    console.error(
      `[stream-website] target renderer crashed: ${details.reason} (exitCode=${details.exitCode})`,
    );
  });

  // The fMP4 URL carries the stream key; log only its origin.
  const destination = fmp4Url
    ? `fMP4 ${config.codec} ${new URL(fmp4Url).origin}`
    : config.whipUrl;
  console.log(
    `[stream-website] preparing ${config.url} (${config.width}x${config.height}@${config.fps}fps -> ${destination})`,
  );
  try {
    if (config.atproto) {
      const { pdsUrl } = await resolveAtprotoIdentity(config.atproto.handle);
      const dbg = targetWindow.webContents.debugger;
      dbg.attach("1.3");
      await simulateAtprotoOAuth(
        {
          send: (method, params) => dbg.sendCommand(method, params),
          on: (event, listener) =>
            dbg.on("message", (_e, method, params) => {
              if (method === event) listener(params);
            }),
        },
        {
          pdsUrl,
          identifier: config.atproto.handle,
          password: config.atproto.password,
        },
      );
    }
    await targetWindow.loadURL(config.url);
  } catch (err) {
    if (!targetWindow.isDestroyed()) {
      targetWindow.destroy();
    }
    throw err;
  }
  console.log("[stream-website] target page ready");

  const capturerSession = session.fromPartition(CAPTURER_PARTITION);
  let captureWindow: BrowserWindow | null = null;
  let whipResourceUrl: string | undefined;
  let push: { req: ClientRequest; error?: Error } | undefined;
  const endPush = () => {
    push?.req.destroy();
    push = undefined;
  };

  // Electron 45 gates getDisplayMedia behind both setPermissionRequestHandler
  // ("display-capture") and setDisplayMediaRequestHandler.
  capturerSession.setPermissionRequestHandler(
    (webContents, permission, callback) => {
      const allowed =
        captureWindow !== null &&
        webContents === captureWindow.webContents &&
        permission === "display-capture";
      callback(allowed);
    },
  );
  capturerSession.setDisplayMediaRequestHandler((_request, callback) => {
    if (targetWindow.isDestroyed()) {
      callback({});
      return;
    }
    callback({
      video: targetWindow.webContents.mainFrame,
      audio: targetWindow.webContents.mainFrame,
      enableLocalEcho: false,
    });
  });

  captureWindow = new BrowserWindow({
    width: 320,
    height: 180,
    show: false,
    webPreferences: {
      session: capturerSession,
      contextIsolation: true,
      // Forge's dev preload bundle uses __dirname, which a sandboxed preload
      // doesn't define; context isolation still keeps Node out of the page.
      sandbox: !isDev,
      nodeIntegration: false,
      backgroundThrottling: false,
      preload: CAPTURE_WINDOW_PRELOAD_WEBPACK_ENTRY,
    },
  });

  const isCapturerFrame = (senderFrame: Electron.WebFrameMain | null) =>
    captureWindow !== null &&
    !captureWindow.isDestroyed() &&
    senderFrame === captureWindow.webContents.mainFrame;

  return new Promise<number>((resolve) => {
    let settled = false;

    const cleanup = async (exitCode: number) => {
      if (settled) return;
      settled = true;

      process.off("SIGINT", onSignal);
      process.off("SIGTERM", onSignal);
      ipcMain.removeHandler("stream-website:get-config");
      ipcMain.removeHandler("stream-website:whip-offer");
      ipcMain.removeHandler("stream-website:push-start");
      ipcMain.removeHandler("stream-website:push-chunk");
      endPush();
      ipcMain.removeListener("stream-website:log", onLog);
      ipcMain.removeListener("stream-website:fatal", onFatal);

      if (whipResourceUrl) {
        const resourceToDelete = whipResourceUrl;
        whipResourceUrl = undefined;
        await deleteWhipResource(resourceToDelete, config.streamKey);
      }

      if (captureWindow && !captureWindow.isDestroyed()) {
        captureWindow.destroy();
      }
      if (!targetWindow.isDestroyed()) {
        targetWindow.destroy();
      }
      resolve(exitCode);
    };

    const onSignal = (signal: NodeJS.Signals) => {
      console.log(`[stream-website] received ${signal}, shutting down`);
      void cleanup(0);
    };

    const onLog = (
      event: Electron.IpcMainEvent,
      level: CaptureLogLevel,
      message: string,
    ) => {
      if (!isCapturerFrame(event.senderFrame)) return;
      if (level === "error") {
        console.error(`[stream-website] ${message}`);
      } else if (level === "warn") {
        console.warn(`[stream-website] ${message}`);
      } else {
        console.log(`[stream-website] ${message}`);
      }
    };

    const onFatal = (event: Electron.IpcMainEvent, message: string) => {
      if (!isCapturerFrame(event.senderFrame)) return;
      console.error(`[stream-website] fatal: ${message}`);
      void cleanup(1);
    };

    ipcMain.handle("stream-website:get-config", (event): CaptureConfig => {
      if (!isCapturerFrame(event.senderFrame)) {
        throw new Error("Unauthorized stream-website:get-config caller");
      }
      return {
        width: config.width,
        height: config.height,
        fps: config.fps,
        bitrateKbps: config.bitrateKbps,
        transport: config.transport,
        codec: config.codec,
      };
    });

    ipcMain.handle("stream-website:push-start", (event) => {
      if (!isCapturerFrame(event.senderFrame) || !fmp4Url) {
        throw new Error("Unauthorized stream-website:push-start caller");
      }
      endPush();
      const send = fmp4Url.startsWith("https:") ? httpsRequest : request;
      const current: { req: ClientRequest; error?: Error } = {
        req: send(fmp4Url, {
          method: "POST",
          headers: { "Content-Type": "video/mp4" },
        }),
      };
      current.req.on("error", (err) => {
        current.error ??= err;
      });
      // The node answers only when the stream ends or is refused.
      current.req.on("response", (res) => {
        let body = "";
        res.setEncoding("utf8");
        res.on("data", (data: string) => (body += data));
        res.on("end", () => {
          current.error ??= new Error(
            `fMP4 push ended with HTTP ${res.statusCode}: ${body.trim()}`,
          );
          current.req.destroy();
        });
      });
      push = current;
    });

    ipcMain.handle(
      "stream-website:push-chunk",
      async (event, chunk: Uint8Array) => {
        if (!isCapturerFrame(event.senderFrame)) {
          throw new Error("Unauthorized stream-website:push-chunk caller");
        }
        const current = push;
        if (!current) throw new Error("No fMP4 push is open");
        if (current.error) throw current.error;
        if (!current.req.write(chunk)) {
          const settled = new AbortController();
          const { signal } = settled;
          try {
            await Promise.race([
              once(current.req, "drain", { signal }),
              once(current.req, "close", { signal }),
            ]);
          } finally {
            settled.abort();
          }
        }
        if (current.error) throw current.error;
        if (current.req.destroyed) throw new Error("fMP4 push closed");
      },
    );

    ipcMain.handle(
      "stream-website:whip-offer",
      async (event, offerSdp: string) => {
        if (!isCapturerFrame(event.senderFrame)) {
          throw new Error("Unauthorized stream-website:whip-offer caller");
        }
        if (typeof offerSdp !== "string" || offerSdp.length === 0) {
          throw new Error("Invalid SDP offer");
        }
        if (whipResourceUrl) {
          const prev = whipResourceUrl;
          whipResourceUrl = undefined;
          await deleteWhipResource(prev, config.streamKey);
        }
        const response = await fetch(config.whipUrl, {
          method: "POST",
          headers: {
            "Content-Type": "application/sdp",
            Authorization: `Bearer ${config.streamKey}`,
          },
          body: offerSdp,
          signal: AbortSignal.timeout(15_000),
        });
        const body = await response.text();
        if (!response.ok) {
          throw new Error(
            `WHIP POST ${config.whipUrl} failed with HTTP ${response.status}: ${body.trim()}`,
          );
        }
        const location = response.headers.get("location");
        if (location) {
          try {
            whipResourceUrl = new URL(location, config.whipUrl).toString();
          } catch {
            // ignore malformed location header
          }
        }
        return { answerSdp: body };
      },
    );

    ipcMain.on("stream-website:log", onLog);
    ipcMain.on("stream-website:fatal", onFatal);
    process.on("SIGINT", onSignal);
    process.on("SIGTERM", onSignal);

    targetWindow.on("closed", () => {
      console.log("[stream-website] target window closed, stopping stream");
      void cleanup(0);
    });

    captureWindow.webContents.on("console-message", (event) => {
      console.log(`[stream-website:capturer:${event.level}] ${event.message}`);
    });

    captureWindow.webContents.on(
      "did-fail-load",
      (_event, errorCode, errorDescription, validatedURL) => {
        console.error(
          `[stream-website] capture window failed to load ${validatedURL}: ${errorDescription} (${errorCode})`,
        );
        void cleanup(1);
      },
    );

    captureWindow.webContents.on("render-process-gone", (_event, details) => {
      console.error(
        `[stream-website] capture renderer crashed: ${details.reason} (exitCode=${details.exitCode})`,
      );
      void cleanup(1);
    });

    captureWindow.loadURL(CAPTURE_WINDOW_WEBPACK_ENTRY).catch((err) => {
      console.error("[stream-website] failed to load capture renderer:", err);
      void cleanup(1);
    });
  });
}
