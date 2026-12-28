import type {
  StreamWebsiteTransport,
  StreamWebsiteVideoCodec,
} from "./stream-website-config";

export interface CaptureConfig {
  width: number;
  height: number;
  fps: number;
  bitrateKbps: number;
  transport: StreamWebsiteTransport;
  codec: StreamWebsiteVideoCodec;
}

export interface WhipOfferResult {
  answerSdp: string;
}

export type CaptureLogLevel = "info" | "warn" | "error";

export interface StreamWebsiteCaptureBridge {
  getConfig: () => Promise<CaptureConfig>;
  sendWhipOffer: (offerSdp: string) => Promise<WhipOfferResult>;
  /** Opens a new fMP4 push to the node, replacing any previous one. */
  startPush: () => Promise<void>;
  /** Resolves once the node's connection has taken the chunk. */
  pushChunk: (chunk: Uint8Array) => Promise<void>;
  log: (level: CaptureLogLevel, message: string) => void;
  fatal: (message: string) => void;
}
