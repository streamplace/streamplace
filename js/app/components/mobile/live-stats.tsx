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
import { Pressable } from "react-native";

export function LiveDvrControls() {
  const { isLive } = useLiveStatus();
  const protocol = usePlayerStore((x) => x.protocol);
  const status = usePlayerStore((x) => x.status);
  const playTime = usePlayerStore((x) => x.playTime);
  const duration = usePlayerStore((x) => x.duration);
  const seekableStart = usePlayerStore((x) => x.seekableStart);
  const togglePlayPause = usePlayerStore((x) => x.togglePlayPause);
  const jumpToLive = usePlayerStore((x) => x.jumpToLive);
  const dvrEnabled = useLivestreamStore(
    (x) => x.segment?.distributionPolicy?.dvrEnabled !== false,
  );

  if (!isLive || !dvrEnabled || protocol !== "hls") return null;

  const behindSec =
    duration > seekableStart ? Math.max(0, duration - playTime) : 0;
  const isBehindLive = behindSec > 6 || status === "pause";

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
            {behindSec > 6
              ? `LIVE · -${formatTime(Math.round(behindSec))}`
              : "Jump to live"}
          </Text>
        </Pressable>
      )}
    </View>
  );
}

export function LiveStats() {
  const { isLive } = useLiveStatus();
  const viewers = useViews();
  const { t } = useTranslation("common");

  if (!isLive) return null;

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
      {viewers !== null && (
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
