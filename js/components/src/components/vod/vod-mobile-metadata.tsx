import { formatHandle, formatHandleWithAt } from "@streamplace/core";
import {
  Eraser,
  Scissors,
  Share2,
  SlidersHorizontal,
  Trash2,
} from "lucide-react-native";
import { useCallback, useContext, useEffect, useState } from "react";
import { Linking, Pressable, useWindowDimensions, View } from "react-native";
import { place } from "streamplace";
import { createStore, useStore } from "zustand";
import { useAuthor } from "../../hooks/useAuthor";
import { useAvatar } from "../../hooks/useAvatar";
import { useCanClip } from "../../hooks/useCanClip";
import { useTitle } from "../../hooks/useTitle";
import { spacing } from "../../lib/theme/tokens";
import { PlayerContext } from "../../player-store/context";
import {
  useCanModerate,
  useNetworkProfileUrl,
  useUrl,
} from "../../streamplace-store";
import { usePDSAgent } from "../../streamplace-store/xrpc";
import { gap, layout, useTheme } from "../../ui";
import { VideoContext } from "../../video-store/context";
import { useVideoStore } from "../../video-store/video-store";
import { ShareSheet } from "../share/sharesheet";
import {
  Avatar,
  Button,
  Dialog,
  DialogFooter,
  ResponsiveDialog,
  SegmentedTabs,
  useToast,
} from "../ui";
import { Text } from "../ui/text";
import { LikeButton } from "./like-button";

const NARROW_BREAKPOINT = 480;
const emptyEmbeddedStore = createStore<{ embedded: boolean }>()(() => ({
  embedded: false,
}));

function rkeyFromAturi(aturi: string): string {
  return aturi.split("/").pop() ?? "";
}

function authorityFromAturi(aturi?: string | null): string | undefined {
  if (!aturi || !aturi.startsWith("at://")) return undefined;
  return aturi.slice("at://".length).split("/")[0] || undefined;
}

