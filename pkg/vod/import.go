package vod

import (
	"context"
	"fmt"
	"os"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/placestream"
)

// ImportFile runs a local media file through the VOD pipeline into store, with no
// upload row or statedb: each track's blob and metafile land at their
// content-addressed keys. The caller publishes records from the result.
func ImportFile(ctx context.Context, store blob.Store, path string) (*ImportResult, error) {
	ctx, span := vodTracer.Start(ctx, "vod.ImportFile")
	defer span.End()

	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close() //nolint:errcheck
	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", path, err)
	}
	span.SetAttributes(attribute.Int64("source_size_bytes", st.Size()))

	res, err := buildTracks(ctx, span, store, f, st.Size(), StagingPrefix+"import-"+uuid.NewString(), "", nil, &byteCounter{})
	if err != nil {
		return nil, err
	}
	log.Log(ctx, "imported VOD file", "path", path, "tracks", len(res.Tracks))
	return res, nil
}

// PublishImportTracks publishes an ing.dasl.muxl.track record per track of an
// imported file into did's repo and returns them as a video record's source.
func PublishImportTracks(ctx context.Context, client XRPCClient, did string, res *ImportResult) (*placestream.MediaDefs_SourceTracks, error) {
	tracks, err := publishTracks(ctx, client, did, res.SigningKey, res.Tracks, nil)
	if err != nil {
		return nil, err
	}
	return sourceTracks(trackRefs(tracks)), nil
}
