import { AtUri } from "@atproto/syntax";
import type Hls from "hls.js";
import {
  forwardRef,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { useTranslation } from "react-i18next";
import { startBrowserCaptioner } from "streamplace";
import {
  IngestMediaSource,
  PlayerProtocol,
  PlayerStatus,
  useAudioTrackLevels,
  useEffectiveVolume,
  useMuted,
  usePlayerStore,
  useSetMuted,
  useStreamplaceStore,
  useVolume,
} from "../..";
import { borderRadius, mt } from "../../lib/theme/atoms";
import {
  spacing,
  statusColors,
  surfaces,
  textAlphas,
  typeScale,
} from "../../lib/theme/tokens";
import { useLivestreamStoreOptional } from "../../livestream-store/use-store";
import {
  allowedHlsAutoLevels,
  clampHlsAutoLevel,
  exceedsDefaultAbrCap,
  hlsLevelFrameRate,
  levelDisplayName,
} from "../../player-store/abr";
import { usePossiblyUnauthedPDSAgent } from "../../streamplace-store/xrpc";
import { useTextTrackCaptions } from "../captions/use-text-track-captions";
import { Text, View } from "../ui/index";
import { Loader } from "../ui/loader";
import { srcToUrl } from "./shared";
import useWebRTC, { useWebRTCIngest } from "./use-webrtc";
import type { VodEngine, VodGlobals } from "./vod-engine/engine";
import { mediaSourceClass } from "./vod-engine/mse";
import { vodLevelsFromHls } from "./vod-levels";
import {
  logWebRTCDiagnostics,
  useWebRTCDiagnostics,
} from "./webrtc-diagnostics";
import { checkWebRTCSupport } from "./webrtc-primitives";

function assignVideoRef(
  ref:
    | React.MutableRefObject<HTMLVideoElement | null>
    | ((instance: HTMLVideoElement | null) => void)
    | null
    | undefined,
  instance: HTMLVideoElement | null,
) {
  if (!ref) return;
  if (typeof ref === "function") ref(instance);
  else ref.current = instance;
}

type VideoProps = {
  url: string;
  videoRef?: React.RefObject<HTMLVideoElement | null>;
  objectFit?: "contain" | "cover";
  pictureInPictureEnabled?: boolean;
};

function useVideoDimensions(
  videoRef: React.RefObject<HTMLVideoElement | null>,
) {
  const [dimensions, setDimensions] = useState({ width: 0, height: 0 });

  useEffect(() => {
    if (!videoRef.current) return;

    function updateSize() {
      setDimensions({
        width: videoRef.current?.videoWidth || 0,
        height: videoRef.current?.videoHeight || 0,
      });
    }

    updateSize();

    const observer = new window.ResizeObserver(updateSize);
    observer.observe(videoRef.current);

    videoRef.current.addEventListener("loadedmetadata", updateSize);
    videoRef.current.addEventListener("resize", updateSize);

    return () => {
      observer.disconnect();
      videoRef.current?.removeEventListener("loadedmetadata", updateSize);
      videoRef.current?.removeEventListener("resize", updateSize);
    };
  }, [videoRef, videoRef.current]);

  return dimensions;
}

export default function WebVideo(props?: {
  objectFit?: "contain" | "cover";
  pictureInPictureEnabled?: boolean;
}) {
  const inProto = usePlayerStore((x) => x.protocol);
  const mode = usePlayerStore((x) => x.mode);
  const isIngesting = usePlayerStore((x) => x.ingestConnectionState !== null);
  const selectedRendition = usePlayerStore((x) => x.selectedRendition);
  const src = usePlayerStore((x) => x.src);
  const setPlayerWidth = usePlayerStore((x) => x.setPlayerWidth);
  const setPlayerHeight = usePlayerStore((x) => x.setPlayerHeight);
  const playbackRate = usePlayerStore((x) => x.playbackRate);
  const { url, protocol } = srcToUrl({ src: src, selectedRendition }, inProto);

  const videoRef = useRef<HTMLVideoElement | null>(null);
  const dimensions = useVideoDimensions(videoRef);

  useEffect(() => {
    if (videoRef.current) {
      setPlayerWidth(dimensions.width);
      setPlayerHeight(dimensions.height);
    }
  }, [dimensions, setPlayerWidth, setPlayerHeight]);

  useEffect(() => {
    if (videoRef.current) videoRef.current.playbackRate = playbackRate;
  }, [playbackRate, protocol, url]);

  const playerProps = {
    url,
    videoRef,
    objectFit: props?.objectFit,
    pictureInPictureEnabled: props?.pictureInPictureEnabled,
  };

  return (
    <>
      {isIngesting ? (
        <WebcamIngestPlayer {...playerProps} />
      ) : protocol === PlayerProtocol.PROGRESSIVE_MP4 ? (
        <ProgressiveMP4Player {...playerProps} />
      ) : protocol === PlayerProtocol.PROGRESSIVE_WEBM ? (
        <ProgressiveWebMPlayer {...playerProps} />
      ) : protocol === PlayerProtocol.HLS ? (
        mode === "vod" && src.startsWith("at://") ? (
          <VodEnginePlayer key={src} {...playerProps} />
        ) : (
          <HLSPlayer {...playerProps} />
        )
      ) : protocol === PlayerProtocol.WEBRTC ? (
        <WebRTCPlayer {...playerProps} />
      ) : (
        (() => {
          throw new Error(`unknown playback protocol ${inProto}`);
        })()
      )}
    </>
  );
}

const updateEvents: Record<string, boolean> = {
  playing: true,
  waiting: true,
  stalled: true,
  pause: true,
  suspend: true,
  mute: true,
  error: true,
};

function observeVideoPlayhead(
  video: HTMLVideoElement,
  onTime: (time: number) => void,
) {
  let frame: number | undefined;
  const sample = () => {
    frame = undefined;
    onTime(video.currentTime);
    if (
      !video.paused &&
      !video.ended &&
      !video.seeking &&
      video.readyState >= video.HAVE_FUTURE_DATA
    ) {
      frame = requestAnimationFrame(sample);
    }
  };
  const sync = () => {
    if (frame !== undefined) cancelAnimationFrame(frame);
    sample();
  };
  const events = [
    "playing",
    "pause",
    "waiting",
    "seeking",
    "seeked",
    "ended",
    "emptied",
  ];
  const listeners = new AbortController();
  for (const type of events) {
    video.addEventListener(type, sync, { signal: listeners.signal });
  }
  sample();
  return () => {
    listeners.abort();
    if (frame !== undefined) cancelAnimationFrame(frame);
  };
}

// The player store wiring every web <video> gets (status and player events,
// volume, PiP, autoplay), as DOM event handlers keyed by event type.
function useVideoBehavior(
  localVideoRef: React.RefObject<HTMLVideoElement | null>,
) {
  const x = usePlayerStore((x) => x);
  const mode = usePlayerStore((x) => x.mode);
  const url = useStreamplaceStore((x) => x.url);
  const playerEvent = usePlayerStore((x) => x.playerEvent);
  const setMuteWasForced = usePlayerStore((x) => x.setMuteWasForced);
  const volume = useEffectiveVolume();
  const muted = useMuted();
  const setMuted = useSetMuted();
  const setStatus = usePlayerStore((x) => x.setStatus);
  const setVideoRef = usePlayerStore((x) => x.setVideoRef);
  const setPlayTime = usePlayerStore((x) => x.setPlayTime);
  const setObservePlayhead = usePlayerStore((x) => x.setObservePlayhead);
  const setDuration = usePlayerStore((x) => x.setDuration);
  const setSeekableStart = usePlayerStore((x) => x.setSeekableStart);
  const setBufferedEnd = usePlayerStore((x) => x.setBufferedEnd);
  const pendingDvrBehindSec = usePlayerStore((x) => x.pendingDvrBehindSec);
  const setPendingDvrBehindSec = usePlayerStore(
    (x) => x.setPendingDvrBehindSec,
  );
  const pendingDvrRef = useRef<number | null>(pendingDvrBehindSec);
  pendingDvrRef.current = pendingDvrBehindSec;

  const syncLiveSeekable = (el: HTMLVideoElement) => {
    if (mode === "live" && el.seekable && el.seekable.length > 0) {
      const sStart = el.seekable.start(0);
      const sEnd = el.seekable.end(el.seekable.length - 1);
      if (isFinite(sStart) && isFinite(sEnd) && sEnd > sStart) {
        setSeekableStart(sStart);
        setDuration(sEnd);
        if (
          pendingDvrRef.current !== null &&
          el.readyState >= 1 &&
          sEnd - sStart > 2
        ) {
          const behind = pendingDvrRef.current;
          pendingDvrRef.current = null;
          setPendingDvrBehindSec(null);
          const target = Math.max(sStart, sEnd - behind);
          el.currentTime = target;
          setPlayTime(target);
        }
        return;
      }
    }
    const d = el.duration;
    if (d !== undefined && isFinite(d) && d > 0) {
      setSeekableStart(0);
      setDuration(d);
      if (
        mode === "live" &&
        pendingDvrRef.current !== null &&
        el.readyState >= 1 &&
        d > 4
      ) {
        const behind = pendingDvrRef.current;
        pendingDvrRef.current = null;
        setPendingDvrBehindSec(null);
        const target = Math.max(0, d - behind);
        el.currentTime = target;
        setPlayTime(target);
      }
    }
  };

  const event = (evType: string) => () => {
    console.log(evType);
    const now = new Date();
    if (updateEvents[evType]) {
      x.setStatus(evType as PlayerStatus);
    }
    console.log("Sending", evType, "status to", url);
    playerEvent(url, now.toISOString(), evType, {});
  };
  const firstAttempt = useRef(true);
  const setAutoplayFailed = usePlayerStore((x) => x.setAutoplayFailed);

  // setPipAction comes from Zustand store
  useEffect(() => {
    if (typeof x.setPipAction === "function") {
      const fn = () => {
        if (localVideoRef.current) {
          try {
            localVideoRef.current.requestPictureInPicture?.();
          } catch (err) {
            console.error("Error requesting Picture-in-Picture:", err);
          }
        } else {
          console.log("No video ref available for PiP");
        }
      };
      x.setPipAction(fn);
    }
    // Cleanup on unmount
    return () => {
      if (typeof x.setPipAction === "function") {
        x.setPipAction(undefined);
      }
    };
  }, []);

  const attemptInitialPlayback = () => {
    const video = localVideoRef.current;
    if (!firstAttempt.current || !video) return;

    firstAttempt.current = false;
    console.log("Attempting to play video");
    video.play().catch((err) => {
      console.log("error playing video", err.name);
      if (err.name === "NotAllowedError") {
        if (mode === "vod") {
          setAutoplayFailed(true);
        } else if (localVideoRef.current) {
          console.log("Setting muted and retrying");
          setMuted(true);
          localVideoRef.current.muted = true;
          localVideoRef.current
            .play()
            .then(() => {
              console.log("Muted play succeeded");
              setMuteWasForced(true);
            })
            .catch((err) => {
              console.error("Muted play also failed", err);
              setAutoplayFailed(true);
            });
        }
      } else {
        // For other errors (not NotAllowedError), also show play button
        setAutoplayFailed(true);
      }
    });
  };

  const canPlay = () => {
    if (localVideoRef.current && !localVideoRef.current.paused) {
      setStatus(PlayerStatus.PLAYING);
    }
    event("canplay")();
    attemptInitialPlayback();
  };

  const canPlayThrough = () => {
    console.log("canPlayThrough called", {
      firstAttempt: firstAttempt.current,
      videoRef: !!localVideoRef.current,
    });
    if (!localVideoRef.current?.paused) {
      setStatus(PlayerStatus.PLAYING);
    }
    event("canplaythrough")();
    attemptInitialPlayback();
  };

  const handlePlaying = () => {
    setAutoplayFailed(false);
    event("playing")();
  };

  const handlePause = () => {
    firstAttempt.current = false;
    event("pause")();
  };

  useEffect(() => {
    return () => {
      setStatus(PlayerStatus.START);
    };
  }, []);

  useEffect(() => {
    if (localVideoRef.current) {
      localVideoRef.current.volume = volume;
      console.log("Setting volume to", volume);
    }
  }, [volume]);

  useEffect(() => {
    console.log(localVideoRef.current?.width, localVideoRef.current?.height);
    setVideoRef(localVideoRef);
  }, [setVideoRef, localVideoRef]);

  useEffect(() => {
    const video = localVideoRef.current;
    if (mode !== "vod" || !video) return;
    setObservePlayhead((onTime) => observeVideoPlayhead(video, onTime));
    return () => setObservePlayhead(undefined);
  }, [localVideoRef, mode, setObservePlayhead]);

  // HLS subtitle renditions and Safari's native HLS text tracks feed the
  // caption overlay.
  useTextTrackCaptions(localVideoRef);

  const handlers = {
    abort: event("abort"),
    canplay: canPlay,
    canplaythrough: canPlayThrough,
    emptied: event("emptied"),
    encrypted: event("encrypted"),
    ended: event("ended"),
    error: event("error"),
    loadeddata: event("loadeddata"),
    loadedmetadata: () => {
      const el = localVideoRef.current;
      if (el) syncLiveSeekable(el);
      event("loadedmetadata")();
    },
    loadstart: event("loadstart"),
    pause: handlePause,
    play: event("play"),
    playing: handlePlaying,
    ratechange: event("ratechange"),
    seeked: () => {
      const el = localVideoRef.current;
      if (el) {
        setStatus(el.paused ? PlayerStatus.PAUSE : PlayerStatus.PLAYING);
      }
      event("seeked")();
    },
    seeking: () => {
      setStatus(PlayerStatus.WAITING);
      event("seeking")();
    },
    stalled: event("stalled"),
    suspend: event("suspend"),
    timeupdate: () => {
      const el = localVideoRef.current;
      if (el) {
        setPlayTime(el.currentTime);
        syncLiveSeekable(el);
      }
    },
    durationchange: () => {
      const el = localVideoRef.current;
      if (el) syncLiveSeekable(el);
    },
    progress: () => {
      const el = localVideoRef.current;
      if (el) {
        if (el.buffered.length > 0) {
          setBufferedEnd(el.buffered.end(el.buffered.length - 1));
        }
        syncLiveSeekable(el);
      }
    },
    volumechange: event("volumechange"),
    waiting: event("waiting"),
  } satisfies Record<string, () => void>;
  return { handlers, muted };
}

const VideoElement = forwardRef<
  HTMLVideoElement,
  VideoProps & {
    videoRef?: React.RefObject<HTMLVideoElement | null>;
    omitSrc?: boolean;
    suppressErrorStatus?: () => boolean;
  }
>((props, ref) => {
  const ingest = usePlayerStore((x) => x.ingestConnectionState !== null);
  const setStatus = usePlayerStore((x) => x.setStatus);
  const localVideoRef = props.videoRef ?? useRef<HTMLVideoElement | null>(null);
  const { handlers: on, muted } = useVideoBehavior(localVideoRef);
  const handleError = () => {
    if (props.suppressErrorStatus?.()) {
      setStatus(PlayerStatus.WAITING);
      return;
    }
    on.error();
  };

  const handleVideoRef = (videoElement: HTMLVideoElement | null) => {
    if (typeof ref === "function") {
      ref(videoElement);
    } else if (ref) {
      (ref as React.MutableRefObject<HTMLVideoElement | null>).current =
        videoElement;
    }
    (localVideoRef as any).current = videoElement;
  };

  return (
    <video
      autoPlay={true}
      playsInline={true}
      ref={handleVideoRef}
      controls={false}
      src={ingest || props.omitSrc ? undefined : props.url}
      muted={muted}
      crossOrigin="anonymous"
      onAbort={on.abort}
      onCanPlay={on.canplay}
      onCanPlayThrough={on.canplaythrough}
      onEmptied={on.emptied}
      onEncrypted={on.encrypted}
      onEnded={on.ended}
      onError={handleError}
      onLoadedData={on.loadeddata}
      onLoadedMetadata={on.loadedmetadata}
      onLoadStart={on.loadstart}
      onPause={on.pause}
      onPlay={on.play}
      onPlaying={on.playing}
      onRateChange={on.ratechange}
      onSeeked={on.seeked}
      onSeeking={on.seeking}
      onStalled={on.stalled}
      onSuspend={on.suspend}
      onTimeUpdate={on.timeupdate}
      onDurationChange={on.durationchange}
      onProgress={on.progress}
      onVolumeChange={on.volumechange}
      onWaiting={on.waiting}
      style={{
        display: "block",
        objectFit: props.objectFit || "contain",
        backgroundColor: "transparent",
        width: "100%",
        height: "100%",
        maxWidth: "100%",
        maxHeight: "100%",
        transform: ingest ? "scaleX(-1)" : undefined,
      }}
      disablePictureInPicture={props.pictureInPictureEnabled === false}
    />
  );
});

export function ProgressiveMP4Player(props: VideoProps) {
  return <VideoElement {...props} />;
}

export function ProgressiveWebMPlayer(props: VideoProps) {
  return <VideoElement {...props} />;
}

export function HLSPlayer(props: VideoProps) {
  const localRef = useRef<HTMLVideoElement | null>(null);
  const hlsRef = useRef<Hls | null>(null);
  const recoveringMediaRef = useRef(false);
  const setVodLevels = usePlayerStore((x) => x.setVodLevels);
  const setPlayingVODRendition = usePlayerStore(
    (x) => x.setPlayingVODRendition,
  );
  const selectedRendition = usePlayerStore((x) => x.selectedRendition);
  const allowHighQuality = usePlayerStore((x) => x.allowHighQuality);
  const setHasHighQualityVariant = usePlayerStore(
    (x) => x.setHasHighQualityVariant,
  );
  const segmentVideos = useLivestreamStoreOptional((x) => x.segment?.video);
  const mode = usePlayerStore((x) => x.mode);
  const startTime = usePlayerStore((x) => x.startTime);
  // The latest picks, for the manifest handler below: choosing a rendition
  // changes the source URL, which recreates hls.js, and the new instance
  // must apply the cap or pin the level before starting segment downloads.
  const selectedRenditionRef = useRef(selectedRendition);
  selectedRenditionRef.current = selectedRendition;
  const allowHighQualityRef = useRef(allowHighQuality);
  allowHighQualityRef.current = allowHighQuality;
  const segmentVideosRef = useRef(segmentVideos);
  segmentVideosRef.current = segmentVideos;
  const applyHlsLevel = useCallback(
    (
      hls: Hls,
      rendition: string | undefined,
      highQuality: boolean,
      videos: typeof segmentVideos,
      isInitial = false,
    ) => {
      const namedLevels = hls.levels.map((l) => ({
        name: levelDisplayName(l),
      }));
      const pinned = levelIndex(namedLevels, rendition);
      const levelInfos = hls.levels.map((l) => ({
        width: l.width,
        height: l.height,
        frameRate: hlsLevelFrameRate(l, videos),
      }));
      setHasHighQualityVariant(levelInfos.some(exceedsDefaultAbrCap));
      if (pinned === -1) {
        if (highQuality) {
          hls.autoLevelCapping = -1;
        } else {
          const allowed = allowedHlsAutoLevels(levelInfos);
          hls.autoLevelCapping = allowed ? allowed[allowed.length - 1] : -1;
        }
        // Setting hls.currentLevel always flushes the MSE video buffer, so only
        // write it when actually leaving a manual pin.
        if (hls.manualLevel !== -1) {
          hls.currentLevel = -1;
        }
      } else {
        hls.autoLevelCapping = -1;
        if (isInitial) {
          hls.startLevel = pinned;
          hls.loadLevel = pinned;
        } else if (hls.manualLevel !== pinned) {
          hls.currentLevel = pinned;
        }
      }
    },
    [setHasHighQualityVariant],
  );

  // other players set some status on start, HLS doesn't, so
  // do this to make sure we we reset off of "error" state
  const setStatus = usePlayerStore((x) => x.setStatus);
  useEffect(() => {
    setStatus(PlayerStatus.START);
  }, [setStatus]);

  useEffect(() => {
    const video = localRef.current;
    if (!video) {
      return;
    }
    // hls.js is loaded on demand so it stays out of the main bundle. The
    // effect may be cleaned up before the import resolves; `cancelled`
    // stops a late setup, and `cleanup` tears down whatever was started.
    let cancelled = false;
    let cleanup: (() => void) | undefined;
    let importRetry: NodeJS.Timeout | undefined;
    const startHlsJs = (HlsClass: typeof Hls) => {
      const startPos =
        mode === "vod" && startTime !== null && startTime > 0
          ? startTime
          : undefined;
      const BaseAbrController = HlsClass.DefaultConfig.abrController;
      class CappedAbrController extends BaseAbrController {
        private readonly hlsInstance: Hls;
        constructor(hlsInstance: Hls) {
          super(hlsInstance);
          this.hlsInstance = hlsInstance;
        }
        private levelInfos() {
          return this.hlsInstance.levels.map((l) => ({
            width: l.width,
            height: l.height,
            frameRate: hlsLevelFrameRate(l, segmentVideosRef.current),
          }));
        }
        override get nextAutoLevel(): number {
          return clampHlsAutoLevel(
            super.nextAutoLevel,
            this.levelInfos(),
            allowHighQualityRef.current,
          );
        }
        override set nextAutoLevel(nextLevel: number) {
          super.nextAutoLevel = nextLevel;
        }
        override get firstAutoLevel(): number {
          return clampHlsAutoLevel(
            super.firstAutoLevel,
            this.levelInfos(),
            allowHighQualityRef.current,
          );
        }
      }
      const hls = new HlsClass({
        maxAudioFramesDrift: 20,
        autoStartLoad: false,
        abrController: CappedAbrController,
        // A `?t=` link starts a VOD partway in; hls.js clamps a position
        // past the end onto the last fragment.
        ...(startPos !== undefined ? { startPosition: startPos } : {}),
      });
      // Load the subtitle group's cues, but let CaptionOverlay draw them
      // (useTextTrackCaptions keeps the chosen track "hidden").
      hls.subtitleDisplay = false;
      hlsRef.current = hls;
      hls.loadSource(props.url);
      try {
        hls.attachMedia(video);
      } catch (e) {
        console.error("error on attachMedia", e);
        hls.destroy();
        hlsRef.current = null;
        video.dispatchEvent(new Event("error"));
        return;
      }
      hls.on(HlsClass.Events.MANIFEST_PARSED, () => {
        if (!localRef.current) {
          return;
        }
        applyHlsLevel(
          hls,
          selectedRenditionRef.current,
          allowHighQualityRef.current,
          segmentVideosRef.current,
          true,
        );
        hls.startLoad(startPos ?? -1);
        setVodLevels(vodLevelsFromHls(mode, hls.levels));
      });
      hls.on(HlsClass.Events.LEVEL_SWITCHED, (_, data) => {
        const l = hls.levels[data.level];
        if (!l) return;
        setPlayingVODRendition(levelDisplayName(l));
      });
      hls.on(HlsClass.Events.FRAG_BUFFERED, () => {
        recoveringMediaRef.current = false;
      });
      // Before a stream is live its playlist is a 404, and a live window
      // can briefly have nothing to serve; hls.js treats both as fatal and
      // stops. Keep asking (every couple of seconds) until the stream is
      // there, so a viewer waiting on the page starts playing when it
      // begins — the same "pre-live" wait WebRTC gets from its reconnects.
      let retry: ReturnType<typeof setTimeout> | null = null;
      let mediaErrorCount = 0;
      let lastMediaErrorAt = 0;
      let lastMediaErrorTime = -1;
      hls.on(HlsClass.Events.ERROR, (_, data) => {
        if (!data.fatal || hlsRef.current !== hls) return;
        if (data.type === HlsClass.ErrorTypes.NETWORK_ERROR) {
          // Tells usePlaybackSession its sid may have been rejected.
          setStatus(PlayerStatus.ERROR);
          if (retry) clearTimeout(retry);
          retry = setTimeout(() => {
            retry = null;
            if (hlsRef.current !== hls) return;
            hls.loadSource(props.url);
          }, 2000);
        } else if (data.type === HlsClass.ErrorTypes.MEDIA_ERROR) {
          const now = Date.now();
          const curTime = Number.isFinite(video.currentTime)
            ? video.currentTime
            : 0;
          if (now - lastMediaErrorAt > 12000) {
            mediaErrorCount = 0;
          }
          mediaErrorCount++;
          lastMediaErrorAt = now;
          if (mediaErrorCount === 1) {
            recoveringMediaRef.current = true;
            lastMediaErrorTime = curTime;
            hls.recoverMediaError();
          } else if (mediaErrorCount === 2) {
            recoveringMediaRef.current = true;
            const stuckAtSameFragment =
              Math.abs(curTime - lastMediaErrorTime) < 3;
            hls.swapAudioCodec();
            hls.recoverMediaError();
            if (mode === "live" && stuckAtSameFragment) {
              const skipPast = () => {
                video.removeEventListener("loadedmetadata", skipPast);
                if (video.seekable && video.seekable.length > 0) {
                  const sEnd = video.seekable.end(video.seekable.length - 1);
                  video.currentTime = Math.min(
                    Math.max(0, sEnd - 1),
                    curTime + 2.5,
                  );
                }
              };
              video.addEventListener("loadedmetadata", skipPast);
            }
          } else {
            recoveringMediaRef.current = false;
            setStatus(PlayerStatus.ERROR);
            if (mode === "live") {
              if (retry) clearTimeout(retry);
              retry = setTimeout(() => {
                retry = null;
                if (hlsRef.current !== hls) return;
                mediaErrorCount = 0;
                hls.loadSource(props.url);
                hls.startLoad(-1);
              }, 3000);
            }
          }
        }
      });
      return () => {
        if (retry) clearTimeout(retry);
        recoveringMediaRef.current = false;
        hls.stopLoad();
        hls.destroy();
        hlsRef.current = null;
        setVodLevels([]);
        setPlayingVODRendition(null);
        setHasHighQualityVariant(false);
      };
    };
    // Native HLS (iPhone Safari): the element gives up on a 404 too, so
    // re-point it at the playlist until it plays.
    const startNative = () => {
      video.src = props.url;
      // Native HLS has no hls.js config to carry the start position, so
      // seek once the element knows how long the media is.
      const onLoadedMetadata = () => {
        if (mode !== "vod" || startTime === null || startTime <= 0) return;
        video.currentTime = Number.isFinite(video.duration)
          ? Math.min(startTime, Math.max(0, video.duration - 0.1))
          : startTime;
      };
      let retry: ReturnType<typeof setTimeout> | null = null;
      const onError = () => {
        if (retry) clearTimeout(retry);
        retry = setTimeout(() => {
          retry = null;
          video.src = props.url;
          video.load();
        }, 2000);
      };
      video.addEventListener("loadedmetadata", onLoadedMetadata);
      video.addEventListener("error", onError);
      return () => {
        if (retry) clearTimeout(retry);
        video.removeEventListener("loadedmetadata", onLoadedMetadata);
        video.removeEventListener("error", onError);
      };
    };
    const canPlayNative = () =>
      video.canPlayType("application/vnd.apple.mpegurl") !== "";
    const loadHls = () => {
      import("hls.js").then(
        ({ default: HlsClass }) => {
          if (cancelled) return;
          if (HlsClass.isSupported()) {
            cleanup = startHlsJs(HlsClass);
          } else if (canPlayNative()) {
            cleanup = startNative();
          }
        },
        (e) => {
          if (cancelled) return;
          console.error("failed to load hls.js", e);
          if (canPlayNative()) {
            cleanup = startNative();
          } else {
            video.dispatchEvent(new Event("error"));
            // VODs do not use the live player's remount retries.
            importRetry = setTimeout(loadHls, 2000);
          }
        },
      );
    };
    loadHls();
    return () => {
      cancelled = true;
      clearTimeout(importRetry);
      cleanup?.();
    };
  }, [props.url, mode, startTime]);

  // The quality menu drives hls.js levels: "auto" leaves ABR to hls.js
  // (capped to 1080p60-ish unless allowHighQuality is set), "source" pins
  // the highest variant, and a named rendition pins that level.
  useEffect(() => {
    const hls = hlsRef.current;
    if (!hls || hls.levels.length === 0) return;
    applyHlsLevel(hls, selectedRendition, allowHighQuality, segmentVideos);
  }, [selectedRendition, allowHighQuality, mode, segmentVideos, applyHlsLevel]);

  return (
    <VideoElement
      {...props}
      omitSrc={true}
      ref={localRef}
      suppressErrorStatus={() =>
        hlsRef.current !== null && recoveringMediaRef.current
      }
    />
  );
}

// The level a quality-menu pick pins, or -1 to leave the choice to ABR.
function levelIndex(levels: { name: string }[], rendition?: string) {
  if (!rendition || rendition === "auto") {
    return -1;
  }
  if (rendition === "source") {
    return levels.length > 0 ? levels.length - 1 : -1;
  }
  return levels.findIndex((l) => l.name === rendition);
}

// Whether the engine plays the record at `src`, which may name its repo by handle.
function playsRecord(engine: VodEngine, src: string) {
  const playing = new AtUri(engine.manifest.uri);
  const wanted = new AtUri(src);
  return (
    playing.rkey === wanted.rkey &&
    (playing.hostname === wanted.hostname ||
      !wanted.hostname.startsWith("did:"))
  );
}

const vodGlobals = () => window as Window & VodGlobals;

// Web VOD on the MSE engine: the video page's booted engine when it plays this
// record, else a fresh one; hls.js without MediaSource or on an early failure.
function VodEnginePlayer(props: VideoProps) {
  const src = usePlayerStore((x) => x.src);
  const startTime = usePlayerStore((x) => x.startTime);
  const node = useStreamplaceStore((x) => x.url);
  const [fallback, setFallback] = useState(false);
  // The boot handover is one-shot: whoever clears __spVodBoot owns the engine.
  const [engine, setEngine] = useState(() => {
    const g = vodGlobals();
    const booted = g.__spVod;
    if (!g.__spVodBoot || !booted || booted.error) return null;
    if (!playsRecord(booted, src)) return null;
    g.__spVodBoot = undefined;
    return booted;
  });

  useEffect(() => {
    if (engine || fallback) return;
    let cancelled = false;
    (async () => {
      const g = vodGlobals();
      const boot = g.__spVodBoot;
      g.__spVodBoot = undefined;
      const booted = await boot;
      // No later run can claim a boot this one took, so a cancelled run releases it.
      if (!cancelled && booted && !booted.error && playsRecord(booted, src)) {
        setEngine(booted);
        return;
      }
      booted?.destroy();
      document.getElementById("sp-vod-boot")?.remove();
      if (cancelled) return;
      if (!mediaSourceClass()) return setFallback(true);
      const { VodEngine } = await import("./vod-engine/engine");
      const fresh = await VodEngine.start(
        `${node}/xrpc/place.stream.playback.getVideoManifest?uri=${encodeURIComponent(src)}`,
        document.createElement("video"),
        { startTime: startTime ?? 0 },
      );
      if (cancelled) fresh.destroy();
      else setEngine(fresh);
    })().catch((err) => {
      console.error("VOD engine failed to start, using HLS", err);
      if (!cancelled) setFallback(true);
    });
    return () => {
      cancelled = true;
    };
  }, [engine, fallback, src, node, startTime]);

  // A new ?t= on the open video seeks the running engine; its seeking handler refetches.
  const seekedTo = useRef(startTime);
  useEffect(() => {
    if (!engine || startTime === seekedTo.current) return;
    seekedTo.current = startTime;
    if (startTime !== null && startTime >= 0) {
      engine.video.currentTime = startTime;
    }
  }, [engine, startTime]);

  // An engine that fails before playing gives way to HLS; later, it's a media error.
  useEffect(() => {
    if (!engine) return;
    const onError = () => {
      if (engine.video.played.length > 0) {
        engine.video.dispatchEvent(new Event("error"));
      } else {
        setEngine(null);
        setFallback(true);
      }
    };
    if (engine.error) onError();
    engine.addEventListener("error", onError);
    return () => {
      engine.removeEventListener("error", onError);
      engine.destroy();
    };
  }, [engine]);

  if (fallback) return <HLSPlayer {...props} />;
  return engine ? <EngineVideo {...props} engine={engine} /> : null;
}

// The engine's <video>, moved into the player with VideoElement's store wiring.
function EngineVideo({ engine, ...props }: VideoProps & { engine: VodEngine }) {
  const box = useRef<HTMLDivElement>(null);
  const ownRef = useRef<HTMLVideoElement | null>(null);
  const videoRef = props.videoRef ?? ownRef;
  const { handlers, muted } = useVideoBehavior(videoRef);
  const latest = useRef(handlers);
  latest.current = handlers;
  const setVodLevels = usePlayerStore((x) => x.setVodLevels);
  const setPlayingVODRendition = usePlayerStore(
    (x) => x.setPlayingVODRendition,
  );
  const selectedRendition = usePlayerStore((x) => x.selectedRendition);
  const allowHighQuality = usePlayerStore((x) => x.allowHighQuality);
  const playbackRate = usePlayerStore((x) => x.playbackRate);

  // Moved before paint, in one task, so a playing boot video keeps playing.
  useLayoutEffect(() => {
    const { video } = engine;
    box.current!.appendChild(video);
    document.getElementById("sp-vod-boot")?.remove();
    assignVideoRef(videoRef, video);
    return () => {
      video.remove();
      assignVideoRef(videoRef, null);
    };
  }, [engine]);

  useLayoutEffect(() => {
    const { video } = engine;
    video.playsInline = true;
    video.controls = false;
    video.disablePictureInPicture = props.pictureInPictureEnabled === false;
    Object.assign(video.style, {
      display: "block",
      objectFit: props.objectFit || "contain",
      backgroundColor: "transparent",
      width: "100%",
      height: "100%",
      maxWidth: "100%",
      maxHeight: "100%",
    });
  }, [engine, props.objectFit, props.pictureInPictureEnabled]);

  useEffect(() => {
    engine.video.muted = muted;
  }, [engine, muted]);

  useEffect(() => {
    engine.video.playbackRate = playbackRate;
  }, [engine, playbackRate]);

  // Listen, then catch up on what the element did before it was adopted.
  useEffect(() => {
    const { video } = engine;
    const ac = new AbortController();
    const types = Object.keys(latest.current) as (keyof typeof handlers)[];
    for (const type of types) {
      video.addEventListener(type, () => latest.current[type](), {
        signal: ac.signal,
      });
    }
    const on = latest.current;
    on.durationchange();
    on.timeupdate();
    on.progress();
    if (!video.paused) on.playing();
    if (video.readyState >= video.HAVE_FUTURE_DATA) on.canplaythrough();
    return () => ac.abort();
  }, [engine]);

  useEffect(() => {
    if (engine.levels.length > 0) setVodLevels(engine.levels);
    const onLevel = () =>
      setPlayingVODRendition(engine.levels[engine.level]?.name ?? null);
    onLevel();
    engine.addEventListener("level", onLevel);
    return () => {
      engine.removeEventListener("level", onLevel);
      setVodLevels([]);
      setPlayingVODRendition(null);
    };
  }, [engine]);

  useEffect(() => {
    engine.setAutoCap(!allowHighQuality);
  }, [engine, allowHighQuality]);

  useEffect(() => {
    engine.setLevel(levelIndex(engine.levels, selectedRendition));
  }, [engine, selectedRendition]);

  return <div ref={box} style={{ width: "100%", height: "100%" }} />;
}

export function WebRTCPlayer(
  props: VideoProps & { videoRef?: React.RefObject<HTMLVideoElement | null> },
) {
  const [webrtcError, setWebrtcError] = useState<string | null>(null);
  const setStatus = usePlayerStore((x) => x.setStatus);
  const setProtocol = usePlayerStore((x) => x.setProtocol);
  const diagnostics = useWebRTCDiagnostics();
  // Check WebRTC compatibility on component mount
  useEffect(() => {
    try {
      checkWebRTCSupport();
      console.log("WebRTC Player - Browser compatibility check passed");
      logWebRTCDiagnostics();
    } catch (error) {
      console.error("WebRTC Player - Compatibility error:", error.message);
      setWebrtcError(error.message);
      setStatus(PlayerStatus.START);
      return;
    }
  }, []);

  // Monitor diagnostics for errors
  useEffect(() => {
    if (!diagnostics.browserSupport && diagnostics.errors.length > 0) {
      setWebrtcError(diagnostics.errors.join(", "));
    }
  }, [diagnostics]);

  if (!diagnostics.done) return <></>;

  if (webrtcError) {
    setProtocol(PlayerProtocol.HLS);
    return (
      <View backgroundColor={surfaces.dark[1]}>
        <View>
          <View>
            <Text>WebRTC Not Supported</Text>
          </View>
          <Text>{webrtcError}</Text>
          {diagnostics.errors.length > 0 && (
            <View>
              <Text>Technical Details:</Text>
              {diagnostics.errors.map((error, index) => (
                <Text key={index}>• {error}</Text>
              ))}
            </View>
          )}
          <Text>
            • To use WebRTC, you may need to disable any blocking extensions or
            update your browser.
          </Text>
          <Text style={[mt[2]]}>Switching to HLS...</Text>
        </View>
      </View>
    );
  }
  return <WebRTCPlayerInner url={props.url} videoRef={props.videoRef} />;
}

const connectionStatusMessages: Record<string, string> = {
  initializing: "Starting up...",
  connecting: "Connecting...",
  "connection-failed": "Connecting...",
  connected: "Connected",
  reconnecting: "Reconnecting...",
  checking: "Checking connection...",
};

export function WebRTCPlayerInner({
  videoRef,
  url,
  width,
  height,
}: {
  videoRef?: React.RefObject<HTMLVideoElement | null>;
  url: string;
  width?: string | number;
  height?: string | number;
}) {
  const [connectionStatus, setConnectionStatus] =
    useState<string>("initializing");

  const status = usePlayerStore((x) => x.status);
  const setStatus = usePlayerStore((x) => x.setStatus);
  const src = usePlayerStore((x) => x.src);
  const selectedRendition = usePlayerStore((x) => x.selectedRendition);

  const playerEvent = usePlayerStore((x) => x.playerEvent);
  const spurl = useStreamplaceStore((x) => x.url);

  const [mediaStream, stuck, audioTracks, audioGroups] = useWebRTC(
    src,
    selectedRendition,
  );
  const levels = useAudioTrackLevels(audioGroups);
  const playbackVideoRef = useRef<HTMLVideoElement | null>(null);
  const setPlaybackVideoRef = useCallback(
    (element: HTMLVideoElement | null) => {
      playbackVideoRef.current = element;
      assignVideoRef(videoRef, element);
    },
    [videoRef],
  );
  const [fullMix, ...stems] = audioTracks;

  // The video element gets the video and the full mix; each stem the viewer
  // mixes in plays from its own audio element below. A new array of audio
  // tracks also means the stream has gained a track.
  const videoStream = useMemo(
    () =>
      mediaStream &&
      new MediaStream([
        ...mediaStream.getVideoTracks(),
        ...(fullMix ? [fullMix] : []),
      ]),
    [mediaStream, audioTracks],
  );

  useEffect(() => {
    if (fullMix) {
      fullMix.enabled = levels[0] > 0;
    }
  }, [fullMix, levels]);

  useEffect(() => {
    if (stuck) {
      setConnectionStatus("connection-failed");
    } else if (mediaStream) {
      setConnectionStatus("connected");
    } else {
      setConnectionStatus("connecting");
    }
  }, [url, mediaStream, stuck, status]);

  useEffect(() => {
    if (stuck && status === PlayerStatus.PLAYING) {
      setStatus(PlayerStatus.STALLED);
    }
    if (!stuck && status === PlayerStatus.STALLED) {
      setStatus(PlayerStatus.PLAYING);
    }
  }, [stuck, status, mediaStream]);

  useEffect(() => {
    if (!mediaStream) {
      return;
    }
    const evt = (evType) => (e) => {
      console.log("webrtc event", evType);
      playerEvent(spurl, new Date().toISOString(), evType, {});
    };
    const active = evt("active");
    const inactive = evt("inactive");
    const ended = evt("ended");
    const mute = evt("mute");
    const unmute = evt("playing");

    mediaStream.addEventListener("active", active);
    mediaStream.addEventListener("inactive", inactive);
    mediaStream.addEventListener("ended", ended);
    for (const track of mediaStream.getTracks()) {
      track.addEventListener("ended", ended);
      track.addEventListener("mute", mute);
      track.addEventListener("unmute", unmute);
    }
    return () => {
      for (const track of mediaStream.getTracks()) {
        track.removeEventListener("ended", ended);
        track.removeEventListener("mute", mute);
        track.removeEventListener("unmute", unmute);
      }
      mediaStream.removeEventListener("active", active);
      mediaStream.removeEventListener("inactive", inactive);
      mediaStream.removeEventListener("ended", ended);
    };
  }, [mediaStream]);

  useEffect(() => {
    if (playbackVideoRef.current) {
      playbackVideoRef.current.srcObject = videoStream;
    }
  }, [videoStream]);

  if (!mediaStream) {
    const isError = connectionStatus === "connection-failed";
    return (
      <View
        backgroundColor={surfaces.dark[1]}
        style={{
          minWidth: "100%",
          minHeight: "100%",
          display: "flex",
          alignItems: "center",
          justifyContent: "center",
        }}
      >
        <View
          style={{
            borderRadius: borderRadius.md,
            padding: 24,
            alignItems: "center",
            gap: 16,
          }}
        >
          {!isError && <Loader size="large" />}
          <Text size="lg" weight="semibold">
            {connectionStatusMessages[connectionStatus] || "Connecting..."}
          </Text>
        </View>
      </View>
    );
  }
  return (
    <>
      <VideoElement url={url} ref={setPlaybackVideoRef} />
      {stems.map(
        (track, i) =>
          track &&
          levels[i + 1] > 0 && (
            <StemAudio
              key={track.id}
              track={track}
              level={levels[i + 1]}
              videoRef={playbackVideoRef}
            />
          ),
      )}
    </>
  );
}

// One stem, playing at its own level under the player's volume and mute.
function StemAudio({
  track,
  level,
  videoRef,
}: {
  track: MediaStreamTrack;
  level: number;
  videoRef: React.RefObject<HTMLVideoElement | null>;
}) {
  const ref = useRef<HTMLAudioElement | null>(null);
  const volume = useVolume();
  const muted = useMuted();

  useEffect(() => {
    if (ref.current) {
      ref.current.srcObject = new MediaStream([track]);
    }
  }, [track]);

  useEffect(() => {
    if (ref.current) {
      ref.current.volume = volume * level;
    }
  }, [volume, level]);

  // The video is the player's playback clock. In particular, pausing a live
  // video must pause its separately rendered stem audio too.
  useEffect(() => {
    const video = videoRef.current;
    const audio = ref.current;
    if (!video || !audio) return;
    const syncPlayback = () => {
      if (video.paused) {
        audio.pause();
      } else {
        audio.play().catch(console.error);
      }
    };
    video.addEventListener("play", syncPlayback);
    video.addEventListener("pause", syncPlayback);
    syncPlayback();
    return () => {
      video.removeEventListener("play", syncPlayback);
      video.removeEventListener("pause", syncPlayback);
    };
  }, [videoRef]);

  return <audio ref={ref} muted={muted} data-testid="player-stem-audio" />;
}

export function WebcamIngestPlayer(props: VideoProps) {
  const ingestMediaSource = usePlayerStore((x) => x.ingestMediaSource);
  const ingestAutoStart = usePlayerStore((x) => x.ingestAutoStart);
  const setIngestLive = usePlayerStore((x) => x.setIngestLive);
  const { t } = useTranslation();

  const [error, setError] = useState<Error | null>(null);
  const captionAgent = usePossiblyUnauthedPDSAgent();
  const oauthSession = useStreamplaceStore((state) => state.oauthSession);
  const [deviceCaptions, setDeviceCaptions] = useState(
    () =>
      new URLSearchParams(window.location.search).get("deviceCaptions") === "1",
  );
  const [captionStatus, setCaptionStatus] = useState("");

  let streamKey = null;

  const [videoElement, setVideoElement] = useState<HTMLVideoElement | null>(
    null,
  );
  const handleRef = useCallback((node: HTMLVideoElement | null) => {
    if (node) {
      setVideoElement(node);
    }
  }, []);

  const url = useStreamplaceStore((x) => x.url);
  const [localMediaStream, setLocalMediaStream] = useState<MediaStream | null>(
    null,
  );
  // we assign a stream key in the webrtcingest hook
  const [remoteMediaStream, setRemoteMediaStream] = useWebRTCIngest({
    endpoint: `${url}/api/ingest/webrtc`,
  });

  useEffect(() => {
    if (ingestMediaSource === IngestMediaSource.DISPLAY) {
      navigator.mediaDevices
        .getDisplayMedia({
          audio: true,
          video: true,
        })
        .then((stream) => {
          setLocalMediaStream(stream);
        })
        .catch((e) => {
          console.error("error getting display media", e);
        });
    } else {
      navigator.mediaDevices
        .getUserMedia({
          audio: true,
          video: {
            width: { min: 200, ideal: 1080, max: 2160 },
            height: { min: 200, ideal: 1920, max: 3840 },
          },
        })
        .then((stream) => {
          setLocalMediaStream(stream);
        })
        .catch((e) => {
          console.error("error getting user media", e.name);
          if (e.name == "NotAllowedError") {
            setError(
              new Error(
                "Unable to access video! Please allow it in your browser settings.",
              ),
            );
          }
        });
    }
  }, [ingestMediaSource]);

  useEffect(() => {
    // if (!ingestAutoStart) {
    //   setRemoteMediaStream(null);
    //   return;
    // }
    if (!localMediaStream) {
      return;
    }
    console.log("setting remote media stream", localMediaStream);
    setIngestLive(true);
    setRemoteMediaStream(localMediaStream);
  }, [localMediaStream, setIngestLive, setRemoteMediaStream]);

  useEffect(() => {
    if (!videoElement) {
      return;
    }
    if (!localMediaStream) {
      return;
    }
    videoElement.srcObject = localMediaStream;
  }, [videoElement, localMediaStream]);

  useEffect(() => {
    if (!deviceCaptions || !localMediaStream || !captionAgent || !oauthSession)
      return;
    let cancelled = false;
    let stop: (() => Promise<void>) | undefined;
    const controller = new AbortController();
    setCaptionStatus(t("device-captions-loading"));
    void startBrowserCaptioner({
      signal: controller.signal,
      nodeURL: url,
      agent: captionAgent,
      stream: localMediaStream,
      model: "tiny",
      language: "",
      onCue: (cue) => setCaptionStatus(cue.text),
      onError: (captionError) => setCaptionStatus(captionError.message),
      onSpeed: (rtf) => {
        if (rtf >= 1) setCaptionStatus(t("device-captions-slow"));
      },
    })
      .then(async (session) => {
        if (cancelled) await session.stop();
        else stop = session.stop;
      })
      .catch((captionError: Error) => {
        if (!cancelled) setCaptionStatus(captionError.message);
      });
    return () => {
      cancelled = true;
      controller.abort();
      void stop?.().catch(console.error);
    };
  }, [deviceCaptions, localMediaStream, captionAgent, oauthSession, url, t]);

  if (error) {
    return (
      <View
        backgroundColor={surfaces.dark[1]}
        style={{
          minWidth: "100%",
          minHeight: "100%",
          display: "flex",
          alignItems: "center",
          justifyContent: "center",
        }}
      >
        <View
          backgroundColor={statusColors.dark.danger}
          style={{
            borderRadius: borderRadius.md,
            padding: 24,
            alignItems: "center",
            gap: 16,
            maxWidth: 400,
          }}
        >
          <Text size="xl" weight="extrabold" color="default">
            {error.message}
          </Text>
        </View>
      </View>
    );
  }

  return (
    <div style={{ position: "relative", width: "100%", height: "100%" }}>
      <VideoElement {...props} ref={handleRef} />
      <div
        style={{
          position: "absolute",
          bottom: spacing[4],
          left: spacing[4],
          right: spacing[4],
          padding: spacing[3],
          borderRadius: borderRadius.md,
          background: surfaces.dark[0],
          color: textAlphas.dark[1],
          fontSize: typeScale.sm.fontSize,
        }}
      >
        <label
          style={{
            display: "flex",
            gap: spacing[2],
            alignItems: "center",
          }}
        >
          <input
            type="checkbox"
            data-testid="device-captions-toggle"
            checked={deviceCaptions}
            disabled={!oauthSession}
            onChange={(event) => {
              if (event.target.checked && !window.crossOriginIsolated) {
                const next = new URL(window.location.href);
                next.searchParams.set("deviceCaptions", "1");
                window.location.assign(next.href);
                return;
              }
              setDeviceCaptions(event.target.checked);
            }}
          />
          {t("device-captions-toggle")}
        </label>
        <p>{t("device-captions-description")}</p>
        {captionStatus && <p role="status">{captionStatus}</p>}
      </div>
    </div>
  );
}
