package model

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func signingKeyFixture(repo, rkey, signer, rev string) *SigningKey {
	return &SigningKey{
		URI:       "at://" + repo + "/place.stream.key/" + rkey,
		DID:       signer,
		RepoDID:   repo,
		RepoRev:   rev,
		CreatedAt: time.Now().UTC(),
	}
}

func TestSigningKeySameRecordKeyInTwoRepos(t *testing.T) {
	ctx := context.Background()
	mod := indexedTestDB(t)
	require.NoError(t, mod.UpdateSigningKey(signingKeyFixture("did:plc:a", "same", "did:key:a", "1")))
	require.NoError(t, mod.UpdateSigningKey(signingKeyFixture("did:plc:b", "same", "did:key:b", "1")))

	revoked, err := mod.RevokeSigningKey(ctx, "at://did:plc:a/place.stream.key/same", "2", time.Now())
	require.NoError(t, err)
	require.NotNil(t, revoked)
	require.Equal(t, "did:key:a", revoked.DID)

	_, err = mod.GetSigningKey(ctx, "did:key:a", "did:plc:a")
	require.ErrorContains(t, err, "signing key revoked")
	key, err := mod.GetSigningKey(ctx, "did:key:b", "did:plc:b")
	require.NoError(t, err)
	require.NotNil(t, key)
}

func TestSigningKeyDuplicateGrantsRevokeOnLast(t *testing.T) {
	ctx := context.Background()
	mod := indexedTestDB(t)
	one := signingKeyFixture("did:plc:a", "one", "did:key:shared", "1")
	two := signingKeyFixture("did:plc:a", "two", "did:key:shared", "2")
	require.NoError(t, mod.UpdateSigningKey(one))
	require.NoError(t, mod.UpdateSigningKey(two))

	revoked, err := mod.RevokeSigningKey(ctx, one.URI, "3", time.Now())
	require.NoError(t, err)
	require.Nil(t, revoked, "another grant still authorizes the key")
	key, err := mod.GetSigningKey(ctx, "did:key:shared", "did:plc:a")
	require.NoError(t, err)
	require.NotNil(t, key)
	require.Equal(t, two.URI, key.URI)

	revoked, err = mod.RevokeSigningKey(ctx, two.URI, "4", time.Now())
	require.NoError(t, err)
	require.NotNil(t, revoked)
	require.Equal(t, two.URI, revoked.URI)
	_, err = mod.GetSigningKey(ctx, "did:key:shared", "did:plc:a")
	require.ErrorContains(t, err, "signing key revoked")

	keys, err := mod.GetSigningKeysForRepo("did:plc:a")
	require.NoError(t, err)
	require.Len(t, keys, 2)
}

func TestSigningKeyOutOfOrderWrites(t *testing.T) {
	ctx := context.Background()
	mod := indexedTestDB(t)
	key := signingKeyFixture("did:plc:a", "k", "did:key:a", "2")
	require.NoError(t, mod.UpdateSigningKey(key))

	revoked, err := mod.RevokeSigningKey(ctx, key.URI, "4", time.Now())
	require.NoError(t, err)
	require.NotNil(t, revoked)

	// Replays of the create cannot reauthorize a revoked key.
	require.NoError(t, mod.UpdateSigningKey(key))
	require.NoError(t, mod.UpdateSigningKey(signingKeyFixture("did:plc:a", "k", "did:key:a", "3")))
	require.NoError(t, mod.UpdateSigningKey(signingKeyFixture("did:plc:a", "k", "did:key:a", "")))
	_, err = mod.GetSigningKey(ctx, "did:key:a", "did:plc:a")
	require.ErrorContains(t, err, "signing key revoked")

	// A later authoritative create revives it.
	require.NoError(t, mod.UpdateSigningKey(signingKeyFixture("did:plc:a", "k", "did:key:a", "5")))
	got, err := mod.GetSigningKey(ctx, "did:key:a", "did:plc:a")
	require.NoError(t, err)
	require.NotNil(t, got)
	revoked, err = mod.RevokeSigningKey(ctx, key.URI, "3", time.Now())
	require.NoError(t, err)
	require.Nil(t, revoked)
	got, err = mod.GetSigningKey(ctx, "did:key:a", "did:plc:a")
	require.NoError(t, err)
	require.NotNil(t, got, "a stale delete cannot revoke the newer grant")
}

func TestSigningKeyDeleteBeforeCreate(t *testing.T) {
	ctx := context.Background()
	mod := indexedTestDB(t)
	uri := "at://did:plc:a/place.stream.key/k"

	revoked, err := mod.RevokeSigningKey(ctx, uri, "5", time.Now())
	require.NoError(t, err)
	require.Nil(t, revoked, "an unseen key has no ingest to stop")
	keys, err := mod.GetSigningKeysForRepo("did:plc:a")
	require.NoError(t, err)
	require.Empty(t, keys, "an unknown-key tombstone is not a grant")

	require.NoError(t, mod.UpdateSigningKey(signingKeyFixture("did:plc:a", "k", "did:key:a", "4")))
	got, err := mod.GetSigningKey(ctx, "did:key:a", "did:plc:a")
	require.NoError(t, err)
	require.Nil(t, got, "the older create must not outlive the newer delete")
}
