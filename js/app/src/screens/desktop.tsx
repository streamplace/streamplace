import {
  Button,
  LivestreamProvider,
  PlayerProvider,
  Text,
  useTheme,
  View,
} from "@streamplace/components";
import { breakpoints } from "@streamplace/components/src/lib/theme/tokens";
import { DiscordPresenceCard } from "components/desktop/discord-presence";
import { ForwardingCard } from "components/desktop/forwarding-card";
import { LogsCard } from "components/desktop/logs-card";
import { ObsCard } from "components/desktop/obs-card";
import { RenditionSettings } from "components/desktop/rendition-settings";
import { StartupCard } from "components/desktop/startup-card";
import { DesktopTitleBar } from "components/desktop/title-bar";
import StreamMonitor from "components/live-dashboard/stream-monitor";
import Loading from "components/loading/loading";
import { useLiveUser } from "hooks/useLiveUser";
import { useEffect } from "react";
import { ScrollView, useWindowDimensions } from "react-native";
import { useStore } from "store";
import { useIsReady, useStreamplaceUrl, useUserProfile } from "store/hooks";

type DesktopWindow = Window & {
  SP_ELECTRON?: { app?: { focus(): Promise<void> } };
};

function DesktopInner() {
  const { theme } = useTheme();
  const isLive = useLiveUser();
  const profile = useUserProfile();
  const logout = useStore((state) => state.logout);
  const { width } = useWindowDimensions();
  const wide = width >= breakpoints.lg;

  const panel = (
    <View style={{ gap: theme.spacing[6] }}>
      <Text size="xl">Streamplace Desktop</Text>
      <View
        style={{
          flexDirection: "row",
          alignItems: "center",
          justifyContent: "space-between",
          gap: theme.spacing[3],
        }}
      >
        <Text color="muted">Signed in as @{profile?.handle}</Text>
        <Button
          variant="secondary"
          width="min"
          testID="desktop-logout"
          onPress={() => logout()}
        >
          Log out
        </Button>
      </View>
      <ForwardingCard />
      <ObsCard />
      <DiscordPresenceCard />
      <RenditionSettings />
      <StartupCard />
      <LogsCard />
    </View>
  );

  // One tree at every width, so resizing never remounts the settings. Wide:
  // the page is window-high and the settings column scrolls. Narrow: it all does.
  return (
    <ScrollView
      style={{ flex: 1, backgroundColor: theme.colors.surface0 }}
      contentContainerStyle={{
        flexDirection: wide ? "row" : "column",
        gap: theme.spacing[4],
        padding: theme.spacing[4],
        ...(wide && { height: "100%" }),
      }}
    >
      <View style={wide ? { flex: 2 } : { width: "100%", aspectRatio: 16 / 9 }}>
        <StreamMonitor
          isLive={isLive}
          userProfile={profile}
          offline={
            <View
              style={{
                flex: 1,
                alignItems: "center",
                justifyContent: "center",
              }}
              testID="desktop-offline"
            >
              <Text color="muted">Offline · start streaming in OBS</Text>
            </View>
          }
        />
      </View>
      <ScrollView style={wide ? { flex: 1 } : undefined}>{panel}</ScrollView>
    </ScrollView>
  );
}

/**
 * Streamplace Desktop's home: this node's configuration for the signed-in
 * streamer, and a preview of their stream.
 */
export default function Desktop() {
  const { theme } = useTheme();
  const isReady = useIsReady();
  const userProfile = useUserProfile();
  const openLoginModal = useStore((state) => state.openLoginModal);
  const showLoginModal = useStore((state) => state.showLoginModal);
  const hideSidebar = useStore((x) => x.setSidebarHidden);
  const showSidebar = useStore((x) => x.setSidebarUnhidden);
  const nodeURL = useStreamplaceUrl();
  const bridge =
    typeof window === "undefined"
      ? undefined
      : (window as DesktopWindow).SP_ELECTRON?.app;

  useEffect(() => {
    if (!bridge) return;
    const controller = new AbortController();
    let stopped = false;
    let timer: ReturnType<typeof setTimeout>;
    const poll = async () => {
      try {
        const response = await fetch(`${nodeURL}/api/desktop/obs-request`, {
          signal: controller.signal,
          cache: "no-store",
        });
        if (response.status === 200 && !stopped) {
          if (!userProfile) openLoginModal({ name: "Desktop" });
          await bridge.focus();
        }
      } catch (error) {
        if (!stopped) console.error("Could not check OBS request", error);
      }
      if (!stopped) timer = setTimeout(poll, 2000);
    };
    void poll();
    return () => {
      stopped = true;
      clearTimeout(timer);
      controller.abort();
    };
  }, [bridge, nodeURL, userProfile, openLoginModal]);

  // Desktop is the only screen, signed in or not; nothing to navigate to.
  useEffect(() => {
    hideSidebar();
    return () => showSidebar();
  }, [hideSidebar, showSidebar]);

  useEffect(() => {
    if (isReady && !userProfile) {
      openLoginModal({ name: "Desktop" });
    }
  }, [isReady, userProfile, openLoginModal]);

  let content: React.ReactNode;
  if (!isReady) {
    content = <Loading />;
  } else if (!userProfile) {
    // The login modal can be dismissed; keep a way back to it.
    content = (
      <View
        style={{
          flex: 1,
          alignItems: "center",
          justifyContent: "center",
          gap: theme.spacing[4],
          backgroundColor: theme.colors.surface0,
        }}
      >
        {!showLoginModal && (
          <>
            <Text size="lg">Log in to start streaming.</Text>
            <Button
              width="min"
              testID="desktop-login"
              onPress={() => openLoginModal({ name: "Desktop" })}
            >
              Log in
            </Button>
          </>
        )}
      </View>
    );
  } else {
    content = (
      <LivestreamProvider src={userProfile.did}>
        <PlayerProvider>
          <DesktopInner />
        </PlayerProvider>
      </LivestreamProvider>
    );
  }

  return (
    <View style={{ flex: 1, backgroundColor: theme.colors.surface0 }}>
      <DesktopTitleBar />
      <View style={{ flex: 1 }}>{content}</View>
    </View>
  );
}
