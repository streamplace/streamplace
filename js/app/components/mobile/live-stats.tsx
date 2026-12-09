import {
  IconButton,
  Text,
  useLivestreamStore,
  usePlayerStore,
  useTranslation,
  useViews,
  View,
  zero,
} from "@streamplace/components";
import { formatTime } from "@streamplace/components/src/components/mobile-player/ui/format-time";
import ViewerCount from "@streamplace/components/src/components/mobile-player/ui/viewer-count";
import {
  borderRadius,
  colors,
  scrims,
  spacing,
  tabularNums,
  textAlphas,
  touchTargets,
  typeScale,
} from "@streamplace/components/src/lib/theme/tokens";
import { useLiveStatus } from "hooks/useLiveStatus";
import { Pause, Play, UsersRound } from "lucide-react-native";
import { useEffect, useRef, useState } from "react";
import { Pressable } from "react-native";

export function LiveDvrControls() {
  const { isLive, livestream } = useLiveStatus();
  const mode = usePlayerStore((x) => x.mode);
  const protocol = usePlayerStore((x) => x.protocol);
  const status = usePlayerStore((x) => x.status);
  const playbackRate = usePlayerStore((x) => x.playbackRate ?? 1);
  const playTime = usePlayerStore((x) => x.playTime);
  const duration = usePlayerStore((x) => x.duration);
  const seekableStart = usePlayerStore((x) => x.seekableStart);
  const dvrDisabled = usePlayerStore((x) => x.dvrDisabled ?? false);
  const dvrSeekEpoch = usePlayerStore((x) => x.dvrSeekEpoch ?? 0);
  const pendingDvrBehindSec = usePlayerStore((x) => x.pendingDvrBehindSec);
  const togglePlayPause = usePlayerStore((x) => x.togglePlayPause);
  const jumpToLive = usePlayerStore((x) => x.jumpToLive);
  const dvrEnabled = useLivestreamStore(
    (x) => x.segment?.distributionPolicy?.dvrEnabled !== false,
  );

  const rawBehindSec =
    duration > seekableStart ? Math.max(0, duration - playTime) : 0;
  const streamEnded = !isLive || Boolean(livestream?.record?.endedAt);
  const hasDvrTail =
    mode === "live" &&
    protocol === "hls" &&
    duration > seekableStart &&
    rawBehindSec > 0.5 &&
    (status === "playing" || status === "pause");

  const pinRef = useRef<{
    sec: number;
    epoch: number;
    pausedAtMs: number | null;
  } | null>(null);
  const [pauseNow, setPauseNow] = useState(Date.now);

  useEffect(() => {
    if (
      dvrDisabled ||
      !dvrEnabled ||
      protocol !== "hls" ||
      streamEnded ||
      status !== "pause"
    ) {
      return;
    }
    setPauseNow(Date.now());
    const id = setInterval(() => setPauseNow(Date.now()), 1000);
    return () => clearInterval(id);
  }, [dvrDisabled, dvrEnabled, protocol, streamEnded, status]);

  if (
    dvrDisabled ||
    !dvrEnabled ||
    protocol !== "hls" ||
    (!isLive && !hasDvrTail)
  ) {
    pinRef.current = null;
    return null;
  }

  let displayBehindSec = Math.round(rawBehindSec);
  if (streamEnded) {
    pinRef.current = null;
    displayBehindSec = Math.max(0, Math.round(rawBehindSec));
  } else if (rawBehindSec <= 6 && status !== "pause") {
    pinRef.current = null;
    displayBehindSec = Math.round(rawBehindSec);
  } else if (
    pendingDvrBehindSec !== null &&
    pendingDvrBehindSec !== undefined
  ) {
    pinRef.current = null;
    displayBehindSec = Math.round(pendingDvrBehindSec);
  } else {
    if (pinRef.current && pinRef.current.epoch !== dvrSeekEpoch) {
      pinRef.current = null;
    }
    if (!pinRef.current) {
      pinRef.current = {
        sec: Math.max(1, Math.round(rawBehindSec)),
        epoch: dvrSeekEpoch,
        pausedAtMs: status === "pause" ? Date.now() : null,
      };
    } else if (status === "pause") {
      if (pinRef.current.pausedAtMs === null) {
        pinRef.current.pausedAtMs = Date.now();
      }
    } else {
      if (pinRef.current.pausedAtMs !== null) {
        pinRef.current.sec += Math.max(
          0,
          Math.round((Date.now() - pinRef.current.pausedAtMs) / 1000),
        );
        pinRef.current.pausedAtMs = null;
      }
      if (
        playbackRate !== 1 ||
        Math.abs(rawBehindSec - pinRef.current.sec) > 6
      ) {
        pinRef.current.sec = Math.max(1, Math.round(rawBehindSec));
      }
    }
    displayBehindSec =
      status === "pause" && pinRef.current.pausedAtMs !== null
        ? pinRef.current.sec +
          Math.max(
            0,
            Math.floor(
              (Math.max(pauseNow, pinRef.current.pausedAtMs) -
                pinRef.current.pausedAtMs) /
                1000,
            ),
          )
        : pinRef.current.sec;
  }

  const isBehindLive = streamEnded
    ? displayBehindSec > 0
    : rawBehindSec > 6 || status === "pause";

  return (
    <View
      style={[
        zero.layout.flex.row,
        zero.layout.flex.alignCenter,
        zero.gap.all[2],
      ]}
    >
      <IconButton
        testID="player-dvr-play-pause"
        size="sm"
        accessibilityLabel={status === "playing" ? "Pause" : "Play"}
        onPress={togglePlayPause}
        style={{
          width: touchTargets.minimum,
          height: touchTargets.minimum,
        }}
      >
        {status === "playing" ? (
          <Pause size={spacing[4]} color={colors.white} />
        ) : (
          <Play size={spacing[4]} color={colors.white} />
        )}
      </IconButton>
      {isBehindLive && (
        <Pressable
          testID="player-live-badge"
          accessibilityRole="button"
          accessibilityLabel="Jump to live"
          onPress={jumpToLive}
          style={{
            minHeight: spacing[8],
            paddingHorizontal: spacing[2],
            paddingVertical: spacing[1],
            borderRadius: borderRadius.full,
            backgroundColor: scrims.light,
            flexDirection: "row",
            alignItems: "center",
            gap: spacing[1],
          }}
        >
          <View
            style={{
              width: spacing[2],
              height: spacing[2],
              borderRadius: borderRadius.full,
              backgroundColor: textAlphas.dark[3],
            }}
          />
          <Text
            size="xs"
            weight="semibold"
            style={[tabularNums, { color: textAlphas.dark[2] }]}
          >
            {streamEnded || displayBehindSec > 6
              ? `LIVE · -${formatTime(Math.round(displayBehindSec))}`
              : "Jump to live"}
          </Text>
        </Pressable>
      )}
    </View>
  );
}

