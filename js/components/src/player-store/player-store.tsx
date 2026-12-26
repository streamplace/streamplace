import { ComAtprotoModerationCreateReport } from "@atproto/api";
import { audioTrackLevels, type AudioTrackGroup } from "@streamplace/core";
import { useContext, useEffect, useMemo, useState } from "react";
import { ChatMessageViewHydrated } from "streamplace";
import { createStore, StoreApi, useStore } from "zustand";
import { useAudioStems, useLivestreamStore } from "../livestream-store";
import storage from "../storage";
import { useStreamplaceStore } from "../streamplace-store";
import { HIGH_QUALITY_STORAGE_KEY, readAllowHighQualitySync } from "./abr";
import { PlayerContext } from "./context";
import {
  IngestMediaSource,
  PlayerEvent,
  PlayerProtocol,
  PlayerState,
  PlayerStatus,
} from "./player-state";

const PROTOCOL_STORAGE_KEY = "player-protocol";

export type PlayerStore = StoreApi<PlayerState>;

export const makePlayerStore = (id?: string): StoreApi<PlayerState> => {
  let highQualitySetByUser = false;
  const store = createStore<PlayerState>()((set) => ({
    id: id || Math.random().toString(36).slice(8),
    mode: "live",
    setMode: (mode) =>
      set((state) => ({
        mode,
        playbackRate: mode === "live" ? 1 : state.playbackRate,
        feedback: null,
      })),
    playbackRate: 1,
    setPlaybackRate: (rate) =>
      set((state) => {
        if (state.mode !== "vod" || !Number.isFinite(rate)) return {};
        return { playbackRate: Math.max(0.25, Math.min(2, rate)) };
      }),
    feedback: null,
    showFeedback: (feedback) => set(() => ({ feedback })),
    clearFeedback: () => set(() => ({ feedback: null })),
    duration: 0,
    setDuration: (duration) => set(() => ({ duration })),
    seekableStart: 0,
    setSeekableStart: (seekableStart) => set(() => ({ seekableStart })),
    bufferedEnd: 0,
    setBufferedEnd: (bufferedEnd) => set(() => ({ bufferedEnd })),
    pendingDvrBehindSec: null,
    setPendingDvrBehindSec: (pendingDvrBehindSec) =>
      set(() => ({ pendingDvrBehindSec })),
    dvrDisabled: false,
    setDvrDisabled: (dvrDisabled: boolean) => set(() => ({ dvrDisabled })),
    dvrSeekEpoch: 0,
    dvrReturnToWebRTC: false,
    requestLiveRewind: (behindSec: number) => {
      const current = store.getState();
      if (behindSec <= 2) {
        current.jumpToLive();
        return;
      }
      if (current.protocol !== PlayerProtocol.HLS) {
        set((state) => ({
          protocol: PlayerProtocol.HLS,
          dvrReturnToWebRTC: current.protocol === PlayerProtocol.WEBRTC,
          pendingDvrBehindSec: behindSec,
          dvrSeekEpoch: state.dvrSeekEpoch + 1,
        }));
        return;
      }
      if (current.duration > 0) {
        const target = Math.max(
          current.seekableStart,
          current.duration - behindSec,
        );
        current.seekTo(target);
      } else {
        set((state) => ({
          pendingDvrBehindSec: behindSec,
          dvrSeekEpoch: state.dvrSeekEpoch + 1,
        }));
      }
    },
    jumpToLive: () => {
      const current = store.getState();
      if (current.dvrReturnToWebRTC && !current.streamForcesHLS) {
        set((state) => ({
          protocol: PlayerProtocol.WEBRTC,
          dvrReturnToWebRTC: false,
          pendingDvrBehindSec: null,
          dvrSeekEpoch: state.dvrSeekEpoch + 1,
          duration: 0,
          seekableStart: 0,
          playTime: 0,
        }));
        return;
      }
      set((state) => ({
        pendingDvrBehindSec: null,
        dvrSeekEpoch: state.dvrSeekEpoch + 1,
      }));
      if (current.duration > 0) {
        const target = Math.max(current.seekableStart, current.duration - 2);
        current.seekTo(target);
        if (current.status !== PlayerStatus.PLAYING) {
          current.togglePlayPause();
        }
        const ref = current.videoRef;
        if (ref && typeof ref === "object" && "current" in ref && ref.current) {
          ref.current.play().catch(() => {});
        }
      }
    },
    vodLevels: [],
    setVodLevels: (vodLevels) => set(() => ({ vodLevels })),
    playingVODRendition: null,
    setPlayingVODRendition: (playingVODRendition) =>
      set(() => ({ playingVODRendition })),

    selectedRendition: "auto",
    setSelectedRendition: (rendition: string) =>
      set((state) => {
        if (rendition === "audio" && state.controlsTimeout) {
          clearTimeout(state.controlsTimeout);
          return {
            ...state,
            selectedRendition: rendition,
            showControls: true,
            controlsTimeout: undefined,
          };
        }
        return { ...state, selectedRendition: rendition };
      }),
    allowHighQuality: readAllowHighQualitySync(),
    setAllowHighQuality: (allow: boolean) => {
      highQualitySetByUser = true;
      storage
        .setItem(HIGH_QUALITY_STORAGE_KEY, allow ? "true" : "false")
        .catch(console.error);
      set(() => ({ allowHighQuality: allow }));
    },
    hasHighQualityVariant: false,
    setHasHighQualityVariant: (hasHighQualityVariant: boolean) =>
      set(() => ({ hasHighQualityVariant })),
    protocol: PlayerProtocol.WEBRTC,
    setProtocol: (protocol: PlayerProtocol) => {
      storage.setItem(PROTOCOL_STORAGE_KEY, protocol).catch(console.error);
      set((state) => ({
        ...state,
        protocol: protocol,
        dvrReturnToWebRTC: false,
        pendingDvrBehindSec: null,
      }));
    },
    streamForcesHLS: false,
    setStreamForcesHLS: (forced: boolean) => {
      if (forced) {
        // Hold on HLS without touching the stored preference.
        set((state) => ({
          ...state,
          streamForcesHLS: true,
          protocol: PlayerProtocol.HLS,
        }));
        return;
      }
      set((state) => ({ ...state, streamForcesHLS: false }));
      // Back to whatever the viewer had chosen.
      storage
        .getItem(PROTOCOL_STORAGE_KEY)
        .then((stored) => {
          if (
            stored &&
            Object.values(PlayerProtocol).includes(stored as PlayerProtocol)
          ) {
            set((state) =>
              state.streamForcesHLS
                ? state
                : { ...state, protocol: stored as PlayerProtocol },
            );
          }
        })
        .catch(console.error);
    },

    stemVolumes: null,
    setStemVolumes: (stemVolumes) => set(() => ({ stemVolumes })),

    src: "",
    setSrc: (src: string) =>
      set((state) =>
        state.src === src ? {} : { src, playbackStartedElsewhere: false },
      ),
    playbackSession: undefined,
    setPlaybackSession: (playbackSession: string | undefined) =>
      set(() => ({ playbackSession })),
    playbackStartedElsewhere: false,
    setPlaybackStartedElsewhere: (playbackStartedElsewhere: boolean) =>
      set(() => ({ playbackStartedElsewhere })),
    playbackSessionActions: undefined,
    setPlaybackSessionActions: (playbackSessionActions) =>
      set(() => ({ playbackSessionActions })),

    ingestMediaSource: undefined,
    setIngestMediaSource: (ingestMediaSource: IngestMediaSource | undefined) =>
      set(() => ({ ingestMediaSource })),

    ingestCamera: "user",
    setIngestCamera: (ingestCamera: "user" | "environment") =>
      set(() => ({ ingestCamera })),

    ingestConnectionState: null,
    setIngestConnectionState: (
      ingestConnectionState: RTCPeerConnectionState | null,
    ) => set(() => ({ ingestConnectionState })),

    ingestAutoStart: true,
    setIngestAutoStart: (ingestAutoStart: boolean) =>
      set(() => ({ ingestAutoStart })),

    ingestStarted: null,
    setIngestStarted: (timestamp: number | null) =>
      set(() => ({ ingestStarted: timestamp })),

    stopIngest: () => {
      (set(() => ({
        ingestLive: false,
        ingestConnectionState: "new",
        ingestStarted: null,
      })),
        setTimeout(
          () =>
            set(() => ({
              ingestLive: false,
              ingestConnectionState: "new",
              ingestStarted: null,
            })),
          200,
        ));
    },

    fullscreen: false,
    setFullscreen: (isFullscreen: boolean) =>
      set(() => ({ fullscreen: isFullscreen })),

    status: PlayerStatus.START,
    setStatus: (status: PlayerStatus) => set(() => ({ status })),

    playTime: 0,
    setPlayTime: (playTime: number) => set(() => ({ playTime })),
    setObservePlayhead: (observePlayhead) => set({ observePlayhead }),
    seekTo: (time: number) =>
      set((state) => {
        const ref = state.videoRef;
        if (ref && typeof ref === "object" && "current" in ref && ref.current) {
          ref.current.currentTime = time;
        }
        return { playTime: time, dvrSeekEpoch: state.dvrSeekEpoch + 1 };
      }),
    setSeekTo: (fn) => set(() => ({ seekTo: fn })),

    startTime: null,
    setStartTime: (startTime: number | null) => set(() => ({ startTime })),

    videoRef: undefined,
    setVideoRef: (
      videoRef:
        | React.MutableRefObject<HTMLVideoElement | null>
        | ((instance: HTMLVideoElement | null) => void)
        | null
        | undefined,
    ) => set(() => ({ videoRef })),

    pipMode: false,
    setPipMode: (pipMode: boolean) => set(() => ({ pipMode })),

    // Picture-in-Picture action function (set by player component)
    pipAction: undefined,
    setPipAction: (action: (() => void) | undefined) =>
      set(() => ({ pipAction: action })),

    togglePlayPause: () =>
      set((state) => {
        const ref = state.videoRef;
        if (ref && typeof ref === "object" && "current" in ref && ref.current) {
          if (ref.current.paused) {
            ref.current.play();
          } else {
            ref.current.pause();
          }
        }
        return {};
      }),
    setTogglePlayPause: (fn) => set(() => ({ togglePlayPause: fn })),

    // Player element width/height setters for global sync
    playerWidth: undefined,
    setPlayerWidth: (playerWidth: number) => set(() => ({ playerWidth })),
    playerHeight: undefined,
    setPlayerHeight: (playerHeight: number) => set(() => ({ playerHeight })),

    // * Whether mute was forced by the browser or not for autoplay
    // * Will get set to 'false' if the user has interacted with the volume
    muteWasForced: false,
    setMuteWasForced: (muteWasForced: boolean) =>
      set(() => ({ muteWasForced })),

    autoplayFailed: false,
    setAutoplayFailed: (autoplayFailed: boolean) =>
      set(() => ({ autoplayFailed })),

    embedded: false,
    setEmbedded: (embedded: boolean) => set(() => ({ embedded })),

    showControls: true,
    controlsTimeout: undefined,
    setShowControls: (showControls: boolean) =>
      set({ showControls, controlsTimeout: undefined }),

    telemetry: true,
    setTelemetry: (telemetry: boolean) => set(() => ({ telemetry })),

    ingestLive: false,
    setIngestLive: (ingestLive: boolean) => set(() => ({ ingestLive })),

    reportingURL: null,
    setReportingURL: (reportingURL: string | null) =>
      set(() => ({ reportingURL })),

    playerEvent: async (
      url: string,
      time: string,
      eventType: string,
      meta: { [key: string]: any },
    ) =>
      set((x) => {
        const data: PlayerEvent = {
          time: time,
          playerId: x.id,
          eventType: eventType,
          meta: {
            ...meta,
          },
        };
        try {
          // fetch url from sp provider
          const reportingURL = x.reportingURL ?? `${url}/api/player-event`;
          fetch(reportingURL, {
            method: "POST",
            body: JSON.stringify(data),
          });
        } catch (e) {
          console.error("error sending player telemetry", e);
        }
        return {};
      }),

    // Clear the controls timeout, if it exists.
    // Should be called on player unmount.
    clearControlsTimeout: () =>
      set((state) => {
        if (state.controlsTimeout) {
          clearTimeout(state.controlsTimeout);
        }
        return { controlsTimeout: undefined };
      }),

    setUserInteraction: () =>
      set((p) => {
        if (p.controlsTimeout) {
          clearTimeout(p.controlsTimeout);
        }
        if (p.selectedRendition === "audio") {
          return { showControls: true, controlsTimeout: undefined };
        }
        let controlsTimeout = setTimeout(() => p.setShowControls(false), 1000);
        return { showControls: true, controlsTimeout };
      }),

    showDebugInfo: false,
    setShowDebugInfo: (showDebugInfo: boolean) =>
      set(() => ({ showDebugInfo })),

    modMessage: null,
    setModMessage: (modMessage: ChatMessageViewHydrated | null) =>
      set(() => ({ modMessage })),

    reportModalOpen: false,
    setReportModalOpen: (reportModalOpen: boolean) =>
      set(() => ({ reportModalOpen })),

    reportSubject: null,
    setReportSubject: (
      subject: ComAtprotoModerationCreateReport.InputSchema["subject"] | null,
    ) => set(() => ({ reportSubject: subject })),

    clipModalOpen: false,
    setClipModalOpen: (clipModalOpen: boolean) =>
      set(() => ({ clipModalOpen })),

    redactModalOpen: false,
    setRedactModalOpen: (redactModalOpen: boolean) =>
      set(() => ({ redactModalOpen })),
  }));

  // Load persisted protocol from storage asynchronously
  (async () => {
    try {
      const storedProtocol = await storage.getItem(PROTOCOL_STORAGE_KEY);
      if (
        storedProtocol &&
        Object.values(PlayerProtocol).includes(storedProtocol as PlayerProtocol)
      ) {
        store.setState({ protocol: storedProtocol as PlayerProtocol });
      }
    } catch (error) {
      console.error("Failed to load player protocol from storage:", error);
    }
    try {
      const storedHighQuality = await storage.getItem(HIGH_QUALITY_STORAGE_KEY);
      if (
        !highQualitySetByUser &&
        (storedHighQuality === "true" || storedHighQuality === "false")
      ) {
        store.setState({ allowHighQuality: storedHighQuality === "true" });
      }
    } catch (error) {
      console.error(
        "Failed to load high-quality preference from storage:",
        error,
      );
    }
  })();

  return store;
};

