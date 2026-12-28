import { useVideoPlayer, VideoPlayerEvents, VideoView } from "expo-video";
import { ArrowRight } from "lucide-react-native";
import { useCallback, useEffect, useRef, useState } from "react";
import { LayoutChangeEvent, Linking } from "react-native";
import {
  MediaStream,
  MediaStreamTrack,
  RTCView,
  RTCView as RTCViewIngest,
} from "react-native-webrtc";
import {
  Button,
  IngestMediaSource,
  PlayerStatus as IngestPlayerStatus,
  PlayerProtocol,
  PlayerStatus,
  Text,
  useAudioTrackLevels,
  useEffectiveVolume,
  usePlayerStore as useIngestPlayerStore,
  useMuted,
  usePlayerStore,
  useStreamplaceStore,
  View,
} from "../..";
import {
  borderRadius,
  fontWeight,
  gap,
  h,
  layout,
  m,
  p,
} from "../../lib/theme/atoms";
import { statusColors } from "../../lib/theme/tokens";
import { useLivestreamStoreOptional } from "../../livestream-store/use-store";
import {
  exceedsDefaultAbrCap,
  levelDisplayName,
  nativeMaxResolution,
  type NativeVideoTrackInfo,
} from "../../player-store/abr";
import type { VodLevel } from "../../player-store/player-state";
import { useNativeSubtitles } from "../captions/use-native-subtitles";
import { srcToUrl } from "./shared";
import useWebRTC, { useWebRTCIngest } from "./use-webrtc";
import { mediaDevices, WebRTCMediaStream } from "./webrtc-primitives.native";

// Add NativeIngestPlayer to the switch below!
export default function VideoNative(props?: {
  objectFit?: "contain" | "cover";
  pictureInPictureEnabled?: boolean;
}) {
  const inProto = usePlayerStore((x) => x.protocol);
  const selectedRendition = usePlayerStore((x) => x.selectedRendition);
  const src = usePlayerStore((x) => x.src);
  const ingest = usePlayerStore((x) => x.ingestConnectionState) != null;
  const { protocol } = srcToUrl({ src, selectedRendition }, inProto);

  return (
    <View>
      {ingest ? (
        <NativeIngestPlayer objectFit={props?.objectFit} />
      ) : protocol === PlayerProtocol.WEBRTC ? (
        <NativeWHEP
          objectFit={props?.objectFit}
          pictureInPictureEnabled={props?.pictureInPictureEnabled}
        />
      ) : (
        <NativeVideo
          objectFit={props?.objectFit}
          pictureInPictureEnabled={props?.pictureInPictureEnabled}
        />
      )}
    </View>
  );
}

