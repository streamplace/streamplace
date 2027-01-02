package model

import (
	"bytes"
	"context"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"
	"github.com/multiformats/go-multihash"
	glex "github.com/streamplace/glex/runtime"
	"github.com/stretchr/testify/require"

	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/ingdasl"
)

func TestDerivedTrackIndexingAndBackfill(t *testing.T) {
	ctx := context.Background()
	m, err := MakeDB(":memory:")
	require.NoError(t, err)
	dbm := m.(*DBModel)

	srcURI := "at://did:plc:creator/ing.dasl.muxl.track/src1"
	srcCID := "bafkrsourcevideo"

	upsert := func(uri string, rec ingdasl.MuxlTrack) {
		t.Helper()
		aturi, err := syntax.ParseATURI(uri)
		require.NoError(t, err)
		var buf bytes.Buffer
		require.NoError(t, rec.MarshalCBOR(&buf))
		require.NoError(t, m.UpsertMuxlTrack(ctx, rec, aturi, "bafyreirec", buf.Bytes()))
	}

	// Alternate encoding (empty role) derived from srcCID + srcURI.
	transcodeURI := "at://did:web:transcoder.example/ing.dasl.muxl.track/r720"
	upsert(transcodeURI, ingdasl.MuxlTrack{
		LexiconTypeID: constants.MUXL_TRACK,
		Content:       ingdasl.MuxlTrack_Content{MuxlTrack_BdaslContent: &ingdasl.MuxlTrack_BdaslContent{Cid: "bafkr720p", Size: 500}},
		Media:         ingdasl.MuxlTrack_Media{MuxlTrack_Video: &ingdasl.MuxlTrack_Video{Codec: "av01.0.08M.08", CodedWidth: 1280, CodedHeight: 720}},
		DerivedFrom:   []ingdasl.MuxlTrack_DerivedFrom_Elem{{MuxlTrack_TrackSource: &ingdasl.MuxlTrack_TrackSource{Cid: srcCID, Uri: &srcURI}}},
		CreatedAt:     "2026-12-22T03:00:00.000Z",
	})

	// Caption track (role = "caption") derived from the same source must NOT match role == "".
	captionRole := "caption"
	captionURI := "at://did:web:transcoder.example/ing.dasl.muxl.track/cap1"
	upsert(captionURI, ingdasl.MuxlTrack{
		LexiconTypeID: constants.MUXL_TRACK,
		Content:       ingdasl.MuxlTrack_Content{MuxlTrack_BdaslContent: &ingdasl.MuxlTrack_BdaslContent{Cid: "bafkrcap", Size: 50}},
		Media:         ingdasl.MuxlTrack_Media{MuxlTrack_Text: &ingdasl.MuxlTrack_Text{Codec: "taml"}},
		Role:          &captionRole,
		DerivedFrom:   []ingdasl.MuxlTrack_DerivedFrom_Elem{{MuxlTrack_TrackSource: &ingdasl.MuxlTrack_TrackSource{Cid: srcCID, Uri: &srcURI}}},
		CreatedAt:     "2026-12-22T03:00:00.000Z",
	})

	// Track derived from an atproto repo blob (#blobSource).
	h, err := multihash.Sum([]byte("bsky-video"), multihash.SHA2_256, -1)
	require.NoError(t, err)
	repoBlobCID := cid.NewCidV1(cid.Raw, h)
	bskyTranscodeURI := "at://did:web:transcoder.example/ing.dasl.muxl.track/bsky720"
	upsert(bskyTranscodeURI, ingdasl.MuxlTrack{
		LexiconTypeID: constants.MUXL_TRACK,
		Content:       ingdasl.MuxlTrack_Content{MuxlTrack_BdaslContent: &ingdasl.MuxlTrack_BdaslContent{Cid: "bafkrbsky720", Size: 300}},
		Media:         ingdasl.MuxlTrack_Media{MuxlTrack_Video: &ingdasl.MuxlTrack_Video{Codec: "av01.0.08M.08", CodedWidth: 1280, CodedHeight: 720}},
		DerivedFrom: []ingdasl.MuxlTrack_DerivedFrom_Elem{{
			MuxlTrack_BlobSource: &ingdasl.MuxlTrack_BlobSource{Blob: glex.Blob{Ref: glex.Link(repoBlobCID), MimeType: "video/mp4", Size: 10}},
		}},
		CreatedAt: "2026-12-22T03:00:00.000Z",
	})

	// Query by sourceCID returns only alternate encodings (role == "").
	got, err := m.GetDerivedTracks(ctx, []string{srcCID}, nil, "")
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, transcodeURI, got[0].URI)

	// Query by sourceURI also finds it.
	got, err = m.GetDerivedTracks(ctx, nil, []string{srcURI}, "")
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, transcodeURI, got[0].URI)

	// Query by role == "caption" finds the caption track.
	got, err = m.GetDerivedTracks(ctx, []string{srcCID}, nil, "caption")
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, captionURI, got[0].URI)

	// Query by repoBlob CID finds the #blobSource derived track.
	got, err = m.GetDerivedTracks(ctx, []string{repoBlobCID.String()}, nil, "")
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, bskyTranscodeURI, got[0].URI)

	// Backfill rebuilds media_track_sources when the table is empty.
	require.NoError(t, dbm.DB.Where("1 = 1").Delete(&MediaTrackSource{}).Error)
	got, err = m.GetDerivedTracks(ctx, []string{srcCID}, nil, "")
	require.NoError(t, err)
	require.Empty(t, got)

	require.NoError(t, backfillMediaTrackSources(ctx, dbm))
	got, err = m.GetDerivedTracks(ctx, []string{srcCID}, nil, "")
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, transcodeURI, got[0].URI)

	// Deleting a track cascades to media_track_sources.
	require.NoError(t, m.DeleteMediaTrack(ctx, transcodeURI))
	got, err = m.GetDerivedTracks(ctx, []string{srcCID}, nil, "")
	require.NoError(t, err)
	require.Empty(t, got)
}
