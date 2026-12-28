package viewlog

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/statedb"
	"stream.place/streamplace/pkg/vod"
)

const liveVideo = "at://did:plc:alice/place.stream.video/v1"

func newLiveTestNode(t *testing.T) (*config.CLI, *statedb.StatefulDB) {
	t.Helper()
	cli := &config.CLI{BroadcasterHost: "station.example.com", ServerHost: "n1.example.com", DBURL: ":memory:", DataDir: t.TempDir()}
	mod, err := model.MakeDB(":memory:")
	require.NoError(t, err)
	state, err := statedb.MakeDB(t.Context(), cli, nil, mod)
	require.NoError(t, err)
	repo, err := atproto.MakeServerRepo(t.Context(), cli, state)
	require.NoError(t, err)
	t.Cleanup(func() { _ = repo.Close() })
	return cli, state
}

// published is every viewCount record in the node's repo, newest window first.
func published(t *testing.T, cli *config.CLI) []*placestream.MediaViewCount {
	t.Helper()
	out, err := atproto.ServerRepoListRecords(t.Context(), constants.PLACE_STREAM_MEDIA_VIEW_COUNT, "", 100, cli.ServerDID(), nil)
	require.NoError(t, err)
	var recs []*placestream.MediaViewCount
	for _, r := range out.Records {
		recs = append(recs, r.Value.Val.(*placestream.MediaViewCount))
	}
	return recs
}

func headRev(t *testing.T) string {
	t.Helper()
	r, _, err := atproto.OpenServerRepo(t.Context())
	require.NoError(t, err)
	return r.SignedCommit().Rev
}

// A day of a video's views is one record rewritten in place, and only when it
// has something new to say.
func TestLiveCounterRewritesOneRecordPerDay(t *testing.T) {
	cli, state := newLiveTestNode(t)
	ctx := t.Context()
	c := NewLiveCounter(cli, state)
	now := time.Date(2026, 12, 22, 23, 58, 0, 0, time.UTC)

	c.Count(liveVideo, "s1")
	c.Count(liveVideo, "s1") // the audio playlist
	c.Count(liveVideo, "s2")
	require.NoError(t, c.flush(ctx, now))
	recs := published(t, cli)
	require.Len(t, recs, 1)
	require.EqualValues(t, 2, recs[0].Count)
	require.Equal(t, "2026-12-22T00:00:00Z", recs[0].WindowStart)
	require.Equal(t, "2026-12-23T00:00:00Z", recs[0].WindowEnd)

	rev := headRev(t)
	require.NoError(t, c.flush(ctx, now.Add(30*time.Second)))
	c.Count(liveVideo, "s2") // reloads its playlist
	require.NoError(t, c.flush(ctx, now.Add(time.Minute)))
	require.Equal(t, rev, headRev(t), "no new views, no commit")

	c.Count(liveVideo, "s3")
	require.NoError(t, c.flush(ctx, now.Add(90*time.Second)))
	recs = published(t, cli)
	require.Len(t, recs, 1)
	require.EqualValues(t, 3, recs[0].Count)

	// After midnight: a new record, and a session already counted stays put.
	c.Count(liveVideo, "s3")
	c.Count(liveVideo, "s4")
	require.NoError(t, c.flush(ctx, now.Add(3*time.Minute)))
	recs = published(t, cli)
	require.Len(t, recs, 2)
	require.EqualValues(t, 1, recs[0].Count)
	require.EqualValues(t, 3, recs[1].Count)
}

// A node that stops between storing sessions and publishing them publishes
// them when it is back, without waiting for the video's next view.
func TestLiveCounterPublishesStoredViewsAfterRestart(t *testing.T) {
	cli, state := newLiveTestNode(t)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	require.NoError(t, state.AddCountedViews(t.Context(), []statedb.CountedView{
		{SID: "s1", VideoURI: liveVideo, Reporter: cli.ServerDID(), WindowStart: now.Truncate(liveWindow)},
	}))
	// Even if it is days later: aggregation skips stored sessions for as long.
	require.NoError(t, NewLiveCounter(cli, state).flush(t.Context(), now.Add(5*24*time.Hour)))
	recs := published(t, cli)
	require.Len(t, recs, 1)
	require.EqualValues(t, 1, recs[0].Count)
}

// Views are held, not lost, while the state database is unavailable.
func TestLiveCounterKeepsViewsItCouldNotStore(t *testing.T) {
	cli, state := newLiveTestNode(t)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	c := NewLiveCounter(cli, state)
	c.Count(liveVideo, "s1")
	down, cancel := context.WithCancel(t.Context())
	cancel()
	require.Error(t, c.flush(down, now))
	require.NoError(t, c.flush(t.Context(), now))
	recs := published(t, cli)
	require.Len(t, recs, 1)
	require.EqualValues(t, 1, recs[0].Count)
}

// The whole reconciliation: a view is reported live, then the logs of the same
// playback are aggregated (twice, as a late CDN part does). The total stays at
// one, the bytes arrive, and a session the node never saw start is picked up.
func TestAggregationAddsUsageWithoutRecountingLiveViews(t *testing.T) {
	cli, state := newLiveTestNode(t)
	ctx := t.Context()
	// Midnight: the aggregation window and the live day start together.
	start := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	c := NewLiveCounter(cli, state)
	c.Count(liveVideo, "live")
	require.NoError(t, c.flush(ctx, start.Add(time.Minute)))

	w := newAggTestWriter(t, t.TempDir(), "did:web:n1.example.com", start)
	for _, sid := range []string{"live", "missed", "unfurler"} {
		w.Log(ctx, Event{Ts: start, Type: EventTypeManifestRequest, VideoURI: liveVideo, SID: sid})
	}
	w.Log(ctx, Event{Ts: start, Type: EventTypeSegmentRequest, SID: "unfurler", CID: "bafymeta", RangeEnd: 99, Starter: true})
	// A signed sid, as an external log writer copies it out of a URL.
	w.Log(ctx, Event{Ts: start, Type: EventTypeSegmentRequest, SID: "1.live.p.1798000000.c2ln", CID: "bafymeta", RangeEnd: 1799})
	w.Log(ctx, Event{Ts: start, Type: EventTypeSegmentRequest, SID: "missed", CID: "bafymeta", RangeEnd: 1799})
	runOneAndClose(t, ctx, w)

	for range 2 {
		require.NoError(t, RunAggregation(ctx, RunAggregationInput{
			Store: w.store, CLI: cli, WindowStart: start, WindowEnd: start.Add(5 * time.Minute),
			FetchMetafile: func(context.Context, string) (*vod.Metafile, error) { return fixtureMetafile(), nil },
			FetchTrackRefs: func(context.Context, string) (map[string]comatproto.RepoStrongRef, error) {
				return fixtureTrackRefs(), nil
			},
			FindCounted: state.FindCountedViews,
		}))
	}
	recs := published(t, cli)
	require.Len(t, recs, 2, "live and usage records don't share a key")
	var count, bytes int64
	for _, r := range recs {
		count += r.Count
		for _, u := range r.Tracks {
			bytes += u.Bytes
		}
	}
	require.EqualValues(t, 2, count, "live + missed; an unfurled page is not a view")
	require.Positive(t, bytes)
}
