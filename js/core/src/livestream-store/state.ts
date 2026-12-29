import { AppBskyActorDefs } from "@atproto/api";
import {
  ChatMessageViewHydrated,
  LivestreamViewHydrated,
  PinnedRecordViewHydrated,
  place,
} from "streamplace";
import type { CaptionClock, LiveCaption } from "../captions/live-cues";
import type { CaptionTrackView } from "../captions/tracks";

/**
 * A permission record plus its AT-URI, which is needed to apply deletion
 * events to records loaded before the websocket connection was established.
 */
export type LivestreamModerationPermission =
  place.stream.moderation.permission.Main & {
    uri?: string;
  };

export interface LivestreamState {
  profile: AppBskyActorDefs.ProfileViewBasic | null;
  chatIndex: { [key: string]: ChatMessageViewHydrated };
  chat: ChatMessageViewHydrated[];
  authors: { [key: string]: ChatMessageViewHydrated["chatProfile"] };
  livestream: LivestreamViewHydrated | null;
  viewers: number | null;
  /** Channel connections on this node, or null when the node doesn't report it. */
  presence: number | null;
  /** Running number of playback sessions this livestream has had. */
  viewTotal: number | null;
  pendingHides: string[];
  segment: place.stream.segment.Main | null;
  recentSegments: place.stream.segment.Main[];
  problems: LivestreamProblem[];
  /** The node's place.stream.ingest.defs#problems, also merged into problems. */
  ingestProblems: LivestreamProblem[];
  renditions: place.stream.defs.Rendition[];
  // Start of the oldest footage the node can rewind to, in ms.
  dvrStartMs: number | null;
  replyToMessage: ChatMessageViewHydrated | null;
  chatDraft: string;
  badgeSlots: {
    streamer: place.stream.badge.defs.BadgeSlot | null;
    user: place.stream.badge.defs.BadgeSlot | null;
  } | null;
  streamKey: string | null;
  setStreamKey: (key: string | null) => void;
  activeTeleport: place.stream.live.teleport.Main | null;
  activeTeleportUri: string | null;
  activeTeleportCID: string | null;
  canceledTeleportURIs: string[];
  setActiveTeleportUri: (uri: string | null) => void;
  websocketConnected: boolean;
  hasReceivedSegment: boolean;
  pinnedComment: PinnedRecordViewHydrated | null;
  moderationPermissions: LivestreamModerationPermission[];
  deletedModerationPermissionURIs: string[];
  /** Latest AT Protocol repo revision applied for each moderation record URI. */
  moderationPermissionRevisions: Record<string, string>;
  setModerationPermissions: (
    permissions: LivestreamModerationPermission[],
  ) => void;
  localLivestreamURI: string | null;
  setLocalLivestreamURI: (uri: string | null) => void;
  /** Caption tracks seen in liveCue events, in arrival order. */
  captionTracks: CaptionTrackView[];
  /** Recent live caption cues by cue id; see reduceLiveCaption. */
  liveCaptions: Record<string, LiveCaption>;
  captionClock: CaptionClock | null;
}

export interface LivestreamProblem {
  code: string;
  message: string;
  severity: "error" | "warning" | "info";
  link?: string;
}
