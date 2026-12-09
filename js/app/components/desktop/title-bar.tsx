import { Text, useTheme } from "@streamplace/components";
import { LogoMark } from "components/brand/logo";
import { useEffect } from "react";
import { Platform } from "react-native";

const TITLE_BAR_HEIGHT = 36;

interface WindowBridge {
  setTitleBarOverlay?: (opts: {
    color?: string;
    symbolColor?: string;
    height?: number;
  }) => Promise<void>;
}

type DesktopWindow = Window & {
  SP_ELECTRON?: {
    isElectron?: boolean;
    platform?: string;
    window?: WindowBridge;
  };
};

/** Custom draggable titlebar paired with Electron's window controls overlay. */
export function DesktopTitleBar() {
  const { theme } = useTheme();
  const electron =
    Platform.OS === "web" && typeof window !== "undefined"
      ? (window as DesktopWindow).SP_ELECTRON
      : undefined;

  useEffect(() => {
    electron?.window
      ?.setTitleBarOverlay?.({
        color: theme.colors.surface0,
        symbolColor: theme.colors.text1,
        height: TITLE_BAR_HEIGHT,
      })
      .catch((error) => {
        console.error("Couldn't sync titlebar overlay", error);
      });
  }, [electron, theme.colors.surface0, theme.colors.text1]);

  if (Platform.OS !== "web" || !electron?.isElectron) return null;

  const isMac = electron.platform === "darwin";

  return (
    <div
      data-testid="desktop-titlebar"
      ref={(el) => {
        el?.style.setProperty("-webkit-app-region", "drag");
      }}
      style={{
        height: TITLE_BAR_HEIGHT,
        flexShrink: 0,
        display: "flex",
        flexDirection: "row",
        alignItems: "center",
        justifyContent: isMac ? "center" : "flex-start",
        gap: theme.spacing[2],
        paddingLeft: isMac ? 80 : theme.spacing[3],
        paddingRight: isMac ? 80 : 140,
        backgroundColor: theme.colors.surface0,
        borderBottom: `1px solid ${theme.colors.borderSubtle}`,
        userSelect: "none",
        boxSizing: "border-box",
      }}
    >
      <LogoMark size={16} />
      <Text size="xs" color="muted" selectable={false} numberOfLines={1}>
        Streamplace Desktop
      </Text>
    </div>
  );
}
