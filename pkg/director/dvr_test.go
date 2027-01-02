package director

import (
	"bytes"
	"context"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/localdb"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/muxl"
	"stream.place/streamplace/pkg/statedb"
	"stream.place/streamplace/pkg/vod"
	"stream.place/streamplace/test"
)

const dvrStreamer = "did:plc:streamer"

// signedSegment is a canonical segment the way live ingest makes one.
func signedSegment(t *testing.T) []byte {
	t.Helper()
	ms, err := media.NewEphemeralMediaSigner(dvrStreamer)
	require.NoError(t, err)
	frag, err := test.Files.ReadFile("fixtures/h264-opus-frag.mp4")
	require.NoError(t, err)
	events := make(chan *muxl.MuxlEvent, 16)
	errs := make(chan error, 1)
	go func() {
		errs <- ms.SignSegmentStream(context.Background(), bytes.NewReader(frag), events, false)
		close(events)
	}()
	var seg []byte
	for ev := range events {
		if ev.Type != "signed-segment" || seg != nil {
			continue
		}
		var ids []string
		for id := range ev.Tracks {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			seg = append(seg, ev.Tracks[id]...)
		}
	}
	require.NoError(t, <-errs)
	return seg
}

type noSettings struct{ model.Model }

func (noSettings) GetServerSettings(context.Context, string, string) (*model.ServerSettings, error) {
	return nil, nil
}

func (noSettings) GetLatestLivestreamForRepo(string) (*model.Livestream, error) { return nil, nil }

// What a streamer's segments say about DVR decides what is kept of them, from
// the segment on that says so.
func TestRecordingFollowsTheSegmentsPolicy(t *testing.T) {
	ctx := context.Background()
	cli := &config.CLI{DBURL: ":memory:", BroadcasterHost: "example.com", ServerHost: "node.example.com", DataDir: t.TempDir()}
	mod, err := model.MakeDB(":memory:")
	require.NoError(t, err)
	state, err := statedb.MakeDB(ctx, cli, nil, mod)
	require.NoError(t, err)
	files, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)
	store := vod.WithRecordedTracks(files, state)
	ss := &StreamSession{
		started: make(chan struct{}), g: &errgroup.Group{}, cli: cli, mod: noSettings{mod}, statefulDB: state,
		repoDID: dvrStreamer, vodStore: store,
		recordings: &vod.Recordings{CLI: cli, State: state, Store: store, SigningKey: func(string) string { return "" }},
	}
	close(ss.started)
	ss.s3Uploader = newStoreRecorder(store, dvrStreamer, liveRecPrefix+dvrStreamer+"/", sessionRecorder{ss: ss})

	data := signedSegment(t)
	start := time.Now().Add(-10 * time.Minute)
	send := func(dvr bool, window int64) {
		start = start.Add(2 * time.Second)
		ss.s3Upload(ctx, &media.NewSegmentNotification{
			Segment:  &localdb.Segment{RepoDID: dvrStreamer, StartTime: start, DistributionPolicy: &localdb.DistributionPolicy{DVREnabled: &dvr, DVRWindowSeconds: &window}},
			Metadata: &media.SegmentMetadata{},
			Muxl:     data,
		})
	}
	send(false, 0) // nothing is kept
	send(true, 0)
	send(true, 0)
	send(true, 300) // kept, but not published
	send(false, 0)
	send(true, 0) // back on, in tracks of its own
	require.NoError(t, ss.flushRecording(ctx))

	objs, err := state.ListCompletedS3SegmentsForRepo(ctx, dvrStreamer)
	require.NoError(t, err)
	require.Len(t, objs, 3)
	var sizes []int
	for _, obj := range objs {
		require.True(t, obj.DVROnly, "none of this is for a VOD")
		sizes = append(sizes, len(obj.Segments))
	}
	require.Equal(t, []int{2, 1, 1}, sizes)
	require.NotEmpty(t, objs[0].Session)
	require.Empty(t, objs[1].Session)
	require.NotEmpty(t, objs[2].Session)
	require.NotEqual(t, objs[0].Session, objs[2].Session)
	tracks, err := state.RecordedTracksForSession(ctx, objs[0].Session)
	require.NoError(t, err)
	require.Len(t, tracks, 2)

	// Past its window, only what isn't part of published tracks goes.
	require.NoError(t, expireDVRObjects(ctx, state, store, dvrStreamer, time.Now()))
	left, err := state.ListCompletedS3SegmentsForRepo(ctx, dvrStreamer)
	require.NoError(t, err)
	require.Equal(t, []string{objs[0].ID, objs[2].ID}, []string{left[0].ID, left[1].ID})
	_, err = files.Open(ctx, objs[1].Key)
	require.ErrorIs(t, err, blob.ErrNotFound)
}
