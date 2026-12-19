import React, { useEffect, useRef, useState } from "react";
import { Platform } from "react-native";
import { PlayerProtocol, PlayerStatus, usePlayerStore } from "../..";

export default function VideoRetry(props: { children: React.ReactNode }) {
  const retryTimeoutRef = useRef<NodeJS.Timeout | null>(null);
  const [retries, setRetries] = useState(0);
  const playing = usePlayerStore((x) => x.status === PlayerStatus.PLAYING);
  const mode = usePlayerStore((x) => x.mode);
  const protocol = usePlayerStore((x) => x.protocol);
  const status = usePlayerStore((x) => x.status);
  // Evicted by a newer owner session: no video and no retries until "Play here".
  const elsewhere = usePlayerStore((x) => x.playbackStartedElsewhere);
  // Web HLSPlayer self-recovers without remounting (which would drop DVR seek position);
  // native HLS players don't, so they keep VideoRetry.
  const selfManaged =
    mode === "vod" ||
    elsewhere ||
    (Platform.OS === "web" && protocol === PlayerProtocol.HLS);
  const paused = status === PlayerStatus.PAUSE;
  const [lastChange, setLastChange] = useState(Date.now());
  const [tick, setTick] = useState(0);

  useEffect(() => {
    setLastChange(Date.now());
  }, [status]);

  useEffect(() => {
    if (selfManaged || paused) return;
    if (!playing) {
      const handle = setInterval(() => {
        setTick(Date.now());
      }, 1000);
      return () => clearInterval(handle);
    }
  }, [setTick, playing, paused, selfManaged]);

  const stalledFor5sec =
    !selfManaged && !playing && !paused && tick - lastChange > 5000;

  useEffect(() => {
    if (stalledFor5sec) {
      console.log("Stalled for 5 seconds, retrying...");
      setRetries((r) => r + 1);
    }
  }, [stalledFor5sec]);

  useEffect(() => {
    if (selfManaged || paused) return;
    if (!playing) {
      const doRetry = () => {
        console.log("Retrying video playback...");
        setRetries((prevRetries) => prevRetries + 1);
      };
      const jitter = 2000 + Math.random() * 1500;
      retryTimeoutRef.current = setTimeout(doRetry, jitter);
    }

    return () => {
      if (retryTimeoutRef.current) {
        console.log("Clearing retry timeout");
        clearTimeout(retryTimeoutRef.current);
        retryTimeoutRef.current = null;
      }
    };
  }, [!playing, paused, selfManaged]);

  if (elsewhere) return null;
  return <React.Fragment key={retries}>{props.children}</React.Fragment>;
}
