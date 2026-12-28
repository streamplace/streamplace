import { useNavigation } from "@react-navigation/native";
import {
  Avatar,
  ContentWarningBadge,
  hexToRgba,
  IconButton,
  PlayerStatus,
  PlayerUI,
  ShareSheet,
  Slider,
  Text,
  Toast,
  useAuthor,
  useAvatar,
  useCameraToggle,
  useCanClip,
  useLivestream,
  useLivestreamInfo,
  useLivestreamStore,
  useMuted,
  useNetworkProfileUrl,
  usePlayerDimensions,
  usePlayerStore,
  useRotation,
  useSegmentDimensions,
  useSetMuted,
  useSetVolume,
  useTheme,
  useTitle,
  useVolume,
  View,
  zero,
} from "@streamplace/components";
import {
  colors,
  motion,
  scrims,
  statusColors,
  textAlphas,
} from "@streamplace/components/src/lib/theme/tokens";
import { formatHandle, formatHandleWithAt } from "@streamplace/core";
import Gradient from "components/ui/gradient";
import Constants from "expo-constants";
import { Image } from "expo-image";
import { useLiveStatus } from "hooks/useLiveStatus";
import {
  ChevronLeft,
  ChevronRight,
  Fullscreen,
  Maximize,
  Minimize,
  Scissors,
  SwitchCamera,
  Volume2,
  VolumeX,
} from "lucide-react-native";
import { useCallback, useEffect, useRef, useState } from "react";
import {
  AccessibilityInfo,
  Linking,
  Platform,
  Pressable,
  useWindowDimensions,
} from "react-native";
import {
  GestureDetector,
  PointerType,
  useCompetingGestures,
  useHoverGesture,
  usePanGesture,
  useTapGesture,
} from "react-native-gesture-handler";
import Animated, {
  runOnJS,
  useAnimatedStyle,
  useSharedValue,
  withTiming,
} from "react-native-reanimated";
import { SafeAreaView } from "react-native-safe-area-context";
import { MobileChatPanel } from "./chat";
import { BottomControlBar } from "./desktop-ui/index";
import { LiveStats } from "./live-stats";
import { useResponsiveLayout } from "./useResponsiveLayout";

