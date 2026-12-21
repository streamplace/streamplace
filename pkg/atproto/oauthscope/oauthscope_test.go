package oauthscope

import (
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	scopeBskyPostCreate  = "repo?collection=app.bsky.feed.post&action=create"
	scopeBskyActorStatus = "repo?collection=app.bsky.actor.status"
)

func TestGrants(t *testing.T) {
	tests := []struct {
		name    string
		granted string
		wanted  string
		want    bool
	}{
		{
			name:    "exact query form",
			granted: "atproto blob:*/* " + scopeBskyPostCreate + " " + scopeBskyActorStatus,
			wanted:  scopeBskyPostCreate,
			want:    true,
		},
		{
			name:    "Tranquil PDS positional single-collection with action",
			granted: "atproto blob:*/* repo:app.bsky.feed.post?action=create repo:app.bsky.actor.status",
			wanted:  scopeBskyPostCreate,
			want:    true,
		},
		{
			name:    "Tranquil PDS positional single-collection default all actions",
			granted: "atproto blob:*/* repo:app.bsky.actor.status",
			wanted:  scopeBskyActorStatus,
			want:    true,
		},
		{
			name:    "reordered query parameters",
			granted: "atproto repo?action=create&collection=app.bsky.feed.post",
			wanted:  scopeBskyPostCreate,
			want:    true,
		},
		{
			name:    "multi-collection scope grants included collection",
			granted: "atproto repo?collection=app.bsky.actor.status&collection=app.bsky.feed.post&action=create",
			wanted:  scopeBskyPostCreate,
			want:    true,
		},
		{
			name:    "multi-collection create-only does not grant all-actions status",
			granted: "atproto repo?collection=app.bsky.actor.status&collection=app.bsky.feed.post&action=create",
			wanted:  scopeBskyActorStatus,
			want:    false,
		},
		{
			name:    "full collection permission implies create action",
			granted: "atproto repo:app.bsky.feed.post",
			wanted:  scopeBskyPostCreate,
			want:    true,
		},
		{
			name:    "split individual action scopes combine to satisfy default all-actions",
			granted: "atproto repo:app.bsky.actor.status?action=create repo:app.bsky.actor.status?action=update repo:app.bsky.actor.status?action=delete",
			wanted:  scopeBskyActorStatus,
			want:    true,
		},
		{
			name:    "explicit all actions satisfies omitted action",
			granted: "atproto repo:app.bsky.actor.status?action=create&action=update&action=delete",
			wanted:  scopeBskyActorStatus,
			want:    true,
		},
		{
			name:    "partial split actions do not satisfy all-actions",
			granted: "atproto repo:app.bsky.actor.status?action=create repo:app.bsky.actor.status?action=update",
			wanted:  scopeBskyActorStatus,
			want:    false,
		},
		{
			name:    "wildcard repo grants any collection and action",
			granted: "atproto repo:*",
			wanted:  scopeBskyPostCreate + " " + scopeBskyActorStatus,
			want:    true,
		},
		{
			name:    "wildcard repo create-only grants post create",
			granted: "atproto repo:*?action=create",
			wanted:  scopeBskyPostCreate,
			want:    true,
		},
		{
			name:    "wildcard repo create-only does not grant all-actions status",
			granted: "atproto repo:*?action=create",
			wanted:  scopeBskyActorStatus,
			want:    false,
		},
		{
			name:    "transition:generic grants repo permissions",
			granted: "atproto transition:generic",
			wanted:  scopeBskyPostCreate + " " + scopeBskyActorStatus,
			want:    true,
		},
		{
			name:    "wrong action denied",
			granted: "atproto repo:app.bsky.feed.post?action=delete",
			wanted:  scopeBskyPostCreate,
			want:    false,
		},
		{
			name:    "similar prefix collection denied",
			granted: "atproto repo:app.bsky.feed.postgate?action=create",
			wanted:  scopeBskyPostCreate,
			want:    false,
		},
		{
			name:    "declined Bluesky scopes denied",
			granted: "atproto blob:*/* include:place.stream.authFull repo:place.stream.livestream",
			wanted:  scopeBskyPostCreate,
			want:    false,
		},
		{
			name:    "trailing question mark and duplicate actions accepted",
			granted: "atproto repo:app.bsky.actor.status? repo:app.bsky.feed.post?action=create&action=create",
			wanted:  scopeBskyPostCreate + " " + scopeBskyActorStatus,
			want:    true,
		},
		{
			name:    "invalid mixed positional and query collection ignored",
			granted: "atproto repo:app.bsky.feed.post?collection=app.bsky.feed.post&action=create",
			wanted:  scopeBskyPostCreate,
			want:    false,
		},
		{
			name:    "unknown attenuating param in granted ignored",
			granted: "atproto repo:app.bsky.feed.post?action=create&futureParam=1",
			wanted:  scopeBskyPostCreate,
			want:    false,
		},
		{
			name:    "partial collection wildcard rejected",
			granted: "atproto repo:app.bsky.*?action=create",
			wanted:  scopeBskyPostCreate,
			want:    false,
		},
		{
			name:    "malformed wanted token rejected",
			granted: "atproto repo:*",
			wanted:  "repo?collection=app.bsky.feed.post&unknown=1",
			want:    false,
		},
		{
			name:    "rpc percent-encoded audience fragment normalized",
			granted: "atproto rpc?aud=did:web:api.bsky.app#bsky_appview&lxm=app.bsky.actor.getProfile",
			wanted:  "rpc:app.bsky.actor.getProfile?aud=did:web:api.bsky.app%23bsky_appview",
			want:    true,
		},
		{
			name:    "rpc wildcard both lxm and aud rejected",
			granted: "atproto rpc:*?aud=*",
			wanted:  "rpc:app.bsky.actor.getProfile?aud=did:web:api.bsky.app%23bsky_appview",
			want:    false,
		},
		{
			name:    "transition:generic covers non-chat rpc method",
			granted: "atproto transition:generic",
			wanted:  "rpc:app.bsky.actor.getProfile?aud=did:web:api.bsky.app%23bsky_appview",
			want:    true,
		},
		{
			name:    "transition:generic excludes chat.bsky rpc method",
			granted: "atproto transition:generic",
			wanted:  "rpc:chat.bsky.convo.listConvos?aud=did:web:api.bsky.chat%23bsky_chat",
			want:    false,
		},
		{
			name:    "transition:generic alone does not satisfy wildcard rpc:*",
			granted: "atproto transition:generic",
			wanted:  "rpc:*?aud=did:web:api.bsky.app%23bsky_appview",
			want:    false,
		},
		{
			name:    "transition:generic plus transition:chat.bsky satisfies wildcard rpc:*",
			granted: "atproto transition:generic transition:chat.bsky",
			wanted:  "rpc:*?aud=did:web:api.bsky.app%23bsky_appview",
			want:    true,
		},
		{
			name:    "blob plus sign in MIME type preserved",
			granted: "atproto blob?accept=image/svg+xml",
			wanted:  "blob:image/svg+xml",
			want:    true,
		},
		{
			name:    "blob wildcard covers specific MIME type",
			granted: "atproto blob:image/*",
			wanted:  "blob:image/png",
			want:    true,
		},
		{
			name:    "account manage implies read",
			granted: "atproto account:email?action=manage",
			wanted:  "account:email",
			want:    true,
		},
		{
			name:    "account read does not imply manage",
			granted: "atproto account:email",
			wanted:  "account:email?action=manage",
			want:    false,
		},
		{
			name:    "identity wildcard covers handle",
			granted: "atproto identity:*",
			wanted:  "identity:handle",
			want:    true,
		},
		{
			name:    "include positional and query forms equivalent",
			granted: "atproto include?nsid=place.stream.authFull",
			wanted:  "include:place.stream.authFull",
			want:    true,
		},
		{
			name:    "empty wanted always satisfied",
			granted: "atproto",
			wanted:  "",
			want:    true,
		},
		{
			name:    "empty granted denies non-empty wanted",
			granted: "",
			wanted:  scopeBskyPostCreate,
			want:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, Grants(tt.granted, tt.wanted))
		})
	}
}

func TestSessionGrantsLegacyEmpty(t *testing.T) {
	require.True(t, SessionGrants("", scopeBskyPostCreate))
	require.True(t, SessionGrants("   ", scopeBskyActorStatus))
	require.False(t, SessionGrants("atproto", scopeBskyPostCreate))
	require.True(t, SessionGrants("atproto repo:app.bsky.feed.post?action=create", scopeBskyPostCreate))
}