export function VodMobileMetadata() {
  const video = useVideoStore((x) => x.video);
  const aturi = useVideoStore((x) => x.aturi);
  const videoCtx = useContext(VideoContext);
  const title = useTitle();
  const author = useAuthor();
  const avatar = useAvatar();
  const baseUrl = useUrl();
  const profileUrl = useNetworkProfileUrl();
  const agent = usePDSAgent();
  const toast = useToast();
  const { width } = useWindowDimensions();
  const { theme } = useTheme();
  const playerCtx = useContext(PlayerContext);
  const playerStore = playerCtx
    ? Object.values(playerCtx.players)[0]
    : undefined;
  const embedded = useStore(
    playerStore ?? emptyEmbeddedStore,
    (x) => x.embedded,
  );
  const canClip = useCanClip("vod");

  const record = video?.record as place.stream.video.Main | undefined;
  const sourceClip =
    record?.source &&
    "$type" in record.source &&
    record.source.$type === "place.stream.media.defs#sourceClip"
      ? (record.source as { video: string })
      : null;
  const sourceLivestream =
    record?.source &&
    "$type" in record.source &&
    record.source.$type === "place.stream.media.defs#sourceLivestream"
      ? (record.source as { streamer: string })
      : null;
  const sourceStreamerDid =
    video?.sourceStreamerDid ??
    sourceLivestream?.streamer ??
    authorityFromAturi(sourceClip?.video);
  const isClip = Boolean(sourceStreamerDid || sourceClip || sourceLivestream);

  const modTargetDid = isClip ? sourceStreamerDid : video?.author.did;
  const modPerms = useCanModerate(modTargetDid);
  const isClipAuthor = Boolean(
    isClip && agent?.did && video?.author.did === agent.did,
  );
  const canGateClip = Boolean(
    isClip && sourceStreamerDid && (modPerms.isOwner || modPerms.canClip),
  );
  const canDeleteClip = canGateClip || isClipAuthor;
  const canManageVodPolicy = Boolean(!isClip && modPerms.canManageLivestream);
  const canRedactVod = Boolean(
    !isClip && (modPerms.isOwner || modPerms.canClip),
  );

  const currentPolicy =
    (video?.clippingPolicy as "everyone" | "mods" | "off" | undefined) ??
    (record?.clippingPolicy as "everyone" | "mods" | "off" | undefined) ??
    "everyone";

  const [showPolicyDialog, setShowPolicyDialog] = useState(false);
  const [selectedPolicy, setSelectedPolicy] = useState<
    "everyone" | "mods" | "off"
  >(currentPolicy);
  const [savingPolicy, setSavingPolicy] = useState(false);

  const [showDeleteDialog, setShowDeleteDialog] = useState(false);
  const [deletingClip, setDeletingClip] = useState(false);
  const [clipDeleted, setClipDeleted] = useState(false);

  useEffect(() => {
    setSelectedPolicy(currentPolicy);
  }, [currentPolicy]);

  useEffect(() => {
    setClipDeleted(false);
  }, [aturi]);

  const handleSavePolicy = useCallback(async () => {
    if (!agent || !video) return;
    setSavingPolicy(true);
    try {
      await agent.client.call(place.stream.media.updateVideo, {
        uri: video.uri as any,
        clippingPolicy: selectedPolicy,
      });
      videoCtx?.store.getState().setVideo({
        ...video,
        clippingPolicy: selectedPolicy,
        record: {
          ...(video.record as unknown as Record<string, unknown>),
          clippingPolicy: selectedPolicy,
        } as unknown as typeof video.record,
      });
      setShowPolicyDialog(false);
      toast.show("Clipping permissions updated", "");
    } catch (err) {
      toast.show(
        "Failed to update clipping permissions",
        err instanceof Error ? err.message : "Please try again",
      );
    } finally {
      setSavingPolicy(false);
    }
  }, [agent, selectedPolicy, toast, video, videoCtx]);

  const handleDeleteClip = useCallback(async () => {
    if (!agent || !video) return;
    setDeletingClip(true);
    try {
      if (canGateClip && sourceStreamerDid) {
        try {
          await agent.client.call(place.stream.moderation.createClipGate, {
            streamer: sourceStreamerDid as any,
            clipUri: video.uri as any,
          });
        } catch (err) {
          const msg = err instanceof Error ? err.message : String(err);
          if (modPerms.isOwner && msg.includes("SessionNotFound")) {
            await agent.client.create(
              place.stream.clip.gate,
              {
                hiddenClip: video.uri as any,
                createdAt: new Date().toISOString() as any,
              },
              { repo: sourceStreamerDid as any },
            );
          } else {
            throw err;
          }
        }
      } else if (isClipAuthor && agent.did) {
        await agent.com.atproto.repo.deleteRecord({
          repo: agent.did,
          collection: "place.stream.video",
          rkey: rkeyFromAturi(video.uri),
        });
      }
      setShowDeleteDialog(false);
      setClipDeleted(true);
      playerStore?.getState().setUserInteraction();
      toast.show("Clip deleted", "This clip has been hidden and disabled.");
    } catch (err) {
      toast.show(
        "Failed to delete clip",
        err instanceof Error ? err.message : "Please try again",
      );
    } finally {
      setDeletingClip(false);
    }
  }, [
    agent,
    canGateClip,
    isClipAuthor,
    modPerms.isOwner,
    playerStore,
    sourceStreamerDid,
    toast,
    video,
  ]);

  if (!video || !aturi) return null;

  if (clipDeleted) {
    return (
      <View
        testID="vod-clip-deleted-banner"
        style={{
          padding: spacing[3],
          borderRadius: theme.borderRadius.md,
          backgroundColor: theme.colors.surface2,
          borderWidth: 1,
          borderColor: theme.colors.border,
          gap: spacing[1],
        }}
      >
        <Text size="base" weight="semibold">
          Clip deleted
        </Text>
        <Text size="sm" color="muted">
          This clip is no longer available for viewing or playback.
        </Text>
      </View>
    );
  }

  const wide = width >= NARROW_BREAKPOINT;
  const profile = author ?? video.author;
  const userSeg = formatHandle(profile);
  const rkey = rkeyFromAturi(aturi);

  const shareTarget = {
    url: `${baseUrl}/${userSeg}/video/${rkey}`,
    embedUrl: `${baseUrl}/embed/${userSeg}/video/${rkey}`,
    message: `Check out "${title || "this video"}" on Streamplace!`,
  };

  const titleEl = (
    <Text size="base" weight="semibold" numberOfLines={2}>
      {title || "Untitled"}
    </Text>
  );

  const channel = (
    <Pressable
      accessibilityRole="link"
      accessibilityLabel={`Open profile for ${userSeg}`}
      onPress={() => Linking.openURL(profileUrl(profile))}
      style={[
        layout.flex.row,
        layout.flex.alignCenter,
        gap.all[2],
        { flexShrink: 1, minWidth: 0 },
      ]}
    >
      <Avatar src={avatar} name={userSeg} size="md" />
      <Text
        size="sm"
        weight="medium"
        numberOfLines={1}
        style={{ flexShrink: 1, minWidth: 0 }}
      >
        {formatHandleWithAt(profile)}
      </Text>
    </Pressable>
  );

  const actions = (
    <View
      style={[
        layout.flex.row,
        layout.flex.alignCenter,
        gap.all[2],
        { flexShrink: 0, flexWrap: "wrap" },
      ]}
    >
      <LikeButton subjectUri={video.uri} />
      {!embedded && canClip && (
        <Button
          testID="vod-clip-button"
          accessibilityLabel="Create clip"
          variant="secondary"
          size="sm"
          width="min"
          onPress={() => playerStore?.getState().setClipModalOpen(true)}
        >
          <Scissors size={spacing[4]} color={theme.colors.foreground} />
          <Text size="sm">Clip</Text>
        </Button>
      )}
      {!embedded && canManageVodPolicy && (
        <Button
          testID="vod-clip-policy-button"
          accessibilityLabel="Clip settings"
          variant="secondary"
          size="sm"
          width="min"
          onPress={() => setShowPolicyDialog(true)}
        >
          <SlidersHorizontal
            size={spacing[4]}
            color={theme.colors.foreground}
          />
          <Text size="sm">Clip settings</Text>
        </Button>
      )}
      {!embedded && canRedactVod && (
        <Button
          testID="vod-redact-button"
          accessibilityLabel="Redact video"
          variant="secondary"
          size="sm"
          width="min"
          onPress={() => playerStore?.getState().setRedactModalOpen?.(true)}
        >
          <Eraser size={spacing[4]} color={theme.colors.foreground} />
          <Text size="sm">Redact</Text>
        </Button>
      )}
      {!embedded && canDeleteClip && (
        <Button
          testID="vod-delete-clip-button"
          accessibilityLabel="Delete clip"
          variant="danger"
          size="sm"
          width="min"
          onPress={() => setShowDeleteDialog(true)}
        >
          <Trash2
            size={spacing[4]}
            color={theme.colors.destructiveForeground}
          />
          <Text size="sm" style={{ color: theme.colors.destructiveForeground }}>
            Delete clip
          </Text>
        </Button>
      )}
      <ShareSheet target={shareTarget}>
        <Button variant="secondary" size="sm" width="min">
          <Share2 size={spacing[4]} color={theme.colors.foreground} />
          <Text size="sm">Share</Text>
        </Button>
      </ShareSheet>
    </View>
  );

  const dialogs = (
    <>
      {canManageVodPolicy && (
        <ResponsiveDialog
          open={showPolicyDialog}
          onOpenChange={setShowPolicyDialog}
          title="Clipping permissions"
          description="Choose who can create clips from this video."
          size="sm"
        >
          <View style={{ gap: spacing[3], paddingVertical: spacing[2] }}>
            <SegmentedTabs
              options={[
                { label: "Everyone", value: "everyone" },
                { label: "Mods only", value: "mods" },
                { label: "Off", value: "off" },
              ]}
              value={selectedPolicy}
              onChange={(v) =>
                setSelectedPolicy(v as "everyone" | "mods" | "off")
              }
            />
          </View>
          <DialogFooter>
            <Button
              width="min"
              variant="secondary"
              onPress={() => setShowPolicyDialog(false)}
              disabled={savingPolicy}
            >
              <Text>Cancel</Text>
            </Button>
            <Button
              testID="vod-save-clip-policy-button"
              width="min"
              variant="primary"
              onPress={handleSavePolicy}
              disabled={savingPolicy}
            >
              <Text>{savingPolicy ? "Saving..." : "Save"}</Text>
            </Button>
          </DialogFooter>
        </ResponsiveDialog>
      )}
      {canDeleteClip && (
        <Dialog
          open={showDeleteDialog}
          onOpenChange={setShowDeleteDialog}
          title="Delete clip?"
          description="This hides the clip from video lists and disables playback."
          dismissible={!deletingClip}
        >
          <DialogFooter>
            <Button
              width="min"
              variant="secondary"
              onPress={() => setShowDeleteDialog(false)}
              disabled={deletingClip}
            >
              <Text>Cancel</Text>
            </Button>
            <Button
              testID="vod-confirm-delete-clip-button"
              width="min"
              variant="danger"
              onPress={handleDeleteClip}
              disabled={deletingClip}
            >
              <Text style={{ color: theme.colors.destructiveForeground }}>
                {deletingClip ? "Deleting..." : "Delete clip"}
              </Text>
            </Button>
          </DialogFooter>
        </Dialog>
      )}
    </>
  );

  if (wide) {
    return (
      <View style={{ gap: spacing[2] }}>
        {titleEl}
        <View
          style={[
            layout.flex.row,
            layout.flex.alignCenter,
            layout.flex.spaceBetween,
            gap.all[3],
          ]}
        >
          {channel}
          {actions}
        </View>
        {dialogs}
      </View>
    );
  }

  return (
    <View style={{ gap: spacing[2] }}>
      {titleEl}
      {channel}
      {actions}
      {dialogs}
    </View>
  );
}
