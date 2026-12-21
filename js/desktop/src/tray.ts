import { BrowserWindow, Menu, nativeImage, Tray } from "electron";
import { resolve } from "path";
import getEnv from "./env";

export const getLogoPath = (): string => {
  if (getEnv().isDev) {
    return resolve(process.cwd(), "assets", "images", "streamplace-logo.png");
  }
  return resolve(process.resourcesPath, "streamplace-logo.png");
};

export const showWindow = (window: BrowserWindow): void => {
  if (window.isDestroyed()) return;
  if (window.isMinimized()) window.restore();
  window.show();
  window.focus();
};

export const createTray = (window: BrowserWindow, onQuit: () => void): Tray => {
  const size =
    process.platform === "darwin" ? 18 : process.platform === "linux" ? 22 : 32;
  const icon = nativeImage
    .createFromPath(getLogoPath())
    .resize({ width: size, height: size });
  const tray = new Tray(icon);
  tray.setToolTip("Streamplace Desktop");

  const updateMenu = () => {
    const visible = !window.isDestroyed() && window.isVisible();
    tray.setContextMenu(
      Menu.buildFromTemplate([
        {
          label: visible ? "Hide Streamplace" : "Open Streamplace",
          click: () => {
            if (window.isDestroyed()) return;
            if (window.isVisible()) {
              window.hide();
            } else {
              showWindow(window);
            }
          },
        },
        { type: "separator" },
        {
          label: "Quit Streamplace",
          click: onQuit,
        },
      ]),
    );
  };

  updateMenu();
  window.on("show", updateMenu);
  window.on("hide", updateMenu);

  if (process.platform !== "darwin") {
    tray.on("click", () => showWindow(window));
  }

  return tray;
};
