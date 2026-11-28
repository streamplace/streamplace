import { useEffect, useState } from "react";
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
import {
  borderAlphas,
  borderRadius,
  colors,
  scrims,
  shadows,
  spacing,
  surfaces,
  tabularNums,
  textAlphas,
  touchTargets,
} from "../../../lib/theme/tokens";
import { usePlayerStore } from "../../../player-store";
import { Text, useTheme } from "../../ui";

export function formatTime(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds));
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  const sec = s % 60;
  const pad = (n: number) => String(n).padStart(2, "0");
  if (h > 0) return `${h}:${pad(m)}:${pad(sec)}`;
  return `${m}:${pad(sec)}`;
}

const TRACK_HEIGHT = spacing[1];
const THUMB_SIZE = spacing[3];
const PREVIEW_MAX_WIDTH = 160;
const PREVIEW_MAX_HEIGHT = 120;

export type VodStoryboard = {
  interval: number;
  width: number;
  height: number;
  cols: number;
  rows: number;
  count: number;
  sheets: string[];
};

function videoRkey(src: string): string | null {
  const match = /^at:\/\/[^/]+\/place\.stream\.video\/([^/?#]+)$/.exec(src);
  return match ? match[1] : null;
}

export function storyboardFrameAt(sb: VodStoryboard, time: number) {
  const perSheet = sb.cols * sb.rows;
  const index = Math.max(
    0,
    Math.min(sb.count - 1, Math.floor(Math.max(0, time) / sb.interval)),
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

function useVodStoryboard(
  mode: string,
  src: string,
  override?: VodStoryboard | null,
): VodStoryboard | null {
  const [loaded, setLoaded] = useState<VodStoryboard | null>(null);

  useEffect(() => {
    if (override !== undefined || mode !== "vod") {
      setLoaded(null);
      return;
    }
    const rkey = videoRkey(src);
    if (!rkey || Platform.OS !== "web" || typeof fetch !== "function") {
      setLoaded(null);
      return;
    }
    const ac = new AbortController();
    fetch(`/vod-storyboard/${encodeURIComponent(rkey)}/storyboard.json`, {
      signal: ac.signal,
    })
      .then((res) => (res.ok ? (res.json() as Promise<VodStoryboard>) : null))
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
        setLoaded(data);
        // Preload sprite sheets so scrubbing across sheet boundaries has no flash.
        if (
          typeof window !== "undefined" &&
          typeof window.Image === "function"
        ) {
          for (const url of data.sheets) {
            const img = new window.Image();
            img.src = url;
          }
        }
      })
      .catch(() => {
        if (!ac.signal.aborted) setLoaded(null);
      });
    return () => ac.abort();
  }, [mode, src, override]);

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
  const playTime = usePlayerStore((x) => x.playTime);
  const duration = usePlayerStore((x) => x.duration);
  const bufferedEnd = usePlayerStore((x) => x.bufferedEnd);
  const seekTo = usePlayerStore((x) => x.seekTo);
  const { theme } = useTheme();
  const storyboard = useVodStoryboard(mode, src, storyboardProp);

  const [trackWidth, setTrackWidth] = useState(0);
  const [scrubbing, setScrubbing] = useState(false);
  const [scrubTime, setScrubTime] = useState(0);
  const [hoverX, setHoverX] = useState<number | null>(null);
  const [previewWidth, setPreviewWidth] = useState(0);

  const clampX = (x: number) => Math.max(0, Math.min(trackWidth, x));
  const timeAt = (x: number) => {
    if (trackWidth <= 0) return 0;
    return (clampX(x) / trackWidth) * duration;
  };

  const pan = usePanGesture({
    runOnJS: true,
    onBegin: (e) => {
      setScrubbing(true);
      onScrubbingChange?.(true);
      setScrubTime(timeAt(e.x));
    },
    onUpdate: (e) => {
      setScrubTime(timeAt(e.x));
    },
    onDeactivate: (e) => {
      seekTo(timeAt(e.x));
    },
    onFinalize: () => {
      setScrubbing(false);
      onScrubbingChange?.(false);
    },
  });

  const tap = useTapGesture({
    runOnJS: true,
    onDeactivate: (e) => {
      seekTo(timeAt(e.x));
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
  const progressPct = Math.max(0, Math.min(1, current / duration)) * 100;
  const bufferedPct = Math.max(0, Math.min(1, bufferedEnd / duration)) * 100;

  const showPreview = trackWidth > 0 && (scrubbing || hoverX !== null);
  const previewTime = scrubbing
    ? scrubTime
    : hoverX !== null
      ? timeAt(hoverX)
      : 0;
  const previewPct = Math.max(0, Math.min(1, previewTime / duration)) * 100;
  const previewCenterX = (previewPct / 100) * trackWidth;
  const cardSize = storyboard ? previewCardSize(storyboard) : null;
  const effectivePreviewWidth = cardSize
    ? cardSize.width
    : previewWidth || spacing[16];
  const previewLeft = Math.max(
    0,
    Math.min(
      Math.max(0, trackWidth - effectivePreviewWidth),
      previewCenterX - effectivePreviewWidth / 2,
    ),
  );
  const frame =
    showPreview && storyboard
      ? storyboardFrameAt(storyboard, previewTime)
      : null;

  return (
    <View
      style={{
        paddingHorizontal: spacing[4],
        marginBottom: -spacing[2],
      }}
    >
      <View style={{ position: "relative" }}>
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
                seekTo(Math.max(0, Math.min(duration, time)));
                onScrubbingChange?.(false);
              },
            })}
            accessibilityActions={[
              { name: "increment" },
              { name: "decrement" },
            ]}
            onAccessibilityAction={({ nativeEvent: { actionName } }) => {
              if (actionName !== "increment" && actionName !== "decrement")
                return;
              seekTo(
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
              setTrackWidth(e.nativeEvent.layout.width)
            }
            style={{
              height: touchTargets.minimum,
              justifyContent: "center",
              ...(Platform.OS === "web" ? ({ cursor: "pointer" } as any) : {}),
            }}
          >
            <View
              style={{
                height: TRACK_HEIGHT,
                borderRadius: borderRadius.full,
                backgroundColor: textAlphas.dark[4],
              }}
            >
              <View
                style={{
                  position: "absolute",
                  top: 0,
                  bottom: 0,
                  left: 0,
                  width: `${bufferedPct}%`,
                  borderRadius: borderRadius.full,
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
                    borderRadius: borderRadius.full,
                    backgroundColor: textAlphas.dark[2],
                  }}
                />
              )}
              <View
                style={{
                  position: "absolute",
                  top: 0,
                  bottom: 0,
                  left: 0,
                  width: `${progressPct}%`,
                  borderRadius: borderRadius.full,
                  backgroundColor: theme.colors.primary,
                }}
              />
              <View
                style={{
                  position: "absolute",
                  top: -(THUMB_SIZE - TRACK_HEIGHT) / 2,
                  left: `${progressPct}%`,
                  marginLeft: -THUMB_SIZE / 2,
                  width: THUMB_SIZE,
                  height: THUMB_SIZE,
                  borderRadius: borderRadius.full,
                  backgroundColor: colors.white,
                }}
              />
            </View>
          </View>
        </GestureDetector>
      </View>
    </View>
  );
}
