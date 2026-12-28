import { contextBridge, ipcRenderer } from "electron";
import type {
  CaptureLogLevel,
  StreamWebsiteCaptureBridge,
} from "./capture-bridge";

const bridge: StreamWebsiteCaptureBridge = {
  getConfig: () => ipcRenderer.invoke("stream-website:get-config"),
  sendWhipOffer: (offerSdp: string) =>
    ipcRenderer.invoke("stream-website:whip-offer", offerSdp),
  startPush: () => ipcRenderer.invoke("stream-website:push-start"),
  pushChunk: (chunk: Uint8Array) =>
    ipcRenderer.invoke("stream-website:push-chunk", chunk),
  log: (level: CaptureLogLevel, message: string) => {
    ipcRenderer.send("stream-website:log", level, message);
  },
  fatal: (message: string) => {
    ipcRenderer.send("stream-website:fatal", message);
  },
};

contextBridge.exposeInMainWorld("SP_CAPTURE", bridge);