export function usePlayerContext() {
  const context = useContext(PlayerContext);
  if (!context) {
    throw new Error("usePlayerContext must be used within a PlayerProvider");
  }
  return context;
}

// Get a specific player store by ID
export function getPlayerStoreById(id: string): PlayerStore {
  const { players } = usePlayerContext();
  const playerStore = players[id];
  if (!playerStore) {
    throw new Error(`No player found with ID: ${id}`);
  }
  return playerStore;
}

// Will get the first player ID in the context
export function getFirstPlayerID(): string {
  const { players } = usePlayerContext();
  const playerIds = Object.keys(players);
  if (playerIds.length === 0) {
    throw new Error("No players found in context");
  }
  return playerIds[0];
}

export function getPlayerStoreFromContext(): PlayerStore {
  console.warn(
    "getPlayerStoreFromContext is deprecated. Use getPlayerStoreById instead.",
  );
  const { players } = usePlayerContext();
  const playerIds = Object.keys(players);
  if (playerIds.length === 0) {
    throw new Error("No players found in context");
  }
  return players[playerIds[0]];
}

// Use a specific player store by ID
// If no ID is provided, it will use the first player in the context
export function usePlayerStore<U>(
  selector: (state: PlayerState) => U,
  playerId?: string,
): U {
  // Always read the context so the hook count is the same with or without
  // an explicit id.
  const players = usePlayerContext().players;
  const store = getPlayerStoreById(playerId ?? Object.keys(players)[0]);
  return useStore(store, selector);
}

