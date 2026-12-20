import { useRoute } from "@react-navigation/native";
import {
  LivestreamProvider,
  PlayerProvider,
  StreamNotificationProvider,
  useLivestreamStore,
  usePinnedComment,
} from "@streamplace/components";
import BentoGrid from "components/live-dashboard/bento-grid";
import Loading from "components/loading/loading";
import { VideoElementProvider } from "contexts/VideoElementContext";
import { useLiveUser } from "hooks/useLiveUser";
import { useCallback, useEffect, useState } from "react";
import { Platform, StyleSheet, View } from "react-native";
import { SafeAreaView } from "react-native-screens/experimental";
import { useStore } from "store";
import { useIsReady, useUserProfile } from "store/hooks";

const DashboardFrame = Platform.OS === "web" ? View : SafeAreaView;

export default function LiveDashboard() {
  const isReady = useIsReady();
  const userProfile = useUserProfile();
  const isLive = useLiveUser();
  const openLoginModal = useStore((state) => state.openLoginModal);
  const route = useRoute();
  const [videoElement, setVideoElement] = useState<HTMLVideoElement | null>(
    null,
  );

  const videoRef = useCallback((node: HTMLVideoElement | null) => {
    if (node !== null) {
      setVideoElement(node);
    }
  }, []);

  useEffect(() => {
    if (isReady && !userProfile) {
      openLoginModal({ name: route.name, params: route.params });
    }
  }, [isReady, userProfile, openLoginModal, route.name, route.params]);

  if (!isReady) {
    return <Loading />;
  }

  if (!userProfile) {
    return <Loading />;
  }

  return (
    <LivestreamProvider src={userProfile.did}>
      <VideoElementProvider videoElement={videoElement}>
        <PlayerProvider>
          <DashboardFrame
            style={styles.fill}
            {...(Platform.OS !== "web" && {
              edges: { top: true, bottom: true, left: true, right: true },
            })}
          >
            <View style={styles.fill}>
              <BentoGrid isLive={isLive} videoRef={videoRef} />
              <DashboardNotifications />
            </View>
          </DashboardFrame>
        </PlayerProvider>
      </VideoElementProvider>
    </LivestreamProvider>
  );
}

function DashboardNotifications() {
  const activeTeleport = useLivestreamStore((s) => s.activeTeleport);
  const pinnedComment = usePinnedComment();
  const notificationIds: string[] = [];
  if (activeTeleport) notificationIds.push("teleport");
  if (pinnedComment) notificationIds.push("pinned-comment");
  if (notificationIds.length === 0) return null;

  return (
    <View style={[StyleSheet.absoluteFill, { pointerEvents: "box-none" }]}>
      <StreamNotificationProvider notificationIds={notificationIds} />
    </View>
  );
}

const styles = StyleSheet.create({
  fill: { flex: 1 },
});
