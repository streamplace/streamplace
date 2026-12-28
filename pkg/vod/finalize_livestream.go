package vod

import (
	"context"
	"fmt"
	"io"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/muxl"
	"stream.place/streamplace/pkg/statedb"
)

// FinalizeInput drives FinalizeLivestreamVOD. It's resolved by the bootstrap
// from the FinalizeLivestreamVODTask payload (plus a model lookup for the
// signing key), so this package needn't import pkg/model.
type FinalizeInput struct {
	// UploadID is the synthetic Upload row created by the finalizeLivestream
	// procedure; the getUploadStatus/publishVideo client contract keys off it.
	UploadID string
	// RepoDID is the streamer whose repo the track records land in.
	RepoDID string
	// LivestreamURI selects which S3Segment objects belong to this stream.
	LivestreamURI string
	// LivestreamURIs, when set, selects the objects of several livestream
	// records (one recording split across records) in recording order;
	// empty means just LivestreamURI.
	LivestreamURIs []string
	// SigningKey is the did:key whose private half C2PA-signed the live
	// segments (the streamer's place.stream.key), recorded on the tracks the
	// streamer sent.
	SigningKey string
}

// FinalizeLivestreamVOD turns a finished livestream's recorded MUXL objects
// into a VOD. The live segments are already C2PA-signed canonical MUXL, so,
// unlike ProcessVOD, there is no remux and no re-signing: each track's segments
// are copied out of the recording into a blob of their own. Returns the CID of
// the source video track.
func FinalizeLivestreamVOD(ctx context.Context, cli *config.CLI, state *statedb.StatefulDB, store blob.Store, in FinalizeInput) (string, error) {
	ctx = log.WithLogValues(ctx, "func", "FinalizeLivestreamVOD", "uploadId", in.UploadID, "did", in.RepoDID, "livestream", in.LivestreamURI)
	ctx, span := vodTracer.Start(ctx, "vod.FinalizeLivestreamVOD", trace.WithAttributes(
		attribute.String("upload_id", in.UploadID),
		attribute.String("did", in.RepoDID),
		attribute.String("livestream", in.LivestreamURI),
	))
	defer span.End()

	uris := in.LivestreamURIs
	if len(uris) == 0 {
		uris = []string{in.LivestreamURI}
	}
	segs, err := state.ListS3SegmentsForLivestreams(ctx, uris)
	if err != nil {
		recordErr(span, "list_segments", err)
		return "", fmt.Errorf("list s3 segments: %w", err)
	}
	if len(segs) == 0 {
		err := fmt.Errorf("no recorded S3 segments for livestream(s) %s", strings.Join(uris, ", "))
		recordErr(span, "list_segments", err)
		return "", err
	}
	keys := make([]string, len(segs))
	for i, s := range segs {
		keys[i] = s.Key
	}
	span.SetAttributes(attribute.Int("object_count", len(keys)))
	log.Log(ctx, "finalizing livestream VOD", "objects", len(keys))

	tracks, err := splitRecordings(ctx, store, StagingPrefix+in.UploadID, keys)
	if err != nil {
		recordErr(span, "split_tracks", err)
		return "", err
	}
	cid := primaryTrack(tracks).CID
	span.SetAttributes(attribute.String("cid", cid), attribute.Int("track_count", len(tracks)))

	if err := runVODStage(ctx, stagePublish, func(ctx context.Context) error {
		return publishRecords(ctx, publishParams{
			cli:        cli,
			state:      state,
			in:         Input{UploadID: in.UploadID, RepoDID: in.RepoDID},
			tracks:     tracks,
			signingKey: in.SigningKey,
		})
	}); err != nil {
		recordErr(span, stagePublish, err)
		return "", fmt.Errorf("publish records: %w", err)
	}

	span.SetStatus(codes.Ok, "")
	log.Log(ctx, "livestream VOD finalized", "cid", cid, "tracks", len(tracks), "objects", len(keys))
	return cid, nil
}

// splitRecordings copies each track of the recorded objects, in order, into a
// blob of its own.
func splitRecordings(ctx context.Context, store blob.Store, staging string, keys []string) ([]TrackBlob, error) {
	readers, closers, err := openFragmentReaders(ctx, store, keys)
	if err != nil {
		return nil, err
	}
	defer closeAll(closers)
	return splitTracks(ctx, store, staging, io.MultiReader(readers...))
}

// splitTracks copies each track of a stream of canonical segments into a blob
// of its own.
func splitTracks(ctx context.Context, store blob.Store, staging string, r io.Reader) ([]TrackBlob, error) {
	unwrapCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	split := newTrackSplitter(ctx, store, staging)
	defer split.Close()
	events := make(chan *muxl.MuxlEvent, 16)
	unwrapped := make(chan error, 1)
	go func() {
		unwrapped <- muxl.RunMuxlUnwrapEvents(unwrapCtx, r, events)
		close(events)
	}()
	var splitErr error
	for ev := range events {
		if splitErr != nil {
			continue
		}
		if splitErr = split.Observe(ev); splitErr != nil {
			cancel()
		}
	}
	err := <-unwrapped
	if splitErr != nil {
		return nil, splitErr
	}
	if err != nil {
		return nil, fmt.Errorf("muxl unwrap: %w", err)
	}
	tracks, err := split.Finish(ctx)
	if err != nil {
		return nil, err
	}
	markRenditions(tracks)
	return tracks, nil
}

// metafileTrackDurationMS sums a track's segment durations (in its timescale)
// and converts to milliseconds.
func metafileTrackDurationMS(t MetafileTrack) int64 {
	if t.Timescale == 0 {
		return 0
	}
	var ticks uint64
	for _, s := range t.Segments {
		ticks += s.DurationTicks
	}
	return int64(ticks * 1000 / uint64(t.Timescale))
}
