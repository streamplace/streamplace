package vod

import (
	"bytes"
	"context"
	"io"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/bdasl"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/muxl"
)

// Older videos keep every track in one blob. These helpers build one, since
// nodes still play, transfer and thumbnail them.

// signedFragments runs the fixture through the pipeline and returns its init
// segment, its signed canonical fragments with all tracks interleaved, and a
// metafile of the fragments.
func signedFragments(t *testing.T, ctx context.Context, store blob.Store) (init, fragments []byte, meta *Metafile) {
	t.Helper()
	fixture, err := os.ReadFile(getFixture("5sec.mp4"))
	require.NoError(t, err)
	signer, err := newUploadSigner(time.Now())
	require.NoError(t, err)
	mb := newMetafileBuilder(ctx, store)
	_, err = streamThroughMuxl(ctx, bytes.NewReader(fixture), int64(len(fixture)), signer.SignerInput, func(ev *muxl.MuxlEvent) error {
		ids := sortedTrackIDs(ev)
		if ev.Type == "init" {
			init = append(init, ev.Data...)
		}
		for _, id := range ids {
			fragments = append(fragments, ev.Tracks[id]...)
		}
		return mb.Observe(ev, ids)
	})
	require.NoError(t, err)
	require.NotEmpty(t, fragments)
	return init, fragments, mb.Finalize(bdasl.CID(fragments), int64(len(fragments)))
}

// initBlob is the oldest layout, [init][fragments]: named by the hash of the
// whole file, with absolute segment offsets.
func initBlob(t *testing.T, ctx context.Context, store blob.Store) ([]byte, *Metafile) {
	t.Helper()
	init, fragments, meta := signedFragments(t, ctx, store)
	body := append(init, fragments...)
	meta.BlobCID, meta.BlobSize = bdasl.CID(body), int64(len(body))
	for id, track := range meta.Tracks {
		track.BlobCID, track.BlobSize = meta.BlobCID, meta.BlobSize
		for i := range track.Segments {
			track.Segments[i].Offset += int64(len(init))
		}
		meta.Tracks[id] = track
	}
	require.NoError(t, writeBlob(ctx, store, BlobsPrefix+meta.BlobCID+".mp4", body))
	return body, meta
}

// flatBlob is the later layout, [flat header][fragments]: named by the hash of
// the fragments alone.
func flatBlob(t *testing.T, ctx context.Context, store blob.Store) ([]byte, *Metafile) {
	t.Helper()
	_, fragments, meta := signedFragments(t, ctx, store)
	header, err := synthFlatHeader(ctx, bytes.NewReader(fragments))
	require.NoError(t, err)
	meta.FlatHeaderSize = int64(len(header))
	body := append(header, fragments...)
	require.NoError(t, writeBlob(ctx, store, BlobsPrefix+meta.BlobCID+".mp4", body))
	return body, meta
}

func writeBlob(ctx context.Context, store blob.Store, key string, b []byte) error {
	w, err := store.NewWriter(ctx, key, "video/mp4")
	if err != nil {
		return err
	}
	defer w.Close()
	if _, err := w.Write(b); err != nil {
		return err
	}
	return w.Complete()
}

func readTestBlob(t *testing.T, ctx context.Context, store blob.Store, key string) []byte {
	t.Helper()
	r, err := store.Open(ctx, key)
	require.NoError(t, err)
	defer r.Close()
	b, err := io.ReadAll(io.NewSectionReader(r, 0, r.Size()))
	require.NoError(t, err)
	return b
}
