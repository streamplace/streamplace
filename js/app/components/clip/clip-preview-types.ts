export type ClipPreviewSource =
  { type: "mp4"; uri: string } | { type: "hls"; uri: string };

export interface ClipPreviewProps {
  source: ClipPreviewSource | null;
  inTime: number;
  outTime: number;
  scrubbingTime: number | null;
  seekTrigger?: { time: number; seq: number } | null;
  playing: boolean;
  muted: boolean;
  onDuration: (duration: number) => void;
  onTimeUpdate: (time: number) => void;
  onReady: () => void;
  onError: (message: string) => void;
}