export function NativeVideo(props?: {
  objectFit?: "contain" | "cover" | "fill" | "none" | "scale-down";
  pictureInPictureEnabled?: boolean;
}) {
  const videoRef = useRef<VideoView | null>(null);
  const protocol = usePlayerStore((x) => x.protocol);
  const mode = usePlayerStore((x) => x.mode);

  const selectedRendition = usePlayerStore((x) => x.selectedRendition);
  const allowHighQuality = usePlayerStore((x) => x.allowHighQuality);
  const sourceVideo = useLivestreamStoreOptional((x) => x.segment?.video?.[0]);
  const [availableVideoTracks, setAvailableVideoTracks] = useState<
    NativeVideoTrackInfo[]
  >([]);
  const maxResolution = nativeMaxResolution(
    selectedRendition,
    allowHighQuality,
    sourceVideo,
    availableVideoTracks,
  );
  const maxResWidth = maxResolution?.width ?? null;
  const maxResHeight = maxResolution?.height ?? null;
  const setVodLevels = usePlayerStore((x) => x.setVodLevels);
  const setPlayingVODRendition = usePlayerStore(
    (x) => x.setPlayingVODRendition,
  );
  const setHasHighQualityVariant = usePlayerStore(
    (x) => x.setHasHighQualityVariant,
  );
  const src = usePlayerStore((x) => x.src);
  const { url } = srcToUrl({ src: src, selectedRendition }, protocol);
  const setStatus = usePlayerStore((x) => x.setStatus);
  const muted = useMuted();
  const volume = useEffectiveVolume();
  const setFullscreen = usePlayerStore((x) => x.setFullscreen);
  const playerEvent = usePlayerStore((x) => x.playerEvent);
  const spurl = useStreamplaceStore((x) => x.url);

  const setPlayerWidth = usePlayerStore((x) => x.setPlayerWidth);
  const setPlayerHeight = usePlayerStore((x) => x.setPlayerHeight);
  const setPlayTime = usePlayerStore((x) => x.setPlayTime);
  const setObservePlayhead = usePlayerStore((x) => x.setObservePlayhead);
  const setDuration = usePlayerStore((x) => x.setDuration);
  const setSeekableStart = usePlayerStore((x) => x.setSeekableStart);
  const setBufferedEnd = usePlayerStore((x) => x.setBufferedEnd);
  const playbackRate = usePlayerStore((x) => x.playbackRate);
  const pendingDvrBehindSec = usePlayerStore((x) => x.pendingDvrBehindSec);
  const setPendingDvrBehindSec = usePlayerStore(
    (x) => x.setPendingDvrBehindSec,
  );
  const pendingDvrRef = useRef<number | null>(pendingDvrBehindSec);
  pendingDvrRef.current = pendingDvrBehindSec;
  const setSeekTo = usePlayerStore((x) => x.setSeekTo);
  const startTime = usePlayerStore((x) => x.startTime);
  const setTogglePlayPause = usePlayerStore((x) => x.setTogglePlayPause);
  const status = usePlayerStore((x) => x.status);
  const statusRef = useRef(status);
  const endedRef = useRef(false);
  const userPausedRef = useRef(false);
  // Source+time already seeked to, so a status change never re-seeks.
  const appliedStartRef = useRef<string | null>(null);

  // State for live dimensions
  const [dimensions, setDimensions] = useState<{
    width: number;
    height: number;
  }>({ width: 0, height: 0 });

  const handleLayout = useCallback((event: LayoutChangeEvent) => {
    const { width, height } = event.nativeEvent.layout;
    if (dimensions.width === width && dimensions.height === height) {
      return;
    }
    setDimensions({ width, height });
    setPlayerWidth(width);
    setPlayerHeight(height);
  }, []);

  useEffect(() => {
    return () => {
      setStatus(PlayerStatus.START);
    };
  }, [setStatus]);

  const player = useVideoPlayer({ uri: url, contentType: "hls" }, (player) => {
    player.loop = mode !== "vod";
    player.muted = muted;
    player.maxResolution = maxResolution;
    player.play();
  });

  useNativeSubtitles(player);

  useEffect(() => {
    player.maxResolution =
      maxResWidth !== null && maxResHeight !== null
        ? { width: maxResWidth, height: maxResHeight }
        : null;
  }, [player, maxResWidth, maxResHeight]);

  useEffect(() => {
    player.muted = muted;
  }, [muted, player]);

  useEffect(() => {
    player.volume = volume;
  }, [volume, player]);

  useEffect(() => {
    player.playbackRate = playbackRate;
  }, [player, playbackRate]);

  useEffect(() => {
    statusRef.current = status;
  }, [status]);

  useEffect(() => {
    player.loop = mode !== "vod";
    endedRef.current = false;
  }, [player, mode]);

  useEffect(() => {
    setTogglePlayPause(() => {
      if (statusRef.current === PlayerStatus.PLAYING) {
        userPausedRef.current = true;
        player.pause();
      } else {
        userPausedRef.current = false;
        if (
          mode === "vod" &&
          (endedRef.current ||
            (player.duration > 0 && player.currentTime >= player.duration))
        ) {
          endedRef.current = false;
          player.currentTime = 0;
          setPlayTime(0);
        }
        player.play();
      }
    });
    return () => setTogglePlayPause(() => {});
  }, [player, setTogglePlayPause, mode, setPlayTime]);

  useEffect(() => {
    const interval = setInterval(() => {
      const rawDuration = player.duration;
      const buffered = (player as any).bufferedPosition;
      const currentTime =
        mode === "vod" && endedRef.current ? rawDuration : player.currentTime;
      setPlayTime(currentTime);
      const effectiveDuration =
        isFinite(rawDuration) && rawDuration > 0
          ? rawDuration
          : typeof buffered === "number" && buffered > 0
            ? Math.max(buffered, currentTime)
            : currentTime > 0
              ? currentTime
              : 0;
      if (effectiveDuration > 0) {
        setSeekableStart(0);
        setDuration(effectiveDuration);
        if (
          mode === "live" &&
          pendingDvrRef.current !== null &&
          effectiveDuration > 3
        ) {
          const behind = pendingDvrRef.current;
          pendingDvrRef.current = null;
          setPendingDvrBehindSec(null);
          const target = Math.max(0, effectiveDuration - behind);
          player.currentTime = target;
          setPlayTime(target);
        }
      }
      if (typeof buffered === "number" && buffered > 0) {
        setBufferedEnd(buffered);
      }
    }, 250);
    return () => clearInterval(interval);
  }, [
    mode,
    player,
    setPlayTime,
    setDuration,
    setSeekableStart,
    setBufferedEnd,
    setPendingDvrBehindSec,
  ]);

  useEffect(() => {
    if (mode !== "vod" || status !== PlayerStatus.PLAYING) return;
    setObservePlayhead((onTime) => {
      onTime(player.currentTime);
      // Expo samples on the player thread; reading currentTime from JS on
      // every frame would synchronously block on Android's main thread.
      const sub = player.addListener("timeUpdate", ({ currentTime }) =>
        onTime(currentTime),
      );
      player.timeUpdateEventInterval = 1 / 60;
      return () => {
        sub.remove();
        player.timeUpdateEventInterval = 0;
      };
    });
    return () => setObservePlayhead(undefined);
  }, [mode, player, setObservePlayhead, status]);

  useEffect(() => {
    setSeekTo((time) => {
      endedRef.current = false;
      player.currentTime = time;
      setPlayTime(time);
    });
    return () => setSeekTo(() => {});
  }, [player, setSeekTo, setPlayTime]);

  // Start a VOD where a `?t=` link asked. The player only accepts a
  // position once the source is loaded, so wait for readyToPlay; the ref
  // preserves the viewer's position if recovery emits readyToPlay again.
  useEffect(() => {
    if (mode !== "vod" || startTime === null) return;
    const key = `${url}#${startTime}`;
    if (appliedStartRef.current === key) return;
    const applyStart = (status: string) => {
      if (status !== "readyToPlay" || appliedStartRef.current === key) return;
      appliedStartRef.current = key;
      const duration = player.duration;
      player.currentTime =
        Number.isFinite(duration) && duration > 0
          ? Math.min(startTime, Math.max(0, duration - 0.1))
          : startTime;
    };
    const sub = player.addListener("statusChange", ({ status }) =>
      applyStart(status),
    );
    applyStart(player.status);
    return () => sub.remove();
  }, [player, url, startTime, mode]);

  useEffect(() => {
    const subs = (
      [
        "playToEnd",
        "playbackRateChange",
        "playingChange",
        "sourceChange",
        "statusChange",
        "volumeChange",
      ] as (keyof VideoPlayerEvents)[]
    ).map((evType) => {
      return player.addListener(evType, (...args) => {
        const now = new Date();
        console.log("video native event", evType);
        if (evType === "sourceChange") {
          endedRef.current = false;
          userPausedRef.current = false;
          setAvailableVideoTracks([]);
        }
        if (
          evType === "playToEnd" &&
          mode === "vod" &&
          Number.isFinite(player.duration) &&
          player.duration > 0
        ) {
          endedRef.current = true;
          setPlayTime(player.duration);
          setStatus(PlayerStatus.PAUSE);
        }
        if (evType === "statusChange") {
          console.log("player.status", ...args, { url });
        }
        playerEvent(spurl, now.toISOString(), evType, { args: args });
      });
    });

    subs.push(
      player.addListener("playingChange", ({ isPlaying }) => {
        if (isPlaying) {
          userPausedRef.current = false;
          if (mode === "vod") {
            const duration = player.duration;
            if (Number.isFinite(duration) && duration > 0)
              setDuration(duration);
          }
          setStatus(PlayerStatus.PLAYING);
        } else {
          if (mode === "vod" && !endedRef.current) {
            setPlayTime(player.currentTime);
          }
          const isPaused =
            userPausedRef.current ||
            (mode === "vod" &&
              (endedRef.current || player.status === "readyToPlay"));
          setStatus(isPaused ? PlayerStatus.PAUSE : PlayerStatus.WAITING);
        }
      }),
      // Tells usePlaybackSession its sid may have been rejected.
      player.addListener("statusChange", ({ status }) => {
        if (status === "error") setStatus(PlayerStatus.ERROR);
      }),
      player.addListener("sourceLoad", ({ availableVideoTracks: tracks }) => {
        if (!Array.isArray(tracks)) return;
        setAvailableVideoTracks(tracks);
        setHasHighQualityVariant(
          tracks.some((track) =>
            exceedsDefaultAbrCap({
              width: track.size?.width,
              height: track.size?.height,
              frameRate: track.frameRate ?? undefined,
            }),
          ),
        );
        if (mode !== "vod") return;
        const seen = new Set<string>();
        const levels: VodLevel[] = [];
        for (const track of tracks) {
          const name = levelDisplayName({
            width: track.size?.width,
            height: track.size?.height,
            bitrate: track.peakBitrate ?? track.bitrate ?? undefined,
          });
          if (seen.has(name)) continue;
          seen.add(name);
          levels.push({
            name,
            frameRate: track.frameRate ?? undefined,
          });
        }
        setVodLevels(levels);
      }),
      player.addListener("videoTrackChange", ({ videoTrack }) => {
        if (!videoTrack) return;
        setPlayingVODRendition(
          levelDisplayName({
            width: videoTrack.size?.width,
            height: videoTrack.size?.height,
            bitrate: videoTrack.peakBitrate ?? videoTrack.bitrate ?? undefined,
          }),
        );
      }),
    );

    return () => {
      for (const sub of subs) {
        sub.remove();
      }
    };
  }, [
    player,
    playerEvent,
    setStatus,
    spurl,
    mode,
    setPlayTime,
    setDuration,
    setVodLevels,
    setPlayingVODRendition,
    setHasHighQualityVariant,
  ]);

  return (
    <>
      <VideoView
        ref={videoRef}
        player={player}
        // Always off — we render our own controls (MobileUi / DesktopUi). Even
        // briefly enabling them flashes expo-video's native control overlay.
        nativeControls={false}
        onFullscreenEnter={() => {
          setFullscreen(true);
        }}
        onFullscreenExit={() => {
          setFullscreen(false);
        }}
        allowsPictureInPicture={props?.pictureInPictureEnabled !== false}
        onLayout={handleLayout}
        style={{
          minWidth: "100%",
          minHeight: "100%",
          flex: 1,
        }}
      />
    </>
  );
}

