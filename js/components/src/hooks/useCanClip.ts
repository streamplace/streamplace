import { useContext } from "react";
import type { place } from "streamplace";
import { createStore, useStore } from "zustand";
import { useLivestreamStoreOptional } from "../livestream-store";
import { PlayerContext } from "../player-store/context";
import { useCanModerate } from "../streamplace-store/moderation";
import { useVideoStoreOptional } from "../video-store";

const fallbackModeStore = createStore<{ mode: "live" | "vod" }>()(() => ({
  mode: "live",
}));

function authorityFromAtUri(uri?: string | null): string | undefined {
  if (!uri || !uri.startsWith("at://")) return undefined;
  const authority = uri.slice("at://".length).split("/")[0];
  return authority || undefined;
}

/**
 * Reports whether clipping is allowed for the currently active stream or video,
 * combining S2PA-burned segment policy, post-facto video policy overrides, and
 * the viewer's 'clip' moderation delegation when restricted to moderators.
 */
export function useCanClip(modeOverride?: "live" | "vod"): boolean {
  const playerCtx = useContext(PlayerContext);
  const firstPlayer = playerCtx
    ? Object.values(playerCtx.players)[0]
    : undefined;
  const storeMode = useStore(firstPlayer ?? fallbackModeStore, (x) => x.mode);
  const mode = modeOverride ?? storeMode;

  const livePolicy = useLivestreamStoreOptional(
    (x) => x.segment?.distributionPolicy?.clippingPolicy,
  );
  const liveDvrEnabled = useLivestreamStoreOptional(
    (x) => x.segment?.distributionPolicy?.dvrEnabled,
  );
  const liveStreamerDid = useLivestreamStoreOptional(
    (x) => x.segment?.creator ?? x.livestream?.author?.did ?? x.profile?.did,
  );

  const video = useVideoStoreOptional((x) => x.video);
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
  const vodSourceStreamerDid =
    video?.sourceStreamerDid ??
    sourceLivestream?.streamer ??
    authorityFromAtUri(sourceClip?.video);
  const vodStreamerDid = vodSourceStreamerDid ?? video?.author?.did;
  const vodPolicy =
    video?.clippingPolicy ??
    (vodSourceStreamerDid ? undefined : record?.clippingPolicy) ??
    "everyone";

  const effectiveLivePolicy =
    liveDvrEnabled === false ? "off" : (livePolicy ?? "everyone");
  const policy = mode === "vod" ? vodPolicy : effectiveLivePolicy;
  const governingDid = mode === "vod" ? vodStreamerDid : liveStreamerDid;

  const { isOwner, canClip } = useCanModerate(
    policy === "mods" ? governingDid : null,
  );

  if (policy === "off") {
    return false;
  }
  if (policy === "mods") {
    return Boolean(isOwner || canClip);
  }
  return true;
}
