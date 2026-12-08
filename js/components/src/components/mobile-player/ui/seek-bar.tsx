import { useEffect, useLayoutEffect, useRef, useState } from "react";
import {
  Image,
  KeyDownEvent,
  LayoutChangeEvent,
  Platform,
  View,
} from "react-native";
import {
  GestureDetector,
  useCompetingGestures,
  useHoverGesture,
  usePanGesture,
  useSimultaneousGestures,
  useTapGesture,
} from "react-native-gesture-handler";
import Animated, {
  Easing,
  useAnimatedStyle,
  useDerivedValue,
  useSharedValue,
  withTiming,
} from "react-native-reanimated";
import {
  borderAlphas,
  borderRadius,
  colors,
  motion,
  scrims,
  shadows,
  spacing,
  surfaces,
  tabularNums,
  textAlphas,
  touchTargets,
} from "../../../lib/theme/tokens";
import { usePlayerStore } from "../../../player-store";
import { PlayerStatus } from "../../../player-store/player-state";
import { useStreamplaceStore } from "../../../streamplace-store";
import { Text, useTheme } from "../../ui";
import { formatTime } from "./format-time";

const TRACK_HEIGHT = spacing[1];
const TRACK_HEIGHT_ACTIVE = spacing[4];
const THUMB_SIZE = spacing[3];
const THUMB_SIZE_ACTIVE = spacing[6];
const EDGE_SNAP = spacing[2];
const PREVIEW_MAX_WIDTH = 160;
const PREVIEW_MAX_HEIGHT = 120;
const MAX_PROGRESS_TWEEN_MS = 250;

// place.stream.playback.getVideoStoryboard's output.
export type VodStoryboard = {
  interval: number;
  offsetMs?: number;
  width: number;
  height: number;
  cols: number;
  rows: number;
  count: number;
  sheets: string[];
};

export function storyboardFrameAt(sb: VodStoryboard, time: number) {
  const perSheet = sb.cols * sb.rows;
  const at = Math.max(0, time) + (sb.offsetMs ?? 0) / 1000;
  const index = Math.max(
    0,
    Math.min(sb.count - 1, Math.floor(at / sb.interval)),
  );
  const sheetIndex = Math.min(
    sb.sheets.length - 1,
    Math.floor(index / perSheet),
  );
  const localIndex = index - sheetIndex * perSheet;
  return {
    sheetUrl: sb.sheets[sheetIndex],
    col: localIndex % sb.cols,
    row: Math.floor(localIndex / sb.cols),
  };
}

function previewCardSize(sb: VodStoryboard) {
  const scale = Math.min(
    PREVIEW_MAX_WIDTH / sb.width,
    PREVIEW_MAX_HEIGHT / sb.height,
  );
  return {
    width: Math.round(sb.width * scale),
    height: Math.round(sb.height * scale),
  };
}

// A video without a storyboard yet gets one generated; ask again meanwhile.
const STORYBOARD_RETRY_MS = 5000;
const STORYBOARD_TRIES = 12;

function useVodStoryboard(
  mode: string,
  src: string,
  override?: VodStoryboard | null,
): VodStoryboard | null {
  const node = useStreamplaceStore((x) => x.url);
  const [loaded, setLoaded] = useState<VodStoryboard | null>(null);

  useEffect(() => {
    if (override !== undefined || mode !== "vod" || !src.startsWith("at://")) {
      setLoaded(null);
      return;
    }
    const ac = new AbortController();
    let retry: ReturnType<typeof setTimeout> | undefined;
    let tries = 0;
    const load = () =>
      fetch(
        `${node}/xrpc/place.stream.playback.getVideoStoryboard?uri=${encodeURIComponent(src)}`,
        { signal: ac.signal },
      )
        .then((res) => {
          if (res.status === 404 && ++tries < STORYBOARD_TRIES) {
            retry = setTimeout(load, STORYBOARD_RETRY_MS);
            return null;
          }
          return res.ok ? (res.json() as Promise<VodStoryboard>) : null;
        })
        .then((data) => {
          if (ac.signal.aborted) return;
          if (
            !data ||
            !Array.isArray(data.sheets) ||
            data.sheets.length === 0 ||
            data.interval <= 0 ||
            data.cols <= 0 ||
            data.rows <= 0 ||
            data.count <= 0
          ) {
            setLoaded(null);
            return;
          }
          const sheets = data.sheets.map((url) =>
            url.startsWith("/") ? node + url : url,
          );
          setLoaded({ ...data, sheets });
          // Preload sprite sheets so scrubbing across sheet boundaries has no flash.
          for (const url of sheets) {
            Image.prefetch(url).catch(() => {});
          }
        })
        .catch(() => {
          if (!ac.signal.aborted) setLoaded(null);
        });
    load();
    return () => {
      ac.abort();
      clearTimeout(retry);
    };
  }, [mode, src, node, override]);

  return override !== undefined ? override : loaded;
}