export function NativeWHEP(props?: {
  objectFit?: "contain" | "cover";
  pictureInPictureEnabled?: boolean;
}) {
  const selectedRendition = usePlayerStore((x) => x.selectedRendition);
  const src = usePlayerStore((x) => x.src);
  const [stream, stuck, audioTracks, audioGroups, videoFrames] = useWebRTC(
    src,
    selectedRendition,
  );
  const status = usePlayerStore((x) => x.status);

  const setPlayerWidth = usePlayerStore((x) => x.setPlayerWidth);
  const setPlayerHeight = usePlayerStore((x) => x.setPlayerHeight);

  // PiP support: wire up videoRef (no direct ref for RTCView)
  const setVideoRef = usePlayerStore((x) => x.setVideoRef);

  // State for live dimensions
  const [dimensions, setDimensions] = useState<{
    width: number;
    height: number;
  }>({ width: 0, height: 0 });

  const handleLayout = useCallback((event: LayoutChangeEvent) => {
    const { width, height } = event.nativeEvent.layout;
    setDimensions({ width, height });
    setPlayerWidth(width);
    setPlayerHeight(height);
  }, []);

  const setStatus = usePlayerStore((x) => x.setStatus);
  const muted = useMuted();
  const volume = useEffectiveVolume();
  const levels = useAudioTrackLevels(audioGroups);

  useEffect(() => {
    if (stuck && status === PlayerStatus.PLAYING) {
      console.log("setting status to stalled", status);
      setStatus(PlayerStatus.STALLED);
    }
    if (!stuck && status === PlayerStatus.STALLED) {
      console.log("setting status to playing", status);
      setStatus(PlayerStatus.PLAYING);
    }
  }, [stuck, status]);

  const mediaStream = stream as unknown as MediaStream;

  // useEffect(() => {
  //   if (!mediaStream) {
  //     setStatus(PlayerStatus.WAITING);
  //     return;
  //   }
  //   setStatus(PlayerStatus.PLAYING);
  // }, [mediaStream, setStatus]);

  // Every received audio track plays; the levels pick the full mix or stems.
  useEffect(() => {
    audioTracks.forEach((track, i) => {
      (track as unknown as MediaStreamTrack | undefined)?._setVolume(
        muted ? 0 : volume * (levels[i] ?? 0),
      );
    });
  }, [audioTracks, muted, volume, levels]);

  // Keep the playerStore videoRef in sync for PiP (if possible)
  useEffect(() => {
    if (typeof setVideoRef === "function") {
      setVideoRef(null); // No direct ref for RTCView, but keep API consistent
    }
  }, [setVideoRef]);

  if (!mediaStream) {
    return <View></View>;
  }

  return (
    <>
      <RTCView
        // Tagged once video frames arrive, which e2e flows wait on: the
        // loading overlay also clears on audio alone.
        testID={videoFrames ? "player-video" : undefined}
        mirror={false}
        objectFit={props?.objectFit || "contain"}
        streamURL={mediaStream.toURL()}
        onLayout={handleLayout}
        pictureInPictureEnabled={props?.pictureInPictureEnabled !== false}
        autoStartPictureInPicture={true}
        pictureInPicturePreferredSize={{
          width: 160,
          height: 90,
        }}
        style={{
          minWidth: "100%",
          minHeight: "100%",
          flex: 1,
        }}
      />
    </>
  );
}

