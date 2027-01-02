import { Text, useTheme } from "@streamplace/components";
import {
  storyboardFrameAt,
  type VodStoryboard,
} from "@streamplace/components/src/components/mobile-player/ui/seek-bar";
import {
  borderRadius,
  colors,
  spacing,
  tabularNums,
  touchTargets,
} from "@streamplace/components/src/lib/theme/tokens";
import { Maximize2, Minus, Plus, ZoomIn } from "lucide-react-native";
import { useEffect, useRef, useState } from "react";
import {
  Image,
  KeyDownEvent,
  LayoutChangeEvent,
  Platform,
  Pressable,
  View,
} from "react-native";
import {
  GestureDetector,
  useCompetingGestures,
  usePanGesture,
  useTapGesture,
} from "react-native-gesture-handler";
import {
  applyDurationPreset,
  clampInPoint,
  clampOutPoint,
  formatClipSpan,
  formatClipTimestamp,
  moveRange,
} from "./clip-math";

const HANDLE_WIDTH = spacing[4]; // 16px visual bracket rail
const TRACK_HEIGHT = spacing[12]; // 48px (> 44px touch target minimum)
const RAIL_THICKNESS = 2;
const ZOOM_THRESHOLD_SEC = 120;

function computeViewport(
  duration: number,
  inTime: number,
  outTime: number,
  zoomed: boolean,
): { start: number; end: number } {
  if (!zoomed || duration <= ZOOM_THRESHOLD_SEC) {
    return { start: 0, end: Math.max(0.1, duration) };
  }
  const span = Math.min(
    duration,
    Math.max(ZOOM_THRESHOLD_SEC, (outTime - inTime) * 2.5),
  );
  const mid = (inTime + outTime) / 2;
  const start = Math.max(0, Math.min(duration - span, mid - span / 2));
  return { start, end: Math.min(duration, start + span) };
}

export interface ClipTrimmerProps {
  duration: number;
  inTime: number;
  outTime: number;
  playheadTime: number;
  mode: "live" | "vod";
  storyboard?: VodStoryboard | null;
  onChangeIn: (nextIn: number) => void;
  onChangeOut: (nextOut: number) => void;
  onChangeRange: (nextIn: number, nextOut: number) => void;
  onScrubPreview: (time: number | null, releaseSeek?: number) => void;
  onSeekPlayhead: (time: number) => void;
}

