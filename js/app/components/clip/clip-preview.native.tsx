import { colors } from "@streamplace/components/src/lib/theme/tokens";
import { useVideoPlayer, VideoView } from "expo-video";
import { useEffect, useMemo, useRef } from "react";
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
  const playerSource = useMemo(() => {
    if (!source) return null;
    if (source.type === "hls") {
      return { uri: source.uri, contentType: "hls" as const };
    }
    return source.uri;
  }, [source?.type, source?.uri]);

  const player = useVideoPlayer(playerSource, (p) => {
    p.loop = false;
    p.muted = muted;
    p.audioMixingMode = "mixWithOthers";
  });

  const boundsRef = useRef({ inTime, outTime, scrubbingTime, playing });
  boundsRef.current = { inTime, outTime, scrubbingTime, playing };
  const readyReportedRef = useRef(false);
  const lastDurationRef = useRef(0);
  const lastTimeRef = useRef(-1);

  useEffect(() => {
    readyReportedRef.current = false;
    lastDurationRef.current = 0;
    lastTimeRef.current = -1;
  }, [source?.uri]);

  useEffect(() => {
    player.muted = muted;
  }, [player, muted]);

  useEffect(() => {
    if (!source) return;
    const statusSub = player.addListener("statusChange", (ev) => {
      if (ev.status === "readyToPlay") {
        if (
          player.duration > 0 &&
          Math.abs(player.duration - lastDurationRef.current) > 0.01
        ) {
          lastDurationRef.current = player.duration;
          onDuration(player.duration);
        }
        if (!readyReportedRef.current) {
          readyReportedRef.current = true;
          onReady();
          const startAt = boundsRef.current.inTime;
          if (startAt > 0) {
            player.currentTime = startAt;
          }
          if (boundsRef.current.playing) {
            player.play();
          }
        }
      } else if (ev.status === "error") {
        onError(ev.error?.message || "Unable to load clip preview");
      }
    });

    return () => {
      statusSub.remove();
    };
  }, [player, source?.uri, onDuration, onReady, onError]);

  useEffect(() => {
    if (!source || !playing || scrubbingTime !== null) return;
    const interval = setInterval(() => {
      if (
        player.duration > 0 &&
        Math.abs(player.duration - lastDurationRef.current) > 0.01
      ) {
        lastDurationRef.current = player.duration;
        onDuration(player.duration);
      }
      const {
        inTime: lo,
        outTime: hi,
        scrubbingTime: scrub,
      } = boundsRef.current;
      if (scrub !== null) return;
      const cur = player.currentTime;
      if (hi > lo && cur >= hi - 0.08) {
        player.currentTime = lo;
        lastTimeRef.current = lo;
        onTimeUpdate(lo);
        if (boundsRef.current.playing) {
          player.play();
        }
        return;
      }
      if (Math.abs(cur - lastTimeRef.current) > 0.01) {
        lastTimeRef.current = cur;
        onTimeUpdate(cur);
      }
    }, 250);

    return () => {
      clearInterval(interval);
    };
  }, [player, source?.uri, playing, scrubbingTime, onDuration, onTimeUpdate]);

  useEffect(() => {
    if (!source) return;
    if (scrubbingTime !== null) {
      player.pause();
      player.currentTime = scrubbingTime;
      return;
    }
    if (playing) {
      if (
        outTime > inTime &&
        (player.currentTime < inTime - 0.25 || player.currentTime >= outTime)
      ) {
        player.currentTime = inTime;
      }
      player.play();
    } else {
      player.pause();
    }
  }, [player, playing, scrubbingTime, inTime, outTime, source]);

  useEffect(() => {
    if (!seekTrigger) return;
    player.currentTime = seekTrigger.time;
    onTimeUpdate(seekTrigger.time);
  }, [player, seekTrigger?.seq]);

  return (
    <View
      testID="clip-preview-stage"
      style={{
        width: "100%",
        height: "100%",
        backgroundColor: colors.black,
      }}
    >
      <VideoView
        player={player}
        contentFit="contain"
        nativeControls={false}
        style={{ width: "100%", height: "100%" }}
      />
    </View>
  );
}
