package vod

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/gstinit"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/muxl"
	"stream.place/streamplace/pkg/s3"
	"stream.place/streamplace/pkg/statedb"
)

func TestFinalizeLivestreamPerTrackObjectsWithRendition(t *testing.T) {
	ctx := context.Background()
	cli := &config.CLI{DBURL: ":memory:", BroadcasterHost: "example.com", ServerHost: "node.example.com", DataDir: t.TempDir()}
	mod, err := model.MakeDB(":memory:")
	require.NoError(t, err)
	state, err := statedb.MakeDB(ctx, cli, nil, mod)
	require.NoError(t, err)
	repo, err := atproto.MakeServerRepo(ctx, cli, state)
	require.NoError(t, err)
	t.Cleanup(func() { _ = repo.Close() })
	store, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)

	// Load a real canonical MUXL segment and split its tracks into separate per-track objects.
	frag, err := os.ReadFile(getFixture("h264-opus-frag.mp4"))
	require.NoError(t, err)
	seg, err := muxl.RunMuxlCanonicalize(ctx, frag, nil)
	require.NoError(t, err)
	byTrack, err := media.SplitCanonicalTracks(ctx, seg)
	require.NoError(t, err)
	require.NotEmpty(t, byTrack[1])
	require.NotEmpty(t, byTrack[2])

	// Mint a rendition track (track ID 100) by remapping video track 1 -> 100.
	renSeg, err := muxl.RunMuxlCanonicalize(ctx, frag, map[uint32]uint32{1: media.RenditionTrackBase})
	require.NoError(t, err)
	renTracks, err := media.SplitCanonicalTracks(ctx, renSeg)
	require.NoError(t, err)
	renChunk := renTracks[media.RenditionTrackBase]
	require.NotEmpty(t, renChunk)

	lsURI := "at://did:plc:streamer/place.stream.livestream/ls1"
	start := time.UnixMilli(1_790_000_000_000)

	recordObj := func(tid uint32, isRendition bool, data []byte) {
		key := fmt.Sprintf("live-rec/did:plc:streamer/%d/obj.m4s", tid)
		if isRendition {
			key = fmt.Sprintf("live-rec/did:plc:streamer/r%d/obj.m4s", tid)
		}
		require.NoError(t, writeBlob(ctx, store, key, data))
		id, err := state.RecordStartForTrack(ctx, "did:plc:streamer", "local", key, lsURI, start, false, tid, isRendition)
		require.NoError(t, err)
		require.NoError(t, state.RecordComplete(ctx, id, 1, int64(len(data)), []s3.RecordedSegment{{StartMs: start.UnixMilli(), Size: int64(len(data))}}))
	}
	// Record track 2 before track 1 so FindClip's track-ID sort is exercised.
	recordObj(2, false, byTrack[2])
	recordObj(1, false, byTrack[1])
	recordObj(media.RenditionTrackBase, true, renChunk)

	// Verify FindS3SegmentAt prefers exact per-track object.
	k1, _, _, ok, err := state.FindS3SegmentAt(ctx, "did:plc:streamer", start.UnixMilli(), 1)
	require.NoError(t, err)
	require.True(t, ok)
	require.Contains(t, k1, "/1/")
	k100, _, _, ok, err := state.FindS3SegmentAt(ctx, "did:plc:streamer", start.UnixMilli(), media.RenditionTrackBase)
	require.NoError(t, err)
	require.True(t, ok)
	require.Contains(t, k100, "/r100/")

	// Create upload row for finalize.
	uploadID := "upload-per-track-1"
	require.NoError(t, state.CreateUpload(ctx, &statedb.Upload{ID: uploadID, RepoDID: "did:plc:streamer"}))

	srcCID, err := FinalizeLivestreamVOD(ctx, cli, state, store, FinalizeInput{
		UploadID:      uploadID,
		RepoDID:       "did:plc:streamer",
		LivestreamURI: lsURI,
		SigningKey:    "did:key:z1",
	})
	require.NoError(t, err)
	require.NotEmpty(t, srcCID)

	// Source tracks (1 and 2) live on the Upload row; rendition track 100 was published
	// to the station's server repo with derivedFrom -> srcCID!
	updated, err := state.GetUpload(ctx, uploadID)
	require.NoError(t, err)
	proc, err := unmarshalProcessed(updated.ProbeJSON)
	require.NoError(t, err)
	require.Len(t, proc.Tracks, 2)

	derived, err := mod.GetDerivedTracks(ctx, []string{srcCID}, nil, "")
	require.NoError(t, err)
	require.Len(t, derived, 1)
	require.Equal(t, cli.ServerDID(), derived[0].RepoDID)
	rec, err := derived[0].ToRecord()
	require.NoError(t, err)
	mt := rec.(*ingdasl.MuxlTrack)
	require.Len(t, mt.DerivedFrom, 1)
	require.Equal(t, srcCID, mt.DerivedFrom[0].MuxlTrack_TrackSource.Cid)

	// Confirm the record was committed to the station server repo too.
	aturi, err := syntax.ParseATURI(derived[0].URI)
	require.NoError(t, err)
	gotRec, err := atproto.ServerRepoGetRecord(ctx, cli.ServerDID(), constants.MUXL_TRACK, aturi.RecordKey().String())
	require.NoError(t, err)
	require.NotNil(t, gotRec)

	// Confirm FindClip over per-track objects emits a valid flat MP4 with tracks ordered by TrackID
	// and excludes station renditions (1 distinct GoP timestamp across 2 track parts).
	clip, err := FindClip(ctx, state, store, emptyBuf{}, "did:plc:streamer", start.Add(-time.Second), start.Add(time.Second), false)
	require.NoError(t, err)
	require.Equal(t, 1, clip.Len())
	require.Len(t, clip.parts, 2)
	var mp4 []byte
	var buf = &byteWriter{out: &mp4}
	require.NoError(t, clip.WriteMP4(ctx, buf))
	gstinit.InitGST()
	md, err := media.ValidateMP4MediaData(ctx, mp4)
	require.NoError(t, err)
	require.Len(t, md.Video, 1)
	require.NotEmpty(t, md.Audio)
}

