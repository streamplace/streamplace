import {
  MenuContainer,
  MenuGroup,
  MenuLabel,
  useToast,
} from "@streamplace/components";
import { SettingToggle } from "components/settings/components/setting-toggle";
import { useEffect, useState } from "react";

interface StartupBridge {
  getStartOnBoot?: () => Promise<boolean>;
  setStartOnBoot?: (enabled: boolean) => Promise<boolean>;
}

type DesktopWindow = Window & { SP_ELECTRON?: { app?: StartupBridge } };

/** Configures whether Streamplace Desktop launches hidden in the tray at login. */
export function StartupCard() {
  const toast = useToast();
  const bridge =
    typeof window === "undefined"
      ? undefined
      : (window as DesktopWindow).SP_ELECTRON?.app;
  const [enabled, setEnabled] = useState(false);
  const [loaded, setLoaded] = useState(false);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    if (!bridge?.getStartOnBoot) return;
    let active = true;
    bridge
      .getStartOnBoot()
      .then((value) => {
        if (!active) return;
        setEnabled(Boolean(value));
        setLoaded(true);
      })
      .catch((error) => {
        console.error("Couldn't read start-on-boot setting", error);
        if (active) setLoaded(true);
      });
    return () => {
      active = false;
    };
  }, [bridge]);

  if (!bridge?.getStartOnBoot || !bridge?.setStartOnBoot) return null;

  const toggle = async (next: boolean) => {
    if (!bridge.setStartOnBoot) return;
    setBusy(true);
    try {
      const updated = await bridge.setStartOnBoot(next);
      setEnabled(Boolean(updated));
    } catch (error) {
      toast.show(
        "Startup",
        error instanceof Error
          ? error.message
          : "Couldn't update start on boot.",
        { variant: "error" },
      );
    } finally {
      setBusy(false);
    }
  };

  return (
    <MenuContainer>
      <MenuLabel>Startup</MenuLabel>
      <MenuGroup>
        <SettingToggle
          title="Start on boot"
          description="Launch Streamplace Desktop hidden in the system tray when you sign in."
          value={enabled}
          onValueChange={toggle}
          disabled={!loaded || busy}
          testID="desktop-start-on-boot"
        />
      </MenuGroup>
    </MenuContainer>
  );
}
