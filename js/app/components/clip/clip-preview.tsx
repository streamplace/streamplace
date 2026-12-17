import { colors } from "@streamplace/components/src/lib/theme/tokens";
import type Hls from "hls.js";
import { useEffect, useRef } from "react";
import { View } from "react-native";
import { ClipPreviewProps } from "./clip-preview-types";

export function ClipPreview({
  source,
  inTime,
  outTime,
  scrubbingTime,
  seekTrigger,
  playing,
  muted,
  onDuration,
  onTimeUpdate,
  onReady,
  onError,
}: ClipPreviewProps) {
  const videoRef = useRef<HTMLVideoElement | null>(null);
  const boundsRef = useRef({ inTime, outTime, scrubbingTime, playing });
  boundsRef.current = { inTime, outTime, scrubbingTime, playing };

  useEffect(() => {
    const el = videoRef.current;
    if (!el || !source) return;

    let hls: Hls | null = null;
    let disposed = false;
    let mediaErrorRecoveries = 0;

    const handleLoaded = () => {
      if (disposed) return;
      if (Number.isFinite(el.duration) && el.duration > 0) {
        onDuration(el.duration);
      }
      onReady();
      const { inTime: startAt, playing: shouldPlay } = boundsRef.current;
      if (startAt > 0 && Math.abs(el.currentTime - startAt) > 0.25) {
        el.currentTime = startAt;
      }
      if (shouldPlay) {
        el.play().catch(() => {});
      }
    };

    const handleDurationChange = () => {
      if (!disposed && Number.isFinite(el.duration) && el.duration > 0) {
        onDuration(el.duration);
      }
    };

    const handleTimeUpdate = () => {
      if (disposed) return;
      const {
        inTime: lo,
        outTime: hi,
        scrubbingTime: scrub,
      } = boundsRef.current;
      if (scrub !== null) return;
      if (hi > lo && el.currentTime >= hi - 0.05) {
        el.currentTime = lo;
        onTimeUpdate(lo);
        if (boundsRef.current.playing && el.paused) {
          el.play().catch(() => {});
        }
        return;
      }
      onTimeUpdate(el.currentTime);
    };

    const handleEnded = () => {
      if (disposed) return;
      el.currentTime = boundsRef.current.inTime;
      if (boundsRef.current.playing) {
        el.play().catch(() => {});
      }
    };

    const handleError = () => {
      if (!disposed && !hls) {
        onError("Unable to load clip preview");
      }
    };

    el.addEventListener("loadedmetadata", handleLoaded);
    el.addEventListener("durationchange", handleDurationChange);
    el.addEventListener("timeupdate", handleTimeUpdate);
    el.addEventListener("ended", handleEnded);
    el.addEventListener("error", handleError);

    const startNative = () => {
      el.src = source.uri;
      el.load();
    };

    if (source.type === "hls") {
      import("hls.js").then(
        ({ default: HlsClass }) => {
          if (disposed) return;
          if (HlsClass.isSupported()) {
            hls = new HlsClass({
              enableWorker: true,
              maxAudioFramesDrift: 20,
              startPosition: Math.max(0, boundsRef.current.inTime),
            });
            hls.on(HlsClass.Events.FRAG_BUFFERED, () => {
              mediaErrorRecoveries = 0;
            });
            hls.on(HlsClass.Events.ERROR, (_ev, data) => {
              if (disposed || !data.fatal || !hls) return;
              if (
                data.type === HlsClass.ErrorTypes.MEDIA_ERROR &&
                mediaErrorRecoveries < 2
              ) {
                mediaErrorRecoveries += 1;
                if (mediaErrorRecoveries === 2) {
                  hls.swapAudioCodec();
                }
                hls.recoverMediaError();
                return;
              }
              onError("Failed to load video stream for preview");
            });
            hls.loadSource(source.uri);
            hls.attachMedia(el);
          } else {
            startNative();
          }
        },
        () => {
          if (disposed) return;
          if (el.canPlayType("application/vnd.apple.mpegurl") !== "") {
            startNative();
          } else {
            onError("Failed to load video stream for preview");
          }
        },
      );
    } else {
      startNative();
    }

    return () => {
      disposed = true;
      el.removeEventListener("loadedmetadata", handleLoaded);
      el.removeEventListener("durationchange", handleDurationChange);
      el.removeEventListener("timeupdate", handleTimeUpdate);
      el.removeEventListener("ended", handleEnded);
      el.removeEventListener("error", handleError);
      if (hls) {
        hls.destroy();
      } else {
        el.removeAttribute("src");
        el.load();
      }
    };
  }, [source?.type, source?.uri]);

  useEffect(() => {
    const el = videoRef.current;
    if (!el) return;
    el.muted = muted;
  }, [muted]);

  useEffect(() => {
    const el = videoRef.current;
    if (!el || !source) return;
    if (scrubbingTime !== null) {
      if (!el.paused) el.pause();
      if (!el.seeking && Math.abs(el.currentTime - scrubbingTime) > 0.05) {
        el.currentTime = scrubbingTime;
      }
      return;
    }
    if (playing) {
      if (
        outTime > inTime &&
        (el.currentTime < inTime - 0.25 || el.currentTime >= outTime)
      ) {
        el.currentTime = inTime;
      }
      el.play().catch(() => {});
    } else if (!el.paused) {
      el.pause();
    }
  }, [playing, scrubbingTime, inTime, outTime, source]);

  useEffect(() => {
    const el = videoRef.current;
    if (!el || !seekTrigger) return;
    if (el.readyState >= 1) {
      el.currentTime = seekTrigger.time;
    }
    onTimeUpdate(seekTrigger.time);
  }, [seekTrigger?.seq]);

  return (
    <View
      testID="clip-preview-stage"
      style={{
        width: "100%",
        height: "100%",
        backgroundColor: colors.black,
      }}
    >
      <video
        ref={videoRef}
        data-testid="clip-preview-video"
        playsInline
        muted={muted}
        style={{
          width: "100%",
          height: "100%",
          objectFit: "contain",
          display: "block",
        }}
      />
    </View>
  );
}
