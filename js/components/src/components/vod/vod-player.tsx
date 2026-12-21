import { useEffect, useRef } from "react";
import { View } from "react-native";
import { colors as tokensColors } from "../../lib/theme/tokens";
import { PlayerProvider } from "../../player-store/player-provider";
import { usePlayerStore } from "../../player-store/player-store";
import { useMuted, useSetMuted } from "../../streamplace-store";
import { CaptionOverlay } from "../captions/caption-overlay";
import { PlayerContextMenu } from "../mobile-player/ui/player-context-menu";
import Video from "../mobile-player/video";

export function VodPlayer({
  src,
  objectFit = "contain",
  embedded,
  muted: mutedProp,
  pictureInPictureEnabled,
  startTime,
  children,
}: {
  src: string;
  objectFit?: "contain" | "cover";
  embedded?: boolean;
  muted?: boolean;
  pictureInPictureEnabled?: boolean;
  /** Seconds into the VOD to start playback at (from a `?t=` URL param). */
  startTime?: number;
  children?: React.ReactNode;
}) {
  return (
    <PlayerProvider>
      <VodPlayerInner
        src={src}
        objectFit={objectFit}
        embedded={!!embedded}
        muted={mutedProp}
        pictureInPictureEnabled={pictureInPictureEnabled}
        startTime={startTime}
      >
        {children}
      </VodPlayerInner>
    </PlayerProvider>
  );
}

function VodPlayerInner({
  src,
  objectFit,
  embedded,
  muted: mutedProp,
  pictureInPictureEnabled,
  startTime,
  children,
}: {
  src: string;
  objectFit: "contain" | "cover";
  embedded: boolean;
  muted?: boolean;
  pictureInPictureEnabled?: boolean;
  startTime?: number;
  children?: React.ReactNode;
}) {
  const setSrc = usePlayerStore((x) => x.setSrc);
  const setMode = usePlayerStore((x) => x.setMode);
  const setEmbedded = usePlayerStore((x) => x.setEmbedded);
  const setStartTime = usePlayerStore((x) => x.setStartTime);
  const storeSrc = usePlayerStore((x) => x.src);

  const setMuted = useSetMuted();
  const muted = useMuted();

  useEffect(() => {
    setMode("vod");
    setSrc(src);
  }, [src, setMode, setSrc]);

  useEffect(() => {
    setStartTime(startTime ?? null);
  }, [startTime, setStartTime]);

  useEffect(() => {
    setEmbedded(embedded);
  }, [embedded, setEmbedded]);

  useEffect(() => {
    if (mutedProp !== undefined) {
      let wasMuted: boolean | null = muted;
      setTimeout(() => setMuted(mutedProp), 200);
      return () => {
        if (wasMuted !== null) setMuted(wasMuted);
      };
    }
  }, [mutedProp]);

  const containerRef = useRef<any>(null);

  return (
    <View
      ref={containerRef}
      style={{
        width: "100%",
        height: "100%",
        backgroundColor: tokensColors.black,
      }}
    >
      {storeSrc === src ? (
        <Video
          objectFit={objectFit}
          pictureInPictureEnabled={pictureInPictureEnabled}
        />
      ) : null}
      {storeSrc === src ? <CaptionOverlay /> : null}
      {children}
      <PlayerContextMenu containerRef={containerRef} />
    </View>
  );
}
