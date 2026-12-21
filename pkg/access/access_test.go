package access

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSpaceAndGrantURIRoundTrip(t *testing.T) {
	space := SpaceURI("did:web:node.example")
	require.Equal(t, "at:space/did:web:node.example/place.stream.access.control/self", space)

	policy := PolicyURI("did:web:node.example")
	require.Equal(t, "at:space/did:web:node.example/place.stream.access.control/self/did:web:node.example/place.stream.access.policy/self", policy)

	uri := GrantURI("did:web:node.example", "did:plc:ewvi7nxzyoun6zhxrhs64oiz", "3jui7kd54zh2y")
	require.Equal(t, "at:space/did:web:node.example/place.stream.access.control/self/did:plc:ewvi7nxzyoun6zhxrhs64oiz/place.stream.access.grant/3jui7kd54zh2y", uri)

	ref, err := ParseGrantURI(uri)
	require.NoError(t, err)
	require.Equal(t, GrantRef{
		Authority: "did:web:node.example",
		Author:    "did:plc:ewvi7nxzyoun6zhxrhs64oiz",
		RKey:      "3jui7kd54zh2y",
	}, ref)
}

func TestParseSpaceRecordURIUpstreamExample(t *testing.T) {
	uri := "at:space/did:plc:ewvi7nxzyoun6zhxrhs64oiz/app.bsky.group/default/did:plc:44ybard66vv44zksje25o7dz/app.bsky.feed.post/3jui7kd54zh2y"
	ref, err := ParseSpaceRecordURI(uri)
	require.NoError(t, err)
	require.Equal(t, SpaceRecordRef{
		SpaceDID:   "did:plc:ewvi7nxzyoun6zhxrhs64oiz",
		SpaceType:  "app.bsky.group",
		SKey:       "default",
		AuthorDID:  "did:plc:44ybard66vv44zksje25o7dz",
		Collection: "app.bsky.feed.post",
		RKey:       "3jui7kd54zh2y",
	}, ref)

	// Upstream example is a valid space record URI, but not an access grant URI.
	_, err = ParseGrantURI(uri)
	require.Error(t, err)
}

func TestParseGrantURIRejectsInvalidShapes(t *testing.T) {
	for _, bad := range []string{
		"",
		"at://did:web:node.example/place.stream.access.grant/3jui7kd54zh2y",
		"at://did:web:node.example/space/place.stream.access.control/self/did:plc:ewvi7nxzyoun6zhxrhs64oiz/place.stream.access.grant/3jui7kd54zh2y",
		"ats://did:web:node.example/space/place.stream.access.control/self/did:plc:ewvi7nxzyoun6zhxrhs64oiz/place.stream.access.grant/3jui7kd54zh2y",
		SpaceURI("did:web:node.example"),
		PolicyURI("did:web:node.example"),
		// Handle instead of space DID
		"at:space/node.example/place.stream.access.control/self/did:plc:ewvi7nxzyoun6zhxrhs64oiz/place.stream.access.grant/3jui7kd54zh2y",
		// Handle instead of author DID
		"at:space/did:web:node.example/place.stream.access.control/self/alice.bsky.social/place.stream.access.grant/3jui7kd54zh2y",
		// Wrong space type
		"at:space/did:web:node.example/place.stream.other/self/did:plc:ewvi7nxzyoun6zhxrhs64oiz/place.stream.access.grant/3jui7kd54zh2y",
		// Wrong skey
		"at:space/did:web:node.example/place.stream.access.control/other/did:plc:ewvi7nxzyoun6zhxrhs64oiz/place.stream.access.grant/3jui7kd54zh2y",
		// Wrong collection
		"at:space/did:web:node.example/place.stream.access.control/self/did:plc:ewvi7nxzyoun6zhxrhs64oiz/place.stream.access.policy/3jui7kd54zh2y",
		// Missing rkey segment
		"at:space/did:web:node.example/place.stream.access.control/self/did:plc:ewvi7nxzyoun6zhxrhs64oiz/place.stream.access.grant",
		// Extra trailing segment
		"at:space/did:web:node.example/place.stream.access.control/self/did:plc:ewvi7nxzyoun6zhxrhs64oiz/place.stream.access.grant/3jui7kd54zh2y/extra",
		// Empty segment
		"at:space/did:web:node.example/place.stream.access.control/self//place.stream.access.grant/3jui7kd54zh2y",
	} {
		_, err := ParseGrantURI(bad)
		require.Error(t, err, bad)
	}
}

func TestRewriteLegacySpaceURI(t *testing.T) {
	legacy := "at://did:web:node.example/space/place.stream.access.control/self/did:plc:ewvi7nxzyoun6zhxrhs64oiz/place.stream.access.grant/3jui7kd54zh2y"
	got, changed, err := RewriteLegacySpaceURI(legacy)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "at:space/did:web:node.example/place.stream.access.control/self/did:plc:ewvi7nxzyoun6zhxrhs64oiz/place.stream.access.grant/3jui7kd54zh2y", got)

	// Already in new form is untouched.
	got2, changed2, err := RewriteLegacySpaceURI(got)
	require.NoError(t, err)
	require.False(t, changed2)
	require.Equal(t, got, got2)

	// Malformed legacy URI errors cleanly.
	_, _, err = RewriteLegacySpaceURI("at://not-a-did/space/place.stream.access.control/self/did:plc:ewvi7nxzyoun6zhxrhs64oiz/place.stream.access.grant/3jui7kd54zh2y")
	require.Error(t, err)
	_, _, err = RewriteLegacySpaceURI("at://did:web:node.example/place.stream.access.grant/3jui7kd54zh2y")
	require.Error(t, err)
}

func TestValidRoleAndMode(t *testing.T) {
	for _, r := range Roles {
		require.True(t, ValidRole(r))
	}
	require.False(t, ValidRole("viewer"))
	require.False(t, ValidRole("superuser"))
	require.True(t, ValidMode(ModeOpen))
	require.True(t, ValidMode(ModeAllowlist))
	require.True(t, ValidMode(ModeOff))
	require.False(t, ValidMode("closed"))
}

func TestParsePolicy(t *testing.T) {
	p, err := ParsePolicy("streamer=allowlist, vod=off,")
	require.NoError(t, err)
	require.Equal(t, map[string]string{RoleStreamer: ModeAllowlist, RoleVOD: ModeOff}, p)
	for _, bad := range []string{"streamer", "streamer=sometimes", "viewer=open", "wizard=open", "admin=open"} {
		_, err := ParsePolicy(bad)
		require.Error(t, err, bad)
	}
	p, err = ParsePolicy("")
	require.NoError(t, err)
	require.Empty(t, p)
}