export function NativeIngestPlayer(props?: {
  objectFit?: "contain" | "cover";
}) {
  const ingestMediaSource = useIngestPlayerStore((x) => x.ingestMediaSource);
  const ingestAutoStart = useIngestPlayerStore((x) => x.ingestAutoStart);
  const setIngestLive = useIngestPlayerStore((x) => x.setIngestLive);
  const setStatus = useIngestPlayerStore((x) => x.setStatus);
  const setVideoRef = usePlayerStore((x) => x.setVideoRef);

  const [error, setError] = useState<Error | null>(null);

  const ingestCamera = useIngestPlayerStore((x) => x.ingestCamera);

  useEffect(() => {
    setStatus(IngestPlayerStatus.PLAYING);
  }, [setStatus]);

  useEffect(() => {
    if (typeof setVideoRef === "function") {
      setVideoRef(null);
    }
  }, [setVideoRef]);

  const url = useStreamplaceStore((x) => x.url);
  const [lms, setLocalMediaStream] = useState<WebRTCMediaStream | null>(null);
  const [, setRemoteMediaStream] = useWebRTCIngest({
    endpoint: `${url}/api/ingest/webrtc`,
  });

  // Use lms directly as localMediaStream
  const localMediaStream = lms;

  useEffect(() => {
    let acquiredStream: WebRTCMediaStream | null = null;

    if (ingestMediaSource === IngestMediaSource.DISPLAY) {
      mediaDevices
        .getDisplayMedia()
        .then((stream: WebRTCMediaStream) => {
          acquiredStream = stream;
          console.log("display media", stream);
          setLocalMediaStream(stream);
        })
        .catch((e: any) => {
          console.log("error getting display media", e);
          console.error("error getting display media", e);
        });
    } else {
      mediaDevices
        .getUserMedia({
          audio: {
            // deviceId: "audio-1",
            // echoCancellation: true,
            // autoGainControl: true,
            // noiseSuppression: true,
            // latency: false,
            // channelCount: false,
          },
          video: {
            facingMode: ingestCamera,
            width: { min: 200, ideal: 1080, max: 2160 },
            height: { min: 200, ideal: 1920, max: 3840 },
          },
        })
        .then((stream: WebRTCMediaStream) => {
          acquiredStream = stream;
          setLocalMediaStream(stream);

          let errs: string[] = [];
          if (stream.getAudioTracks().length === 0) {
            console.warn("No audio tracks found in user media stream");
            errs.push("microphone");
          }
          if (stream.getVideoTracks().length === 0) {
            console.warn("No video tracks found in user media stream");
            errs.push("camera");
          }
          if (errs.length > 0) {
            setError(
              new Error(
                `We could not access your ${errs.join(" and ")}. To stream, you need to give us permission to access these.`,
              ),
            );
          } else {
            setError(null);
          }
        })
        .catch((e: any) => {
          console.error("error getting user media", e);
          setError(
            new Error(
              "We could not access your camera or microphone. To stream, you need to give us permission to access these.",
            ),
          );
        });
    }

    return () => {
      if (acquiredStream) {
        acquiredStream.getTracks().forEach((track) => track.stop());
      }
      setLocalMediaStream(null);
    };
  }, [ingestMediaSource, ingestCamera]);

  useEffect(() => {
    if (localMediaStream) {
      setIngestLive(true);
    }
  }, [localMediaStream]);

  useEffect(() => {
    if (!localMediaStream) {
      return;
    }
    console.log("setting remote media stream", localMediaStream);
    // @ts-expect-error: WebRTCMediaStream may not have all MediaStream properties, but is compatible for our use
    setRemoteMediaStream(localMediaStream);
  }, [localMediaStream, ingestAutoStart, setRemoteMediaStream]);

  if (!localMediaStream) {
    return null;
  }

  if (error) {
    return (
      <View
        backgroundColor={statusColors.dark.danger}
        style={[p[4], m[4], gap.all[2], { borderRadius: borderRadius.md }]}
      >
        <View>
          <Text style={[fontWeight.semibold]} size="2xl">
            Error encountered!
          </Text>
        </View>
        <Text>{error.message}</Text>
        {error.message.includes(
          "To stream, you need to give us permission to access these.",
        ) && (
          <Button
            onPress={Linking.openSettings}
            style={[h[10]]}
            variant="secondary"
          >
            <View style={[layout.flex.row, gap.all[1]]}>
              <Text>Open Settings</Text>
              <ArrowRight color="white" size="18" />
            </View>
          </Button>
        )}
      </View>
    );
  }

  return (
    <RTCViewIngest
      mirror={ingestCamera !== "environment"}
      objectFit={props?.objectFit || "contain"}
      streamURL={localMediaStream.toURL()}
      zOrder={0}
      style={{
        minWidth: "100%",
        minHeight: "100%",
        flex: 1,
      }}
    />
  );
}
