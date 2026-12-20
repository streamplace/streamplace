package spxrpc

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/localdb"
)

// A request that names no limit lists the streamer's published segments, at
// the lexicon's default, and nothing unpublished to an anonymous caller.
func TestGetSegmentsDefaultLimit(t *testing.T) {
	ldb, err := localdb.MakeDB(":memory:")
	require.NoError(t, err)
	s := &Server{localDB: ldb}
	const did = "did:plc:streamer"
	for i, published := range []bool{true, true, false} {
		require.NoError(t, ldb.CreateSegment(&localdb.Segment{
			ID: string(rune('a' + i)), RepoDID: did, SigningKeyDID: "did:key:zKey", Published: published,
			StartTime: time.Now().Add(time.Duration(i) * time.Second),
			MediaData: &localdb.SegmentMediaData{
				Video: []*localdb.SegmentMediadataVideo{{Codec: "h264", Width: 1280, Height: 720}},
				Audio: []*localdb.SegmentMediadataAudio{{Codec: "opus"}},
			},
		}))
	}
	out, err := s.handlePlaceStreamLiveGetSegments(context.Background(), "", 0, did)
	require.NoError(t, err)
	require.Len(t, out.Segments, 2)
	out, err = s.handlePlaceStreamLiveGetSegments(context.Background(), "", 1, did)
	require.NoError(t, err)
	require.Len(t, out.Segments, 1)
}
