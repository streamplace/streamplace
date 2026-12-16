import { contextBridge, ipcRenderer } from "electron";

// Handled in index.ts; see obs.ts, startup.ts, and window.ts for the shapes.
contextBridge.exposeInMainWorld("SP_ELECTRON", {
  isElectron: true,
  platform: process.platform,
  app: {
    openLogFolder: () => ipcRenderer.invoke("app:openLogFolder"),
    focus: () => ipcRenderer.invoke("app:focus"),
    getStartOnBoot: () => ipcRenderer.invoke("app:getStartOnBoot"),
    setStartOnBoot: (enabled: boolean) =>
      ipcRenderer.invoke("app:setStartOnBoot", enabled),
  },
  window: {
    setTitleBarOverlay: (opts: {
      color?: string;
      symbolColor?: string;
      height?: number;
    }) => ipcRenderer.invoke("window:setTitleBarOverlay", opts),
  },
  obs: {
    status: () => ipcRenderer.invoke("obs:status"),
    installPlugin: () => ipcRenderer.invoke("obs:installPlugin"),
    configureStream: () => ipcRenderer.invoke("obs:configureStream"),
    stopOnTeleport: (enabled?: boolean) =>
      ipcRenderer.invoke("obs:stopOnTeleport", enabled),
  },
  // Rich presence while this account's livestream is live.
  discord: {
    update: (presence: { enabled: boolean; did?: string }) =>
      ipcRenderer.invoke("discord:update", presence),
  },
  // Desktop logins open in the system browser so passkeys work; the local
  // node holds the callback for the app to poll.
  auth: {
    openLogin: (url: string) => ipcRenderer.invoke("auth:openLogin", url),
  },
});
