// Vanilla Zustand store for the livestream state. No React imports.
//
// The React bindings (`useLivestreamStore`, `useLivestreamStoreOptional`,
// `getStoreFromContext`, etc.) live in @streamplace/components.
import { createStore, StoreApi } from "zustand";
import { LivestreamState } from "./state";

export type LivestreamStore = StoreApi<LivestreamState>;

export const makeLivestreamStore = (): StoreApi<LivestreamState> => {
  return createStore<LivestreamState>()((set) => ({
    profile: null,
    chatIndex: {},
    chat: [],
    livestream: null,
    viewers: null,
    presence: null,
    viewTotal: null,
    pendingHides: [],
    segment: null,
    renditions: [],
    dvrStartMs: null,
    replyToMessage: null,
    chatDraft: "",
    badgeSlots: null,
    streamKey: null,
    setStreamKey: (sk) => set({ streamKey: sk }),
    authors: {},
    recentSegments: [],
    problems: [],
    ingestProblems: [],
    activeTeleport: null,
    activeTeleportUri: null,
    activeTeleportCID: null,
    canceledTeleportURIs: [],
    setActiveTeleportUri: (uri) =>
      set((state) =>
        uri === state.activeTeleportUri
          ? state
          : {
              activeTeleportUri: uri,
              activeTeleportCID: null,
              activeTeleport: null,
            },
      ),
    websocketConnected: false,
    hasReceivedSegment: false,
    pinnedComment: null,
    moderationPermissions: [],
    deletedModerationPermissionURIs: [],
    moderationPermissionRevisions: {},
    setModerationPermissions: (permissions) =>
      set((state) => {
        const deletedURIs = new Set(state.deletedModerationPermissionURIs);
        return {
          moderationPermissions: permissions.filter(
            (permission) => !permission.uri || !deletedURIs.has(permission.uri),
          ),
        };
      }),
    localLivestreamURI: null,
    setLocalLivestreamURI: (uri) => set({ localLivestreamURI: uri }),
    captionTracks: [],
    liveCaptions: {},
    captionClock: null,
  }));
};
