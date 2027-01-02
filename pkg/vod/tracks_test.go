package vod

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/bluesky-social/indigo/xrpc"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/bdasl"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/muxl"
	"stream.place/streamplace/pkg/placestream"
)

// An imported file ends up as one blob per track, each named by the hash of
// its own bytes and playable from its own sidecars.
func TestImportFileSplitsTracks(t *testing.T) {
	warmGST()
	ctx := context.Background()
	store, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)
	res, err := ImportFile(ctx, store, getFixture("5sec.mp4"))
	require.NoError(t, err)
	require.Len(t, res.Tracks, 2)
	require.Equal(t, "video", res.Tracks[0].Type)
	require.Equal(t, "audio", res.Tracks[1].Type)
	require.NotZero(t, res.Tracks[0].FPSNum)
	require.Zero(t, res.Tracks[1].Source, "an upload's tracks are all originals")

	metas := make([]*Metafile, len(res.Tracks))
	for i, track := range res.Tracks {
		body := readTestBlob(t, ctx, store, BlobsPrefix+track.CID+".mp4")
		require.Equal(t, track.CID, bdasl.CID(body), "the CID covers exactly the stored bytes")
		require.Equal(t, track.Size, int64(len(body)))
		require.InDelta(t, 5000, track.DurationMS, 200)

		meta, err := readMetafile(ctx, store, track.CID)
		require.NoError(t, err)
		require.Zero(t, meta.FlatHeaderSize)
		require.Len(t, meta.Tracks, 1)
		var end int64
		for _, m := range meta.Tracks {
			require.Equal(t, track.CID, m.BlobCID)
			for _, seg := range m.Segments {
				require.Equal(t, end, seg.Offset, "segments tile the blob")
				end += seg.Size
			}
			require.NoError(t, bdasl.Verify(m.InitCID, readTestBlob(t, ctx, store, BlobsPrefix+m.InitCID+".mp4")))
		}
		require.Equal(t, track.Size, end)
		metas[i] = meta

		// A node that only downloads the blob derives the same sidecars.
		peer, err := blob.NewFileStore(t.TempDir())
		require.NoError(t, err)
		require.NoError(t, writeBlob(ctx, peer, BlobsPrefix+track.CID+".mp4", body))
		rebuilt, _, err := ensureSidecars(ctx, peer, track.CID, track.Size)
		require.NoError(t, err)
		require.Equal(t, meta, rebuilt)
	}

	thumb, err := generateThumbnail(ctx, store, res.Tracks[0].CID, metas[0])
	require.NoError(t, err)
	require.True(t, bytes.HasPrefix(thumb, []byte{0xFF, 0xD8, 0xFF}), "expected JPEG SOI marker")

	// Nothing is lost: interleaving the blobs again makes an ordinary MP4.
	merged := MergeMetafiles(metas)
	require.Len(t, merged.Tracks, 2)
	var interleaved []byte
	for i := range merged.Tracks["1"].Segments {
		for _, id := range []string{"1", "2"} {
			track := merged.Tracks[id]
			if i < len(track.Segments) {
				seg := track.Segments[i]
				interleaved = append(interleaved, readTestBlob(t, ctx, store, BlobsPrefix+track.BlobCID+".mp4")[seg.Offset:seg.Offset+seg.Size]...)
			}
		}
	}
	require.NoError(t, muxl.RunMuxlWrap(ctx, bytes.NewReader(interleaved), "flat", &bytes.Buffer{}))
}

func TestMergeMetafiles(t *testing.T) {
	one := &Metafile{BlobCID: "shared", FlatHeaderSize: 100, Tracks: map[string]MetafileTrack{
		"1": {Type: "video", BlobCID: "shared", Segments: []MetafileSegment{{Offset: 0, Size: 5}}},
		"2": {Type: "audio", BlobCID: "shared", Segments: []MetafileSegment{{Offset: 5, Size: 5}}},
	}}
	require.Same(t, one, MergeMetafiles([]*Metafile{one}))

	// A dub made elsewhere reuses an ID, and lives in a blob without a header.
	dub := &Metafile{BlobCID: "dub", Tracks: map[string]MetafileTrack{
		"1": {Type: "audio", BlobCID: "dub", Segments: []MetafileSegment{{Offset: 0, Size: 7}}},
	}}
	merged := MergeMetafiles([]*Metafile{one, dub})
	require.Zero(t, merged.FlatHeaderSize)
	require.Len(t, merged.Tracks, 3)
	require.Equal(t, int64(100), merged.Tracks["1"].Segments[0].Offset)
	require.Equal(t, int64(105), merged.Tracks["2"].Segments[0].Offset)
	require.Equal(t, "dub", merged.Tracks["3"].BlobCID)
	require.Zero(t, merged.Tracks["3"].Segments[0].Offset)
	require.Zero(t, one.Tracks["1"].Segments[0].Offset, "the input is left alone")
}

