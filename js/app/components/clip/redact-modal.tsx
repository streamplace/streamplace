import {
  Admonition,
  Button,
  DialogFooter,
  getFirstPlayerID,
  getPlayerStoreById,
  IconButton,
  PlayerStatus,
  ResponsiveDialog,
  SegmentedTabs,
  Text,
  toast,
  useDID,
  useLivestreamStore,
  useMuted,
  usePlayerStore,
  useSetMuted,
  useStreamplaceStore,
  useTheme,
  useUrl,
} from "@streamplace/components";
import type { VodStoryboard } from "@streamplace/components/src/components/mobile-player/ui/seek-bar";
import {
  borderRadius,
  colors,
  scrims,
  spacing,
  tabularNums,
  touchTargets,
} from "@streamplace/components/src/lib/theme/tokens";
import { usePDSAgent } from "@streamplace/components/src/streamplace-store/xrpc";
import { getSyncedDate } from "@streamplace/components/src/time-sync";
import { VideoContext } from "@streamplace/components/src/video-store/context";
import { useVideoStoreOptional } from "@streamplace/components/src/video-store/video-store";
import {
  Check,
  Eraser,
  Pause,
  Play,
  RefreshCw,
  Volume2,
  VolumeX,
} from "lucide-react-native";
import { useCallback, useContext, useEffect, useRef, useState } from "react";
import { ActivityIndicator, Platform, Pressable, View } from "react-native";
import { place } from "streamplace";
import { bytesToPlayableUri, type TempPlayableFile } from "./clip-file";
import {
  clampInPoint,
  clampOutPoint,
  computeInitialBounds,
  formatClipSpan,
  formatClipTimestamp,
  LIVE_BUFFER_SECONDS,
  type LiveClipSegment,
  parseClipSegmentsHeader,
  resolveLiveClipRange,
} from "./clip-math";
import { ClipPreview } from "./clip-preview";
import type { ClipPreviewSource } from "./clip-preview-types";
import { ClipTrimmer } from "./clip-trimmer";

type RedactMode = "both" | "audio" | "video";

const REDACT_MODE_DESCRIPTIONS: Record<RedactMode, string> = {
  both: "Permanently excises video and audio in this range (jump-cut). Clips wholly inside this range become unavailable; later clips keep their timestamps.",
  audio:
    "Permanently replaces all audio tracks in this range with silence while keeping video intact. Ripples out to all clips.",
  video:
    "Permanently replaces video frames in this range with black frames while keeping audio intact. Ripples out to all clips.",
};

