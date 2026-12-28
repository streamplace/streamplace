import { ComAtprotoModerationCreateReport } from "@atproto/api";
import type { CaptionTrackView, ElementCaptionTrack } from "@streamplace/core";
import { ChatMessageViewHydrated } from "streamplace";

export enum PlayerProtocol {
  WEBRTC = "webrtc",
  HLS = "hls",
  PROGRESSIVE_MP4 = "progressive-mp4",
  PROGRESSIVE_WEBM = "progressive-webm",
}

export type PlayerMode = "live" | "vod";

export type PlayerFeedback =
  | { type: "speed"; playbackRate: number }
  | { type: "frame"; direction: "back" | "forward" };

export type VodLevel = { name: string; frameRate?: number };

export enum PlayerStatus {
  START = "start",
  PLAYING = "playing",
  STALLED = "stalled",
  SUSPEND = "suspend",
  WAITING = "waiting",
  PAUSE = "pause",
  MUTE = "mute",
  ERROR = "error",
}

export type PlayerStatusTracker = Partial<Record<PlayerStatus, number>>;

export enum IngestMediaSource {
  USER = "user",
  DISPLAY = "display",
}

export interface PlayerState {
  id: string;
  mode: PlayerMode;
  setMode: (mode: PlayerMode) => void;
  playbackRate: number;
  setPlaybackRate: (rate: number) => void;
  feedback: PlayerFeedback | null;
  showFeedback: (feedback: PlayerFeedback) => void;
  clearFeedback: () => void;
  duration: number;
  setDuration: (duration: number) => void;
  seekableStart: number;
  setSeekableStart: (seekableStart: number) => void;
  bufferedEnd: number;
  setBufferedEnd: (bufferedEnd: number) => void;
  pendingDvrBehindSec: number | null;
  setPendingDvrBehindSec: (sec: number | null) => void;
  dvrDisabled: boolean;
  setDvrDisabled: (disabled: boolean) => void;
  dvrSeekEpoch: number;
  dvrReturnToWebRTC: boolean;
  requestLiveRewind: (behindSec: number) => void;
  jumpToLive: () => void;
  selectedRendition: string;
  setSelectedRendition: (rendition: string) => void;
  /** Whether ABR may automatically pick renditions above 1080p60-ish.
   *  Defaults to false; persisted locally when the viewer picks a higher rendition. */
  allowHighQuality: boolean;
  setAllowHighQuality: (allow: boolean) => void;
  /** True when the active HLS/VOD manifest carries a variant above 1080p60-ish. */
  hasHighQualityVariant: boolean;
  setHasHighQualityVariant: (has: boolean) => void;

  /** Quality levels parsed from HLS manifest (VOD only) */
  vodLevels: VodLevel[];
  setVodLevels: (levels: VodLevel[]) => void;

  /** Actual rendition name currently playing when in auto/source mode (web HLS only) */
  playingVODRendition: string | null;
  setPlayingVODRendition: (name: string | null) => void;

  /** Caption tracks the server lists for this stream or video (listTracks). */
  captionServerTracks: CaptionTrackView[];
  setCaptionServerTracks: (tracks: CaptionTrackView[]) => void;
  /** Caption tracks the playback element exposes: web TextTracks or
   *  expo-video subtitle tracks. */
  captionElementTracks: ElementCaptionTrack[];
  setCaptionElementTracks: (tracks: ElementCaptionTrack[]) => void;
  /** True when the element draws the selected track itself (native
   *  AVPlayer/ExoPlayer subtitles), so the overlay stays empty. */
  captionElementRenders: boolean;
  setCaptionElementRenders: (renders: boolean) => void;
  /** Active cue lines of the selected element TextTrack (web). */
  captionElementLines: string[];
  setCaptionElementLines: (lines: string[]) => void;
  /** The viewer's explicit track id; null follows live caption sources
   *  or the preferred caption language on VOD. */
  captionTrackId: string | null;
  setCaptionTrackId: (id: string | null) => void;
  protocol: PlayerProtocol;
  setProtocol: (protocol: PlayerProtocol) => void;
  /** The stream being watched has B-frames, which WebRTC playback can't
   *  handle, so the player is held on HLS regardless of the viewer's
   *  low-latency preference (which stays stored for other streams). */
  streamForcesHLS: boolean;
  setStreamForcesHLS: (forced: boolean) => void;

  /** The viewer's volume (0-1) for each audio stem, keyed by its
   *  alternateGroup: null plays the full mix, otherwise the stems play
   *  instead (1 for a stem without an entry). WebRTC playback only. */
  stemVolumes: Record<number, number> | null;
  setStemVolumes: (stemVolumes: Record<number, number> | null) => void;

  /** Source (streamer did) */
  src: string;
  /** The streamer's own playback session (getPlaybackSession) for their
   *  unpublished stream, threaded onto the HLS playlist URL. */
  playbackSession?: string;
  setPlaybackSession: (sid: string | undefined) => void;
  /** A newer owner session took over pre-live playback; this player stays
   *  stopped until the viewer picks "Play here". Cleared on a new src. */
  playbackStartedElsewhere: boolean;
  setPlaybackStartedElsewhere: (elsewhere: boolean) => void;
  /** Set by usePlaybackSession while it holds the owner's session: playHere
   *  mints a fresh one and resumes after eviction; remint replaces a rejected
   *  one (rate-limited). */
  playbackSessionActions?: { playHere: () => void; remint: () => void };
  setPlaybackSessionActions: (
    actions: { playHere: () => void; remint: () => void } | undefined,
  ) => void;

  /** Function to set the source URL */
  setSrc: (src: string) => void;

  /** Flag indicating if ingest is live */
  ingestLive: boolean;
  setIngestLive: (ingestLive: boolean) => void;

