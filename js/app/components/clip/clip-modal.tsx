import { useNavigation } from "@react-navigation/native";
import {
  Button,
  DialogFooter,
  getFirstPlayerID,
  getPlayerStoreById,
  IconButton,
  Input,
  PlayerStatus,
  ResponsiveDialog,
  Text,
  toast,
  useDID,
  useLivestreamStore,
  useMuted,
  useNetworkName,
  usePlayerStore,
  useSetMuted,
  useStreamplaceStore,
  useTheme,
  useTranslation,
  useUrl,
} from "@streamplace/components";
import { BlueskyIcon } from "@streamplace/components/src/components/icons/bluesky-icon";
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
import { useVideoStoreOptional } from "@streamplace/components/src/video-store/video-store";
import { formatHandle, formatHandleWithAt } from "@streamplace/core";
import { useKeyboard } from "hooks/useKeyboard";
import {
  Check,
  Copy,
  Download,
  ExternalLink,
  LogIn,
  Pause,
  Play,
  RefreshCw,
  Scissors,
  Volume2,
  VolumeX,
} from "lucide-react-native";
import { useCallback, useEffect, useRef, useState } from "react";
import {
  ActivityIndicator,
  Clipboard,
  Keyboard,
  Linking,
  Platform,
  Pressable,
  View,
} from "react-native";
import { useUserProfile } from "store/hooks";
import { place } from "streamplace";
import { getTidFromAtUri } from "utils/video";
import {
  bytesToPlayableUri,
  exportClipMp4,
  type TempPlayableFile,
} from "./clip-file";
import {
  computeInitialBounds,
  formatClipSpan,
  LIVE_BUFFER_SECONDS,
  type LiveClipSegment,
  parseClipSegmentsHeader,
  resolveLiveClipRange,
} from "./clip-math";
import { ClipPreview } from "./clip-preview";
import type { ClipPreviewSource } from "./clip-preview-types";
import { ClipTrimmer } from "./clip-trimmer";

interface PublishedClipInfo {
  uri: string;
  tid: string;
  userSeg: string;
  title: string;
  durationSec: number;
  shareUrl: string;
}