export function ClipTrimmer({
  duration,
  inTime,
  outTime,
  playheadTime,
  mode,
  storyboard,
  onChangeIn,
  onChangeOut,
  onChangeRange,
  onScrubPreview,
  onSeekPlayhead,
}: ClipTrimmerProps) {
  const { theme } = useTheme();
  const [trackWidth, setTrackWidth] = useState(0);
  const [focusedHandle, setFocusedHandle] = useState<"in" | "out" | null>(null);
  const [draggingHandle, setDraggingHandle] = useState<
    "in" | "out" | "range" | null
  >(null);
  const canZoom = duration > ZOOM_THRESHOLD_SEC;
  const [zoomed, setZoomed] = useState(() => duration > ZOOM_THRESHOLD_SEC);
  const [lockedView, setLockedView] = useState<{
    start: number;
    end: number;
  } | null>(null);

  useEffect(() => {
    setZoomed(duration > ZOOM_THRESHOLD_SEC);
  }, [duration > ZOOM_THRESHOLD_SEC]);

  const dragStartInRef = useRef(inTime);
  const dragStartOutRef = useRef(outTime);
  const dragSpanSecRef = useRef(duration);
  const latestInRef = useRef(inTime);
  const latestOutRef = useRef(outTime);
  latestInRef.current = inTime;
  latestOutRef.current = outTime;

  const activeView =
    lockedView ?? computeViewport(duration, inTime, outTime, zoomed);
  const viewStart = activeView.start;
  const viewEnd = activeView.end;
  const viewSpan = Math.max(0.1, viewEnd - viewStart);

  const usableWidth = Math.max(1, trackWidth - HANDLE_WIDTH * 2);

  const inX = Math.max(
    0,
    Math.min(usableWidth, ((inTime - viewStart) / viewSpan) * usableWidth),
  );
  const outX = Math.max(
    inX,
    Math.min(usableWidth, ((outTime - viewStart) / viewSpan) * usableWidth),
  );
  const playheadClamped = Math.max(inTime, Math.min(outTime, playheadTime));
  const playheadX =
    HANDLE_WIDTH +
    Math.max(
      0,
      Math.min(
        usableWidth,
        ((playheadClamped - viewStart) / viewSpan) * usableWidth,
      ),
    );

  const inPan = usePanGesture({
    runOnJS: true,
    minDistance: Platform.OS === "web" ? 0 : 2,
    activeOffsetX: Platform.OS === "web" ? undefined : [-4, 4],
    onBegin: () => {
      dragStartInRef.current = latestInRef.current;
      dragSpanSecRef.current = viewSpan;
      setLockedView({ start: viewStart, end: viewEnd });
      setDraggingHandle("in");
      onScrubPreview(latestInRef.current);
    },
    onUpdate: (e) => {
      if (usableWidth <= 1 || duration <= 0) return;
      const deltaSec = (e.translationX / usableWidth) * dragSpanSecRef.current;
      const next = clampInPoint(
        dragStartInRef.current + deltaSec,
        latestOutRef.current,
        duration,
      );
      onChangeIn(next);
      onScrubPreview(next);
    },
    onFinalize: () => {
      setDraggingHandle(null);
      setLockedView(null);
      onScrubPreview(null, latestInRef.current);
    },
  });

  const outPan = usePanGesture({
    runOnJS: true,
    minDistance: Platform.OS === "web" ? 0 : 2,
    activeOffsetX: Platform.OS === "web" ? undefined : [-4, 4],
    onBegin: () => {
      dragStartOutRef.current = latestOutRef.current;
      dragSpanSecRef.current = viewSpan;
      setLockedView({ start: viewStart, end: viewEnd });
      setDraggingHandle("out");
      onScrubPreview(latestOutRef.current);
    },
    onUpdate: (e) => {
      if (usableWidth <= 1 || duration <= 0) return;
      const deltaSec = (e.translationX / usableWidth) * dragSpanSecRef.current;
      const next = clampOutPoint(
        dragStartOutRef.current + deltaSec,
        latestInRef.current,
        duration,
      );
      onChangeOut(next);
      onScrubPreview(next);
    },
    onFinalize: () => {
      setDraggingHandle(null);
      setLockedView(null);
      const previewEndStart = Math.max(
        latestInRef.current,
        latestOutRef.current - 2.5,
      );
      onScrubPreview(null, previewEndStart);
    },
  });

  const seekToX = (x: number) => {
    if (usableWidth <= 1 || duration <= 0) return;
    const relX = Math.max(0, Math.min(usableWidth, x));
    const tappedTime = viewStart + (relX / usableWidth) * viewSpan;
    onSeekPlayhead(Math.max(inTime, Math.min(outTime, tappedTime)));
  };
  const trackTap = useTapGesture({
    runOnJS: true,
    onDeactivate: (e) => {
      if (!e.canceled) seekToX(e.x - HANDLE_WIDTH);
    },
  });

  // Between the handles: a tap seeks, a drag moves the whole selection.
  const rangeTap = useTapGesture({
    runOnJS: true,
    onDeactivate: (e) => {
      if (!e.canceled) seekToX(inX + e.x);
    },
  });
  const rangePan = usePanGesture({
    runOnJS: true,
    activeOffsetX: [-4, 4],
    onActivate: () => {
      dragStartInRef.current = inTime;
      dragStartOutRef.current = outTime;
      setLockedView({ start: viewStart, end: viewEnd });
      setDraggingHandle("range");
      onScrubPreview(inTime);
    },
    onUpdate: (e) => {
      if (usableWidth <= 1 || duration <= 0) return;
      const next = moveRange(
        dragStartInRef.current + (e.translationX / usableWidth) * viewSpan,
        dragStartOutRef.current - dragStartInRef.current,
        viewStart,
        viewEnd,
      );
      onChangeRange(next.inTime, next.outTime);
      onScrubPreview(next.inTime);
    },
    onDeactivate: () => {
      setDraggingHandle(null);
      setLockedView(null);
      onScrubPreview(null, latestInRef.current);
    },
  });
  const rangeGesture = useCompetingGestures(rangePan, rangeTap);

  const onTrackLayout = (e: LayoutChangeEvent) => {
    setTrackWidth(e.nativeEvent.layout.width);
  };

  const handleInKeyDown = (e: KeyDownEvent) => {
    const key = e.nativeEvent.key;
    const step = (e.nativeEvent as any).shiftKey ? 5 : 0.5;
    let next: number | null = null;
    if (key === "ArrowLeft")
      next = clampInPoint(inTime - step, outTime, duration);
    else if (key === "ArrowRight")
      next = clampInPoint(inTime + step, outTime, duration);
    else if (key === "Home") next = clampInPoint(0, outTime, duration);
    else if (key === "End") next = clampInPoint(outTime, outTime, duration);
    if (next !== null) {
      e.preventDefault();
      onChangeIn(next);
      onSeekPlayhead(next);
    }
  };

  const handleOutKeyDown = (e: KeyDownEvent) => {
    const key = e.nativeEvent.key;
    const step = (e.nativeEvent as any).shiftKey ? 5 : 0.5;
    let next: number | null = null;
    if (key === "ArrowLeft")
      next = clampOutPoint(outTime - step, inTime, duration);
    else if (key === "ArrowRight")
      next = clampOutPoint(outTime + step, inTime, duration);
    else if (key === "Home") next = clampOutPoint(inTime, inTime, duration);
    else if (key === "End") next = clampOutPoint(duration, inTime, duration);
    if (next !== null) {
      e.preventDefault();
      onChangeOut(next);
      onSeekPlayhead(Math.max(inTime, next - 2));
    }
  };

  const clipSpan = Math.max(0, outTime - inTime);
  const tileCount =
    trackWidth > 0 ? Math.max(6, Math.min(12, Math.floor(trackWidth / 52))) : 8;
  const tileWidth = trackWidth > 0 ? trackWidth / tileCount : 0;

  const presets = [15, 30, 60].filter((s) => s < duration - 0.5);

  return (
    <View style={{ gap: spacing[2] }}>
      {/* Top readout & micro-nudge row */}
      <View
        style={{
          flexDirection: "row",
          alignItems: "center",
          justifyContent: "space-between",
          gap: spacing[2],
        }}
      >
        {/* In-point readout + nudges */}
        <View
          style={{
            flexDirection: "row",
            alignItems: "center",
            gap: spacing[1],
          }}
        >
          <View style={{ gap: 2 }}>
            <Text
              size="xs"
              weight="semibold"
              style={{ color: theme.colors.text3 }}
            >
              IN
            </Text>
            <Text
              testID="clip-in-time"
              size="sm"
              weight="semibold"
              style={[tabularNums, { color: theme.colors.text1 }]}
            >
              {formatClipTimestamp(inTime)}
            </Text>
          </View>
          <NudgeButton
            testID="clip-in-minus"
            label="Move clip start back 1 second"
            icon="minus"
            onPress={() => {
              const next = clampInPoint(inTime - 1, outTime, duration);
              onChangeIn(next);
              onSeekPlayhead(next);
            }}
          />
          <NudgeButton
            testID="clip-in-plus"
            label="Move clip start forward 1 second"
            icon="plus"
            onPress={() => {
              const next = clampInPoint(inTime + 1, outTime, duration);
              onChangeIn(next);
              onSeekPlayhead(next);
            }}
          />
        </View>

        {/* Selected span pill */}
        <View
          testID="clip-duration-badge"
          style={{
            paddingHorizontal: spacing[3],
            paddingVertical: spacing[1],
            borderRadius: borderRadius.full,
            backgroundColor: theme.colors.surface3,
            borderWidth: 1,
            borderColor: theme.colors.border,
          }}
        >
          <Text
            size="xs"
            weight="semibold"
            style={[tabularNums, { color: theme.colors.text1 }]}
          >
            {formatClipSpan(clipSpan)}
          </Text>
        </View>

        {/* Out-point readout + nudges */}
        <View
          style={{
            flexDirection: "row",
            alignItems: "center",
            gap: spacing[1],
          }}
        >
          <NudgeButton
            testID="clip-out-minus"
            label="Move clip end back 1 second"
            icon="minus"
            onPress={() => {
              const next = clampOutPoint(outTime - 1, inTime, duration);
              onChangeOut(next);
              onSeekPlayhead(Math.max(inTime, next - 2));
            }}
          />
          <NudgeButton
            testID="clip-out-plus"
            label="Move clip end forward 1 second"
            icon="plus"
            onPress={() => {
              const next = clampOutPoint(outTime + 1, inTime, duration);
              onChangeOut(next);
              onSeekPlayhead(Math.max(inTime, next - 2));
            }}
          />
          <View style={{ alignItems: "flex-end", gap: 2 }}>
            <Text
              size="xs"
              weight="semibold"
              style={{ color: theme.colors.text3 }}
            >
              OUT
            </Text>
            <Text
              testID="clip-out-time"
              size="sm"
              weight="semibold"
              style={[tabularNums, { color: theme.colors.text1 }]}
            >
              {formatClipTimestamp(outTime)}
            </Text>
          </View>
        </View>
      </View>

      {/* Interactive Filmstrip & Trim Bracket */}
      <View
        testID="clip-trimmer-track"
        onLayout={onTrackLayout}
        style={[
          {
            height: TRACK_HEIGHT + spacing[2],
            justifyContent: "center",
            position: "relative",
            // Keep handles clear of Android's 24dp left/right system edge-back inset.
            marginHorizontal: Platform.OS === "web" ? 0 : spacing[3],
          },
          Platform.OS === "web" ? ({ userSelect: "none" } as object) : null,
        ]}
      >
        {/* Base filmstrip / ruler container */}
        <GestureDetector gesture={trackTap}>
          <View
            style={{
              height: TRACK_HEIGHT,
              borderRadius: borderRadius.md,
              backgroundColor: theme.colors.surface1,
              borderWidth: 1,
              borderColor: theme.colors.borderSubtle,
              overflow: "hidden",
              flexDirection: "row",
            }}
          >
            {storyboard && tileWidth > 0
              ? Array.from({ length: tileCount }).map((_, idx) => {
                  const sampleSec =
                    viewStart + ((idx + 0.5) / tileCount) * viewSpan;
                  const frame = storyboardFrameAt(storyboard, sampleSec);
                  const scale = Math.max(
                    tileWidth / storyboard.width,
                    TRACK_HEIGHT / storyboard.height,
                  );
                  const scaledW = storyboard.width * scale;
                  const scaledH = storyboard.height * scale;
                  return (
                    <View
                      key={idx}
                      pointerEvents="none"
                      style={{
                        width: tileWidth,
                        height: TRACK_HEIGHT,
                        overflow: "hidden",
                      }}
                    >
                      <Image
                        source={{ uri: frame.sheetUrl }}
                        style={{
                          width: storyboard.cols * scaledW,
                          height: storyboard.rows * scaledH,
                          transform: [
                            { translateX: -frame.col * scaledW },
                            { translateY: -frame.row * scaledH },
                          ],
                        }}
                      />
                    </View>
                  );
                })
              : Array.from({ length: 24 }).map((_, idx) => (
                  <View
                    key={idx}
                    pointerEvents="none"
                    style={{
                      flex: 1,
                      alignItems: "center",
                      justifyContent: "center",
                    }}
                  >
                    <View
                      style={{
                        width: 1,
                        height: idx % 4 === 0 ? spacing[6] : spacing[3],
                        backgroundColor:
                          idx % 4 === 0
                            ? theme.colors.borderStrong
                            : theme.colors.borderSubtle,
                      }}
                    />
                  </View>
                ))}
          </View>
        </GestureDetector>

        {trackWidth > 0 && (
          <>
            {/* Left dimmed mask before IN */}
            {inX > 0 && (
              <View
                pointerEvents="none"
                style={{
                  position: "absolute",
                  left: 0,
                  width: inX,
                  height: TRACK_HEIGHT,
                  borderTopLeftRadius: borderRadius.md,
                  borderBottomLeftRadius: borderRadius.md,
                  backgroundColor: theme.colors.overlay,
                }}
              />
            )}

            {/* Right dimmed mask after OUT */}
            {usableWidth - outX > 0 && (
              <View
                pointerEvents="none"
                style={{
                  position: "absolute",
                  left: HANDLE_WIDTH * 2 + outX,
                  right: 0,
                  height: TRACK_HEIGHT,
                  borderTopRightRadius: borderRadius.md,
                  borderBottomRightRadius: borderRadius.md,
                  backgroundColor: theme.colors.overlay,
                }}
              />
            )}

            {/* Top & bottom active selection rails connecting IN and OUT handles */}
            <GestureDetector gesture={rangeGesture}>
              <View
                testID="clip-range"
                style={[
                  {
                    position: "absolute",
                    left: inX + HANDLE_WIDTH,
                    width: Math.max(0, outX - inX),
                    height: TRACK_HEIGHT,
                    borderTopWidth: RAIL_THICKNESS,
                    borderBottomWidth: RAIL_THICKNESS,
                    borderColor: theme.colors.primary,
                  },
                  Platform.OS === "web"
                    ? ({
                        cursor:
                          draggingHandle === "range" ? "grabbing" : "grab",
                      } as object)
                    : null,
                ]}
              />
            </GestureDetector>

            {/* Playhead needle */}
            <View
              pointerEvents="none"
              testID="clip-playhead"
              style={{
                position: "absolute",
                left: playheadX - 1,
                width: 2,
                height: TRACK_HEIGHT + spacing[1],
                borderRadius: borderRadius.full,
                backgroundColor: colors.white,
              }}
            />

            {/* Left IN Handle */}
            <GestureDetector gesture={inPan}>
              <View
                testID="clip-handle-in"
                accessible
                focusable
                tabIndex={0}
                accessibilityRole="adjustable"
                accessibilityLabel="Clip start"
                accessibilityValue={{
                  min: 0,
                  max: Math.round(duration),
                  now: Math.round(inTime),
                  text: formatClipTimestamp(inTime),
                }}
                onFocus={() => setFocusedHandle("in")}
                onBlur={() =>
                  setFocusedHandle((cur) => (cur === "in" ? null : cur))
                }
                {...(Platform.OS === "web"
                  ? { onKeyDown: handleInKeyDown }
                  : null)}
                hitSlop={{
                  top: spacing[2],
                  bottom: spacing[2],
                  left: spacing[4],
                  right: spacing[2],
                }}
                style={[
                  {
                    position: "absolute",
                    left: inX,
                    width: HANDLE_WIDTH,
                    height: TRACK_HEIGHT,
                    borderTopLeftRadius: borderRadius.md,
                    borderBottomLeftRadius: borderRadius.md,
                    backgroundColor: theme.colors.primary,
                    alignItems: "center",
                    justifyContent: "center",
                    flexDirection: "row",
                    gap: 2,
                  },
                  Platform.OS === "web"
                    ? ({
                        cursor:
                          draggingHandle === "in" ? "grabbing" : "ew-resize",
                        outlineStyle: focusedHandle === "in" ? "solid" : "none",
                        outlineWidth: 2,
                        outlineOffset: 2,
                        outlineColor: theme.colors.focus,
                      } as object)
                    : null,
                ]}
              >
                <GripBars color={theme.colors.primaryForeground} />
              </View>
            </GestureDetector>

            {/* Right OUT Handle */}
            <GestureDetector gesture={outPan}>
              <View
                testID="clip-handle-out"
                accessible
                focusable
                tabIndex={0}
                accessibilityRole="adjustable"
                accessibilityLabel="Clip end"
                accessibilityValue={{
                  min: 0,
                  max: Math.round(duration),
                  now: Math.round(outTime),
                  text: formatClipTimestamp(outTime),
                }}
                onFocus={() => setFocusedHandle("out")}
                onBlur={() =>
                  setFocusedHandle((cur) => (cur === "out" ? null : cur))
                }
                {...(Platform.OS === "web"
                  ? { onKeyDown: handleOutKeyDown }
                  : null)}
                hitSlop={{
                  top: spacing[2],
                  bottom: spacing[2],
                  left: spacing[2],
                  right: spacing[4],
                }}
                style={[
                  {
                    position: "absolute",
                    left: HANDLE_WIDTH + outX,
                    width: HANDLE_WIDTH,
                    height: TRACK_HEIGHT,
                    borderTopRightRadius: borderRadius.md,
                    borderBottomRightRadius: borderRadius.md,
                    backgroundColor: theme.colors.primary,
                    alignItems: "center",
                    justifyContent: "center",
                    flexDirection: "row",
                    gap: 2,
                  },
                  Platform.OS === "web"
                    ? ({
                        cursor:
                          draggingHandle === "out" ? "grabbing" : "ew-resize",
                        outlineStyle:
                          focusedHandle === "out" ? "solid" : "none",
                        outlineWidth: 2,
                        outlineOffset: 2,
                        outlineColor: theme.colors.focus,
                      } as object)
                    : null,
                ]}
              >
                <GripBars color={theme.colors.primaryForeground} />
              </View>
            </GestureDetector>
          </>
        )}
      </View>

      {/* Quick duration preset chips */}
      <View
        style={{
          flexDirection: "row",
          alignItems: "center",
          justifyContent: "space-between",
          flexWrap: "wrap",
          gap: spacing[2],
        }}
      >
        <View
          style={{
            flexDirection: "row",
            alignItems: "center",
            gap: spacing[1],
          }}
        >
          {presets.map((sec) => {
            const active = Math.abs(clipSpan - sec) < 0.3;
            return (
              <PresetChip
                key={sec}
                testID={`clip-preset-${sec}s`}
                label={`${sec}s`}
                active={active}
                onPress={() => {
                  const next = applyDurationPreset(
                    sec,
                    inTime,
                    outTime,
                    duration,
                    mode,
                  );
                  onChangeRange(next.inTime, next.outTime);
                  onSeekPlayhead(next.inTime);
                }}
              />
            );
          })}
          <PresetChip
            testID="clip-preset-full"
            label={duration <= 60 ? "Full" : "60s max"}
            active={
              Math.abs(clipSpan - Math.min(duration, 60)) < 0.3 &&
              presets.indexOf(Math.round(Math.min(duration, 60))) === -1
            }
            onPress={() => {
              const next = applyDurationPreset(
                Math.min(duration, 60),
                0,
                duration,
                duration,
                mode,
              );
              onChangeRange(next.inTime, next.outTime);
              onSeekPlayhead(next.inTime);
            }}
          />
        </View>
        <View
          style={{
            flexDirection: "row",
            alignItems: "center",
            gap: spacing[2],
          }}
        >
          {canZoom && (
            <Pressable
              testID="clip-zoom-toggle"
              accessibilityRole="button"
              accessibilityLabel={
                zoomed ? "Show full video timeline" : "Zoom timeline to clip"
              }
              onPress={() => setZoomed((z) => !z)}
              style={{
                flexDirection: "row",
                alignItems: "center",
                gap: spacing[1],
                paddingHorizontal: spacing[2],
                paddingVertical: spacing[1],
                borderRadius: borderRadius.full,
                backgroundColor: theme.colors.surface1,
                borderWidth: 1,
                borderColor: theme.colors.borderSubtle,
              }}
            >
              {zoomed ? (
                <Maximize2 size={spacing[3]} color={theme.colors.text2} />
              ) : (
                <ZoomIn size={spacing[3]} color={theme.colors.text2} />
              )}
              <Text size="xs" style={{ color: theme.colors.text2 }}>
                {zoomed ? "Full timeline" : "Zoom in"}
              </Text>
            </Pressable>
          )}
          <Text size="xs" style={[tabularNums, { color: theme.colors.text3 }]}>
            {mode === "live" ? "Live buffer" : "Total"}{" "}
            {formatClipTimestamp(duration)}
          </Text>
        </View>
      </View>
    </View>
  );
}

