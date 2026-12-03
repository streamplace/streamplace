import {
  MenuContainer,
  MenuGroup,
  MenuLabel,
  storage,
} from "@streamplace/components";
import { SettingToggle } from "components/settings/components/setting-toggle";
import { useEffect, useState } from "react";
import { useOAuthSession } from "store/hooks";

const ENABLED_KEY = "desktopDiscordPresence";

interface DiscordBridge {
  update(presence: { enabled: boolean; did?: string }): Promise<void>;
}

type DesktopWindow = Window & {
  SP_ELECTRON?: { discord?: DiscordBridge };
};

/** Publishes this account's live stream to Discord while it is live. */
export function DiscordPresenceCard() {
  const bridge =
    typeof window === "undefined"
      ? undefined
      : (window as DesktopWindow).SP_ELECTRON?.discord;
  const session = useOAuthSession();
  const did = session?.did;
  const [enabled, setEnabled] = useState(false);
  const [loaded, setLoaded] = useState(false);

  useEffect(() => {
    let active = true;
    storage
      .getItem(ENABLED_KEY)
      .then((stored) => {
        if (!active) return;
        setEnabled(stored === "true");
        setLoaded(true);
      })
      .catch((error) => {
        console.error("Couldn't load the Discord presence setting", error);
        if (active) setLoaded(true);
      });
    return () => {
      active = false;
    };
  }, []);

  useEffect(() => {
    if (!loaded) return;
    storage
      .setItem(ENABLED_KEY, String(enabled))
      .catch((error) =>
        console.error("Couldn't save the Discord presence setting", error),
      );
  }, [enabled, loaded]);

  useEffect(() => {
    if (!bridge || !loaded) return;
    bridge
      .update({ enabled, did })
      .catch((error) => console.error("Discord presence failed", error));
  }, [bridge, loaded, enabled, did]);

  useEffect(() => {
    if (!bridge) return;
    return () => {
      bridge
        .update({ enabled: false })
        .catch((error) => console.error("Discord presence failed", error));
    };
  }, [bridge]);

  if (!bridge) return null;

  return (
    <MenuContainer>
      <MenuLabel>Discord</MenuLabel>
      <MenuGroup>
        <SettingToggle
          title="Rich presence"
          description="Show 🔴LIVE and your stream link while you're live."
          value={enabled}
          onValueChange={setEnabled}
          testID="desktop-discord-presence"
        />
      </MenuGroup>
    </MenuContainer>
  );
}
