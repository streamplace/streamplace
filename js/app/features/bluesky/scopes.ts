// OAuth scope handling for optional Bluesky permissions. The scope values
// mirror pkg/atproto/lexicon_permission_sets.go on the Go side.
export {
  SCOPE_BSKY_ACTOR_STATUS,
  SCOPE_BSKY_POST_CREATE,
  grantsScope,
  scopeGrants,
  withoutBlueskyScopes,
} from "@streamplace/core";
