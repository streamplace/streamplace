package atproto

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/placestream"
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

	// A video using it still has a view, with the record as it was signed.
	const video = "at://" + repo + "/place.stream.video/3mvvideo2222a"
	require.NoError(t, mod.UpsertVideo(ctx, placestream.Video{
		Source: placestream.Video_Source{MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{Tracks: []comatproto.RepoStrongRef{{Uri: uri, Cid: cid}}}},
	}, video))
	view, err := mod.GetVideoView(ctx, video)
	require.NoError(t, err)
	body, err := json.Marshal(view.Tracks)
	require.NoError(t, err)
	require.Contains(t, string(body), `"tracks":["bafkr4ia","bafkr4ib"]`)
	require.Contains(t, string(body), `"futureField":"x"`)
	require.Contains(t, string(body), `"cid":"`+cid+`"`)

	// Content this node can't fetch is a track without a blob, not an error.
	unknown, _ := index("3mvtrack2222b", map[string]any{
		"content": map[string]any{"$type": "ing.dasl.muxl.track#somethingElse"},
		"media":   audio,
	})
	blobs, err := mod.TrackBlobs(ctx, []comatproto.RepoStrongRef{{Uri: uri}})
	require.NoError(t, err)
	require.Equal(t, []string{"bafkr4iaudio"}, blobs)

	// A video missing any of its tracks isn't one this node can play.
	for _, missing := range []string{unknown, "at://" + repo + "/" + constants.MUXL_TRACK + "/3mvmissing22a"} {
		blobs, err := mod.TrackBlobs(ctx, []comatproto.RepoStrongRef{{Uri: uri}, {Uri: missing}})
		require.NoError(t, err)
		require.Empty(t, blobs)
	}
}
