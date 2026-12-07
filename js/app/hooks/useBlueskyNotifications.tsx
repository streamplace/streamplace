import { useToast } from "@streamplace/components";
import { CircleX } from "lucide-react-native";
import { useEffect, useRef } from "react";
import { Platform } from "react-native";
import { useStore } from "../store";

function titleCase(str: string) {
  return str
    .split(" ")
    .map((word) => word.charAt(0).toUpperCase() + word.slice(1))
    .join(" ");
}

/**
 * hook to listen for bluesky notifications and display them as toasts
 * call this hook once at the app level
 */
export function useBlueskyNotifications() {
  let toast = useToast();
  const notification = useStore((state) => state.notification);
  const clearNotification = useStore((state) => state.clearNotification);
  const authStatus = useStore((state) => state.authStatus);
  const loginLoading = useStore((state) => state.loginState.loading);
  const lastErrorToastIdRef = useRef<string | null>(null);

  // Dismiss any stale login error toast as soon as a new login starts or succeeds.
  useEffect(() => {
    if (
      (authStatus === "loggedIn" || loginLoading) &&
      lastErrorToastIdRef.current
    ) {
      toast.hide(lastErrorToastIdRef.current);
      lastErrorToastIdRef.current = null;
    }
  }, [authStatus, loginLoading]);

  useEffect(() => {
    if (notification) {
      let toastId: string;
      // if it's a missing params notification, we'll want to parse the message properly
      // e.g. Missing params, got: https://iori.kiryu.cloud/login?error=authorize_failed&error_description=code%3D400%2C+message%3Dfailed+to+resolve+handle+%27https%3A%2F%2Fselfhosted.social%27%3A+handle+syntax+didn%27t+validate+via+regex%3A+https%3A%2F%2Fselfhosted.social
      if (notification.message.startsWith("Missing params, got")) {
        const urlPart = notification.message.replace(
          "Missing params, got: ",
          "",
        );
        try {
          const url = new URL(urlPart);
          const error = url.searchParams.get("error") || "Unknown error";
          const errorDescription =
            url.searchParams.get("error_description") || "No description";
          toastId = toast.show(
            notification.type === "success"
              ? "Congrats!"
              : "Login issue: " + titleCase(error.replace("_", " ")),
            `${decodeURIComponent(errorDescription)}`,
            {
              duration: 8,
              variant: notification.type,
              actionLabel: Platform.OS === "web" ? "Copy message" : undefined,
              iconLeft: CircleX,
              onAction:
                Platform.OS === "web"
                  ? () => {
                      navigator.clipboard.writeText(
                        `${error}: ${decodeURIComponent(errorDescription)}`,
                      );
                    }
                  : undefined,
            },
          );
        } catch (e) {
          // fallback if URL parsing fails
          toastId = toast.show(
            notification.type === "success"
              ? "Congrats!"
              : "An issue occured when logging in",
            notification.message,
            {
              duration: 8,
              variant: notification.type,
              actionLabel: Platform.OS === "web" ? "Copy message" : undefined,
              onAction:
                Platform.OS === "web"
                  ? () => {
                      navigator.clipboard.writeText(notification.message);
                    }
                  : undefined,
            },
          );
        }
      } else {
        toastId = toast.show(
          notification.type === "success"
            ? "Congrats!"
            : "An issue occured when logging in",
          notification.message,
          {
            duration: 8,
            variant: notification.type,
            actionLabel: Platform.OS === "web" ? "Copy message" : undefined,
            onAction:
              Platform.OS === "web"
                ? () => {
                    navigator.clipboard.writeText(notification.message);
                  }
                : undefined,
          },
        );
      }
      if (notification.type === "error") {
        lastErrorToastIdRef.current = toastId;
      }
      // clears the notification in the store after showing
      clearNotification();
    }
  }, [notification, clearNotification]);
}
