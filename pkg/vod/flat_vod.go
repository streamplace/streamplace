package vod

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"

	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/muxl"
)

// openFragmentReaders opens the canonical fragment objects as sequential
// readers in order. The caller closes the returned closers.
func openFragmentReaders(ctx context.Context, store blob.Store, keys []string) ([]io.Reader, []io.Closer, error) {
	readers := make([]io.Reader, 0, len(keys))
	closers := make([]io.Closer, 0, len(keys))
	for _, key := range keys {
		r, err := store.Open(ctx, key)
		if err != nil {
			for _, c := range closers {
				_ = c.Close()
			}
			return nil, nil, fmt.Errorf("open object %s: %w", key, err)
		}
		closers = append(closers, r)
		readers = append(readers, io.NewSectionReader(r, 0, r.Size()))
	}
	return readers, closers, nil
}

func closeAll(closers []io.Closer) {
	for _, c := range closers {
		_ = c.Close()
	}
}

// synthFlatHeader synthesizes the flat-MP4 faststart header for a stream of
// bare canonical fragments. muxl owns all the co64 offset math over the
// [header][fragments] layout, so the returned header is exactly the bytes to
// prepend to the fragments.
func synthFlatHeader(ctx context.Context, fragments io.Reader) ([]byte, error) {
	var metas bytes.Buffer
	if err := muxl.RunMuxlMetafiles(ctx, fragments, &metas); err != nil {
		return nil, fmt.Errorf("emit metafiles: %w", err)
	}
	var header bytes.Buffer
	if err := muxl.RunMuxlSynthesizeFlatHeader(ctx, bytes.NewReader(metas.Bytes()), &header); err != nil {
		return nil, fmt.Errorf("synthesize flat header: %w", err)
	}
	if header.Len() == 0 {
		return nil, errors.New("muxl produced an empty flat header")
	}
	return header.Bytes(), nil
}
