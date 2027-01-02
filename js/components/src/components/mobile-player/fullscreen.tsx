import { useEffect, useRef } from "react";
import type { ViewInstance } from "react-native";
import {
  DanmuOverlay,
  getFirstPlayerID,
  useDanmuEnabled,
  useDanmuLaneCount,
  useDanmuMaxMessages,
  useDanmuOpacity,
  useDanmuSpeed,
  usePlayerStore,
} from "../..";
import { View } from "../../components/ui";
import { CaptionOverlay } from "../captions/caption-overlay";
import { usePlaybackSession } from "./playback-session";
import { AudioOnlyOverlay } from "./ui/audio-only-overlay";
import { PlaybackElsewhereOverlay } from "./ui/playback-elsewhere";
import { PlayerContextMenu } from "./ui/player-context-menu";
import Video from "./video";
import { HostedVideo } from "./video-host";
import VideoRetry from "./video-retry";

export function Fullscreen(props: {
  src: string;
  children?: React.ReactNode;
  objectFit?: "contain" | "cover";
  pictureInPictureEnabled?: boolean;
}) {
  const playerId = getFirstPlayerID();
  const protocol = usePlayerStore((x) => x.protocol, playerId);
  const fullscreen = usePlayerStore((x) => x.fullscreen, playerId);
  const setFullscreen = usePlayerStore((x) => x.setFullscreen, playerId);

  const danmuEnabled = useDanmuEnabled();
  const danmuOpacity = useDanmuOpacity();
  const danmuSpeed = useDanmuSpeed();
  const danmuLaneCount = useDanmuLaneCount();
  const danmuMaxMessages = useDanmuMaxMessages();

  const divRef = useRef<ViewInstance>(null);
  const videoRef = useRef<HTMLVideoElement | null>(null);
  // iPhone Safari has no Element.requestFullscreen, only the video
  // element's own webkitEnterFullscreen; the store holds that element.
  const storeVideoRef = usePlayerStore((x) => x.videoRef, playerId);
  const videoElement = (): HTMLVideoElement | null => {
    if (videoRef.current) return videoRef.current;
    if (storeVideoRef && typeof storeVideoRef !== "function") {
      return storeVideoRef.current ?? null;
    }
    return null;
  };

  useEffect(() => {
    if (!divRef.current) {
      return;
    }
    (async () => {
      if (fullscreen && !document.fullscreenElement) {
        try {
          const div = divRef.current as unknown as HTMLDivElement;
          if (typeof div.requestFullscreen === "function") {
            await div.requestFullscreen();
          } else if (videoElement()) {
            const v = videoElement() as any;
            if (typeof v.webkitEnterFullscreen === "function") {
              await v.webkitEnterFullscreen();
            } else if (typeof v.requestFullscreen === "function") {
              await v.requestFullscreen();
            }
          }
          setFullscreen(true);
        } catch (e) {
          console.error("fullscreen failed", e.message);
        }
      }
      if (!fullscreen) {
        if (document.fullscreenElement) {
          try {
            await document.exitFullscreen();
          } catch (e) {
            console.error("fullscreen exit failed", e.message);
          }
        }
        setFullscreen(false);
      }
    })();
  }, [fullscreen, protocol]);

  useEffect(() => {
    const listener = () => {
      setFullscreen(!!document.fullscreenElement);
    };
    document.addEventListener("fullscreenchange", listener);
    document.addEventListener("webkitfullscreenchange", listener);
    return () => {
      document.removeEventListener("fullscreenchange", listener);
      document.removeEventListener("webkitfullscreenchange", listener);
    };
  }, []);

  // iPhone Safari goes fullscreen on the video element itself, and reports
  // it with the video's own webkit events rather than document.fullscreen*;
  // without these the store still says "fullscreen" after the viewer swipes
  // out, and the button needs a second tap to work again.
  useEffect(() => {
    const v = videoElement();
    if (!v) return;
    const began = () => setFullscreen(true);
    const ended = () => setFullscreen(false);
    v.addEventListener("webkitbeginfullscreen", began);
    v.addEventListener("webkitendfullscreen", ended);
    return () => {
      v.removeEventListener("webkitbeginfullscreen", began);
      v.removeEventListener("webkitendfullscreen", ended);
    };
  }, [storeVideoRef, props.src]);

  return (
    <View
      ref={divRef}
      style={{ width: "100%", height: "100%", overflow: "hidden" }}
    >
      <HostedVideo>
        <VideoSource src={props.src} />
        <VideoRetry>
          <Video
            objectFit={props.objectFit}
            pictureInPictureEnabled={props.pictureInPictureEnabled}
          />
        </VideoRetry>
      </HostedVideo>
      <AudioOnlyOverlay />
      <DanmuOverlay
        enabled={danmuEnabled}
        opacity={danmuOpacity}
        speed={danmuSpeed}
        laneCount={danmuLaneCount}
        maxMessages={danmuMaxMessages}
      />
      <CaptionOverlay />
      {props.children}
      <PlaybackElsewhereOverlay />
      <PlayerContextMenu containerRef={divRef} />
    </View>
  );
}

// Hosted with the video, so a layout change that remounts this Fullscreen
// doesn't reset the video's state: its source (the streamer's playback
// session is part of the URL), or a failed autoplay, which the surviving
// video doesn't retry and only the play button can recover from.
function VideoSource(props: { src: string }) {
  const setSrc = usePlayerStore((x) => x.setSrc);
  const setAutoplayFailed = usePlayerStore((x) => x.setAutoplayFailed);
  useEffect(() => {
    setSrc(props.src);
    setAutoplayFailed(false);
  }, [props.src]);
  usePlaybackSession(props.src);
  return null;
}
