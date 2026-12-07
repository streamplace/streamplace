import { Button } from "@streamplace/components";
import { useEffect } from "react";
import { Platform, View } from "react-native";

export default function AppReturnScreen({ route }) {
  const scheme = route.params?.scheme;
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
        onPress={() => {
          document.location.href = `${scheme}:/${document.location.search}`;
        }}
      >
        Complete login
      </Button>
    </View>
  );
}
