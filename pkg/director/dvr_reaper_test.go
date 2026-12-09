package director

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/s3"
	"stream.place/streamplace/pkg/statedb"
)

func TestReapExpiredDVRSegmentsWithClipPinning(t *testing.T) {
	ctx := context.Background()
	state, err := statedb.MakeDB(ctx, &config.CLI{DBURL: ":memory:"}, nil, nil)
	require.NoError(t, err)
	store, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)
	mod, err := model.MakeDB(":memory:")
	require.NoError(t, err)

	const (
		streamerDID = "did:plc:dvrstreamer1234567890"
		viewerDID   = "did:plc:dvrviewer123456789012"
		clipURI     = "at://" + viewerDID + "/place.stream.video/3ldvrclip1"
	)

	writeObjWithMode := func(key string, parts [][]byte, starts []time.Time, dvrOnly bool) {
		body := bytes.Join(parts, nil)
		w, werr := store.NewWriter(ctx, key, "video/iso.segment")
		require.NoError(t, werr)
		_, werr = w.Write(body)
		require.NoError(t, werr)
		require.NoError(t, w.Complete())

		id, serr := state.RecordStartWithMode(ctx, streamerDID, "local", key, "", starts[0], dvrOnly)
		require.NoError(t, serr)
		var segs []s3.RecordedSegment
		for i, p := range parts {
			segs = append(segs, s3.RecordedSegment{StartMs: starts[i].UnixMilli(), Size: int64(len(p))})
		}
		require.NoError(t, state.RecordComplete(ctx, id, 1, int64(len(body)), segs))
	}
	writeObj := func(key string, parts [][]byte, starts []time.Time) {
		writeObjWithMode(key, parts, starts, true)
	}

	t0 := time.UnixMilli(1_760_000_000_000).UTC()
	writeObjWithMode("live-rec/"+streamerDID+"/saved-vod.m4s", [][]byte{[]byte("saved-vod-gop")}, []time.Time{t0.Add(-20 * time.Second)}, false)
	writeObj("live-rec/"+streamerDID+"/old.m4s", [][]byte{[]byte("old-0"), []byte("old-1")}, []time.Time{t0, t0.Add(2 * time.Second)})
	writeObj("live-rec/"+streamerDID+"/mixed.m4s", [][]byte{[]byte("unpinned-early"), []byte("pinned-clip-gop")}, []time.Time{t0.Add(20 * time.Second), t0.Add(40 * time.Second)})
	writeObj("live-rec/"+streamerDID+"/recent.m4s", [][]byte{[]byte("fresh-gop")}, []time.Time{t0.Add(80 * time.Second)})

	// Active #sourceLivestream clip covers [t0+38s, t0+42s], pinning the t0+40s segment.
	clipATURI, err := syntax.ParseATURI(clipURI)
	require.NoError(t, err)
	require.NoError(t, mod.UpsertVideo(ctx, placestream.Video{
		Title:      "Pinned Live Clip",
		CreatedAt:  t0.Add(45 * time.Second).Format(time.RFC3339),
		DurationMs: 4000,
		Source: placestream.Video_Source{
			MediaDefs_SourceLivestream: &placestream.MediaDefs_SourceLivestream{
				LexiconTypeID: "place.stream.media.defs#sourceLivestream",
				Streamer:      streamerDID,
				Start:         t0.Add(38 * time.Second).Format(time.RFC3339Nano),
				End:           t0.Add(42 * time.Second).Format(time.RFC3339Nano),
			},
		},
	}, clipATURI))

	cutoff := t0.Add(60 * time.Second)
	reaped, compacted, err := ReapExpiredDVRSegments(ctx, state, store, mod, streamerDID, cutoff)
	require.NoError(t, err)
	require.Equal(t, 1, reaped, "fully unpinned expired object should be deleted")
	require.Equal(t, 1, compacted, "partially pinned expired object should be compacted")

	_, err = store.Open(ctx, "live-rec/"+streamerDID+"/old.m4s")
	require.ErrorIs(t, err, blob.ErrNotFound)
	savedReader, err := store.Open(ctx, "live-rec/"+streamerDID+"/saved-vod.m4s")
	require.NoError(t, err, "saved non-DVROnly VOD recordings must not be reaped by DVR window expiry")
	_ = savedReader.Close()

	objs, err := state.ListCompletedS3SegmentsForRepo(ctx, streamerDID)
	require.NoError(t, err)
	require.Len(t, objs, 3, "saved VOD object + compacted pinned object + recent object remain")

	var compactedObj *statedb.S3Segment
	for i := range objs {
		if objs[i].Key != "live-rec/"+streamerDID+"/recent.m4s" && objs[i].Key != "live-rec/"+streamerDID+"/saved-vod.m4s" {
			compactedObj = &objs[i]
		}
	}
	require.NotNil(t, compactedObj)
	require.Len(t, compactedObj.Segments, 1)
	require.Equal(t, t0.Add(40*time.Second).UnixMilli(), compactedObj.Segments[0].StartMs)

	r, err := store.Open(ctx, compactedObj.Key)
	require.NoError(t, err)
	buf := make([]byte, r.Size())
	_, _ = r.ReadAt(buf, 0)
	_ = r.Close()
	require.Equal(t, []byte("pinned-clip-gop"), buf)

	// Gating the clip releases its pin so the next reap cleans up the expired segments.
	require.NoError(t, mod.CreateClipGate(ctx, &model.ClipGate{
		URI:        "at://" + streamerDID + "/place.stream.clip.gate/3lgate1",
		RKey:       "3lgate1",
		CID:        "bafygate1",
		RepoDID:    streamerDID,
		HiddenClip: clipURI,
		CreatedAt:  t0.Add(70 * time.Second),
	}))

	reaped2, compacted2, err := ReapExpiredDVRSegments(ctx, state, store, mod, streamerDID, cutoff)
	require.NoError(t, err)
	require.Equal(t, 1, reaped2)
	require.Equal(t, 0, compacted2)

	_, err = store.Open(ctx, compactedObj.Key)
	require.ErrorIs(t, err, blob.ErrNotFound)

	// DVR-only recordings (livestreamRecording=false, dvrEnabled=true) are excluded from VOD finalization queries.
	lsURI := "at://" + streamerDID + "/place.stream.livestream/3ldvromode"
	recDVR := dvrModeRecorder{state: state, dvrOnly: func() bool { return true }}
	recVOD := dvrModeRecorder{state: state, dvrOnly: func() bool { return false }}
	dvrID, err := recDVR.RecordStart(ctx, streamerDID, "local", "live-rec/"+streamerDID+"/dvr-only.m4s", lsURI, t0.Add(100*time.Second))
	require.NoError(t, err)
	require.NoError(t, recDVR.RecordComplete(ctx, dvrID, 1, 10, []s3.RecordedSegment{{StartMs: t0.Add(100 * time.Second).UnixMilli(), Size: 10}}))

	vodSegs, err := state.ListS3SegmentsForLivestreams(ctx, []string{lsURI})
	require.NoError(t, err)
	require.Empty(t, vodSegs, "DVR-only objects must not be published into a permanent VOD")
	allSegs, err := state.ListAllS3SegmentsForLivestreams(ctx, []string{lsURI})
	require.NoError(t, err)
	require.Len(t, allSegs, 1)

	vodID, err := recVOD.RecordStart(ctx, streamerDID, "local", "live-rec/"+streamerDID+"/vod-on.m4s", lsURI, t0.Add(110*time.Second))
	require.NoError(t, err)
	require.NoError(t, recVOD.RecordComplete(ctx, vodID, 1, 10, []s3.RecordedSegment{{StartMs: t0.Add(110 * time.Second).UnixMilli(), Size: 10}}))
	vodSegs, err = state.ListS3SegmentsForLivestreams(ctx, []string{lsURI})
	require.NoError(t, err)
	require.Len(t, vodSegs, 1)

	// Periodic Director.ReapIdleDVRRecordings cleans up expired DVR-only objects after a stream ends,
	// while leaving non-DVR-only VOD objects untouched.
	winSec := int64(300)
	dvrTrue := true
	cfgRec := placestream.MetadataConfiguration{
		DistributionPolicy: &placestream.MetadataDistributionPolicy{
			DvrEnabled:       &dvrTrue,
			DvrWindowSeconds: &winSec,
		},
	}
	var cfgBuf bytes.Buffer
	require.NoError(t, cfgRec.MarshalCBOR(&cfgBuf))
	cfgRaw := cfgBuf.Bytes()
	require.NoError(t, mod.CreateMetadataConfiguration(ctx, &model.MetadataConfiguration{
		RepoDID: streamerDID,
		Record:  &cfgRaw,
	}))
	wIdle, err := store.NewWriter(ctx, "live-rec/"+streamerDID+"/dvr-only.m4s", "video/iso.segment")
	require.NoError(t, err)
	_, err = wIdle.Write([]byte("0123456789"))
	require.NoError(t, err)
	require.NoError(t, wIdle.Complete())

	d := &Director{statefulDB: state, vodStore: store, mod: mod}
	d.ReapIdleDVRRecordings(ctx)

	afterSweep, err := state.ListAllS3SegmentsForLivestreams(ctx, []string{lsURI})
	require.NoError(t, err)
	require.Len(t, afterSweep, 1)
	require.Equal(t, vodID, afterSweep[0].ID, "idle DVR sweep must reap expired DVR-only object and preserve VOD object")
}
