import { PlayerStatus, usePlayerStore } from "@streamplace/components";
import { scrims } from "@streamplace/components/src/lib/theme/tokens";
import { Pause, Play } from "lucide-react-native";
import { useCallback, useEffect, useRef, useState } from "react";
import Animated, {
  useAnimatedStyle,
  useSharedValue,
  withSequence,
  withTiming,
} from "react-native-reanimated";

export function PlayPauseIndicator() {
  const status = usePlayerStore((x) => x.status);
  const lastPlayback = useRef<"playing" | "paused" | null>(
    status === PlayerStatus.PLAYING
      ? "playing"
      : status === PlayerStatus.PAUSE
        ? "paused"
        : null,
  );
  const [iconPlaying, setIconPlaying] = useState(
    status === PlayerStatus.PLAYING,
  );
  const opacity = useSharedValue(0);
  const scale = useSharedValue(0.5);

  const animate = useCallback(
    (toPlaying: boolean) => {
      opacity.value = 1;
      opacity.value = withSequence(
        withTiming(1, { duration: 100 }),
        withTiming(1, { duration: 400 }),
        withTiming(0, { duration: 300 }),
      );
      if (toPlaying) {
        scale.value = 0.8;
        scale.value = withSequence(
          withTiming(1, { duration: 100 }),
          withTiming(1, { duration: 400 }),
          withTiming(1.3, { duration: 300 }),
        );
      } else {
        scale.value = 1;
        scale.value = withSequence(
          withTiming(0.8, { duration: 100 }),
          withTiming(0.8, { duration: 500 }),
        );
      }
    },
    [opacity, scale],
  );

  useEffect(() => {
    const next =
      status === PlayerStatus.PLAYING
        ? "playing"
        : status === PlayerStatus.PAUSE
          ? "paused"
          : null;
    if (next === null) return;
    if (lastPlayback.current !== null && lastPlayback.current !== next) {
      const toPlaying = next === "playing";
      setIconPlaying(toPlaying);
      animate(toPlaying);
    }
    lastPlayback.current = next;
  }, [status, animate]);

  const animatedStyle = useAnimatedStyle(() => ({
    opacity: opacity.value,
    transform: [{ scale: scale.value }],
  }));

  return (
    <Animated.View
      testID="play-pause-indicator"
      style={[
        {
          position: "absolute",
          top: "50%",
          left: "50%",
          marginLeft: -32,
          marginTop: -32,
          width: 64,
          height: 64,
          borderRadius: 32,
          backgroundColor: scrims.dark,
          justifyContent: "center",
          alignItems: "center",
          pointerEvents: "none",
        },
        animatedStyle,
      ]}
    >
      {iconPlaying ? (
        <Play size={32} color="white" fill="white" />
      ) : (
        <Pause size={32} color="white" fill="white" />
      )}
    </Animated.View>
  );
}