  /** Current connection state of ingest RTP/RTC peer connection */
  ingestConnectionState: RTCPeerConnectionState | null;

  /** Function to update the ingest connection state */
  setIngestConnectionState: (state: RTCPeerConnectionState | null) => void;

  ingestMediaSource?: IngestMediaSource;
  setIngestMediaSource?: (source: IngestMediaSource) => void;

  ingestCamera: "user" | "environment";
  setIngestCamera: (camera: "user" | "environment") => void;

  ingestAutoStart?: boolean;
  setIngestAutoStart?: (autoStart: boolean) => void;

  /**  stop ingest process, again with a slight delay to allow UI to update */
  stopIngest: () => void;

  /** Timestamp (number) when ingest started, or null if not started */
  ingestStarted: number | null;

  /** Function to set the ingestStarted timestamp */
  setIngestStarted: (timestamp: number | null) => void;

  /** Player fullscreen state */
  fullscreen: boolean;

  /** Function to set the fullscreen state */
  setFullscreen: (isFullscreen: boolean) => void;

  /** Current player status */
  status: PlayerStatus;

  /** Function to update the player status */
  setStatus: (status: PlayerStatus) => void;

  /** Current playback time in seconds */
  playTime: number;

  /** Report playback progress; use seekTo to request a seek. */
  setPlayTime: (playTime: number) => void;

  /** Observe the playback clock for the visible seek bar, without updating the store every frame. */
  observePlayhead?: (onTime: (time: number) => void) => () => void;
  setObservePlayhead: (observe: PlayerState["observePlayhead"]) => void;

  /** Seek the video element to a specific time */
  seekTo: (time: number) => void;
  setSeekTo: (fn: (time: number) => void) => void;

  /**
   * Seconds into a VOD to start playback at, set from a `?t=` URL param.
   * The active backend seeks there once per source, after it has loaded;
   * later scrubbing is left alone.
   */
  startTime: number | null;

  /** Function to set the requested initial playback time */
  setStartTime: (startTime: number | null) => void;

  /** Reference to the video element for direct manipulation (used for PiP) */
  videoRef:
    | React.MutableRefObject<HTMLVideoElement | null>
    | ((instance: HTMLVideoElement | null) => void)
    | null
    | undefined;

  /** Function to set the video reference */
  setVideoRef: (
    videoRef:
      | React.MutableRefObject<HTMLVideoElement | null>
      | ((instance: HTMLVideoElement | null) => void)
      | null
      | undefined,
  ) => void;

  pipAction: (() => void) | undefined;
  /** Function to set the Picture-in-Picture action */
  setPipAction: (action: (() => void) | undefined) => void;

  togglePlayPause: () => void;
  setTogglePlayPause: (fn: () => void) => void;

  /** Player element width (CSS value or number) */
  playerWidth?: string | number;
  /** Function to set the player width */
  setPlayerWidth: (width: number) => void;

  /** Player element height (CSS value or number) */
  playerHeight?: string | number;
  /** Function to set the player height */
  setPlayerHeight: (height: number) => void;

  /** Flag indicating if player is in Picture-in-Picture mode */
  pipMode: boolean;

  /** Function to set the Picture-in-Picture mode */
  setPipMode: (pipMode: boolean) => void;

  /** Flag indicating if mute was forced by system (e.g., autoplay policy) */
  muteWasForced: boolean;

  /** Function to set the muteWasForced flag */
  setMuteWasForced: (muteWasForced: boolean) => void;

  /** Flag indicating if autoplay failed and needs user interaction */
  autoplayFailed: boolean;

  /** Function to set the autoplayFailed flag */
  setAutoplayFailed: (autoplayFailed: boolean) => void;

  /** Flag indicating if the player is embedded in another context */
  embedded: boolean;

  /** Function to set the embedded flag */
  setEmbedded: (embedded: boolean) => void;

  /**
   * Whether the player UI's bottom controls are showing; captions rise above
   * them. The UI that draws them reports it.
   */
  showControls: boolean;

  /** Function to set the showControls flag */
  setShowControls: (showControls: boolean) => void;

  telemetry: boolean;
  setTelemetry: (telemetry: boolean) => void;

  playerEvent: (
    url: string,
    time: string,
    eventType: string,
    meta: { [key: string]: any },
  ) => void;

  showDebugInfo: boolean;
  setShowDebugInfo: (showDebugInfo: boolean) => void;

  /** Message to be moderated */
  modMessage: ChatMessageViewHydrated | null;

  /** Function to set the mod message */
  setModMessage: (message: ChatMessageViewHydrated | null) => void;

  /** URL to send player events to (if not default) */
  reportingURL: string | null;

  /** Function to set the reporting URL */
  setReportingURL: (reportingURL: string | null) => void;

  /** Is the report modal open? */
  reportModalOpen: boolean;

  /** Function to set the report modal open state */
  setReportModalOpen: (reportModalOpen: boolean) => void;

  /** Subject to report */
  reportSubject: ComAtprotoModerationCreateReport.InputSchema["subject"] | null;

  /** Function to set the report subject */
  setReportSubject: (
    subject: ComAtprotoModerationCreateReport.InputSchema["subject"] | null,
  ) => void;

  /** Is the clip editor modal open? */
  clipModalOpen: boolean;

  /** Function to set the clip editor modal open state */
  setClipModalOpen: (clipModalOpen: boolean) => void;

  /** Is the media redaction modal open? */
  redactModalOpen: boolean;

  /** Function to set the media redaction modal open state */
  setRedactModalOpen: (redactModalOpen: boolean) => void;
}

export type PlayerEvent = {
  id?: string;
  time: string;
  playerId: string;
  eventType: string;
  meta: { [key: string]: any };
};
