export interface CaptureConfig {
  width: number;
  height: number;
  fps: number;
  bitrateKbps: number;
}

export interface WhipOfferResult {
  answerSdp: string;
}

export type CaptureLogLevel = "info" | "warn" | "error";

export interface StreamWebsiteCaptureBridge {
  getConfig: () => Promise<CaptureConfig>;
  sendWhipOffer: (offerSdp: string) => Promise<WhipOfferResult>;
  log: (level: CaptureLogLevel, message: string) => void;
  fatal: (message: string) => void;
}