export function LiveStats() {
  const { isLive } = useLiveStatus();
  const mode = usePlayerStore((x) => x.mode);
  const protocol = usePlayerStore((x) => x.protocol);
  const status = usePlayerStore((x) => x.status);
  const playTime = usePlayerStore((x) => x.playTime);
  const duration = usePlayerStore((x) => x.duration);
  const seekableStart = usePlayerStore((x) => x.seekableStart);
  const dvrDisabled = usePlayerStore((x) => x.dvrDisabled ?? false);
  const viewers = useViews();
  const { t } = useTranslation("common");

  const hasDvrTail =
    !dvrDisabled &&
    mode === "live" &&
    protocol === "hls" &&
    duration > seekableStart &&
    duration - playTime > 0.5 &&
    (status === "playing" || status === "pause");

  if (!isLive && !hasDvrTail) return null;

  return (
    <View
      style={[
        zero.layout.flex.row,
        zero.layout.flex.alignCenter,
        zero.gap.all[2],
        zero.pl[2],
      ]}
    >
      <LiveDvrControls />
      {isLive && viewers !== null && (
        <View
          accessible
          accessibilityLabel={t("watching-count", { count: viewers })}
          pointerEvents="none"
          style={[
            zero.layout.flex.row,
            zero.layout.flex.alignCenter,
            zero.gap.all[1],
          ]}
        >
          <UsersRound size={spacing[4]} color={colors.white} />
          <ViewerCount
            count={viewers}
            style={{ ...typeScale.sm, ...tabularNums, color: colors.white }}
          />
        </View>
      )}
    </View>
  );
}
