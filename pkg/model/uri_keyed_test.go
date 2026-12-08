package model

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestSameRecordKeyAcrossRepos: record keys are only unique per repo, so two
// repos may legally use the same rkey. Blocks, chat gates and VOD gates must
// keep them as independent rows with independent deletes.
func TestSameRecordKeyAcrossRepos(t *testing.T) {
	ctx := context.Background()
	mod := indexedTestDB(t)
	const rkey = "3lsamekey"
	now := time.Now().UTC()

	blockURI := func(did string) string { return "at://" + did + "/app.bsky.graph.block/" + rkey }
	gateURI := func(did string) string { return "at://" + did + "/place.stream.chat.gate/" + rkey }
	vodGateURI := func(did string) string { return "at://" + did + "/place.stream.vod.gate/" + rkey }

	for _, did := range []string{"did:plc:alice", "did:plc:bob"} {
		require.NoError(t, mod.CreateBlock(ctx, &Block{URI: blockURI(did), CID: "cid-" + did, RepoDID: did, SubjectDID: "did:plc:victim", Record: []byte(did), CreatedAt: now}))
		require.NoError(t, mod.CreateGate(ctx, &Gate{URI: gateURI(did), CID: "cid-" + did, RepoDID: did, HiddenMessage: "at://did:plc:user/place.stream.chat.message/" + did, CreatedAt: now}))
		require.NoError(t, mod.CreateVodGate(ctx, &VodGate{URI: vodGateURI(did), CID: "cid-" + did, RepoDID: did, HiddenComment: "at://did:plc:user/place.stream.vod.comment/" + did, CreatedAt: now}))
	}
	require.Equal(t, int64(2), countRows(t, mod, &Block{}))
	require.Equal(t, int64(2), countRows(t, mod, &Gate{}))
	require.Equal(t, int64(2), countRows(t, mod, &VodGate{}))

	// Deleting alice's records leaves bob's, which a redelivery of alice's
	// create must not touch either.
	require.NoError(t, mod.DeleteBlock(ctx, blockURI("did:plc:alice")))
	require.NoError(t, mod.DeleteGate(ctx, gateURI("did:plc:alice")))
	require.NoError(t, mod.DeleteVodGate(ctx, vodGateURI("did:plc:alice")))

	block, err := mod.GetBlock(ctx, blockURI("did:plc:alice"))
	require.NoError(t, err)
	require.Nil(t, block)
	gate, err := mod.GetGate(ctx, gateURI("did:plc:alice"))
	require.NoError(t, err)
	require.Nil(t, gate)
	vodGate, err := mod.GetVodGate(ctx, vodGateURI("did:plc:alice"))
	require.NoError(t, err)
	require.Nil(t, vodGate)

	block, err = mod.GetBlock(ctx, blockURI("did:plc:bob"))
	require.NoError(t, err)
	require.NotNil(t, block)
	require.Equal(t, "cid-did:plc:bob", block.CID)
	gate, err = mod.GetGate(ctx, gateURI("did:plc:bob"))
	require.NoError(t, err)
	require.NotNil(t, gate)
	require.Equal(t, "cid-did:plc:bob", gate.CID)
	vodGate, err = mod.GetVodGate(ctx, vodGateURI("did:plc:bob"))
	require.NoError(t, err)
	require.NotNil(t, vodGate)
	require.Equal(t, "cid-did:plc:bob", vodGate.CID)
}