export function ClipModal() {
  const { t } = useTranslation("common");
  const { theme } = useTheme();
  const { keyboardHeight } = useKeyboard();
  const navigation = useNavigation<any>();
  const nodeUrl = useUrl();
  const networkName = useNetworkName();

  const playerStore = getPlayerStoreById(getFirstPlayerID());
  const open = usePlayerStore((x) => x.clipModalOpen);
  const setOpen = usePlayerStore((x) => x.setClipModalOpen);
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
  const userProfile = useUserProfile();

  const streamProfile = useLivestreamStore((x) => x.profile);
  const livestreamView = useLivestreamStore((x) => x.livestream);
  const liveSegment = useLivestreamStore((x) => x.segment);
  const liveSegmentRef = useRef(liveSegment);
  liveSegmentRef.current = liveSegment;
  const videoView = useVideoStoreOptional((x) => x.video);
  const videoAturi = useVideoStoreOptional((x) => x.aturi);

  const isLoggedIn = Boolean(oauthSession && callerDid);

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
  const [title, setTitle] = useState("");
  const [storyboard, setStoryboard] = useState<VodStoryboard | null>(null);

  const [liveWindowStartMs, setLiveWindowStartMs] = useState<number>(0);
  const [segmentStartsMs, setSegmentStartsMs] = useState<number[]>([]);
  const [clipSegments, setClipSegments] = useState<LiveClipSegment[]>([]);
  const [refreshNonce, setRefreshNonce] = useState(0);

  const [isPublishing, setIsPublishing] = useState(false);
  const [isDownloading, setIsDownloading] = useState(false);
  const [actionError, setActionError] = useState<string | null>(null);
  const [publishedClip, setPublishedClip] = useState<PublishedClipInfo | null>(
    null,
  );
  const [copiedLink, setCopiedLink] = useState(false);

  const tempFileRef = useRef<TempPlayableFile | null>(null);
  const boundsInitializedRef = useRef(false);
  const openSnapshotPlayTimeRef = useRef(0);

  const videoRecord = videoView?.record as place.stream.video.Main | undefined;
  const isSourceClip = Boolean(
    videoRecord?.source &&
    "$type" in videoRecord.source &&
    (videoRecord.source.$type === "place.stream.media.defs#sourceClip" ||
      videoRecord.source.$type === "place.stream.media.defs#sourceLivestream"),
  );
  const livestreamRecord = livestreamView?.record as
    place.stream.livestream.Main | undefined;

  const sourceAuthor =
    mode === "vod" ? videoView?.author : (streamProfile ?? undefined);
  const defaultTitle =
    mode === "vod"
      ? videoRecord?.title?.trim() || "Clip"
      : livestreamRecord?.title?.trim() ||
        (sourceAuthor ? `${formatHandle(sourceAuthor)} live` : "Live clip");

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

  // Exit DOM fullscreen if needed and pause main VOD playback while editing a clip.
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
      setPublishedClip(null);
      setActionError(null);
      setPreviewError(null);
      setCopiedLink(false);
      boundsInitializedRef.current = false;
      return;
    }

    if (Platform.OS === "web" && fullscreen) {
      setFullscreen(false);
    }

    openSnapshotPlayTimeRef.current = playerStore.getState().playTime;
    boundsInitializedRef.current = false;
    setTitle(defaultTitle);
    setPlaying(true);
    setScrubbingTime(null);
    setActionError(null);
    setPublishedClip(null);
  }, [open]);

  // Keep main VOD playback paused while editing a clip, including if buffering finishes after opening.
  useEffect(() => {
    if (open && mode === "vod" && mainStatus === PlayerStatus.PLAYING) {
      toggleMainPlayPause();
    }
  }, [open, mode, mainStatus, toggleMainPlayPause]);

  // Mute the underlying live stream while previewing a live clip, then restore.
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

  // Load VOD / Clip preview & storyboard.
  useEffect(() => {
    if (!open || !isLoggedIn || mode !== "vod") return;
    const targetUri = videoAturi || src;
    if (!targetUri || !targetUri.startsWith("at://")) {
      setPreviewError("No playable video found to clip.");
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
        if (
          ac.signal.aborted ||
          !sb ||
          !Array.isArray(sb.sheets) ||
          !sb.sheets.length
        ) {
          setStoryboard(null);
          return;
        }
        setStoryboard({
          ...sb,
          sheets: sb.sheets.map((u) => (u.startsWith("/") ? nodeUrl + u : u)),
        });
      })
      .catch(() => {
        if (!ac.signal.aborted) setStoryboard(null);
      });

    return () => ac.abort();
  }, [open, isLoggedIn, mode, videoAturi, src, nodeUrl]);

  // Load recent live buffer MP4 + segment start timestamps.
  useEffect(() => {
    if (!open || !isLoggedIn || mode !== "live" || !oauthSession) return;
    const streamerId = streamProfile?.did || src;
    if (!streamerId) {
      setPreviewError("No active stream to clip.");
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
    setStoryboard(null);
    setPreviewError(null);
    setPreviewLoading(true);
    setPreviewSource(null);

    const nowDate = getSyncedDate();
    const liveSeg = liveSegmentRef.current;
    const finiteDvrWindowSec =
      liveSeg?.distributionPolicy?.dvrWindowSeconds &&
      liveSeg.distributionPolicy.dvrWindowSeconds > 0
        ? liveSeg.distributionPolicy.dvrWindowSeconds
        : null;
    const playerSnapshot = playerStore.getState();
    const behindLiveSec =
      playerSnapshot.protocol === "hls" && playerSnapshot.duration > 0
        ? Math.max(0, playerSnapshot.duration - openSnapshotPlayTimeRef.current)
        : 0;
    const bufferSpanSec =
      finiteDvrWindowSec !== null
        ? Math.min(LIVE_BUFFER_SECONDS, finiteDvrWindowSec)
        : LIVE_BUFFER_SECONDS;
    const centerBehindSec =
      behindLiveSec > 10
        ? finiteDvrWindowSec !== null
          ? Math.min(behindLiveSec, finiteDvrWindowSec)
          : behindLiveSec
        : 0;
    const endOffsetSec =
      centerBehindSec > 0
        ? Math.max(0, centerBehindSec - bufferSpanSec / 2)
        : 0;
    const endNow = new Date(nowDate.getTime() - endOffsetSec * 1000);
    const earliestStartMs =
      finiteDvrWindowSec !== null
        ? nowDate.getTime() - finiteDvrWindowSec * 1000
        : -Infinity;
    const startWindow = new Date(
      Math.max(earliestStartMs, endNow.getTime() - bufferSpanSec * 1000),
    );

    const loadLiveBuffer = async () => {
      try {
        const clipPath = `/xrpc/place.stream.live.getClip?streamer=${encodeURIComponent(streamerId)}&start=${encodeURIComponent(startWindow.toISOString())}&end=${encodeURIComponent(endNow.toISOString())}`;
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
          if (clipRes.status === 404) {
            throw new Error(
              "No recent live segments available yet — wait a few seconds and try again.",
            );
          }
          if (clipRes.status === 503) {
            throw new Error(
              "Live buffer is still syncing from the origin station — try again in a moment.",
            );
          }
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
          throw new Error("Live clip buffer returned empty media.");
        }

        const playable = await bytesToPlayableUri(
          bytes,
          `streamplace-live-buffer-${Date.now()}.mp4`,
        );
        if (cancelled) {
          playable.cleanup();
          return;
        }
        tempFileRef.current = playable;
        setLiveWindowStartMs(actualStartMs);
        setSegmentStartsMs(
          parsedSegStarts.filter((ms) => ms >= actualStartMs - 1000),
        );
        setClipSegments(parsedClipSegments);
        setPreviewSource({ type: "mp4", uri: playable.uri });
      } catch (err: any) {
        if (!cancelled) {
          setPreviewError(err?.message || "Failed to capture live buffer.");
          setPreviewLoading(false);
        }
      }
    };

    void loadLiveBuffer();

    return () => {
      cancelled = true;
    };
  }, [
    open,
    isLoggedIn,
    mode,
    oauthSession,
    streamProfile?.did,
    src,
    nodeUrl,
    refreshNonce,
    cleanupTempFile,
  ]);

  const handlePreviewDuration = useCallback(
    (d: number) => {
      if (!Number.isFinite(d) || d <= 0) return;
      setDuration(d);
      if (!boundsInitializedRef.current) {
        const initial = computeInitialBounds(
          d,
          openSnapshotPlayTimeRef.current,
          mode,
        );
        setInTime(initial.inTime);
        setOutTime(initial.outTime);
        setPlayheadTime(initial.inTime);
        boundsInitializedRef.current = true;
      } else {
        setOutTime((prevOut) => (prevOut > d ? d : prevOut));
      }
    },
    [mode],
  );

  const triggerSeek = useCallback((time: number) => {
    setPlayheadTime(time);
    setSeekTrigger((prev) => ({ time, seq: (prev?.seq ?? 0) + 1 }));
  }, []);

  const handleScrubPreview = useCallback(
    (time: number | null, releaseSeek?: number) => {
      setScrubbingTime(time);
      if (time !== null) {
        setPlayheadTime(time);
      } else if (releaseSeek !== undefined) {
        triggerSeek(releaseSeek);
      }
    },
    [triggerSeek],
  );

  const handlePublish = useCallback(
    async (overrideTitle?: string) => {
      if (
        !agent ||
        !isLoggedIn ||
        !callerDid ||
        duration <= 0 ||
        previewLoading ||
        (mode === "live" && liveWindowStartMs <= 0)
      ) {
        return;
      }
      Keyboard.dismiss();
      setIsPublishing(true);
      setActionError(null);

      try {
        const rawTitle =
          typeof overrideTitle === "string" ? overrideTitle : title;
        const cleanTitle = rawTitle.trim() || defaultTitle;
        const out =
          mode === "vod"
            ? await agent.client.call(place.stream.media.createClip, {
                video: (videoAturi || src) as any,
                startMs: Math.round(inTime * 1000),
                endMs: Math.round(outTime * 1000),
                title: cleanTitle,
              })
            : await (async () => {
                const streamerId = streamProfile?.did || src;
                const { startIso, endIso } = resolveLiveClipRange(
                  liveWindowStartMs,
                  inTime,
                  outTime,
                  segmentStartsMs,
                  clipSegments,
                );
                return agent.client.call(place.stream.media.createClip, {
                  streamer: streamerId,
                  start: startIso as any,
                  end: endIso as any,
                  title: cleanTitle,
                });
              })();

        const uri = out.uri as string;
        const tid = getTidFromAtUri(uri);
        const userSeg = userProfile?.handle || callerDid;
        const shareUrl = `${nodeUrl}/${userSeg}/video/${tid}`;

        setPlaying(false);
        setPublishedClip({
          uri,
          tid,
          userSeg,
          title: cleanTitle,
          durationSec: Math.max(1, outTime - inTime),
          shareUrl,
        });
      } catch (err: any) {
        setActionError(err?.message || "Failed to publish clip.");
      } finally {
        setIsPublishing(false);
      }
    },
    [
      agent,
      isLoggedIn,
      clipSegments,
      callerDid,
      duration,
      previewLoading,
      title,
      defaultTitle,
      mode,
      videoAturi,
      src,
      inTime,
      outTime,
      streamProfile?.did,
      liveWindowStartMs,
      segmentStartsMs,
      userProfile?.handle,
      nodeUrl,
    ],
  );

  const handleDownload = useCallback(async () => {
    if (
      !oauthSession ||
      duration <= 0 ||
      previewLoading ||
      (mode === "live" && liveWindowStartMs <= 0)
    ) {
      return;
    }
    setIsDownloading(true);
    setActionError(null);

    try {
      let path: string;
      if (mode === "vod") {
        const targetUri = videoAturi || src;
        const startMs = Math.round(inTime * 1000);
        const endMs = Math.round(outTime * 1000);
        path = `/xrpc/place.stream.playback.getVideoClip?uri=${encodeURIComponent(targetUri)}&start=${startMs}&end=${endMs}`;
      } else {
        const streamerId = streamProfile?.did || src;
        const { startIso, endIso } = resolveLiveClipRange(
          liveWindowStartMs,
          inTime,
          outTime,
          segmentStartsMs,
          clipSegments,
        );
        path = `/xrpc/place.stream.live.getClip?streamer=${encodeURIComponent(streamerId)}&start=${encodeURIComponent(startIso)}&end=${encodeURIComponent(endIso)}`;
      }

      const res = await oauthSession.fetchHandler(path, { method: "GET" });
      if (!res.ok) {
        throw new Error(`Export failed (${res.status})`);
      }
      const bytes = new Uint8Array(await res.arrayBuffer());
      const slug = (title.trim() || defaultTitle)
        .toLowerCase()
        .replace(/[^a-z0-9]+/g, "-")
        .replace(/^-+|-+$/g, "")
        .slice(0, 40);
      const filename = `${slug || "clip"}.mp4`;
      const exported = await exportClipMp4(bytes, filename);
      if (exported) {
        toast.show("Clip exported", `Saved ${filename}`, {
          variant: "success",
          duration: 3,
        });
      }
    } catch (err: any) {
      setActionError(err?.message || "Failed to export MP4.");
    } finally {
      setIsDownloading(false);
    }
  }, [
    oauthSession,
    duration,
    previewLoading,
    mode,
    videoAturi,
    src,
    inTime,
    outTime,
    streamProfile?.did,
    liveWindowStartMs,
    segmentStartsMs,
    clipSegments,
    title,
    defaultTitle,
  ]);

  const handleCopyPublishedLink = useCallback(async () => {
    if (!publishedClip) return;
    try {
      if (Platform.OS === "web" && navigator.clipboard) {
        await navigator.clipboard.writeText(publishedClip.shareUrl);
      } else {
        Clipboard.setString(publishedClip.shareUrl);
      }
      setCopiedLink(true);
      setTimeout(() => setCopiedLink(false), 2000);
    } catch {
      // Ignore clipboard permission errors.
    }
  }, [publishedClip]);

  const handleWatchPublishedClip = useCallback(() => {
    if (!publishedClip) return;
    const { userSeg, tid } = publishedClip;
    setOpen(false);
    navigation.navigate("Video", { user: userSeg, tid });
  }, [publishedClip, setOpen, navigation]);

  const sourceKindLabel =
    mode === "live" ? "Live" : isSourceClip ? "Clip" : "Video";
  const subtitle = sourceAuthor
    ? `${sourceKindLabel} · ${formatHandleWithAt(sourceAuthor)}`
    : sourceKindLabel;
  const isMobileKeyboardOpen = Platform.OS !== "web" && keyboardHeight > 0;
  const actionsBlocked =
    duration <= 0 ||
    previewLoading ||
    (mode === "live" && liveWindowStartMs <= 0) ||
    Boolean(previewError) ||
    isPublishing ||
    isDownloading;
  const publishDisabled = actionsBlocked;
  const publishButton = (
    <Button
      testID="clip-publish-button"
      accessibilityLabel="Publish clip"
      variant="primary"
      width="min"
      disabled={publishDisabled}
      loading={isPublishing}
      onPress={() => void handlePublish()}
    >
      <Scissors size={spacing[4]} color={theme.colors.inverseForeground} />
      <Text>
        {isPublishing
          ? t("clip-publishing", { defaultValue: "Publishing…" })
          : t("clip-publish", { defaultValue: "Publish clip" })}
      </Text>
    </Button>
  );

  return (
    <ResponsiveDialog
      open={open}
      onOpenChange={setOpen}
      title={
        publishedClip
          ? t("clip-published-heading", { defaultValue: "Clip published" })
          : t("clip-create", { defaultValue: "Create clip" })
      }
      showCloseButton
      dismissible={false}
      size="lg"
    >
      {!isLoggedIn ? (
        <View
          testID="clip-login-prompt"
          style={{
            paddingVertical: spacing[4],
            gap: spacing[4],
          }}
        >
          <View
            style={{
              padding: spacing[4],
              borderRadius: borderRadius.lg,
              backgroundColor: theme.colors.surface1,
              borderWidth: 1,
              borderColor: theme.colors.borderSubtle,
              gap: spacing[2],
            }}
          >
            <Text size="base" weight="semibold">
              Sign in to clip
            </Text>
            <Text size="sm" style={{ color: theme.colors.text2 }}>
              {t("clip-login-prompt", {
                defaultValue:
                  "Sign in to clip streams and videos, save highlights to your profile, or export MP4s.",
              })}
            </Text>
          </View>
          <DialogFooter withBorder={false} style={{ paddingHorizontal: 0 }}>
            <Button
              variant="secondary"
              width="min"
              onPress={() => setOpen(false)}
            >
              <Text>Cancel</Text>
            </Button>
            <Button
              testID="clip-login-button"
              variant="primary"
              width="min"
              onPress={() => {
                setOpen(false);
                navigation.navigate("MainTabs", {
                  screen: "HomeTab",
                  params: { screen: "Login" },
                });
              }}
            >
              <LogIn size={spacing[4]} color={theme.colors.inverseForeground} />
              <Text>{t("clip-login-action", { defaultValue: "Log in" })}</Text>
            </Button>
          </DialogFooter>
        </View>
      ) : publishedClip ? (
        <View
          testID="clip-published-view"
          style={{
            gap: spacing[4],
            paddingTop: spacing[1],
          }}
        >
          <View
            style={{
              padding: spacing[4],
              borderRadius: borderRadius.lg,
              backgroundColor: theme.colors.surface1,
              borderWidth: 1,
              borderColor: theme.colors.borderSubtle,
              gap: spacing[3],
            }}
          >
            <View
              style={{
                flexDirection: "row",
                alignItems: "center",
                justifyContent: "space-between",
                gap: spacing[2],
              }}
            >
              <Text
                size="lg"
                weight="semibold"
                numberOfLines={2}
                style={{ flex: 1 }}
              >
                {publishedClip.title}
              </Text>
              <View
                style={{
                  paddingHorizontal: spacing[2],
                  paddingVertical: spacing[1],
                  borderRadius: borderRadius.full,
                  backgroundColor: theme.colors.surface3,
                }}
              >
                <Text
                  size="xs"
                  weight="semibold"
                  style={[tabularNums, { color: theme.colors.text1 }]}
                >
                  {formatClipSpan(publishedClip.durationSec)}
                </Text>
              </View>
            </View>

            <View
              style={{
                flexDirection: "row",
                alignItems: "center",
                justifyContent: "space-between",
                gap: spacing[2],
                paddingHorizontal: spacing[3],
                paddingVertical: spacing[2],
                borderRadius: borderRadius.md,
                backgroundColor: theme.colors.surface0,
                borderWidth: 1,
                borderColor: theme.colors.borderSubtle,
              }}
            >
              <Text
                testID="clip-published-url"
                size="sm"
                numberOfLines={1}
                style={{ flex: 1, color: theme.colors.text2 }}
              >
                {publishedClip.shareUrl}
              </Text>
              <Pressable
                testID="clip-copy-link-button"
                accessibilityRole="button"
                accessibilityLabel="Copy clip link"
                onPress={handleCopyPublishedLink}
                style={{
                  flexDirection: "row",
                  alignItems: "center",
                  gap: spacing[1],
                  paddingHorizontal: spacing[2],
                  paddingVertical: spacing[1],
                  borderRadius: borderRadius.sm,
                  backgroundColor: theme.colors.surface2,
                }}
              >
                {copiedLink ? (
                  <Check size={spacing[4]} color={theme.colors.success} />
                ) : (
                  <Copy size={spacing[4]} color={theme.colors.text1} />
                )}
                <Text size="xs" weight="medium">
                  {copiedLink
                    ? t("clip-copied-link", { defaultValue: "Copied!" })
                    : t("clip-copy-link", { defaultValue: "Copy link" })}
                </Text>
              </Pressable>
            </View>

            <View
              style={{
                flexDirection: "row",
                alignItems: "center",
                gap: spacing[2],
                flexWrap: "wrap",
              }}
            >
              <Button
                variant="secondary"
                size="sm"
                width="min"
                onPress={() => {
                  const text = `Check out "${publishedClip.title}" on Streamplace! ${publishedClip.shareUrl}`;
                  Linking.openURL(
                    `https://bsky.app/intent/compose?text=${encodeURIComponent(text)}`,
                  );
                }}
              >
                <BlueskyIcon size={spacing[4]} color={theme.colors.text1} />
                <Text size="sm">Share to {networkName}</Text>
              </Button>
              <Button
                variant="ghost"
                size="sm"
                width="min"
                onPress={() => {
                  setPublishedClip(null);
                  setPlaying(true);
                }}
              >
                <Scissors size={spacing[4]} color={theme.colors.text2} />
                <Text size="sm" style={{ color: theme.colors.text2 }}>
                  {t("clip-another", { defaultValue: "Clip another" })}
                </Text>
              </Button>
            </View>
          </View>

          <DialogFooter withBorder={false} style={{ paddingHorizontal: 0 }}>
            <Button
              variant="secondary"
              width="min"
              onPress={() => setOpen(false)}
            >
              <Text>Done</Text>
            </Button>
            <Button
              testID="clip-watch-button"
              variant="primary"
              width="min"
              onPress={handleWatchPublishedClip}
            >
              <ExternalLink
                size={spacing[4]}
                color={theme.colors.inverseForeground}
              />
              <Text>{t("clip-watch", { defaultValue: "Watch clip" })}</Text>
            </Button>
          </DialogFooter>
        </View>
      ) : (
        <View testID="clip-editor" style={{ gap: spacing[4] }}>
          {/* Source badge + optional live refresh */}
          <View
            style={{
              flexDirection: "row",
              alignItems: "center",
              justifyContent: "space-between",
              gap: spacing[2],
            }}
          >
            <View
              style={{
                flexShrink: 1,
                paddingHorizontal: spacing[2],
                paddingVertical: spacing[1],
                borderRadius: borderRadius.full,
                backgroundColor: theme.colors.surface1,
                borderWidth: 1,
                borderColor: theme.colors.borderSubtle,
              }}
            >
              <Text
                testID="clip-source-badge"
                size="xs"
                weight="medium"
                numberOfLines={1}
                style={{ color: theme.colors.text2 }}
              >
                {subtitle}
              </Text>
            </View>
            {mode === "live" && (
              <Pressable
                testID="clip-refresh-live-button"
                accessibilityRole="button"
                accessibilityLabel="Refresh live buffer"
                disabled={previewLoading}
                onPress={() => setRefreshNonce((n) => n + 1)}
                style={{
                  flexDirection: "row",
                  alignItems: "center",
                  gap: spacing[1],
                  paddingHorizontal: spacing[2],
                  paddingVertical: spacing[1],
                  borderRadius: borderRadius.full,
                  backgroundColor: theme.colors.surface1,
                  borderWidth: 1,
                  borderColor: theme.colors.borderSubtle,
                }}
              >
                <RefreshCw size={spacing[3]} color={theme.colors.text2} />
                <Text size="xs" style={{ color: theme.colors.text2 }}>
                  {t("clip-refresh-live", {
                    defaultValue: "Refresh live buffer",
                  })}
                </Text>
              </Pressable>
            )}
          </View>

          {/* 16:9 Looping Preview Stage */}
          <View
            style={{
              width: "100%",
              aspectRatio: 16 / 9,
              maxHeight: 320,
              alignSelf: "center",
              borderRadius: borderRadius.lg,
              overflow: "hidden",
              backgroundColor: colors.black,
              borderWidth: 1,
              borderColor: theme.colors.borderSubtle,
              position: "relative",
            }}
          >
            {previewSource && !previewError && (
              <ClipPreview
                source={previewSource}
                inTime={inTime}
                outTime={outTime}
                scrubbingTime={scrubbingTime}
                seekTrigger={seekTrigger}
                playing={playing}
                muted={muted}
                onDuration={handlePreviewDuration}
                onTimeUpdate={setPlayheadTime}
                onReady={() => setPreviewLoading(false)}
                onError={(msg) => {
                  setPreviewLoading(false);
                  setPreviewError(msg);
                }}
              />
            )}

            {previewLoading && !previewError && (
              <View
                pointerEvents="none"
                style={{
                  position: "absolute",
                  top: 0,
                  left: 0,
                  right: 0,
                  bottom: 0,
                  alignItems: "center",
                  justifyContent: "center",
                  backgroundColor: scrims.dark,
                  gap: spacing[2],
                }}
              >
                <ActivityIndicator color={colors.white} />
                <Text size="xs" style={{ color: colors.white }}>
                  {mode === "live"
                    ? "Capturing recent live buffer…"
                    : "Loading preview…"}
                </Text>
              </View>
            )}

            {previewError && (
              <View
                testID="clip-preview-error"
                style={{
                  flex: 1,
                  padding: spacing[4],
                  alignItems: "center",
                  justifyContent: "center",
                  gap: spacing[2],
                }}
              >
                <Text
                  size="sm"
                  style={{ color: theme.colors.danger, textAlign: "center" }}
                >
                  {previewError}
                </Text>
                {mode === "live" && (
                  <Button
                    variant="secondary"
                    size="sm"
                    width="min"
                    onPress={() => setRefreshNonce((n) => n + 1)}
                  >
                    <Text size="sm">Retry</Text>
                  </Button>
                )}
              </View>
            )}

            {/* Preview playback controls overlay */}
            {previewSource && !previewError && (
              <View
                pointerEvents="box-none"
                style={{
                  position: "absolute",
                  bottom: spacing[2],
                  left: spacing[2],
                  right: spacing[2],
                  flexDirection: "row",
                  alignItems: "center",
                  justifyContent: "space-between",
                }}
              >
                <IconButton
                  testID="clip-preview-play-toggle"
                  size="sm"
                  accessibilityLabel={
                    playing ? "Pause clip preview" : "Play clip preview"
                  }
                  onPress={() => setPlaying((p) => !p)}
                  style={{
                    backgroundColor: scrims.dark,
                    minWidth: touchTargets.minimum,
                    minHeight: touchTargets.minimum,
                  }}
                >
                  {playing ? (
                    <Pause
                      size={spacing[4]}
                      color={colors.white}
                      fill={colors.white}
                    />
                  ) : (
                    <Play
                      size={spacing[4]}
                      color={colors.white}
                      fill={colors.white}
                    />
                  )}
                </IconButton>

                <IconButton
                  testID="clip-preview-mute-toggle"
                  size="sm"
                  accessibilityLabel={
                    muted ? "Unmute clip preview" : "Mute clip preview"
                  }
                  onPress={() => setMuted((m) => !m)}
                  style={{
                    backgroundColor: scrims.dark,
                    minWidth: touchTargets.minimum,
                    minHeight: touchTargets.minimum,
                  }}
                >
                  {muted ? (
                    <VolumeX size={spacing[4]} color={colors.white} />
                  ) : (
                    <Volume2 size={spacing[4]} color={colors.white} />
                  )}
                </IconButton>
              </View>
            )}
          </View>

          {/* Draggable In & Out Trimmer */}
          {duration > 0 && !previewError && (
            <ClipTrimmer
              duration={duration}
              inTime={inTime}
              outTime={outTime}
              playheadTime={playheadTime}
              mode={mode}
              storyboard={storyboard}
              onChangeIn={setInTime}
              onChangeOut={setOutTime}
              onChangeRange={(nextIn, nextOut) => {
                setInTime(nextIn);
                setOutTime(nextOut);
              }}
              onScrubPreview={handleScrubPreview}
              onSeekPlayhead={triggerSeek}
            />
          )}

          {/* Title input (with inline publish action while mobile keyboard is open) */}
          <View
            style={{
              flexDirection: "row",
              alignItems: "flex-end",
              gap: spacing[2],
            }}
          >
            <View style={{ flex: 1 }}>
              <Input
                testID="clip-title-input"
                accessibilityLabel={t("clip-title-label", {
                  defaultValue: "Clip title",
                })}
                label={t("clip-title-label", { defaultValue: "Clip title" })}
                value={title}
                onChangeText={setTitle}
                onFocus={() => {
                  if (Platform.OS !== "web") {
                    setPlaying(false);
                  }
                }}
                maxLength={140}
                returnKeyType="done"
                onSubmitEditing={(e) => {
                  if (!publishDisabled) {
                    void handlePublish(e?.nativeEvent?.text);
                  }
                }}
                placeholder={t("clip-title-placeholder", {
                  defaultValue: "Name this moment…",
                })}
              />
            </View>
            {isMobileKeyboardOpen && publishButton}
          </View>

          {actionError && (
            <Text
              testID="clip-action-error"
              size="sm"
              style={{ color: theme.colors.danger }}
            >
              {actionError}
            </Text>
          )}

          {/* Footer actions */}
          <DialogFooter
            justify="space-between"
            withBorder={false}
            style={{
              paddingHorizontal: 0,
              paddingBottom: 0,
              flexWrap: "wrap",
            }}
          >
            <Button
              testID="clip-download-button"
              accessibilityLabel="Download clip MP4"
              variant="secondary"
              width="min"
              disabled={actionsBlocked}
              loading={isDownloading}
              onPress={handleDownload}
            >
              <Download size={spacing[4]} color={theme.colors.text1} />
              <Text>
                {isDownloading
                  ? t("clip-downloading", { defaultValue: "Exporting…" })
                  : t("clip-download", { defaultValue: "Download MP4" })}
              </Text>
            </Button>

            <View
              style={{
                flexDirection: "row",
                alignItems: "center",
                gap: spacing[2],
              }}
            >
              <Button
                variant="ghost"
                width="min"
                disabled={isPublishing || isDownloading}
                onPress={() => setOpen(false)}
              >
                <Text>Cancel</Text>
              </Button>
              {!isMobileKeyboardOpen && publishButton}
            </View>
          </DialogFooter>
        </View>
      )}
    </ResponsiveDialog>
  );
}