/* Convenience selectors/hooks */
export const usePlayerProtocol = (
  playerId?: string,
): [PlayerProtocol, (protocol: PlayerProtocol) => void] =>
  usePlayerStore((x) => [x.protocol, x.setProtocol], playerId);

export const intoPlayerProtocol = (protocol: string): PlayerProtocol => {
  switch (protocol) {
    case "hls":
      return PlayerProtocol.HLS;
    case "progressive-mp4":
      return PlayerProtocol.PROGRESSIVE_MP4;
    case "progressive-webm":
      return PlayerProtocol.PROGRESSIVE_WEBM;
    default:
      return PlayerProtocol.WEBRTC;
  }
};

// returns true if the livestream has been offline for more than 10 seconds and we're not playing
export const useOffline = () => {
  const status = usePlayerStore((x) => x.status);
  const segment = useLivestreamStore((x) => x.segment);
  const [now, setNow] = useState(Date.now());
  useEffect(() => {
    const interval = setInterval(() => {
      setNow(Date.now());
    }, 500);
    return () => clearInterval(interval);
  }, []);
  if (status === PlayerStatus.PLAYING) {
    return false;
  }
  if (!segment?.startTime) {
    return false;
  }
  return now - Date.parse(segment.startTime) > 10000;
};

export const useIsMyStream = () => {
  const myHandle = useStreamplaceStore((state) => state.handle);
  const myDid = useStreamplaceStore((state) => state.oauthSession?.did);
  const channelId = usePlayerStore((state) => state.src);
  return () => {
    return myHandle === channelId || myDid === channelId;
  };
};

// The level of each received WebRTC audio track, given the tracks' groups
// (see useWebRTC), for the viewer's stem volumes; see audioTrackLevels.
export const useAudioTrackLevels = (trackGroups: AudioTrackGroup[]) => {
  const stems = useAudioStems();
  const stemVolumes = usePlayerStore((x) => x.stemVolumes);
  return useMemo(
    () => audioTrackLevels(trackGroups, stems, stemVolumes),
    [trackGroups, stems, stemVolumes],
  );
};