// Preview a drag locally, then commit its final position to the native player.
export function SeekBar({
  onScrubbingChange,
  storyboard: storyboardProp,
}: {
  onScrubbingChange?: (active: boolean) => void;
  storyboard?: VodStoryboard | null;
}) {
  const mode = usePlayerStore((x) => x.mode);
  const src = usePlayerStore((x) => x.src);
  const playTime = usePlayerStore((x) => (x.mode === "vod" ? x.playTime : 0));
  const duration = usePlayerStore((x) => x.duration);
  const bufferedEnd = usePlayerStore((x) => x.bufferedEnd);
  const seekTo = usePlayerStore((x) => x.seekTo);
  const playing = usePlayerStore((x) => x.status === PlayerStatus.PLAYING);
  const { theme } = useTheme();
  const storyboard = useVodStoryboard(mode, src, storyboardProp);

  const [containerWidth, setContainerWidth] = useState(0);
  const [scrubbing, setScrubbing] = useState(false);
  const [scrubTime, setScrubTime] = useState(0);
  const [hoverX, setHoverX] = useState<number | null>(null);
  const [previewWidth, setPreviewWidth] = useState(0);

  const isActive = scrubbing || hoverX !== null;
  const trackHeight = isActive ? TRACK_HEIGHT_ACTIVE : TRACK_HEIGHT;
  const thumbSize = isActive ? THUMB_SIZE_ACTIVE : THUMB_SIZE;
  const visualTime = useSharedValue(playTime);
  const canAnimate = mode === "vod" && playing && !scrubbing && duration > 0;
  const previous = useRef({ time: playTime, canAnimate, src });
  useLayoutEffect(() => {
    const last = previous.current;
    const stepMs = (playTime - last.time) * 1000;
    // Interpolate confirmed samples, not an estimated clock that can run ahead.
    visualTime.value =
      canAnimate &&
      last.canAnimate &&
      last.src === src &&
      playTime < duration &&
      stepMs > 0 &&
      stepMs <= MAX_PROGRESS_TWEEN_MS * 2
        ? withTiming(playTime, {
            duration: Math.min(stepMs, MAX_PROGRESS_TWEEN_MS),
            easing: Easing.linear,
          })
        : playTime;
    last.time = playTime;
    last.canAnimate = canAnimate;
    last.src = src;
  }, [canAnimate, duration, playTime, src, visualTime]);
  const progress = useDerivedValue(() => {
    const time = scrubbing ? scrubTime : visualTime.value;
    return duration > 0 ? Math.max(0, Math.min(1, time / duration)) : 0;
  });
  const progressStyle = useAnimatedStyle(() => ({
    width: `${progress.value * 100}%`,
  }));
  const thumbStyle = useAnimatedStyle(() => ({
    left: Math.max(
      0,
      Math.min(
        containerWidth - thumbSize,
        progress.value * containerWidth - thumbSize / 2,
      ),
    ),
  }));
  const seek = (time: number) => {
    visualTime.value = time;
    seekTo(time);
  };

  // Full-bleed bar with a small magnetic snap margin at both ends so hitting
  // 0:00 or the end doesn't require pixel-exact aim at x=0 or x=width.
  const activeSpan = Math.max(0, containerWidth - EDGE_SNAP * 2);
  const timeAt = (x: number) => {
    if (activeSpan <= 0) return 0;
    const clamped = Math.max(0, Math.min(activeSpan, x - EDGE_SNAP));
    return (clamped / activeSpan) * duration;
  };

  const pan = usePanGesture({
    runOnJS: true,
    minDistance: Platform.OS === "web" ? 0 : undefined,
    onBegin: (e) => {
      setScrubbing(true);
      onScrubbingChange?.(true);
      setScrubTime(timeAt(e.x));
    },
    onUpdate: (e) => {
      setScrubTime(timeAt(e.x));
    },
    onDeactivate: (e) => {
      if (!e.canceled) seek(timeAt(e.x));
    },
    onFinalize: () => {
      setScrubbing(false);
      onScrubbingChange?.(false);
    },
  });

  const tap = useTapGesture({
    runOnJS: true,
    onDeactivate: (e) => {
      if (!e.canceled) seek(timeAt(e.x));
      onScrubbingChange?.(false);
    },
  });

  const hover = useHoverGesture({
    runOnJS: true,
    onBegin: (e) => {
      setHoverX(e.x);
    },
    onUpdate: (e) => {
      setHoverX(e.x);
    },
    onFinalize: () => {
      setHoverX(null);
    },
  });

  const gesture = useSimultaneousGestures(
    hover,
    useCompetingGestures(pan, tap),
  );

  if (mode !== "vod" || duration <= 0) {
    return null;
  }

  const current = scrubbing ? scrubTime : playTime;
  const bufferedPct = Math.max(0, Math.min(1, bufferedEnd / duration)) * 100;

  const showPreview = activeSpan > 0 && isActive;
  const previewTime = scrubbing
    ? scrubTime
    : hoverX !== null
      ? timeAt(hoverX)
      : 0;
  const previewPct = Math.max(0, Math.min(1, previewTime / duration)) * 100;
  const previewCenterX = (previewPct / 100) * containerWidth;
  const cardSize = storyboard ? previewCardSize(storyboard) : null;
  const effectivePreviewWidth = cardSize
    ? cardSize.width
    : previewWidth || spacing[16];
  const previewLeft = Math.max(
    EDGE_SNAP,
    Math.min(
      Math.max(EDGE_SNAP, containerWidth - EDGE_SNAP - effectivePreviewWidth),
      previewCenterX - effectivePreviewWidth / 2,
    ),
  );
  const webTransition =
    Platform.OS === "web"
      ? ({
          transitionProperty: "height, width, top",
          transitionDuration: `${motion.fast}ms`,
          transitionTimingFunction: motion.easingCss,
        } as any)
      : undefined;
  const frame =
    showPreview && storyboard
      ? storyboardFrameAt(storyboard, previewTime)
      : null;

  return (
    <View
      style={{
        position: "relative",
        marginBottom: -spacing[2],
      }}
    >
      {showPreview && (
        <View
          testID="seek-bar-preview"
          pointerEvents="none"
          onLayout={(e: LayoutChangeEvent) =>
            setPreviewWidth(e.nativeEvent.layout.width)
          }
          style={{
            position: "absolute",
            bottom: touchTargets.minimum - spacing[2],
            left: previewLeft,
            alignItems: "center",
            gap: spacing[1],
            zIndex: 10,
          }}
        >
          {frame && cardSize && storyboard && (
            <View
              testID="seek-bar-preview-thumb"
              style={[
                {
                  width: cardSize.width,
                  height: cardSize.height,
                  borderRadius: borderRadius.md,
                  borderWidth: 1,
                  borderColor: borderAlphas.dark.strong,
                  backgroundColor: surfaces.dark[1],
                  overflow: "hidden",
                },
                shadows.lg,
              ]}
            >
              <Image
                source={{ uri: frame.sheetUrl }}
                resizeMode="stretch"
                style={{
                  position: "absolute",
                  top: 0,
                  left: 0,
                  width: storyboard.cols * cardSize.width,
                  height: storyboard.rows * cardSize.height,
                  transform: [
                    { translateX: -frame.col * cardSize.width },
                    { translateY: -frame.row * cardSize.height },
                  ],
                }}
              />
            </View>
          )}
          <View
            style={{
              backgroundColor: scrims.dark,
              borderRadius: borderRadius.sm,
              borderWidth: 1,
              borderColor: borderAlphas.dark.default,
              paddingHorizontal: spacing[2],
              paddingVertical: spacing[1],
            }}
          >
            <Text
              size="xs"
              weight="medium"
              style={[tabularNums, { color: colors.white }]}
            >
              {formatTime(previewTime)}
            </Text>
          </View>
        </View>
      )}
      <GestureDetector gesture={gesture}>
        <View
          accessible
          accessibilityRole="adjustable"
          accessibilityLabel="Playback position"
          accessibilityValue={{ min: 0, max: duration, now: current }}
          {...(Platform.OS === "web" && {
            tabIndex: 0,
            "aria-valuemin": 0,
            "aria-valuemax": duration,
            "aria-valuenow": current,
            onKeyDown: (event: KeyDownEvent) => {
              let time: number;
              switch (event.nativeEvent.key) {
                case "ArrowLeft":
                case "ArrowDown":
                  time = playTime - 10;
                  break;
                case "ArrowRight":
                case "ArrowUp":
                  time = playTime + 10;
                  break;
                case "Home":
                  time = 0;
                  break;
                case "End":
                  time = duration;
                  break;
                default:
                  return;
              }
              event.preventDefault();
              seek(Math.max(0, Math.min(duration, time)));
              onScrubbingChange?.(false);
            },
          })}
          accessibilityActions={[{ name: "increment" }, { name: "decrement" }]}
          onAccessibilityAction={({ nativeEvent: { actionName } }) => {
            if (actionName !== "increment" && actionName !== "decrement")
              return;
            seek(
              Math.max(
                0,
                Math.min(
                  duration,
                  playTime + (actionName === "increment" ? 10 : -10),
                ),
              ),
            );
            onScrubbingChange?.(false);
          }}
          onLayout={(e: LayoutChangeEvent) =>
            setContainerWidth(e.nativeEvent.layout.width)
          }
          style={{
            height: touchTargets.minimum,
            justifyContent: "center",
            ...(Platform.OS === "web" ? ({ cursor: "pointer" } as any) : {}),
          }}
        >
          <View
            testID="seek-bar-track"
            pointerEvents="none"
            style={[
              {
                height: trackHeight,
                backgroundColor: textAlphas.dark[4],
              },
              webTransition,
            ]}
          >
            <View
              style={{
                position: "absolute",
                top: 0,
                bottom: 0,
                left: 0,
                width: `${bufferedPct}%`,
                backgroundColor: textAlphas.dark[3],
              }}
            />
            {hoverX !== null && !scrubbing && (
              <View
                style={{
                  position: "absolute",
                  top: 0,
                  bottom: 0,
                  left: 0,
                  width: `${previewPct}%`,
                  backgroundColor: textAlphas.dark[2],
                }}
              />
            )}
            <Animated.View
              testID="seek-bar-progress"
              style={[
                {
                  position: "absolute",
                  top: 0,
                  bottom: 0,
                  left: 0,
                  backgroundColor: theme.colors.primary,
                },
                progressStyle,
              ]}
            />
            <Animated.View
              testID="seek-bar-thumb"
              style={[
                {
                  position: "absolute",
                  top: -(thumbSize - trackHeight) / 2,
                  width: thumbSize,
                  height: thumbSize,
                  borderRadius: borderRadius.full,
                  backgroundColor: colors.white,
                },
                webTransition,
                thumbStyle,
              ]}
            />
          </View>
        </View>
      </GestureDetector>
    </View>
  );
}