function GripBars({ color }: { color: string }) {
  return (
    <>
      <View
        style={{
          width: 2,
          height: spacing[4],
          borderRadius: borderRadius.full,
          backgroundColor: color,
        }}
      />
      <View
        style={{
          width: 2,
          height: spacing[4],
          borderRadius: borderRadius.full,
          backgroundColor: color,
        }}
      />
    </>
  );
}

function NudgeButton({
  testID,
  label,
  icon,
  onPress,
}: {
  testID: string;
  label: string;
  icon: "minus" | "plus";
  onPress: () => void;
}) {
  const { theme } = useTheme();
  return (
    <Pressable
      testID={testID}
      accessibilityRole="button"
      accessibilityLabel={label}
      onPress={onPress}
      hitSlop={{
        top: spacing[2],
        bottom: spacing[2],
        left: spacing[1],
        right: spacing[1],
      }}
      style={({ pressed }) => [
        {
          minWidth: spacing[8],
          minHeight: spacing[8],
          borderRadius: borderRadius.md,
          backgroundColor: pressed
            ? theme.colors.surfaceHover
            : theme.colors.surface1,
          borderWidth: 1,
          borderColor: theme.colors.borderSubtle,
          alignItems: "center",
          justifyContent: "center",
        },
        Platform.OS !== "web"
          ? {
              minWidth: Math.min(36, touchTargets.minimum),
              minHeight: Math.min(36, touchTargets.minimum),
            }
          : null,
      ]}
    >
      {icon === "minus" ? (
        <Minus size={spacing[3]} color={theme.colors.text2} />
      ) : (
        <Plus size={spacing[3]} color={theme.colors.text2} />
      )}
    </Pressable>
  );
}

function PresetChip({
  testID,
  label,
  active,
  onPress,
}: {
  testID: string;
  label: string;
  active: boolean;
  onPress: () => void;
}) {
  const { theme } = useTheme();
  return (
    <Pressable
      testID={testID}
      accessibilityRole="button"
      accessibilityLabel={`Set clip length ${label}`}
      accessibilityState={{ selected: active }}
      onPress={onPress}
      hitSlop={{ top: spacing[2], bottom: spacing[2] }}
      style={({ pressed }) => ({
        paddingHorizontal: spacing[2],
        paddingVertical: spacing[1],
        borderRadius: borderRadius.full,
        backgroundColor: active
          ? theme.colors.surface3
          : pressed
            ? theme.colors.surfaceHover
            : theme.colors.surface1,
        borderWidth: 1,
        borderColor: active ? theme.colors.primary : theme.colors.borderSubtle,
      })}
    >
      <Text
        size="xs"
        weight="medium"
        style={[
          tabularNums,
          { color: active ? theme.colors.text1 : theme.colors.text2 },
        ]}
      >
        {label}
      </Text>
    </Pressable>
  );
}