// recordedTracks is a finalized recording: the streamer's H.264 and Opus, the
// node's AV1 rendition and AAC encode, a stem of its own, and captions.
var recordedTracks = []TrackBlob{
	{ID: 1, CID: "bafkr4ia", Size: 1, DurationMS: 5000, Type: "video", Codec: "avc1.640028", Width: 1920, Height: 1080, FPSNum: 30, FPSDen: 1},
	{ID: 2, CID: "bafkr4ib", Size: 2, DurationMS: 5000, Type: "audio", Codec: "opus", SampleRate: 48000, Channels: 2, Group: 1},
	{ID: 3, CID: "bafkr4ic", Size: 3, DurationMS: 5000, Type: "audio", Codec: "opus", SampleRate: 48000, Channels: 2, Group: 2},
	{ID: 4, CID: "bafkr4id", Size: 4, DurationMS: 5000, Type: "audio", Codec: "mp4a.40.2", SampleRate: 48000, Channels: 2, Group: 1},
	{ID: 5, CID: "bafkr4ie", Size: 5, DurationMS: 5000, Type: "video", Codec: "av01.0.08M.08", Width: 1280, Height: 720},
	{ID: 6, CID: "bafkr4if", Size: 6, DurationMS: 5000, Type: "text", Codec: "wvtt", Language: "en"},
}

// fakePDS answers putRecord, refusing the collections a session has no scope for.
type fakePDS struct {
	refuse  string
	records []map[string]any
	writes  []map[string]any // of applyWrites
	deleted []string
}

func (f *fakePDS) Do(_ context.Context, _, _, path string, _ map[string]any, body, out any) error {
	switch path {
	case "com.atproto.repo.applyWrites":
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		var in struct{ Writes []map[string]any }
		if err := json.Unmarshal(data, &in); err != nil {
			return err
		}
		f.writes = append(f.writes, in.Writes...)
		return nil
	case "com.atproto.repo.deleteRecord":
		f.deleted = append(f.deleted, body.(comatproto.RepoDeleteRecord_Input).Rkey)
		return nil
	}
	if _, ok := out.(*comatproto.RepoUploadBlob_Output); ok {
		return nil
	}
	in := body.(comatproto.RepoPutRecord_Input)
	if in.Collection == f.refuse {
		return fmt.Errorf("do: %w", &xrpc.Error{StatusCode: http.StatusForbidden})
	}
	data, err := json.Marshal(in.Record)
	if err != nil {
		return err
	}
	var rec map[string]any
	if err := json.Unmarshal(data, &rec); err != nil {
		return err
	}
	f.records = append(f.records, rec)
	*out.(*comatproto.RepoPutRecord_Output) = comatproto.RepoPutRecord_Output{Uri: fmt.Sprintf("at://%s/%s/%d", in.Repo, in.Collection, len(f.records)), Cid: "bafyrei"}
	return nil
}

func TestPublishTracks(t *testing.T) {
	pds := &fakePDS{}
	tracks := slices.Clone(recordedTracks)
	markRenditions(tracks)
	source, err := publishTracks(context.Background(), pds, "did:plc:alice", "did:key:z1", tracks, nil)
	require.NoError(t, err)
	require.Len(t, source, 6)

	type want struct {
		cid, media, from string
	}
	for i, w := range []want{
		{"bafkr4ia", "video", ""},
		{"bafkr4ie", "video", "bafkr4ia 1"},
		{"bafkr4ib", "audio", ""},
		{"bafkr4id", "audio", "bafkr4ib 3"},
		{"bafkr4ic", "audio", ""}, // a stem is its own sound, not an encode of the mix
		{"bafkr4if", "text", "bafkr4ib 3"},
	} {
		rec := pds.records[i]
		require.Equal(t, constants.MUXL_TRACK, rec["$type"])
		require.Equal(t, w.cid, rec["content"].(map[string]any)["cid"])
		require.Equal(t, "ing.dasl.muxl.track#"+w.media, rec["media"].(map[string]any)["$type"])
		require.Equal(t, fmt.Sprintf("at://did:plc:alice/%s/%d", constants.MUXL_TRACK, i+1), source[i].Ref.Uri)
		if w.from == "" {
			require.NotContains(t, rec, "derivedFrom")
			require.Contains(t, rec, "signers")
			continue
		}
		from := rec["derivedFrom"].([]any)[0].(map[string]any)
		require.Equal(t, w.from, fmt.Sprintf("%s %s", from["cid"], from["uri"].(string)[len("at://did:plc:alice/"+constants.MUXL_TRACK+"/"):]))
		require.NotContains(t, rec, "signers", "the node signs its renditions with its own key")
	}
	require.Equal(t, "caption", pds.records[5]["role"])
}

