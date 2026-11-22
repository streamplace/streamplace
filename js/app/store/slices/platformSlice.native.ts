import {
  AuthorizationStatus,
  getInitialNotification,
  getMessaging,
  getToken,
  onMessage,
  onNotificationOpenedApp,
  onTokenRefresh,
  requestPermission,
  setBackgroundMessageHandler,
  subscribeToTopic,
} from "@react-native-firebase/messaging";
import Constants from "expo-constants";
import { openAuthSessionAsync } from "expo-web-browser";
import { getNativeOAuthRedirectUrl } from "features/bluesky/oauthCallback";
import { PermissionsAndroid, Platform } from "react-native";
import { AppStore } from "store";
import { StateCreator } from "zustand";

export interface PlatformSlice {
  status: "idle" | "loading" | "failed";
  notificationToken: string | null;
  notificationDestination: string | null;
  // actions
  handleNotification: (payload?: { [key: string]: string | object }) => void;
  clearNotificationDestination: () => void;
  openLoginLink: (url: string) => Promise<void>;
  initPushNotifications: () => Promise<void>;
  registerNotificationToken: () => Promise<void>;
  // web-only actions; no-ops on native. Present so the shared PlatformSlice
  // type is identical across platforms and the settings toggle can call
  // them unconditionally.
  enableWebNotifications: () => Promise<NotificationPermission>;
  disableWebNotifications: () => Promise<void>;
  webNotificationPermission: () => NotificationPermission;
}

const checkApplicationPermission = async () => {
  if (Platform.OS === "android") {
    try {
      await PermissionsAndroid.request(
        PermissionsAndroid.PERMISSIONS.POST_NOTIFICATIONS,
      );
    } catch (error) {
      console.log("error getting notifications ", error);
    }
  }
};

export const createPlatformSlice: StateCreator<
  AppStore,
  [],
  [],
  PlatformSlice
> = (set, get) => ({
  status: "idle",
  notificationToken: null,
  notificationDestination: null,
  handleNotification: (payload) => {
    if (!payload) return;
    if (typeof payload.path !== "string") return;
    set({ notificationDestination: payload.path });
  },
  clearNotificationDestination: () => {
    set({ notificationDestination: null });
  },
  openLoginLink: async (url: string) => {
    set({ status: "loading" });
    try {
      const redirectUrl = getNativeOAuthRedirectUrl(
        Constants.expoConfig?.scheme,
      );
      // Expo 58's proxy task can reopen a stale Custom Tab after cancellation.
      // Keep the direct-launch behavior used before the native upgrade.
      const res = await openAuthSessionAsync(url, redirectUrl, {
        useProxyActivity: false,
      });
      set({ status: "idle" });
      if (res.type === "success") {
        await get().oauthCallback(res.url);
      }
    } catch (error) {
      set({ status: "failed" });
    }
  },
  initPushNotifications: async () => {
    try {
      const msg = getMessaging();

      // Handle background messages (when app is backgrounded)
      setBackgroundMessageHandler(msg, async (remoteMessage) => {
        console.log("Message handled in the background!", remoteMessage);
      });

      // Request runtime permission on Android (POST_NOTIFICATIONS)
      await checkApplicationPermission();

      // Request notification permission from the OS
      const authorizationStatus = await requestPermission(msg);

      if (authorizationStatus === AuthorizationStatus.AUTHORIZED) {
        console.log("User has notification permissions enabled.");
      } else if (authorizationStatus === AuthorizationStatus.PROVISIONAL) {
        console.log("User has provisional notification permissions.");
      } else {
        console.log("User has notification permissions disabled");
      }

      // Fetch device token
      const token = await getToken(msg);
      if (token) {
        set({ notificationToken: token });
        console.log("Notification token acquired:", token);
      } else {
        console.warn("Failed to acquire notification token");
      }

      // FCM rotates tokens periodically. Keep the store in sync so the
      // registration effect re-runs and re-registers the new token, otherwise
      // a rotated token never reaches the server until the next cold start.
      onTokenRefresh(msg, (refreshed) => {
        console.log("Notification token refreshed");
        set({ notificationToken: refreshed });
      });

      // Subscribe to topic(s) if desired
      subscribeToTopic(msg, "live")
        .then(() => console.log("Subscribed to live!"))
        .catch((e) => console.warn("Failed to subscribe to live topic", e));

      // Foreground message handler
      onMessage(msg, (remoteMessage) => {
        console.log("Foreground message:", remoteMessage);
        // Could surface an in-app notification or toast here
      });

      // User tapped a notification while app was in background/foreground
      onNotificationOpenedApp(msg, (remoteMessage) => {
        console.log(
          "App opened by notification while in background/foreground:",
          remoteMessage,
        );
        try {
          // route to the destination encoded in notification payload
          const data = remoteMessage?.data;
          if (data) {
            get().handleNotification(data as any);
          }
        } catch (e) {
          console.error("handleNotification error", e);
        }
      });

      // App opened from quit state by a notification
      try {
        const initial = await getInitialNotification(msg);
        if (initial) {
          console.log("App opened by notification from closed state:", initial);
          const data = initial?.data;
          if (data) {
            get().handleNotification(data as any);
          }
        }
      } catch (e) {
        console.warn("getInitialNotification error", e);
      }

      return;
    } catch (e) {
      console.log("initPushNotifications error", e);
    }
  },
  registerNotificationToken: async () => {
    try {
      // Ensure configured base URL is present
      if (typeof process.env.EXPO_PUBLIC_STREAMPLACE_URL !== "string") {
        console.log("process.env.EXPO_PUBLIC_STREAMPLACE_URL undefined!");
        return;
      }

      // The store is flat (slices are spread, not namespaced), so read these
      // directly off get(). The previous get().platform / get().bluesky access
      // was always undefined, which meant token was undefined and this threw
      // before ever registering anything.
      const { notificationToken, oauthSession } = get();

      const token = notificationToken;
      if (!token) {
        console.log("No notification token to register yet");
        return;
      }

      const body: { token: string; type: string; repoDID?: string } = {
        token,
        type: "firebase",
      };

      const did = oauthSession?.did;
      if (did) {
        body.repoDID = did;
      }

      try {
        const res = await fetch(
          `${process.env.EXPO_PUBLIC_STREAMPLACE_URL}/api/notification`,
          {
            method: "POST",
            headers: {
              "content-type": "application/json",
            },
            body: JSON.stringify(body),
          },
        );
        console.log("registerNotificationToken status:", res.status);
      } catch (e) {
        console.log("Error registering notification token:", e);
      }
    } catch (e) {
      console.error("registerNotificationToken error", e);
    }
  },
  enableWebNotifications: async () => {
    // web-only; native uses FCM via initPushNotifications
    return "denied";
  },
  disableWebNotifications: async () => {
    // web-only
  },
  webNotificationPermission: () => {
    return "denied";
  },
});
