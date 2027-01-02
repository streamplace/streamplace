package media

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/aqtime"
	"stream.place/streamplace/pkg/bus"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/localdb"
)

// A node that carries a stream without a recording of it to read would list
// footage in its playlist that it can't serve.
func TestRewindNeedsARecording(t *testing.T) {
	ctx := context.Background()
	seg, _ := distributionFixture(t)
	mm := &MediaManager{cli: &config.CLI{}, bus: bus.NewBus()}
	t.Cleanup(mm.ShutdownCaptions)
	var recorded atomic.Bool
	mm.RecordedSince = func(context.Context, string, time.Time) (bool, error) { return recorded.Load(), nil }

	dvr := true
	first := time.Now().Truncate(time.Millisecond)
	send := func(at time.Time) {
		vs := &validatedSegment{repoDID: "alice", meta: &SegmentMetadata{StartTime: aqtime.FromTime(at), Published: true, DistributionPolicy: &localdb.DistributionPolicy{DVREnabled: &dvr}}}
		require.NoError(t, mm.distributeSegment(ctx, vs, seg))
	}
	send(first)
	require.Eventually(t, func() bool { return mm.GetLiveWindow("alice") != nil }, 10*time.Second, 10*time.Millisecond)
	require.False(t, mm.GetLiveWindow("alice").DVREnabled())
	require.True(t, mm.LiveDVRStart("alice").IsZero())

	recorded.Store(true)
	send(first.Add(time.Second))
	require.Eventually(t, func() bool { return first.Equal(mm.LiveDVRStart("alice")) }, 10*time.Second, 10*time.Millisecond, "what is still in memory can be rewound to")
}
