package upload

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/statedb"
)

func TestCreateBskyVideoDiscardsOnQueueFailure(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	cli := &config.CLI{DataDir: dataDir, DBURL: ":memory:"}
	state, err := statedb.MakeDB(ctx, cli, nil, nil)
	require.NoError(t, err)

	uploadDir := filepath.Join(dataDir, "uploads")
	mgr, err := New(ctx, cli, state)
	require.NoError(t, err)

	// Force complete() to fail after the body has been written by dropping the
	// app_tasks table so EnqueueTask returns an error.
	require.NoError(t, state.DB.Exec("DROP TABLE app_tasks").Error)

	body := []byte("fake-mp4-bytes")
	id, err := mgr.CreateBskyVideo(ctx, "did:plc:alice", "video/mp4", "a.mp4", int64(len(body)), bytes.NewReader(body))
	require.Error(t, err)
	require.Empty(t, id)

	// Neither the upload row nor the stored file should be left behind.
	var count int64
	require.NoError(t, state.DB.Model(&statedb.Upload{}).Count(&count).Error)
	require.Zero(t, count)

	entries, err := os.ReadDir(uploadDir)
	require.NoError(t, err)
	require.Empty(t, entries)
}
