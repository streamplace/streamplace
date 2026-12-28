import { LinkingOptions } from "@react-navigation/native";
import { VideoHostProvider } from "@streamplace/components";
import React, { useEffect } from "react";
import { SafeAreaProvider } from "react-native-safe-area-context";
import SharedProvider from "./provider.shared";

// Without initial metrics the first frame is blank while the provider measures.
const initialMetrics = {
  insets: { top: 0, right: 0, bottom: 0, left: 0 },
  frame: { x: 0, y: 0, width: window.innerWidth, height: window.innerHeight },
};

export default function Provider({
  children,
  linking,
}: {
  children: React.ReactNode;
  linking: LinkingOptions<ReactNavigation.RootParamList>;
}) {
  useEffect(() => {
    // atproto requires 127.0.0.1 rather than localhost
    const u = new URL(document.location.href);
    if (u.hostname === "localhost") {
      u.hostname = "127.0.0.1";
      document.location.href = u.toString();
    }
  }, []);
  return (
    <SafeAreaProvider initialMetrics={initialMetrics}>
      <SharedProvider linking={linking}>
        {/* Owns players' <video> elements so a layout change doesn't reload them. */}
        <VideoHostProvider>{children}</VideoHostProvider>
      </SharedProvider>
    </SafeAreaProvider>
  );
}
