package statedb

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/config"
)

// A row nobody has refreshed names a node that stopped ingesting (or no longer
// exists); proxying to it hangs the caller, so it is not an origin.
func TestLatestBroadcastOriginIgnoresStaleRows(t *testing.T) {
	state, err := MakeDB(context.Background(), &config.CLI{DBURL: ":memory:"}, nil, nil)
	require.NoError(t, err)
	const streamer = "did:plc:streamer"

	require.NoError(t, state.UpsertBroadcastOrigin(streamer, "did:web:gone.example", "", time.Now()))
	// Save stamps UpdatedAt itself, so age the row underneath it.
	require.NoError(t, state.DB.Model(&BroadcastOrigin{}).Where("streamer_repo_did = ?", streamer).
		UpdateColumn("updated_at", time.Now().Add(-30*24*time.Hour)).Error)
	origin, err := state.GetLatestBroadcastOriginForStreamer(streamer)
	require.NoError(t, err)
	require.Nil(t, origin, "a month-old origin is not where the stream is")

	require.NoError(t, state.UpsertBroadcastOrigin(streamer, "did:web:live.example", "", time.Now()))
	origin, err = state.GetLatestBroadcastOriginForStreamer(streamer)
	require.NoError(t, err)
	require.NotNil(t, origin)
	require.Equal(t, "did:web:live.example", origin.ServerDID)
}
