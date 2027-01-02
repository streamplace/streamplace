package media

import (
	"context"
	"testing"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/crypto/spkey"
)

func TestDefaultTranscodeTrust(t *testing.T) {
	ctx := context.Background()

	ownPriv, _, err := spkey.GenerateStreamKey()
	require.NoError(t, err)
	ownPub, err := ownPriv.PublicKey()
	require.NoError(t, err)

	streamerTrustedPriv, _, err := spkey.GenerateStreamKey()
	require.NoError(t, err)
	streamerTrustedPub, err := streamerTrustedPriv.PublicKey()
	require.NoError(t, err)

	nodeTrustedPriv, _, err := spkey.GenerateStreamKey()
	require.NoError(t, err)
	nodeTrustedPub, err := nodeTrustedPriv.PublicKey()
	require.NoError(t, err)

	untrustedPriv, _, err := spkey.GenerateStreamKey()
	require.NoError(t, err)
	untrustedPub, err := untrustedPriv.PublicKey()
	require.NoError(t, err)

	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{
		DID: syntax.DID("did:web:per-streamer.example"),
		Keys: map[string]identity.VerificationMethod{
			"atproto": {Type: "Multikey", PublicKeyMultibase: streamerTrustedPub.Multibase()},
		},
	})
	dir.Insert(identity.Identity{
		DID: syntax.DID("did:web:node-trusted.example"),
		Keys: map[string]identity.VerificationMethod{
			"atproto": {Type: "Multikey", PublicKeyMultibase: nodeTrustedPub.Multibase()},
		},
	})

	trust := &DefaultTranscodeTrust{
		CLI: &config.CLI{
			ServerHost:         "station.example",
			BroadcasterHost:    "station.example",
			TrustedTranscoders: []string{"did:web:node-trusted.example"},
		},
		Directory:    func() identity.Directory { return dir },
		OwnSignerKey: func() (string, error) { return ownPub.DIDKey(), nil },
	}
	tc := TrustContext{
		SourceDID:         "did:plc:creator",
		SourceTrustedDIDs: []string{"did:web:per-streamer.example"},
	}

	// IsTrustedDID covers creator, own station, per-streamer trusted, and node trusted.
	for _, did := range []string{
		"did:plc:creator",
		"did:web:station.example",
		"did:web:per-streamer.example",
		"did:web:node-trusted.example",
	} {
		ok, err := trust.IsTrustedDID(ctx, did, tc)
		require.NoError(t, err)
		require.True(t, ok, "expected %s to be trusted", did)
	}
	ok, err := trust.IsTrustedDID(ctx, "did:web:stranger.example", tc)
	require.NoError(t, err)
	require.False(t, ok)

	// VerifyKey resolves keys across all layers and rejects untrusted keys.
	require.NoError(t, trust.VerifyKey(ctx, ownPub.DIDKey(), tc))
	require.NoError(t, trust.VerifyKey(ctx, streamerTrustedPub.DIDKey(), tc))
	require.NoError(t, trust.VerifyKey(ctx, nodeTrustedPub.DIDKey(), tc))
	require.ErrorIs(t, trust.VerifyKey(ctx, untrustedPub.DIDKey(), tc), ErrUntrustedTranscoder)
}
