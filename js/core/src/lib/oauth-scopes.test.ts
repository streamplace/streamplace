import { describe, expect, it } from "vitest";
import {
  SCOPE_BSKY_ACTOR_STATUS,
  SCOPE_BSKY_POST_CREATE,
  grantsScope,
  scopeGrants,
  withoutBlueskyScopes,
} from "./oauth-scopes";

describe("grantsScope / scopeGrants", () => {
  describe("repo permission syntax variations (Tranquil PDS & ATProto spec)", () => {
    it("matches Streamplace's requested query form verbatim", () => {
      const granted =
        "atproto blob:*/* repo?collection=app.bsky.feed.post&action=create repo?collection=app.bsky.actor.status";
      expect(scopeGrants(granted, SCOPE_BSKY_POST_CREATE)).toBe(true);
      expect(scopeGrants(granted, SCOPE_BSKY_ACTOR_STATUS)).toBe(true);
    });

    it("matches Tranquil PDS positional collection form", () => {
      const granted =
        "atproto blob:*/* repo:app.bsky.feed.post?action=create repo:app.bsky.actor.status";
      expect(scopeGrants(granted, SCOPE_BSKY_POST_CREATE)).toBe(true);
      expect(scopeGrants(granted, SCOPE_BSKY_ACTOR_STATUS)).toBe(true);
    });

    it("matches reordered query parameters", () => {
      const granted =
        "atproto repo?action=create&collection=app.bsky.feed.post";
      expect(scopeGrants(granted, SCOPE_BSKY_POST_CREATE)).toBe(true);
    });

    it("matches multi-collection scopes containing the wanted collection", () => {
      const granted =
        "atproto repo?collection=app.bsky.actor.status&collection=app.bsky.feed.post&action=create";
      expect(scopeGrants(granted, SCOPE_BSKY_POST_CREATE)).toBe(true);
      // Only create was granted on actor.status, not update/delete
      expect(scopeGrants(granted, SCOPE_BSKY_ACTOR_STATUS)).toBe(false);
    });

    it("matches broader action sets (omitted action = create+update+delete)", () => {
      expect(
        scopeGrants("atproto repo:app.bsky.feed.post", SCOPE_BSKY_POST_CREATE),
      ).toBe(true);
      expect(
        scopeGrants(
          "atproto repo?collection=app.bsky.feed.post",
          SCOPE_BSKY_POST_CREATE,
        ),
      ).toBe(true);
      expect(
        scopeGrants(
          "atproto repo:app.bsky.feed.post?action=update&action=create",
          SCOPE_BSKY_POST_CREATE,
        ),
      ).toBe(true);
    });

    it("combines split individual action scopes to satisfy an all-actions grant", () => {
      const allThreeSplit = [
        "atproto",
        "repo:app.bsky.actor.status?action=create",
        "repo:app.bsky.actor.status?action=update",
        "repo:app.bsky.actor.status?action=delete",
      ].join(" ");
      expect(scopeGrants(allThreeSplit, SCOPE_BSKY_ACTOR_STATUS)).toBe(true);

      const explicitAllActions =
        "atproto repo:app.bsky.actor.status?action=create&action=update&action=delete";
      expect(scopeGrants(explicitAllActions, SCOPE_BSKY_ACTOR_STATUS)).toBe(
        true,
      );

      // Missing delete must NOT satisfy full actor.status grant
      const onlyTwo =
        "atproto repo:app.bsky.actor.status?action=create repo:app.bsky.actor.status?action=update";
      expect(scopeGrants(onlyTwo, SCOPE_BSKY_ACTOR_STATUS)).toBe(false);
    });

    it("handles wildcard repo scopes and transition:generic", () => {
      expect(scopeGrants("atproto repo:*", SCOPE_BSKY_POST_CREATE)).toBe(true);
      expect(scopeGrants("atproto repo:*", SCOPE_BSKY_ACTOR_STATUS)).toBe(true);
      expect(
        scopeGrants("atproto repo?collection=*", SCOPE_BSKY_ACTOR_STATUS),
      ).toBe(true);
      expect(
        scopeGrants("atproto repo:*?action=create", SCOPE_BSKY_POST_CREATE),
      ).toBe(true);
      expect(
        scopeGrants("atproto repo:*?action=create", SCOPE_BSKY_ACTOR_STATUS),
      ).toBe(false);
      expect(
        scopeGrants("atproto transition:generic", SCOPE_BSKY_POST_CREATE),
      ).toBe(true);
      expect(
        scopeGrants("atproto transition:generic", SCOPE_BSKY_ACTOR_STATUS),
      ).toBe(true);
    });

    it("rejects wrong actions, different collections, and prefix-similar NSIDs", () => {
      expect(
        scopeGrants(
          "atproto repo:app.bsky.feed.post?action=delete",
          SCOPE_BSKY_POST_CREATE,
        ),
      ).toBe(false);
      expect(
        scopeGrants(
          "atproto repo:app.bsky.feed.post?action=update",
          SCOPE_BSKY_POST_CREATE,
        ),
      ).toBe(false);
      expect(
        scopeGrants(
          "atproto repo:app.bsky.feed.postgate?action=create",
          SCOPE_BSKY_POST_CREATE,
        ),
      ).toBe(false);
      expect(
        scopeGrants(
          "atproto blob:*/* include:place.stream.authFull repo:place.stream.livestream",
          SCOPE_BSKY_POST_CREATE,
        ),
      ).toBe(false);
    });

    it("handles extra whitespace, duplicate params, and trailing question mark", () => {
      expect(
        scopeGrants(
          "  atproto   repo:app.bsky.feed.post?action=create&action=create  ",
          SCOPE_BSKY_POST_CREATE,
        ),
      ).toBe(true);
      expect(
        scopeGrants(
          "atproto repo:app.bsky.actor.status?",
          SCOPE_BSKY_ACTOR_STATUS,
        ),
      ).toBe(true);
    });

    it("ignores malformed or unknown-parameter granted scopes rather than over-granting", () => {
      // Both positional and collection param is invalid per ATProto spec
      expect(
        scopeGrants(
          "atproto repo:app.bsky.feed.post?collection=app.bsky.feed.post&action=create",
          SCOPE_BSKY_POST_CREATE,
        ),
      ).toBe(false);
      // Unknown param could attenuate permission; must not grant
      expect(
        scopeGrants(
          "atproto repo:app.bsky.feed.post?action=create&futureParam=1",
          SCOPE_BSKY_POST_CREATE,
        ),
      ).toBe(false);
      // Partial collection wildcard is forbidden by spec
      expect(
        scopeGrants(
          "atproto repo:app.bsky.*?action=create",
          SCOPE_BSKY_POST_CREATE,
        ),
      ).toBe(false);
      // Malformed percent encoding
      expect(
        scopeGrants("atproto repo:%ZZ?action=create", SCOPE_BSKY_POST_CREATE),
      ).toBe(false);
      // Malformed wanted token must not vacuously match
      expect(
        grantsScope(
          "atproto repo:*",
          "repo?collection=app.bsky.feed.post&unknown=1",
        ),
      ).toBe(false);
    });
  });

  describe("other ATProto resource types", () => {
    it("normalizes rpc scopes including percent-encoded audience fragments", () => {
      const granted =
        "atproto rpc?aud=did:web:api.bsky.app#bsky_appview&lxm=app.bsky.actor.getProfile";
      expect(
        grantsScope(
          granted,
          "rpc:app.bsky.actor.getProfile?aud=did:web:api.bsky.app%23bsky_appview",
        ),
      ).toBe(true);
      expect(
        grantsScope(
          "atproto rpc:*?aud=did:web:api.bsky.app%23bsky_appview",
          "rpc:app.bsky.actor.getProfile?aud=did:web:api.bsky.app%23bsky_appview",
        ),
      ).toBe(true);
      // Both lxm=* and aud=* is invalid per spec
      expect(
        grantsScope(
          "atproto rpc:*?aud=*",
          "rpc:app.bsky.actor.getProfile?aud=did:web:api.bsky.app%23bsky_appview",
        ),
      ).toBe(false);
      // transition:generic excludes chat.bsky.*, so it must not satisfy wildcard rpc:* alone
      expect(
        grantsScope(
          "atproto transition:generic",
          "rpc:app.bsky.actor.getProfile?aud=did:web:api.bsky.app%23bsky_appview",
        ),
      ).toBe(true);
      expect(
        grantsScope(
          "atproto transition:generic",
          "rpc:chat.bsky.convo.listConvos?aud=did:web:api.bsky.chat%23bsky_chat",
        ),
      ).toBe(false);
      expect(
        grantsScope(
          "atproto transition:generic",
          "rpc:*?aud=did:web:api.bsky.app%23bsky_appview",
        ),
      ).toBe(false);
      expect(
        grantsScope(
          "atproto transition:generic transition:chat.bsky",
          "rpc:*?aud=did:web:api.bsky.app%23bsky_appview",
        ),
      ).toBe(true);
    });

    it("normalizes blob scopes and preserves '+' in MIME types", () => {
      expect(
        grantsScope("atproto blob?accept=image/svg+xml", "blob:image/svg+xml"),
      ).toBe(true);
      expect(grantsScope("atproto blob:image/*", "blob:image/png")).toBe(true);
      expect(grantsScope("atproto blob:*/*", "blob:video/mp4")).toBe(true);
      expect(grantsScope("atproto blob:image/png", "blob:image/jpeg")).toBe(
        false,
      );
    });

    it("normalizes account, identity, and include scopes", () => {
      expect(
        grantsScope("atproto account:email?action=manage", "account:email"),
      ).toBe(true);
      expect(
        grantsScope("atproto account:email", "account:email?action=manage"),
      ).toBe(false);
      expect(
        grantsScope("atproto transition:email", "account:email?action=read"),
      ).toBe(true);
      expect(grantsScope("atproto identity:*", "identity:handle")).toBe(true);
      expect(
        grantsScope(
          "atproto include?nsid=place.stream.authFull",
          "include:place.stream.authFull",
        ),
      ).toBe(true);
    });
  });

  describe("legacy & empty scopes", () => {
    it("treats null or empty sessionScope as full grant in scopeGrants", () => {
      expect(scopeGrants(null, SCOPE_BSKY_POST_CREATE)).toBe(true);
      expect(scopeGrants("", SCOPE_BSKY_POST_CREATE)).toBe(true);
      expect(scopeGrants("   ", SCOPE_BSKY_POST_CREATE)).toBe(true);
    });

    it("treats empty granted scope as denying non-empty wanted in grantsScope", () => {
      expect(grantsScope("", SCOPE_BSKY_POST_CREATE)).toBe(false);
      expect(grantsScope("atproto", "")).toBe(true);
    });

    it("checks multiple space-separated wanted scopes", () => {
      const granted =
        "atproto repo:app.bsky.feed.post?action=create repo:app.bsky.actor.status";
      expect(
        grantsScope(
          granted,
          `${SCOPE_BSKY_POST_CREATE} ${SCOPE_BSKY_ACTOR_STATUS}`,
        ),
      ).toBe(true);
      expect(
        grantsScope(
          "atproto repo:app.bsky.feed.post?action=create",
          `${SCOPE_BSKY_POST_CREATE} ${SCOPE_BSKY_ACTOR_STATUS}`,
        ),
      ).toBe(false);
    });
  });
});

describe("withoutBlueskyScopes", () => {
  it("strips Bluesky repo write scopes in any syntax while preserving other tokens verbatim", () => {
    const scope = [
      "atproto",
      "blob:*/*",
      "repo?collection=app.bsky.feed.post&action=create",
      "repo:app.bsky.actor.status",
      "repo?action=create&collection=app.bsky.graph.follow",
      "rpc:app.bsky.actor.getProfile?aud=did:web:api.bsky.app%23bsky_appview",
      "include:place.stream.authFull",
      "repo?collection=place.stream.livestream",
    ].join(" ");

    expect(withoutBlueskyScopes(scope)).toBe(
      [
        "atproto",
        "blob:*/*",
        "rpc:app.bsky.actor.getProfile?aud=did:web:api.bsky.app%23bsky_appview",
        "include:place.stream.authFull",
        "repo?collection=place.stream.livestream",
      ].join(" "),
    );
  });

  it("drops only app.bsky.* collections from a mixed multi-collection repo scope", () => {
    const scope =
      "atproto repo?collection=app.bsky.feed.post&collection=place.stream.livestream&action=create";
    expect(withoutBlueskyScopes(scope)).toBe(
      "atproto repo?collection=place.stream.livestream&action=create",
    );
  });
});
