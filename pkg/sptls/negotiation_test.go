package sptls

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestHostWarnings(t *testing.T) {
	var warnings hostWarnings
	now := time.Unix(0, 0)
	const host = "pds.example.com"

	var logged atomic.Int32
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if warnings.allow(host, now) {
				logged.Add(1)
			}
		})
	}
	wg.Wait()
	require.EqualValues(t, 1, logged.Load())
	require.True(t, warnings.allow("other.example.com", now.Add(time.Hour)))
	require.False(t, warnings.allow(host, now.Add(24*time.Hour-time.Nanosecond)))
	require.True(t, warnings.allow(host, now.Add(24*time.Hour)))
	require.False(t, warnings.allow("other.example.com", now.Add(24*time.Hour)))
}