export function RedactModal() {
  const { theme } = useTheme();
  const nodeUrl = useUrl();

  const playerStore = getPlayerStoreById(getFirstPlayerID());
  const open = usePlayerStore((x) => x.redactModalOpen);
  const setOpen = usePlayerStore((x) => x.setRedactModalOpen);
  const mode = usePlayerStore((x) => x.mode);
  const src = usePlayerStore((x) => x.src);
  const mainDuration = usePlayerStore((x) => x.duration);
  const mainStatus = usePlayerStore((x) => x.status);
  const toggleMainPlayPause = usePlayerStore((x) => x.togglePlayPause);
  const fullscreen = usePlayerStore((x) => x.fullscreen);
  const setFullscreen = usePlayerStore((x) => x.setFullscreen);
  const mainMuted = useMuted();
  const setMainMuted = useSetMuted();
  const mainMutedRef = useRef(mainMuted);
  mainMutedRef.current = mainMuted;

  const oauthSession = useStreamplaceStore((x) => x.oauthSession);
  const agent = usePDSAgent();
  const callerDid = useDID();

  const streamProfile = useLivestreamStore((x) => x.profile);
  const videoCtx = useContext(VideoContext);
  const videoView = useVideoStoreOptional((x) => x.video);
  const videoAturi = useVideoStoreOptional((x) => x.aturi);

  const isLoggedIn = Boolean(oauthSession && callerDid && agent);

  const [previewSource, setPreviewSource] = useState<ClipPreviewSource | null>(
    null,
  );
  const [previewLoading, setPreviewLoading] = useState(false);
  const [previewError, setPreviewError] = useState<string | null>(null);
  const [duration, setDuration] = useState(0);
  const [inTime, setInTime] = useState(0);
  const [outTime, setOutTime] = useState(0);
  const [playheadTime, setPlayheadTime] = useState(0);
  const [scrubbingTime, setScrubbingTime] = useState<number | null>(null);
  const [seekTrigger, setSeekTrigger] = useState<{
    time: number;
    seq: number;
  } | null>(null);
  const [playing, setPlaying] = useState(true);
  const [muted, setMuted] = useState(false);
  const [storyboard, setStoryboard] = useState<VodStoryboard | null>(null);

  const [liveWindowStartMs, setLiveWindowStartMs] = useState<number>(0);
  const [segmentStartsMs, setSegmentStartsMs] = useState<number[]>([]);
  const [clipSegments, setClipSegments] = useState<LiveClipSegment[]>([]);
  const [refreshNonce, setRefreshNonce] = useState(0);

  const [redactMode, setRedactMode] = useState<RedactMode>("both");
  const [confirming, setConfirming] = useState(false);
  const [isRedacting, setIsRedacting] = useState(false);
  const [actionError, setActionError] = useState<string | null>(null);
  const [redactedCount, setRedactedCount] = useState<number | null>(null);

  const tempFileRef = useRef<TempPlayableFile | null>(null);
  const boundsInitializedRef = useRef(false);
  const openSnapshotPlayTimeRef = useRef(0);

  const videoRecord = videoView?.record as place.stream.video.Main | undefined;

  const cleanupTempFile = useCallback(() => {
    if (tempFileRef.current) {
      tempFileRef.current.cleanup();
      tempFileRef.current = null;
    }
  }, []);

  useEffect(() => {
    return () => {
      cleanupTempFile();
    };
  }, [cleanupTempFile]);

  useEffect(() => {
    if (!open) {
      cleanupTempFile();
      setPreviewSource(null);
      setPreviewLoading(false);
      setDuration(0);
      setInTime(0);
      setOutTime(0);
      setPlayheadTime(0);
      setLiveWindowStartMs(0);
      setSegmentStartsMs([]);
      setClipSegments([]);
      setActionError(null);
      setPreviewError(null);
      setConfirming(false);
      setRedactedCount(null);
      boundsInitializedRef.current = false;
      return;
    }
    if (Platform.OS === "web" && fullscreen) {
      setFullscreen(false);
    }
    openSnapshotPlayTimeRef.current = playerStore.getState().playTime;
    boundsInitializedRef.current = false;
    setRedactMode("both");
    setConfirming(false);
    setRedactedCount(null);
    setPlaying(true);
    setScrubbingTime(null);
    setActionError(null);
  }, [open]);

  useEffect(() => {
    if (open && mode === "vod" && mainStatus === PlayerStatus.PLAYING) {
      toggleMainPlayPause();
    }
  }, [open, mode, mainStatus, toggleMainPlayPause]);

  useEffect(() => {
    if (!open || !isLoggedIn || mode !== "live") return;
    const shouldRestoreUnmuted = !mainMutedRef.current;
    if (shouldRestoreUnmuted) {
      setMainMuted(true);
    }
    return () => {
      if (shouldRestoreUnmuted) {
        setMainMuted(false);
      }
    };
  }, [open, isLoggedIn, mode, setMainMuted]);

  // Load VOD preview & storyboard.
  useEffect(() => {
    if (!open || !isLoggedIn || mode !== "vod") return;
    const targetUri = videoAturi || src;
    if (!targetUri || !targetUri.startsWith("at://")) {
      setPreviewError("No playable source video found to redact.");
      return;
    }
    setPreviewError(null);
    setPreviewLoading(true);
    const knownDuration =
      mainDuration > 0
        ? mainDuration
        : videoRecord?.durationMs
          ? videoRecord.durationMs / 1000
          : 0;
    if (knownDuration > 0) {
      const initial = computeInitialBounds(
        knownDuration,
        openSnapshotPlayTimeRef.current,
        "vod",
      );
      setDuration(knownDuration);
      setInTime(initial.inTime);
      setOutTime(initial.outTime);
      setPlayheadTime(initial.inTime);
      boundsInitializedRef.current = true;
    }
    setPreviewSource({
      type: "hls",
      uri: `${nodeUrl}/xrpc/place.stream.playback.getVideoPlaylist?uri=${encodeURIComponent(targetUri)}&ext=hls.m3u8`,
    });

    const ac = new AbortController();
    fetch(
      `${nodeUrl}/xrpc/place.stream.playback.getVideoStoryboard?uri=${encodeURIComponent(targetUri)}`,
      { signal: ac.signal },
    )
      .then((res) => (res.ok ? (res.json() as Promise<VodStoryboard>) : null))
      .then((sb) => {
        if (ac.signal.aborted || !sb || !Array.isArray(sb.sheets)) return;
        setStoryboard({
          ...sb,
          sheets: sb.sheets.map((s) => (s.startsWith("/") ? nodeUrl + s : s)),
        });
      })
      .catch(() => {
        if (!ac.signal.aborted) setStoryboard(null);
      });

    return () => ac.abort();
  }, [open, isLoggedIn, mode, videoAturi, src, nodeUrl]);

  // Load recent live DVR buffer MP4.
  useEffect(() => {
    if (!open || !isLoggedIn || mode !== "live" || !oauthSession) return;
    const streamerId = streamProfile?.did || src;
    if (!streamerId) {
      setPreviewError("No active stream to redact.");
      return;
    }

    let cancelled = false;
    cleanupTempFile();
    boundsInitializedRef.current = false;
    setDuration(0);
    setInTime(0);
    setOutTime(0);
    setPlayheadTime(0);
    setLiveWindowStartMs(0);
    setSegmentStartsMs([]);
    setClipSegments([]);
    setConfirming(false);
    setStoryboard(null);
    setPreviewError(null);
    setPreviewLoading(true);
    setPreviewSource(null);

    const nowDate = getSyncedDate();
    const playerSnapshot = playerStore.getState();
    const behindLiveSec =
      playerSnapshot.protocol === "hls" && playerSnapshot.duration > 0
        ? Math.max(0, playerSnapshot.duration - openSnapshotPlayTimeRef.current)
        : 0;
    const centerBehindSec = behindLiveSec > 10 ? behindLiveSec : 0;
    const endOffsetSec =
      centerBehindSec > 0
        ? Math.max(0, centerBehindSec - LIVE_BUFFER_SECONDS / 2)
        : 0;
    const endNow = new Date(nowDate.getTime() - endOffsetSec * 1000);
    const startWindow = new Date(endNow.getTime() - LIVE_BUFFER_SECONDS * 1000);

    const loadLiveBuffer = async () => {
      try {
        const clipPath = `/xrpc/place.stream.live.getClip?streamer=${encodeURIComponent(streamerId)}&start=${encodeURIComponent(startWindow.toISOString())}&end=${encodeURIComponent(endNow.toISOString())}&redact=1`;
        const segsPromise = fetch(
          `${nodeUrl}/xrpc/place.stream.live.getSegments?userDID=${encodeURIComponent(streamerId)}&limit=80`,
        )
          .then((r) => (r.ok ? r.json() : null))
          .catch(() => null);

        const [clipRes, segsJson] = await Promise.all([
          oauthSession.fetchHandler(clipPath, { method: "GET" }),
          segsPromise,
        ]);
        if (cancelled) return;
        if (!clipRes.ok) {
          throw new Error(`Could not load live buffer (${clipRes.status})`);
        }

        const parsedSegStarts: number[] = [];
        if (segsJson && Array.isArray(segsJson.segments)) {
          for (const item of segsJson.segments) {
            const st = item?.record?.startTime;
            if (typeof st === "string") {
              const ms = Date.parse(st);
              if (Number.isFinite(ms)) parsedSegStarts.push(ms);
            }
          }
        }
        parsedSegStarts.sort((a, b) => a - b);

        const parsedClipSegments = parseClipSegmentsHeader(
          clipRes.headers.get("x-clip-segments"),
        );
        const headerStart = clipRes.headers.get("x-clip-start");
        let actualStartMs = headerStart ? Date.parse(headerStart) : NaN;
        if (!Number.isFinite(actualStartMs)) {
          const inWindow = parsedSegStarts.filter(
            (ms) => ms >= startWindow.getTime() && ms <= endNow.getTime(),
          );
          actualStartMs =
            inWindow.length > 0 ? inWindow[0] : startWindow.getTime();
        }

        const bytes = new Uint8Array(await clipRes.arrayBuffer());
        if (cancelled) return;
        if (bytes.byteLength === 0) {
          throw new Error("Live buffer returned empty media.");
        }

        const playable = await bytesToPlayableUri(
          bytes,
          `streamplace-redact-buffer-${Date.now()}.mp4`,
        );
        if (cancelled) {
          playable.cleanup();
          return;
        }
        tempFileRef.current = playable;
        setLiveWindowStartMs(actualStartMs);
        setSegmentStartsMs(parsedSegStarts);
        setClipSegments(parsedClipSegments);
        setPreviewSource({ type: "mp4", uri: playable.uri });
      } catch (err) {
        if (!cancelled) {
          setPreviewLoading(false);
          setPreviewError(
            err instanceof Error ? err.message : "Failed to load stream buffer",
          );
        }
      }
    };

    void loadLiveBuffer();
    return () => {
      cancelled = true;
    };
  }, [open, isLoggedIn, mode, streamProfile?.did, src, refreshNonce, nodeUrl]);

  const handleLoadedDuration = useCallback(
    (loadedDur: number) => {
      setPreviewLoading(false);
      if (!Number.isFinite(loadedDur) || loadedDur <= 0) return;
      setDuration(loadedDur);
      if (!boundsInitializedRef.current) {
        const initial = computeInitialBounds(
          loadedDur,
          openSnapshotPlayTimeRef.current,
          mode,
        );
        setInTime(initial.inTime);
        setOutTime(initial.outTime);
        setPlayheadTime(initial.inTime);
        boundsInitializedRef.current = true;
      } else {
        setOutTime((prev) => Math.min(prev, loadedDur));
        setInTime((prev) => Math.min(prev, Math.max(0, loadedDur - 0.5)));
      }
    },
    [mode],
  );

  const requestSeek = useCallback((t: number) => {
    setPlayheadTime(t);
    setSeekTrigger((prev) => ({ time: t, seq: (prev?.seq ?? 0) + 1 }));
  }, []);

  const handleInChange = useCallback(
    (nextIn: number) => {
      const clamped = clampInPoint(nextIn, outTime, duration);
      setInTime(clamped);
      setConfirming(false);
      requestSeek(clamped);
    },
    [outTime, duration, requestSeek],
  );

  const handleOutChange = useCallback(
    (nextOut: number) => {
      const clamped = clampOutPoint(nextOut, inTime, duration);
      setOutTime(clamped);
      setConfirming(false);
      requestSeek(Math.max(inTime, clamped - 1.5));
    },
    [inTime, duration, requestSeek],
  );

  const handleRangeChange = useCallback(
    (nextIn: number, nextOut: number) => {
      setInTime(nextIn);
      setOutTime(nextOut);
      setConfirming(false);
      requestSeek(nextIn);
    },
    [requestSeek],
  );

  const handleConfirmRedact = useCallback(async () => {
    if (
      !agent ||
      isRedacting ||
      duration <= 0 ||
      previewLoading ||
      (mode === "live" && liveWindowStartMs <= 0)
    ) {
      return;
    }
    setIsRedacting(true);
    setActionError(null);
    try {
      if (mode === "vod") {
        const targetUri = videoAturi || src;
        const streamerDid = videoView?.author?.did;
        if (!targetUri || !streamerDid) {
          throw new Error("Missing video URI or streamer identity.");
        }
        const startMs = Math.max(0, Math.round(inTime * 1000));
        const endMs = Math.max(startMs + 500, Math.round(outTime * 1000));
        const res = await agent.client.call(
          place.stream.moderation.redactMedia,
          {
            streamer: streamerDid as any,
            videoUri: targetUri as any,
            startMs,
            endMs,
            mode: redactMode,
          },
        );
        setRedactedCount(res.redactedSegments);
        // Refresh the hydrated video view in store so updated duration & tracks take effect.
        try {
          const refreshed = await agent.client.call(
            place.stream.media.getVideo,
            { uri: targetUri as any },
          );
          videoCtx?.store.getState().setVideo(refreshed as any);
        } catch {
          // Non-fatal: record is already updated server-side.
        }
      } else {
        const streamerDid = streamProfile?.did || src;
        if (!streamerDid) {
          throw new Error("Missing streamer identity.");
        }
        const { startIso, endIso } = resolveLiveClipRange(
          liveWindowStartMs,
          inTime,
          outTime,
          segmentStartsMs,
          clipSegments,
        );
        const res = await agent.client.call(
          place.stream.moderation.redactMedia,
          {
            streamer: streamerDid as any,
            start: startIso as any,
            end: endIso as any,
            mode: redactMode,
          },
        );
        setRedactedCount(res.redactedSegments);
      }
      setConfirming(false);
      toast.show(
        "Media redacted",
        "Original bytes were purged and changes rippled out to clips.",
      );
    } catch (err) {
      setActionError(
        err instanceof Error ? err.message : "Failed to redact selected range.",
      );
    } finally {
      setIsRedacting(false);
    }
  }, [
    agent,
    clipSegments,
    duration,
    inTime,
    isRedacting,
    liveWindowStartMs,
    mode,
    previewLoading,
    outTime,
    redactMode,
    segmentStartsMs,
    src,
    streamProfile?.did,
    videoAturi,
    videoCtx,
    videoView?.author?.did,
  ]);

  const spanSec = Math.max(0, outTime - inTime);

  return (
    <ResponsiveDialog
      open={open}
      onOpenChange={setOpen}
      title={mode === "vod" ? "Redact Video Segment" : "Redact Stream Segment"}
      description="Select In and Out points to permanently delete video, audio, or both. Changes ripple out to all clips."
      size="lg"
      dismissible={false}
      showCloseButton
    >
      <View testID="redact-modal" style={{ gap: spacing[3] }}>
        {redactedCount !== null ? (
          <View
            testID="redact-success-banner"
            style={{
              padding: spacing[4],
              borderRadius: borderRadius.lg,
              backgroundColor: theme.colors.surface2,
              borderWidth: 1,
              borderColor: theme.colors.border,
              gap: spacing[3],
              alignItems: "center",
            }}
          >
            <View
              style={{
                width: spacing[10],
                height: spacing[10],
                borderRadius: borderRadius.full,
                backgroundColor: theme.colors.surface3,
                alignItems: "center",
                justifyContent: "center",
              }}
            >
              <Check size={spacing[5]} color={theme.colors.primary} />
            </View>
            <Text size="base" weight="semibold">
              Redacted {redactedCount}{" "}
              {redactedCount === 1 ? "segment" : "segments"}
            </Text>
            <Text size="sm" color="muted" style={{ textAlign: "center" }}>
              The selected media bytes have been permanently removed from
              storage and updated across all clips referencing this timeline.
            </Text>
            <Button
              testID="redact-done-button"
              width="min"
              variant="primary"
              onPress={() => {
                setOpen(false);
                if (
                  mode === "vod" &&
                  Platform.OS === "web" &&
                  typeof window !== "undefined"
                ) {
                  window.location.reload();
                }
              }}
            >
              <Text>Done</Text>
            </Button>
          </View>
        ) : (
          <>
            {/* Video Preview */}
            <View
              style={{
                width: "100%",
                aspectRatio: 16 / 9,
                maxHeight: 280,
                backgroundColor: colors.black,
                borderRadius: borderRadius.lg,
                overflow: "hidden",
                position: "relative",
                justifyContent: "center",
                alignItems: "center",
              }}
            >
              {previewSource ? (
                <ClipPreview
                  source={previewSource}
                  inTime={inTime}
                  outTime={outTime}
                  playing={playing}
                  muted={muted}
                  scrubbingTime={scrubbingTime}
                  seekTrigger={seekTrigger}
                  onDuration={handleLoadedDuration}
                  onReady={() => setPreviewLoading(false)}
                  onTimeUpdate={setPlayheadTime}
                  onError={(msg) => {
                    setPreviewLoading(false);
                    setPreviewError(msg);
                  }}
                />
              ) : null}

              {previewLoading && !previewError && (
                <View
                  style={{
                    position: "absolute",
                    inset: 0,
                    backgroundColor: scrims.dark,
                    justifyContent: "center",
                    alignItems: "center",
                    gap: spacing[2],
                  }}
                >
                  <ActivityIndicator color={colors.white} />
                  <Text size="xs" style={{ color: colors.white }}>
                    Loading media preview...
                  </Text>
                </View>
              )}

              {previewError && (
                <View
                  style={{
                    padding: spacing[4],
                    alignItems: "center",
                    gap: spacing[2],
                  }}
                >
                  <Text
                    size="sm"
                    style={{ color: colors.white, textAlign: "center" }}
                  >
                    {previewError}
                  </Text>
                  {mode === "live" && (
                    <Button
                      size="sm"
                      width="min"
                      variant="secondary"
                      onPress={() => setRefreshNonce((n) => n + 1)}
                    >
                      <RefreshCw
                        size={spacing[4]}
                        color={theme.colors.foreground}
                      />
                      <Text size="sm">Retry</Text>
                    </Button>
                  )}
                </View>
              )}

              {previewSource && !previewError && (
                <View
                  style={{
                    position: "absolute",
                    bottom: spacing[2],
                    left: spacing[2],
                    right: spacing[2],
                    flexDirection: "row",
                    justifyContent: "space-between",
                    alignItems: "center",
                  }}
                >
                  <View style={{ flexDirection: "row", gap: spacing[1] }}>
                    <IconButton
                      size="sm"
                      accessibilityLabel={
                        playing ? "Pause preview" : "Play preview"
                      }
                      onPress={() => setPlaying((p) => !p)}
                      style={{
                        backgroundColor: scrims.dark,
                        width: touchTargets.minimum,
                        height: touchTargets.minimum,
                      }}
                    >
                      {playing ? (
                        <Pause size={spacing[4]} color={colors.white} />
                      ) : (
                        <Play size={spacing[4]} color={colors.white} />
                      )}
                    </IconButton>
                    <IconButton
                      size="sm"
                      accessibilityLabel={
                        muted ? "Unmute preview" : "Mute preview"
                      }
                      onPress={() => setMuted((m) => !m)}
                      style={{
                        backgroundColor: scrims.dark,
                        width: touchTargets.minimum,
                        height: touchTargets.minimum,
                      }}
                    >
                      {muted ? (
                        <VolumeX size={spacing[4]} color={colors.white} />
                      ) : (
                        <Volume2 size={spacing[4]} color={colors.white} />
                      )}
                    </IconButton>
                  </View>

                  <View
                    style={{
                      paddingHorizontal: spacing[2],
                      paddingVertical: spacing[1],
                      borderRadius: borderRadius.sm,
                      backgroundColor: scrims.dark,
                    }}
                  >
                    <Text
                      size="xs"
                      weight="semibold"
                      style={[tabularNums, { color: colors.white }]}
                    >
                      {formatClipTimestamp(inTime)} –{" "}
                      {formatClipTimestamp(outTime)} ({formatClipSpan(spanSec)})
                    </Text>
                  </View>
                </View>
              )}
            </View>

            {/* Draggable Trimmer */}
            {duration > 0 && !previewError && (
              <ClipTrimmer
                duration={duration}
                inTime={inTime}
                outTime={outTime}
                playheadTime={playheadTime}
                mode={mode === "vod" ? "vod" : "live"}
                storyboard={storyboard}
                onChangeIn={handleInChange}
                onChangeOut={handleOutChange}
                onChangeRange={handleRangeChange}
                onSeekPlayhead={(t) => {
                  setScrubbingTime(null);
                  requestSeek(t);
                }}
                onScrubPreview={(time, releaseSeek) => {
                  setScrubbingTime(time);
                  if (time === null && releaseSeek !== undefined) {
                    requestSeek(releaseSeek);
                  }
                }}
              />
            )}

            {/* Fine Nudge Row */}
            {duration > 0 && !previewError && (
              <View
                style={{
                  flexDirection: "row",
                  flexWrap: "wrap",
                  gap: spacing[2],
                  justifyContent: "space-between",
                  alignItems: "center",
                }}
              >
                <View style={{ flexDirection: "row", gap: spacing[1] }}>
                  <Pressable
                    testID="redact-set-in"
                    onPress={() => handleInChange(playheadTime)}
                    style={{
                      minHeight: spacing[9],
                      paddingHorizontal: spacing[2],
                      borderRadius: borderRadius.md,
                      backgroundColor: theme.colors.surface2,
                      borderWidth: 1,
                      borderColor: theme.colors.borderSubtle,
                      justifyContent: "center",
                    }}
                  >
                    <Text size="xs" weight="medium">
                      Set In
                    </Text>
                  </Pressable>
                  <Pressable
                    testID="redact-set-out"
                    onPress={() => handleOutChange(playheadTime)}
                    style={{
                      minHeight: spacing[9],
                      paddingHorizontal: spacing[2],
                      borderRadius: borderRadius.md,
                      backgroundColor: theme.colors.surface2,
                      borderWidth: 1,
                      borderColor: theme.colors.borderSubtle,
                      justifyContent: "center",
                    }}
                  >
                    <Text size="xs" weight="medium">
                      Set Out
                    </Text>
                  </Pressable>
                </View>
                {mode === "live" && (
                  <Pressable
                    testID="redact-refresh-buffer"
                    onPress={() => setRefreshNonce((n) => n + 1)}
                    style={{
                      minHeight: spacing[9],
                      paddingHorizontal: spacing[2],
                      borderRadius: borderRadius.md,
                      backgroundColor: theme.colors.surface2,
                      borderWidth: 1,
                      borderColor: theme.colors.borderSubtle,
                      flexDirection: "row",
                      alignItems: "center",
                      gap: spacing[1],
                    }}
                  >
                    <RefreshCw size={spacing[3]} color={theme.colors.text2} />
                    <Text size="xs" weight="medium">
                      Refresh buffer
                    </Text>
                  </Pressable>
                )}
              </View>
            )}

            {/* Redaction Mode Selector */}
            <View testID="redact-mode-tabs" style={{ gap: spacing[2] }}>
              <Text size="sm" weight="medium">
                What to delete in selected range
              </Text>
              <SegmentedTabs
                options={[
                  { label: "Video + Audio", value: "both" },
                  { label: "Audio only", value: "audio" },
                  { label: "Video only", value: "video" },
                ]}
                value={redactMode}
                onChange={(val) => {
                  setRedactMode(val as RedactMode);
                  setConfirming(false);
                }}
              />
              <Text size="xs" color="muted">
                {REDACT_MODE_DESCRIPTIONS[redactMode]}
              </Text>
            </View>

            {actionError && (
              <Admonition variant="error" size="sm">
                <Text size="sm">{actionError}</Text>
              </Admonition>
            )}

            {confirming ? (
              <View
                testID="redact-confirm-panel"
                style={{
                  padding: spacing[3],
                  borderRadius: borderRadius.md,
                  backgroundColor: theme.colors.surface2,
                  borderWidth: 1,
                  borderColor: theme.colors.destructive,
                  gap: spacing[2],
                }}
              >
                <Text size="sm" weight="semibold">
                  Permanently redact {formatClipSpan(spanSec)} (
                  {redactMode === "both"
                    ? "Video + Audio"
                    : redactMode === "audio"
                      ? "Audio only"
                      : "Video only"}
                  )?
                </Text>
                <Text size="xs" color="muted">
                  This irreversibly overwrites the original media segments in
                  storage and cannot be undone.
                </Text>
                <View
                  style={{
                    flexDirection: "row",
                    justifyContent: "flex-end",
                    gap: spacing[2],
                  }}
                >
                  <Button
                    width="min"
                    variant="secondary"
                    size="sm"
                    disabled={isRedacting}
                    onPress={() => setConfirming(false)}
                  >
                    <Text size="sm">Cancel</Text>
                  </Button>
                  <Button
                    testID="redact-confirm-button"
                    width="min"
                    variant="danger"
                    size="sm"
                    loading={isRedacting}
                    disabled={isRedacting}
                    onPress={handleConfirmRedact}
                  >
                    <Eraser
                      size={spacing[4]}
                      color={theme.colors.destructiveForeground}
                    />
                    <Text
                      size="sm"
                      style={{ color: theme.colors.destructiveForeground }}
                    >
                      Confirm redaction
                    </Text>
                  </Button>
                </View>
              </View>
            ) : (
              <DialogFooter>
                <Button
                  testID="redact-cancel-button"
                  width="min"
                  variant="secondary"
                  onPress={() => setOpen(false)}
                >
                  <Text>Cancel</Text>
                </Button>
                <Button
                  testID="redact-submit-button"
                  width="min"
                  variant="danger"
                  disabled={
                    duration <= 0 ||
                    !!previewError ||
                    previewLoading ||
                    (mode === "live" && liveWindowStartMs <= 0)
                  }
                  onPress={() => setConfirming(true)}
                >
                  <Eraser
                    size={spacing[4]}
                    color={theme.colors.destructiveForeground}
                  />
                  <Text style={{ color: theme.colors.destructiveForeground }}>
                    Redact range
                  </Text>
                </Button>
              </DialogFooter>
            )}
          </>
        )}
      </View>
    </ResponsiveDialog>
  );
}