type emptyBuf struct{}

func (emptyBuf) BufferedSegments(string) []media.BufferedSegment { return nil }

type byteWriter struct{ out *[]byte }

func (w *byteWriter) Write(p []byte) (int, error) {
	*w.out = append(*w.out, p...)
	return len(p), nil
}

func TestLiveTracksPerTrackObjectsGrowIndependently(t *testing.T) {
	f := newRecordingFixture(t)
	ctx := context.Background()

	frag, err := os.ReadFile(getFixture("h264-opus-frag.mp4"))
	require.NoError(t, err)
	seg, err := muxl.RunMuxlCanonicalize(ctx, frag, nil)
	require.NoError(t, err)
	byTrack, err := media.SplitCanonicalTracks(ctx, seg)
	require.NoError(t, err)
	require.NotEmpty(t, byTrack[1])
	require.NotEmpty(t, byTrack[2])

	addTrackObj := func(key string, tid uint32, data []byte, sec int) {
		require.NoError(t, writeBlob(ctx, f.files, key, data))
		id, err := f.r.State.RecordStartForTrack(ctx, recordedDID, "bucket", key, "at://live", f.at(sec), true, tid, false)
		require.NoError(t, err)
		require.NoError(t, f.r.State.RecordComplete(ctx, id, 1, int64(len(data)), []s3.RecordedSegment{{StartMs: f.at(sec).UnixMilli(), Size: int64(len(data))}}))
		require.NoError(t, f.live.Add(ctx, id))
	}

	// Cutover 1: track 1 then track 2 in separate per-track objects.
	addTrackObj("live-rec/1/a.m4s", 1, byTrack[1], 0)
	addTrackObj("live-rec/2/a.m4s", 2, byTrack[2], 0)

	rows1 := f.tracks()
	require.Len(t, rows1, 2)
	_, meta1, err := f.read(rows1[0].CID)
	require.NoError(t, err)
	_, meta2, err := f.read(rows1[1].CID)
	require.NoError(t, err)
	// Neither track should be offset past zero by the other track's object.
	require.Nil(t, meta1.Tracks["1"].Segments[0].StartTicks)
	require.Nil(t, meta2.Tracks["2"].Segments[0].StartTicks)
	size1Before := meta1.BlobSize
	size2Before := meta2.BlobSize

	// Cutover 2: both tracks grow cleanly across a second cutover, and a late
	// rendition track at track ID 100 starting 10s in preserves its 10s timeline
	// offset without colliding with any source track.
	addTrackObj("live-rec/1/b.m4s", 1, byTrack[1], 10)
	addTrackObj("live-rec/2/b.m4s", 2, byTrack[2], 10)

	renSeg, err := muxl.RunMuxlCanonicalize(ctx, frag, map[uint32]uint32{1: media.RenditionTrackBase})
	require.NoError(t, err)
	renTracks, err := media.SplitCanonicalTracks(ctx, renSeg)
	require.NoError(t, err)
	require.NoError(t, writeBlob(ctx, f.files, "live-rec/r100/b.m4s", renTracks[media.RenditionTrackBase]))
	renID, err := f.r.State.RecordStartForTrack(ctx, recordedDID, "bucket", "live-rec/r100/b.m4s", "at://live", f.at(10), true, media.RenditionTrackBase, true)
	require.NoError(t, err)
	require.NoError(t, f.r.State.RecordComplete(ctx, renID, 1, int64(len(renTracks[media.RenditionTrackBase])), []s3.RecordedSegment{{StartMs: f.at(10).UnixMilli(), Size: int64(len(renTracks[media.RenditionTrackBase]))}}))
	require.NoError(t, f.live.Add(ctx, renID))

	rows2 := f.tracks()
	require.Len(t, rows2, 3)
	require.True(t, rows2[2].IsRendition)
	require.Equal(t, uint32(media.RenditionTrackBase), rows2[2].TrackID)
	_, meta1After, err := f.read(rows2[0].CID)
	require.NoError(t, err)
	_, meta2After, err := f.read(rows2[1].CID)
	require.NoError(t, err)
	_, metaRen, err := f.read(rows2[2].CID)
	require.NoError(t, err)
	require.Greater(t, meta1After.BlobSize, size1Before)
	require.Greater(t, meta2After.BlobSize, size2Before)
	// Late rendition starting at t=10s must carry a non-zero StartTicks matching track 1's timeline.
	require.NotNil(t, metaRen.Tracks["100"].Segments[0].StartTicks)
	require.Greater(t, *metaRen.Tracks["100"].Segments[0].StartTicks, uint64(0))
}
