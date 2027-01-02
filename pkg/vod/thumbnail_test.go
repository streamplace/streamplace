package vod

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/log"
)

// TestGenerateThumbnail runs the VOD pipeline end-to-end against a real
// file-backed store, then exercises generateThumbnail: it should pull
// the midpoint video segment + its init segment out of the store,
// flatten the signed m4s, and render a valid JPEG.
func TestGenerateThumbnail(t *testing.T) {
	warmGST()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx = log.WithLogValues(ctx, "test", "TestGenerateThumbnail")

	store, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)
	_, meta := initBlob(t, ctx, store)
	cid := meta.BlobCID

	thumb, err := generateThumbnail(ctx, store, cid, meta)
	require.NoError(t, err)
	require.NotEmpty(t, thumb)
	require.True(t, bytes.HasPrefix(thumb, []byte{0xFF, 0xD8, 0xFF}), "expected JPEG SOI marker")

	// Thumbnail renders once and then serves the stored JPEG, even with the
	// video gone.
	require.NoError(t, writeMetafile(ctx, store, cid, meta))
	cached, err := Thumbnail(ctx, store, cid)
	require.NoError(t, err)
	require.True(t, bytes.HasPrefix(cached, []byte{0xFF, 0xD8, 0xFF}), "expected JPEG SOI marker")
	require.NoError(t, store.Delete(ctx, BlobsPrefix+cid+".mp4"))
	again, err := Thumbnail(ctx, store, cid)
	require.NoError(t, err)
	require.Equal(t, cached, again)
}
