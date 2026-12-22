package atproto

import (
	"context"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/spid"
)

// The lexicon is a draft and its unions are open, so a node must index records
// written by a newer one: under the record's own CID, though the node can't
// re-encode the parts it doesn't know.
func TestHandleCreateUpdateIndexesMuxlTracks(t *testing.T) {
	ctx := context.Background()
	atsync, mod, _ := offlineSynchronizer(t)
	require.True(t, indexedCollection(constants.MUXL_TRACK))

	const repo = "did:plc:aaaaaaaaaaaaaaaaaaaaaaaa"
	index := func(rkey string, rec map[string]any) (uri, cid string) {
		t.Helper()
		rec["$type"] = constants.MUXL_TRACK
		rec["createdAt"] = "2026-12-22T00:00:00.000Z"
		data, err := atdata.MarshalCBOR(rec)
		require.NoError(t, err)
		c, err := spid.GetCIDFromBytes(data)
		require.NoError(t, err)
		require.NoError(t, atsync.handleCreateUpdate(ctx, repo, syntax.RecordKey(rkey), &data, c.String(),
			syntax.NSID(constants.MUXL_TRACK), false, false, ""))
		return "at://" + repo + "/" + constants.MUXL_TRACK + "/" + rkey, c.String()
	}
	audio := map[string]any{"$type": "ing.dasl.muxl.track#audio", "codec": "opus", "sampleRate": int64(48000), "numberOfChannels": int64(2)}

	uri, cid := index("3mvtrack2222a", map[string]any{
		"content":     map[string]any{"$type": "ing.dasl.muxl.track#bdaslContent", "cid": "bafkr4iaudio", "size": int64(5)},
		"media":       audio,
		"derivedFrom": []any{map[string]any{"$type": "ing.dasl.muxl.track#mixOfTracks", "tracks": []any{"bafkr4ia", "bafkr4ib"}}},
		"futureField": "x",
	})
	row, err := mod.GetMediaTrackByURI(ctx, uri)
	require.NoError(t, err)
	require.Equal(t, cid, row.CID)
	require.Equal(t, "bafkr4iaudio", row.Blob)
	info, err := row.Info()
	require.NoError(t, err)
	require.Equal(t, model.TrackInfo{MediaType: "audio"}, info)

	// Content this node can't fetch is a track without a blob, not an error.
	unknown, _ := index("3mvtrack2222b", map[string]any{
		"content": map[string]any{"$type": "ing.dasl.muxl.track#somethingElse"},
		"media":   audio,
	})
	blobs, err := mod.TrackBlobs(ctx, []comatproto.RepoStrongRef{{Uri: unknown}, {Uri: uri}, {Uri: "at://" + repo + "/" + constants.MUXL_TRACK + "/3mvmissing22a"}})
	require.NoError(t, err)
	require.Equal(t, []string{"bafkr4iaudio"}, blobs)
}