const { borders, gap, h, layout, p, position, w, r, ml, pb, px, py, pl } = zero;
export function MobileUi({
  setShowChat,
  showChat,
  hideMobileChat,
  embed = false,
}: {
  setShowChat?: (show: boolean) => void;
  showChat?: boolean;
  hideMobileChat?: boolean;
  embed?: boolean;
}) {
  const { theme } = useTheme();
  const navigation = useNavigation();
  const {
    ingest,
    title,
    setTitle,
    showCountdown,
    setShowCountdown,
    recordSubmitted,
    setRecordSubmitted,
    toggleGoLive,
    toggleStopStream,
    profile: streamProfile,
  } = useLivestreamInfo();
  const { width, height } = usePlayerDimensions();
  const { isPlayerRatioGreater } = useSegmentDimensions();
  const { doSetIngestCamera } = useCameraToggle();
  const profile = useAuthor();
  const watchTitle = useTitle();
  const window = useWindowDimensions();
  const isLandscape = window.width > window.height;
  const avatar = useAvatar();
  const profileUrl = useNetworkProfileUrl();
  const headerControlStyle = {
    borderRadius: theme.borderRadius.md,
    minHeight: theme.touchTargets.minimum,
  };

  const mode = usePlayerStore((state) => state.mode);
  const status = usePlayerStore((state) => state.status);
  const fullscreen = usePlayerStore((state) => state.fullscreen);
  // Native gesture handlers win over plain views stacked above them, so the
  // tap layer would swallow the "Play here" button's taps.
  const playbackElsewhere = usePlayerStore(
    (state) => state.playbackStartedElsewhere,
  );
  const hasEnded = usePlayerStore(
    (state) =>
      state.mode === "vod" &&
      state.status !== PlayerStatus.PLAYING &&
      state.duration > 0 &&
      state.playTime >= state.duration,
  );
  const hasMetadataBelow = mode === "vod" || hideMobileChat;
  const muteWasForced = usePlayerStore((state) => state.muteWasForced);
  const setMuteWasForced = usePlayerStore((state) => state.setMuteWasForced);
  const [playerIsReady, setPlayerIsReady] = useState(false);
  const playerStatusReady = usePlayerStore(
    (state) => state.status === PlayerStatus.PLAYING,
  );
  useEffect(() => {
    if (playerIsReady) return;
    if (playerStatusReady) {
      setPlayerIsReady(true);
    } else {
      const handle = setTimeout(() => {
        setPlayerIsReady(true);
      }, 5000);
      return () => clearTimeout(handle);
    }
  }, [playerStatusReady]);
  const muted = useMuted();
  const setMuted = useSetMuted();
  const ls = useLivestream();
  const { isLive } = useLiveStatus();
  const dvrDisabled = usePlayerStore((state) => state.dvrDisabled);
  const canClip = useCanClip();
  const segment = useLivestreamStore((x) => x.segment);
  const contentWarnings =
    (segment?.contentWarnings?.warnings as string[]) || [];

  const { shouldShowFloatingMetrics, shouldShowChatSidePanel, chatPanelWidth } =
    useResponsiveLayout();

  const [showLoading, setShowLoading] = useState(false);

  const openChatOnlyMode = () => {
    const user = streamProfile && formatHandle(streamProfile);
    if (!user) return;
    navigation.navigate("PopoutChat" as any, { user });
  };

  useEffect(() => {
    if (recordSubmitted) setShowLoading(false);
  }, [recordSubmitted]);

  const isPortrait = !shouldShowChatSidePanel;
  const isSelfAndNotLive = ingest !== null && ls === null;
  const isSelfAndLive = ingest !== null && ls !== null;

  // Leave time to discover and reach playback controls before they fade.
  const FADE_OUT_DELAY = 6000;
  const fadeOpacity = useSharedValue(1);
  const fadeTimeout = useRef<NodeJS.Timeout | undefined>(undefined);
  const [controlsInteractive, setControlsInteractive] = useState(true);
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [scrubbing, setScrubbing] = useState(false);
  const [controlsFocused, setControlsFocused] = useState(false);
  const keyboardInput = useRef(false);
  const [screenReaderEnabled, setScreenReaderEnabled] = useState(false);
  useEffect(() => {
    // React Native Web's screen-reader query is a constant true stub.
    if (Platform.OS === "web") return;
    void AccessibilityInfo.isScreenReaderEnabled().then(setScreenReaderEnabled);
    const subscription = AccessibilityInfo.addEventListener(
      "screenReaderChanged",
      setScreenReaderEnabled,
    );
    return () => subscription.remove();
  }, []);
  const selectedRendition = usePlayerStore((state) => state.selectedRendition);
  const clipModalOpen = usePlayerStore((state) => state.clipModalOpen);
  const setClipModalOpen = usePlayerStore((state) => state.setClipModalOpen);

  const hideControls = useCallback(() => {
    clearTimeout(fadeTimeout.current);
    setControlsInteractive(false);
    fadeOpacity.value = withTiming(0, { duration: motion.slow });
  }, [fadeOpacity]);

  const resetFadeTimer = useCallback(() => {
    setControlsInteractive(true);
    fadeOpacity.value = withTiming(1, { duration: motion.base });
    clearTimeout(fadeTimeout.current);
    if (selectedRendition === "audio") return;
    if (ingest !== null) return;
    // On an emulator Maestro takes longer than the fade to find and tap a
    // control after revealing it, so e2e builds keep the controls up.
    if (Constants.expoConfig?.extra?.e2e) return;
    if (
      status === PlayerStatus.PAUSE ||
      hasEnded ||
      settingsOpen ||
      clipModalOpen ||
      scrubbing ||
      (controlsFocused && (Platform.OS !== "web" || keyboardInput.current)) ||
      screenReaderEnabled
    )
      return;
    fadeTimeout.current = setTimeout(hideControls, FADE_OUT_DELAY);
  }, [
    fadeOpacity,
    hideControls,
    selectedRendition,
    ingest,
    status,
    hasEnded,
    settingsOpen,
    clipModalOpen,
    scrubbing,
    controlsFocused,
    screenReaderEnabled,
  ]);

  useEffect(() => {
    resetFadeTimer();
    return () => {
      clearTimeout(fadeTimeout.current);
    };
  }, [resetFadeTimer]);

  // Captions rise above the bottom controls while they show.
  const bottomControls =
    (ingest === null && (Platform.OS === "web" || mode === "live")) ||
    mode === "vod";
  const setShowControls = usePlayerStore((state) => state.setShowControls);
  useEffect(() => {
    setShowControls(bottomControls && controlsInteractive);
    return () => setShowControls(false);
  }, [bottomControls, controlsInteractive, setShowControls]);

  useEffect(() => {
    if (Platform.OS !== "web") return;
    const onKeyDown = () => {
      keyboardInput.current = true;
      if (controlsFocused) resetFadeTimer();
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
  }, [controlsFocused, resetFadeTimer]);

  const onPointerDown = () => {
    keyboardInput.current = false;
    resetFadeTimer();
  };

  const showUI = () => {
    "worklet";
    fadeOpacity.value = withTiming(1, { duration: motion.base });
  };

  const onPlayerHover = () => {
    "worklet";
    showUI();
    // Schedule timer reset on JS thread
    runOnJS(resetFadeTimer)();
  };

  const animatedFadeStyle = useAnimatedStyle(() => ({
    opacity: fadeOpacity.value,
  }));

  const hover = useHoverGesture({ onUpdate: onPlayerHover });
  const pan = usePanGesture({ onUpdate: onPlayerHover });
  const tap = useTapGesture({
    runOnJS: true,
    onDeactivate: (event) => {
      if (event.canceled) return;
      // Mouse hover can reveal the controls before this click completes.
      if (
        event.pointerType !== PointerType.MOUSE &&
        controlsInteractive &&
        ingest === null
      )
        hideControls();
      else resetFadeTimer();
    },
  });
  let chatSection: React.ReactNode = null;
  if (
    mode !== "vod" &&
    !hideMobileChat &&
    !isSelfAndNotLive &&
    playerIsReady &&
    isPortrait
  ) {
    chatSection = (
      <MobileChatPanel isPlayerRatioGreater={isPlayerRatioGreater} />
    );
  }
  const combined = useCompetingGestures(hover, pan, tap);
  return (
    <>
      <View
        pointerEvents="box-none"
        style={[layout.position.absolute, h.percent[100], w.percent[100]]}
      >
        {!playbackElsewhere && (
          <GestureDetector gesture={combined}>
            <View
              style={[layout.position.absolute, h.percent[100], w.percent[100]]}
            />
          </GestureDetector>
        )}
        <Animated.View
          onPointerDown={onPointerDown}
          onFocus={() => setControlsFocused(true)}
          onBlur={() => setControlsFocused(false)}
          pointerEvents={controlsInteractive ? "box-none" : "none"}
          aria-hidden={!controlsInteractive}
          accessibilityElementsHidden={!controlsInteractive}
          importantForAccessibility={
            controlsInteractive ? "auto" : "no-hide-descendants"
          }
          style={[
            layout.position.absolute,
            h.percent[100],
            w.percent[100],
            animatedFadeStyle,
          ]}
        >
          {/* Main UI Overlay */}
          <View
            pointerEvents={controlsInteractive ? "box-none" : "none"}
            style={[h.percent[100], w.percent[100]]}
          >
            {ingest === null ? (
              <Gradient
                pointerEvents={controlsInteractive ? "box-none" : "none"}
                fromColor={scrims.dark}
                toColor={colors.black}
                opacityColor2={0}
              >
                <SafeAreaView
                  // VOD's container already insets the video below the notch, so
                  // the controls only need the small style padding; live fills
                  // the window and clears the notch with the top edge inset.
                  edges={mode === "vod" ? [] : ["top"]}
                  style={[
                    layout.flex.column,
                    mode === "vod" ? py[2] : pb[2],
                    px[2],
                    gap.all[2],
                    w.percent[100],
                  ]}
                >
                  <View
                    style={[
                      layout.flex.row,
                      layout.flex.alignCenter,
                      gap.all[2],
                      pl[2],
                    ]}
                  >
                    {!embed && (
                      <IconButton
                        size="sm"
                        accessibilityLabel="Back"
                        onPress={() => {
                          navigation.canGoBack()
                            ? navigation.goBack()
                            : navigation.navigate("MainTabs" as any, {
                                screen: "HomeTab",
                              });
                        }}
                        style={{ backgroundColor: scrims.light }}
                      >
                        <ChevronLeft color={colors.white} />
                      </IconButton>
                    )}
                    {isLandscape && (Platform.OS !== "web" || fullscreen) ? (
                      <View style={{ flex: 1, minWidth: 0 }}>
                        <Text
                          size="base"
                          weight="semibold"
                          numberOfLines={1}
                          style={{ color: colors.white }}
                        >
                          {watchTitle ||
                            (mode === "vod" ? "Untitled" : "Live stream")}
                        </Text>
                        {profile && (
                          <Text
                            size="sm"
                            numberOfLines={1}
                            style={{ color: textAlphas.dark[2] }}
                          >
                            {formatHandleWithAt(profile)}
                          </Text>
                        )}
                      </View>
                    ) : !hasMetadataBelow && profile ? (
                      <Pressable
                        accessibilityRole="link"
                        accessibilityLabel={`Open profile for ${formatHandle(profile)}`}
                        onPress={() => Linking.openURL(profileUrl(profile))}
                        style={[
                          headerControlStyle,
                          { flex: 1, minWidth: 0 },
                          layout.flex.row,
                          layout.flex.alignCenter,
                          gap.all[2],
                          p[2],
                        ]}
                      >
                        <Avatar
                          src={avatar}
                          name={formatHandle(profile)}
                          size="sm"
                        />
                        <Text
                          numberOfLines={1}
                          ellipsizeMode="tail"
                          size="sm"
                          style={{
                            color: colors.white,
                            flexShrink: 1,
                          }}
                        >
                          {formatHandle(profile)}
                        </Text>
                      </Pressable>
                    ) : (
                      <View style={{ flex: 1 }} />
                    )}
                    <View
                      style={[
                        headerControlStyle,
                        { flexShrink: 0 },
                        layout.flex.row,
                        layout.flex.alignCenter,
                        mode !== "vod" ? px[2] : px[0],
                      ]}
                    >
                      {mode !== "vod" &&
                        !embed &&
                        !dvrDisabled &&
                        isLive &&
                        canClip && (
                          <IconButton
                            testID="player-clip-button"
                            size="sm"
                            accessibilityLabel="Create clip"
                            onPress={() => setClipModalOpen(true)}
                          >
                            <Scissors color={colors.white} size={20} />
                          </IconButton>
                        )}
                      {mode !== "vod" && <ShareSheet />}
                      {mode !== "vod" && <PlayerUI.CaptionsButton size={20} />}
                      <PlayerUI.ContextMenu
                        onOpenChange={setSettingsOpen}
                        onOpenChat={
                          streamProfile ? openChatOnlyMode : undefined
                        }
                      />
                      {mode !== "vod" &&
                        shouldShowChatSidePanel &&
                        setShowChat && (
                          <IconButton
                            size="sm"
                            accessibilityLabel={
                              showChat ? "Hide chat" : "Show chat"
                            }
                            onPress={() => {
                              setShowChat(!showChat);
                            }}
                            style={[ml[1]]}
                          >
                            {showChat ? (
                              <ChevronRight color={colors.white} size={20} />
                            ) : (
                              <ChevronLeft color={colors.white} size={20} />
                            )}
                          </IconButton>
                        )}
                    </View>
                  </View>
                  {contentWarnings.length > 0 && (
                    <View style={{ alignSelf: "flex-start", maxWidth: "100%" }}>
                      <ContentWarningBadge
                        warnings={contentWarnings}
                        truncate
                      />
                    </View>
                  )}
                </SafeAreaView>
              </Gradient>
            ) : (
              <SafeAreaView
                // VOD's container already insets the video below the notch, so
                // the controls only need the small style padding; live fills
                // the window and clears the notch with the top edge inset.
                edges={mode === "vod" ? [] : ["top"]}
                style={[
                  px[2],
                  py[2],
                  layout.flex.row,
                  layout.flex.spaceBetween,
                  w.percent[100],
                ]}
              >
                {/* Left Controls Column */}
                <View
                  style={[layout.flex.column, gap.all[2], { maxWidth: "70%" }]}
                >
                  <LeftControlsPanel
                    navigation={navigation}
                    muted={muted}
                    setMuted={setMuted}
                    muteWasForced={muteWasForced}
                    setMuteWasForced={setMuteWasForced}
                  />
                </View>

                {/* Right Controls Column */}
                <View
                  style={[layout.flex.row, gap.all[2], layout.flex.align.start]}
                >
                  <View>
                    <View
                      style={[
                        {
                          padding: 9,
                          backgroundColor: scrims.light,
                          borderRadius: 12,
                        },
                        r[2],
                      ]}
                    >
                      <ShareSheet />
                    </View>
                  </View>

                  <RightControlsPanel
                    ingest={ingest}
                    doSetIngestCamera={doSetIngestCamera}
                    shouldShowChatSidePanel={shouldShowChatSidePanel}
                    isPortrait={!shouldShowChatSidePanel}
                    showChat={showChat}
                    setShowChat={setShowChat}
                  />
                </View>
              </SafeAreaView>
            )}

            {shouldShowFloatingMetrics && isSelfAndLive && (
              <View
                style={[
                  layout.position.absolute,
                  position.top[32],
                  position.left[0],
                  position.right[0],
                  layout.flex.column,
                  layout.flex.center,
                ]}
              >
                <PlayerUI.MetricsPanel
                  showMetrics={shouldShowFloatingMetrics}
                />
              </View>
            )}
            {Platform.OS !== "web" && mode !== "vod" && ingest !== null && (
              <View
                style={[
                  layout.position.absolute,
                  { bottom: theme.spacing[2], right: theme.spacing[2] },
                ]}
              >
                <RotateButton />
              </View>
            )}
          </View>
          {isSelfAndNotLive && (
            <PlayerUI.InputPanel
              title={title}
              setTitle={setTitle}
              toggleGoLive={toggleGoLive}
              isLive={isSelfAndLive}
            />
          )}

          <PlayerUI.CountdownOverlay
            visible={showCountdown}
            width={width}
            height={height - 150}
            onDone={() => {
              if (!recordSubmitted && title != "") {
                setShowLoading(true);
              }
              setShowCountdown(false);
            }}
          />
          <PlayerUI.LoadingOverlay
            visible={showLoading}
            width={width}
            height={height - 150}
            subtitle="We're setting up your stream."
          />

          <Toast
            open={recordSubmitted}
            onOpenChange={setRecordSubmitted}
            title="You're live!"
            description="We're notifying your followers that you just went live."
            duration={5}
          />
        </Animated.View>
        <PlayerUI.AutoplayButton />
      </View>
      {ingest === null && (Platform.OS === "web" || mode === "live") && (
        <Animated.View
          style={[
            layout.position.absolute,
            position.bottom[0],
            w.percent[100],
            { zIndex: 999 },
            animatedFadeStyle,
          ]}
          pointerEvents={controlsInteractive ? "box-none" : "none"}
          aria-hidden={!controlsInteractive}
          accessibilityElementsHidden={!controlsInteractive}
          importantForAccessibility={
            controlsInteractive ? "auto" : "no-hide-descendants"
          }
          onPointerDown={onPointerDown}
          onFocus={() => setControlsFocused(true)}
          onBlur={() => setControlsFocused(false)}
        >
          <Gradient
            pointerEvents={controlsInteractive ? "box-none" : "none"}
            fromColor={colors.black}
            toColor={scrims.dark}
            opacityColor1={0}
            style={{ paddingBottom: theme.spacing[2] }}
          >
            {Platform.OS === "web" ? (
              <BottomControlBar
                ingest={ingest}
                pipSupported={false}
                pipActive={false}
                showContextMenu={false}
                onScrubbingChange={setScrubbing}
                visible={controlsInteractive}
                volumeSliderWidth={80}
                liveStats={mode === "live" ? <LiveStats /> : undefined}
                showChat={showChat ?? false}
                setShowChat={setShowChat}
              />
            ) : (
              <SafeAreaView
                edges={hideMobileChat ? [] : ["bottom"]}
                pointerEvents="box-none"
                style={[layout.flex.column, w.percent[100]]}
              >
                <PlayerUI.SeekBar
                  visible={controlsInteractive}
                  onScrubbingChange={(active) => {
                    setScrubbing(active);
                    if (!active) resetFadeTimer();
                  }}
                />
                <View
                  pointerEvents="box-none"
                  style={[
                    layout.flex.row,
                    layout.flex.alignCenter,
                    layout.flex.spaceBetween,
                    px[2],
                  ]}
                >
                  <View pointerEvents="box-none" style={{ flex: 1 }}>
                    <LiveStats />
                  </View>
                  <RotateButton />
                </View>
              </SafeAreaView>
            )}
          </Gradient>
        </Animated.View>
      )}
      {/* VOD scrub/play controls live OUTSIDE the gesture detector so the seek
          bar's own pan gesture isn't swallowed by the overlay's tap/pan Race.
          They still fade with the rest of the UI via the shared opacity. */}
      {mode === "vod" && Platform.OS !== "web" && (
        <Animated.View
          style={[
            {
              position: "absolute",
              bottom: 0,
              left: 0,
              right: 0,
            },
            animatedFadeStyle,
          ]}
          // Let taps on empty space fall through to the overlay's tap-to-reveal
          // gesture; only the controls themselves capture touches.
          pointerEvents={controlsInteractive ? "box-none" : "none"}
          accessibilityElementsHidden={!controlsInteractive}
          importantForAccessibility={
            controlsInteractive ? "auto" : "no-hide-descendants"
          }
          onFocus={() => setControlsFocused(true)}
          onBlur={() => setControlsFocused(false)}
        >
          <Gradient
            pointerEvents="box-none"
            fromColor={colors.black}
            toColor={scrims.dark}
            opacityColor1={0}
            style={{ paddingBottom: theme.spacing[2] }}
          >
            <PlayerUI.SeekBar
              visible={controlsInteractive}
              onScrubbingChange={(active) => {
                setScrubbing(active);
                if (!active) resetFadeTimer();
              }}
            />
            <PlayerUI.VodControls>
              <View style={{ flex: 1 }} />
              {!embed && canClip && (
                <IconButton
                  testID="player-clip-button"
                  size="sm"
                  accessibilityLabel="Create clip"
                  onPress={() => setClipModalOpen(true)}
                >
                  <Scissors color={colors.white} size={20} />
                </IconButton>
              )}
              <PlayerUI.CaptionsButton size={20} />
              <RotateButton />
            </PlayerUI.VodControls>
          </Gradient>
        </Animated.View>
      )}
      {chatSection}
    </>
  );
}

function LeftControlsPanel({
  navigation,
  muted,
  setMuted,
  muteWasForced,
  setMuteWasForced,
}: {
  navigation: any;
  muted: boolean;
  setMuted: (muted: boolean) => void;
  muteWasForced: boolean;
  setMuteWasForced: (forced: boolean) => void;
}) {
  const profile = useAuthor();
  const avatar = useAvatar();
  // Get content warnings from segment
  const segment = useLivestreamStore((x) => x.segment);
  const contentWarnings =
    (segment?.contentWarnings?.warnings as string[]) || [];

  return (
    <>
      {/* Back Button and Profile */}
      <View
        style={[
          {
            padding: 3,
            paddingRight: 8,
            backgroundColor: scrims.light,
            borderRadius: 12,
            alignSelf: "flex-start",
          },
          r[2],
        ]}
      >
        <View style={[layout.flex.row, layout.flex.center, gap.all[2]]}>
          <Pressable
            onPress={() => {
              navigation.canGoBack()
                ? navigation.goBack()
                : navigation.navigate("MainTabs" as any, { screen: "HomeTab" });
            }}
          >
            <ChevronLeft color={colors.white} />
          </Pressable>
          <Image
            source={
              avatar ? { uri: avatar } : require("assets/images/goose.png")
            }
            key={profile?.did}
            style={[
              {
                width: 36,
                height: 36,
              },
              { borderRadius: 999 },
              borders.width.thin,
              borders.color.gray[700],
            ]}
          />
          <Text numberOfLines={1} ellipsizeMode="tail">
            {profile && formatHandle(profile)}
          </Text>
        </View>
      </View>

      {/* Muted indicator */}
      {muted && (
        <Pressable
          onPress={() => {
            if (muteWasForced) {
              setMuted(false);
              setMuteWasForced(false);
            } else {
              setMuted(false);
            }
          }}
          style={[
            {
              flexDirection: "row",
              alignItems: "center",
              gap: 8,
            },
          ]}
        >
          <View
            style={[
              {
                padding: 4,
                backgroundColor: scrims.light,
                borderRadius: 999,
                borderWidth: 2,
                borderColor: hexToRgba(statusColors.dark.danger, 0.2),
              },
            ]}
          >
            <VolumeX
              size="24"
              color={hexToRgba(statusColors.dark.danger, 0.8)}
            />
          </View>
          <Text color="muted" size="sm">
            Tap to unmute
          </Text>
        </Pressable>
      )}
      <View>
        <ContentWarningBadge warnings={contentWarnings} truncate />
      </View>
    </>
  );
}

function RightControlsPanel({
  ingest,
  doSetIngestCamera,
  shouldShowChatSidePanel,
  isPortrait,
  showChat,
  setShowChat,
}: {
  ingest: string | null;
  doSetIngestCamera: () => void;
  shouldShowChatSidePanel: boolean;
  isPortrait: boolean;
  showChat?: boolean;
  setShowChat?: (show: boolean) => void;
}) {
  const { theme } = useTheme();
  const volume = useVolume();
  const setVolume = useSetVolume();
  const muted = useMuted();
  const setMuted = useSetMuted();
  const fullscreen = usePlayerStore((x) => x.fullscreen);
  const setFullscreen = usePlayerStore((x) => x.setFullscreen);

  const [showVolumeSlider, setShowVolumeSlider] = useState(false);

  const handleVolumePress = () => {
    setShowVolumeSlider(!showVolumeSlider);
  };

  const handleVolumeChange = (values: number[]) => {
    const newVolume = values[0] / 100; // Convert from 0-100 to 0-1
    setVolume(newVolume);
    if (newVolume === 0) {
      setMuted(true);
    } else {
      setMuted(false);
    }
  };

  const sliderValue = (muted ? 0 : volume) * 100;

  return (
    <View
      style={[
        zero.layout.flex.column,
        zero.gap.all[2],
        zero.layout.flex.align.end,
      ]}
    >
      <View
        style={[
          {
            backgroundColor: scrims.light,
            borderRadius: 12,
            paddingVertical: 2.25 * 4,
          },
          zero.r[2],
          isPortrait ? zero.layout.flex.column : zero.layout.flex.row,
          zero.layout.flex.center,
          zero.gap.all[4],
          isPortrait ? zero.px[2] : zero.px[3],
          zero.layout.position.relative,
        ]}
      >
        {ingest === null ? (
          Platform.OS === "web" && <PlayerUI.ContextMenu />
        ) : (
          <>
            <Pressable onPress={doSetIngestCamera}>
              <SwitchCamera color={theme.colors.foreground} size={20} />
            </Pressable>
            {Platform.OS === "web" && <PlayerUI.StreamContextMenu />}
          </>
        )}
        {Platform.OS === "web" ? (
          <>
            <Pressable
              onPress={() => {
                setFullscreen(!fullscreen);
              }}
              style={[zero.p[2], r[1]]}
            >
              {fullscreen ? (
                <Minimize color={theme.colors.text} size={20} />
              ) : (
                <Fullscreen color={theme.colors.text} size={20} />
              )}
            </Pressable>
            <Pressable onPress={handleVolumePress}>
              {muted || volume === 0 ? (
                <VolumeX color={theme.colors.foreground} size={20} />
              ) : (
                <Volume2 color={theme.colors.foreground} size={20} />
              )}
            </Pressable>
          </>
        ) : ingest === null ? (
          <PlayerUI.ContextMenu />
        ) : (
          <PlayerUI.StreamContextMenu />
        )}
        {shouldShowChatSidePanel && setShowChat && (
          <Pressable
            onPress={() => {
              setShowChat(!showChat);
            }}
          >
            {showChat ? (
              <ChevronRight color={colors.white} size={20} />
            ) : (
              <ChevronLeft color={colors.white} size={20} />
            )}
          </Pressable>
        )}
      </View>
      {/* Volume Slider Popup */}
      {showVolumeSlider && (
        <View
          style={[
            {
              padding: 10,
              backgroundColor: scrims.dark,
              borderRadius: 12,
              width: 150,
              height: 36,
              bottom: -36 - 10,
            },
            zero.r[2],
            zero.layout.position.absolute,
          ]}
          onTouchStart={(e) => e.stopPropagation()}
          onTouchMove={(e) => e.stopPropagation()}
          onTouchEnd={(e) => e.stopPropagation()}
        >
          <Slider.Root
            style={{
              position: "relative",
              display: "flex",
              alignItems: "center",
              width: "100%",
              height: 12,
            }}
            value={sliderValue}
            min={0}
            max={100}
            onValueChange={handleVolumeChange}
          >
            <Slider.Track
              style={{
                position: "absolute",
                width: "100%",
                height: 3,
                backgroundColor: textAlphas.dark[4],
                borderRadius: 999,
                top: "50%",
                transform: [{ translateY: -1.5 }],
              }}
            >
              <Slider.Range
                style={{
                  position: "absolute",
                  backgroundColor: colors.white,
                  borderRadius: 999,
                  height: 3,
                  top: 0,
                }}
              />
              <Slider.Thumb
                style={{
                  position: "absolute",
                  width: 16,
                  height: 16,
                  borderRadius: 8,
                  backgroundColor: colors.white,
                  top: -6.5,
                  transform: [{ translateX: -8 }],
                }}
              />
            </Slider.Track>
          </Slider.Root>
        </View>
      )}
    </View>
  );
}

/** Native fullscreen/rotation toggle, pinned to the player's bottom-right. */
function RotateButton() {
  const { theme } = useTheme();
  const { toggleRotation, canRotate, currentOrientation } = useRotation();
  if (!canRotate) return null;
  return (
    <IconButton
      size="md"
      accessibilityLabel={
        currentOrientation === 1 ? "Enter fullscreen" : "Exit fullscreen"
      }
      onPress={toggleRotation}
    >
      {currentOrientation === 1 ? (
        <Maximize color={colors.white} size={theme.spacing[6]} />
      ) : (
        <Minimize color={colors.white} size={theme.spacing[6]} />
      )}
    </IconButton>
  );
}
