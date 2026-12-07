import { Button } from "@streamplace/components";
import { useEffect } from "react";
import { Platform, View } from "react-native";

// Reverse-DNS custom URL scheme (e.g. tv.aquareum, tv.aquareum.dev); rejects
// script/web schemes and any characters outside RFC 3986 scheme syntax.
const APP_SCHEME_RE = /^[a-zA-Z][a-zA-Z0-9+-]*(?:\.[a-zA-Z0-9+-]+)+$/;

export default function AppReturnScreen({ route }) {
  const rawScheme = route.params?.scheme;
  const scheme =
    typeof rawScheme === "string" && APP_SCHEME_RE.test(rawScheme)
      ? rawScheme
      : null;

  useEffect(() => {
    if (
      Platform.OS === "web" &&
      scheme &&
      typeof window !== "undefined" &&
      window.location.search
    ) {
      window.location.replace(`${scheme}:/${window.location.search}`);
    }
  }, [scheme]);
  return (
    <View
      style={[
        { flex: 1 },
        { alignItems: "center" },
        { justifyContent: "center" },
      ]}
    >
      <Button
        size="lg"
        width="min"
        disabled={!scheme}
        onPress={() => {
          if (scheme) {
            window.location.href = `${scheme}:/${window.location.search}`;
          }
        }}
      >
        Complete login
      </Button>
    </View>
  );
}
