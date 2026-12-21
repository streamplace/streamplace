import { BrowserWindow } from "electron";
import getEnv from "./env";
import { getLogoPath } from "./tray";

export const TITLE_BAR_HEIGHT = 36;

export type TitleBarOverlayConfig = {
  color?: string;
  symbolColor?: string;
  height?: number;
};

export const applyTitleBarOverlay = (
  window: BrowserWindow,
  opts: TitleBarOverlayConfig,
): void => {
  if (
    process.platform === "darwin" ||
    window.isDestroyed() ||
    typeof window.setTitleBarOverlay !== "function"
  ) {
    return;
  }
  const overlay: Electron.TitleBarOverlayOptions = {};
  if (typeof opts.color === "string") overlay.color = opts.color;
  if (typeof opts.symbolColor === "string") {
    overlay.symbolColor = opts.symbolColor;
  }
  if (typeof opts.height === "number" && opts.height > 0) {
    overlay.height = Math.round(opts.height);
  }
  try {
    window.setTitleBarOverlay(overlay);
  } catch (error) {
    console.error("Failed to update titleBarOverlay", error);
  }
};

export const makeWindow = async (opts?: {
  show?: boolean;
}): Promise<BrowserWindow> => {
  const { isDev } = getEnv();
  const isMac = process.platform === "darwin";
  const window = new BrowserWindow({
    height: 600,
    width: 800,
    show: opts?.show ?? true,
    icon: getLogoPath(),
    backgroundColor: "#0a0a0b",
    titleBarStyle: "hidden",
    titleBarOverlay: isMac
      ? true
      : {
          color: "#0a0a0b",
          symbolColor: "#ebebec",
          height: TITLE_BAR_HEIGHT,
        },
    ...(isMac && { trafficLightPosition: { x: 12, y: 12 } }),
    webPreferences: {
      // Forge's dev preload bundle uses __dirname, which a sandboxed preload
      // doesn't define; context isolation still keeps Node out of the page.
      sandbox: !isDev,
      preload: MAIN_WINDOW_PRELOAD_WEBPACK_ENTRY,
    },
  });

  // Window-level bindings work under Wayland, where global shortcuts don't.
  window.webContents.on("before-input-event", (event, input) => {
    if (input.type !== "keyDown") {
      return;
    }
    const key = input.key.toLowerCase();
    const devtools =
      (input.shift && (input.control || input.meta) && key === "i") ||
      (input.meta && input.alt && key === "i");
    if (devtools) {
      event.preventDefault();
      window.webContents.toggleDevTools();
      return;
    }
    if (input.shift && (input.control || input.meta) && key === "r") {
      event.preventDefault();
      window.webContents.reload();
    }
  });

  window.removeMenu();

  return window;
};