// Captions are of the main mix, wherever a stem comes in the recording.
func TestMarkRenditionsStemFirst(t *testing.T) {
	tracks := []TrackBlob{{ID: 2, Type: "audio", Codec: "opus", Group: 2}, {ID: 3, Type: "audio", Codec: "opus", Group: 1}, {ID: 4, Type: "text"}}
	markRenditions(tracks)
	require.Equal(t, uint32(3), tracks[2].Source)
	require.Equal(t, uint32(3), byKind(tracks)[0].ID)
}

// Until a user signs in again their session can't write the new collection;
// publishing still works, and the video still finds every blob.
func TestPublishTracksWithoutScope(t *testing.T) {
	ctx := context.Background()
	pds := &fakePDS{refuse: constants.MUXL_TRACK}
	source, err := publishTracks(ctx, pds, "did:plc:alice", "did:key:z1", recordedTracks[:2], nil)
	require.NoError(t, err)
	require.Len(t, source, 2)

	m, err := model.MakeDB(":memory:")
	require.NoError(t, err)
	for i, rec := range pds.records {
		data, err := json.Marshal(rec)
		require.NoError(t, err)
		var track placestream.MediaTrack
		require.NoError(t, json.Unmarshal(data, &track))
		require.NoError(t, m.UpsertMediaTrack(ctx, track, syntax.ATURI(source[i].Ref.Uri)))
	}
	blobs, err := m.TrackBlobs(ctx, trackRefs(source))
	require.NoError(t, err)
	require.Equal(t, []string{"bafkr4ia", "bafkr4ib"}, blobs)
}

// A processed upload publishes its tracks the way it stored them; one that was
// processed into a single blob still publishes records of that blob.
func TestProcessedUploadRoundTrip(t *testing.T) {
	data, err := json.Marshal(processedUpload{Tracks: recordedTracks})
	require.NoError(t, err)
	p, err := unmarshalProcessed(string(data))
	require.NoError(t, err)
	require.Equal(t, recordedTracks, p.Tracks)
	require.Nil(t, p.Video)

	p, err = unmarshalProcessed(`{"durationMs":5000,"video":{"trackId":1,"codec":"x-h264"},"audioTracks":[{"trackId":2,"codec":"mpeg"}]}`)
	require.NoError(t, err)
	require.Empty(t, p.Tracks)
	pds := &fakePDS{}
	_, err = publishSharedBlobTracks(context.Background(), pds, "did:plc:alice", "bafkr4is", 10, "did:key:z1", p.VODResult, nil)
	require.NoError(t, err)
	require.Len(t, pds.records, 2)
	for _, rec := range pds.records {
		require.Equal(t, constants.PLACE_STREAM_MEDIA_TRACK, rec["$type"])
		require.Equal(t, "bafkr4is", rec["track"].(map[string]any)["blob"])
	}
}

func TestPublishMuxlTracksMarksReused(t *testing.T) {
	pds := &fakePDS{}
	tracks := []TrackBlob{
		{ID: 1, CID: "bafkr4iv", Size: 100, DurationMS: 1000, Type: "video", Codec: "avc1.640028", Width: 1280, Height: 720},
		{ID: 2, CID: "bafkr4ia", Size: 50, DurationMS: 1000, Type: "audio", Codec: "opus", SampleRate: 48000, Channels: 2},
	}
	existing := map[string]comatproto.RepoStrongRef{
		"bafkr4iv": {Uri: "at://did:plc:alice/" + constants.MUXL_TRACK + "/existing", Cid: "bafyexisting"},
	}
	out, err := publishMuxlTracks(context.Background(), pds, "did:plc:alice", "did:key:z1", tracks, existing)
	require.NoError(t, err)
	require.Len(t, out, 2)
	require.True(t, out[0].Reused)
	require.Equal(t, "bafyexisting", out[0].Ref.Cid)
	require.False(t, out[1].Reused)
	require.Len(t, pds.records, 1, "reused track must not be written again")
}
