package statedb

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/config"
)

// Nodes behind one hostname each see part of a session's requests; only the
// first to report it may count it, or the station's total doubles.
func TestCountedViewsCreditOneReporter(t *testing.T) {
	WithAllDatabases(t, func(state *StatefulDB) {
		ctx := t.Context()
		const video, other = "at://did:plc:a/place.stream.video/v1", "at://did:plc:a/place.stream.video/v2"
		day := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
		next := day.Add(24 * time.Hour)
		require.NoError(t, state.AddCountedViews(ctx, []CountedView{
			{SID: "s1", VideoURI: video, Reporter: "did:web:n1", WindowStart: day},
			{SID: "s2", VideoURI: video, Reporter: "did:web:n1", WindowStart: day},
		}))
		require.NoError(t, state.AddCountedViews(ctx, []CountedView{
			{SID: "s2", VideoURI: video, Reporter: "did:web:n2", WindowStart: next},
			{SID: "s3", VideoURI: video, Reporter: "did:web:n2", WindowStart: next},
			{SID: "s2", VideoURI: other, Reporter: "did:web:n2", WindowStart: next},
		}))
		count := func(reporter, uri string, window time.Time) int64 {
			n, err := state.CountViews(ctx, reporter, uri, window)
			require.NoError(t, err)
			return n
		}
		require.EqualValues(t, 2, count("did:web:n1", video, day))
		require.EqualValues(t, 1, count("did:web:n2", video, next), "s2 stays with n1")
		require.EqualValues(t, 1, count("did:web:n2", other, next), "another video is another view")

		windows, err := state.CountedViewWindows(ctx, "did:web:n2", day)
		require.NoError(t, err)
		require.Len(t, windows, 2)
		require.True(t, windows[0].WindowStart.Equal(next))

		found, err := state.FindCountedViews(ctx, []string{"s1", "s3", "unknown"})
		require.NoError(t, err)
		require.Len(t, found, 2)

		require.NoError(t, state.PruneCountedViews(ctx, next))
		require.Zero(t, count("did:web:n1", video, day))
		require.EqualValues(t, 1, count("did:web:n2", video, next))
	})
}

// A CDN log part that arrives late re-runs its window on whichever node takes
// the task. The records are in the first node's repo, so that node has to be
// the one to rewrite them.
func TestReaggregationReturnsToTheWindowsReporter(t *testing.T) {
	WithAllDatabases(t, func(state *StatefulDB) {
		ctx := t.Context()
		start := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
		window := ViewCountAggregateTask{WindowStart: start, WindowEnd: start.Add(5 * time.Minute)}
		var ranOn []string
		state.SetViewCountAggregator(func(context.Context, ViewCountAggregateTask) error {
			ranOn = append(ranOn, state.CLI.ServerDID())
			return nil
		})
		// Takes and runs the next aggregation task node may have, if any.
		runAs := func(host string) bool {
			cli := config.CLI{ServerHost: host, BroadcasterHost: "station"}
			state.CLI = &cli
			task, err := state.DequeueTask(ctx, "w", TaskViewCountAggregate, viewCountAggregateTaskFor(cli.ServerDID()))
			require.NoError(t, err)
			if task == nil {
				return false
			}
			require.NoError(t, state.processTask(ctx, task))
			return true
		}
		for _, key := range []string{"first pass", "late part"} {
			_, err := state.EnqueueTask(ctx, TaskViewCountAggregate, window, WithTaskKey(key))
			require.NoError(t, err)
		}
		require.True(t, runAs("n1"))
		require.True(t, runAs("n2"))
		require.False(t, runAs("n2"), "the handed-over window is not n2's to run")
		require.Equal(t, []string{"did:web:n1"}, ranOn)
		require.True(t, runAs("n1"))
		require.Equal(t, []string{"did:web:n1", "did:web:n1"}, ranOn)
	})
}
