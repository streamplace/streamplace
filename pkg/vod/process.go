// Package vod implements the post-upload processing pipeline for a VOD
// upload: read the user's raw file from wherever the upload manager
// stored it, run it through gstreamer (parsebin -> mp4mux -> muxl
// signer), and write each resulting track to a content-addressed key of
// its own under a blob.Store.
//
// The pipeline is streaming end-to-end — bytes flow from the source
// (file or ranged S3 GETs), through gstreamer's appsrc -> parsebin ->
// fdkaacenc/h264parse -> mp4mux -> appsink, into the muxl wasm signer,
// and out to one blob.Store writer per track. A track's CID is known only
// when its last byte is written, at which point we Move its staging blob
// to the content-addressed key.
package vod

import (
	"context"
	"fmt"
	"io"
	"os"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"

	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/muxl"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/spmetrics"
	"stream.place/streamplace/pkg/statedb"
)

var vodTracer = otel.Tracer("vod")

const (
	// vodStageHeartbeat is how often runVODStage logs a "still working"
	// line for a post-pipeline stage (S3 upload/move, metafile, thumbnail,
	// publish), so a slow or wedged backend call is visible rather than
	// silent. It keeps ticking until the stage actually returns.
	vodStageHeartbeat = 5 * time.Second
	// vodStageTimeout bounds any single post-pipeline stage. These call
	// out to S3 and the user's PDS; a wedged connection should fail the
	// task — freeing the worker — well before the 30-minute task lock
	// expires and a second worker picks the same upload up. NOTE: it can
	// only interrupt stages that honor the context; completeStaging's
	// underlying Writer.Complete() takes none, so there the timeout bounds
	// only the logging, not the call itself.
	vodStageTimeout = 10 * time.Minute
)

// stage labels for spmetrics.VODProcessErrorsTotal — keep these in sync
// with whatever the dashboard / alert routing keys off.
const (
	stageOpenSource         = "open_source"
	stageSigner             = "create_signer"
	stagePipeline           = "gstreamer_pipeline"
	stageSplitTracks        = "split_tracks"
	stageStagingComplete    = "store_complete"
	stageContentAddressCopy = "content_address_move"
	stageMetafile           = "write_metafile"
	stagePublish            = "publish_records"
	stagePublishRepo        = "publish_to_repo"
)

// Input is the per-upload state needed to drive ProcessVOD. It's a
// flattened copy of statedb.VODProcessTask so this package doesn't
// import statedb (which would invite a dependency cycle with the queue
// processor).
type Input struct {
	UploadID string
	RepoDID  string
	MimeType string
	Filename string
	Size     int64
	// Backend describes the upload source backend ("file" or "s3"),
	// matching what the upload manager stored on the row. Used only
	// for metrics labeling; the actual reading goes through the
	// blob.Store passed to ProcessVOD.
	Backend string
	// Location is the backend-specific URL/path (a file path or
	// "s3://bucket/key" URL) the upload landed at. Translated to a
	// Store key via Store.ParseLocation.
	Location string
	// Metadata is the uploader's place.stream.metadata.configuration at processing
	// time, stamped into the signed VOD's S2PA segment manifests.
	Metadata *placestream.MetadataConfiguration
	// BskyVideo publishes the processed MP4 and its track records to the
	// user's repo as soon as it is processed (app.bsky.video.uploadVideo).
	BskyVideo bool
}

// StagingPrefix is where in-progress VOD outputs land before being
// renamed to their content-addressed key. We park them under a
// dedicated prefix so a periodic janitor can sweep abandoned uploads.
const StagingPrefix = "vod-staging/"

// BlobsPrefix is where finalized, content-addressed blobs land in the
// Store: `<BlobsPrefix><cid>.mp4` for content + init segments,
// `<BlobsPrefix><cid>.json` for metafiles, `<BlobsPrefix><cid>.jpg` for
// rendered thumbnails. The prefix is intentionally
// content-agnostic — the blob doesn't know what kind of video it's for
// or whether it's a primary fmp4, a per-track init, or a metafile.
// CDN deployments map `<vod-cdn-url>/blobs/...` straight at this layout.
const BlobsPrefix = "blobs/"

// ProcessVOD runs the streaming pipeline for one VOD upload and returns
// the BDASL CID of its video track. Reads come from `in` via the supplied
// Store; each track lands at BlobsPrefix+<cid>.mp4 in the same Store.
//
// The Store is the storage layer; it can be either a FileStore (single-
// node deployments) or an S3Store (production). Future Stores can mix
// caches and archives behind the same interface.
func ProcessVOD(ctx context.Context, cli *config.CLI, state *statedb.StatefulDB, store blob.Store, in Input) (string, error) {
	ctx = log.WithLogValues(ctx, "func", "ProcessVOD", "uploadId", in.UploadID, "did", in.RepoDID)
	ctx, span := vodTracer.Start(ctx, "vod.ProcessVOD", trace.WithAttributes(
		attribute.String("upload_id", in.UploadID),
		attribute.String("did", in.RepoDID),
		attribute.String("backend", in.Backend),
		attribute.String("mime_type", in.MimeType),
		attribute.Int64("input_size_bytes", in.Size),
	))
	defer span.End()

	startTime := time.Now()
	spmetrics.VODProcessAttemptsTotal.WithLabelValues(in.Backend).Inc()
	defer func() {
		spmetrics.VODProcessDurationMS.Observe(float64(time.Since(startTime).Milliseconds()))
	}()

	log.Log(ctx, "starting VOD processing",
		"backend", in.Backend,
		"size", in.Size,
		"mimeType", in.MimeType,
		"location", in.Location,
	)

	src, size, closer, err := openSource(ctx, store, in)
	if err != nil {
		recordErr(span, stageOpenSource, err)
		return "", fmt.Errorf("open source: %w", err)
	}
	defer closer()
	span.SetAttributes(attribute.Int64("source_size_bytes", size))
	spmetrics.VODInputBytes.Observe(float64(size))

	// Start a progress reporter that polls the byte counter and writes
	// percentage updates to the DB every 2 seconds. It stops when the
	// pipeline completes (progressDone closed) or the context is cancelled.
	counter := &byteCounter{}
	progressDone := make(chan struct{})
	defer close(progressDone)
	go reportProgress(ctx, state, in.UploadID, counter, size, progressDone, 2*time.Second)

	res, err := buildTracks(ctx, span, store, src, size, StagingPrefix+in.UploadID, in.RepoDID, in.Metadata, counter)
	if err != nil {
		return "", err
	}
	_ = state.SetUploadProgress(ctx, in.UploadID, 95)
	cid := primaryTrack(res.Tracks).CID

	// Thumbnail generation is deferred: the place.stream.video record is
	// created client-side now, so there's no server-side record to attach
	// one to. generateThumbnail (and its fmp4 fix) stay in the tree,
	// exercised by vod-test, for when thumbnails are wired to the client.
	if err := runVODStage(ctx, stagePublish, func(ctx context.Context) error {
		return publishRecords(ctx, publishParams{
			cli:        cli,
			state:      state,
			in:         in,
			tracks:     res.Tracks,
			signingKey: res.SigningKey,
		})
	}); err != nil {
		recordErr(span, stagePublish, err)
		return "", fmt.Errorf("publish records: %w", err)
	}
	if in.BskyVideo {
		if err := runVODStage(ctx, stagePublishRepo, func(ctx context.Context) error {
			return publishToRepo(ctx, state, store, in.UploadID, in.RepoDID, res.Tracks)
		}); err != nil {
			recordErr(span, stagePublishRepo, err)
			return "", fmt.Errorf("publish to repo: %w", err)
		}
	}

	spmetrics.VODProcessSuccessesTotal.WithLabelValues(in.Backend).Inc()
	span.SetStatus(codes.Ok, "")
	log.Log(ctx, "VOD processed",
		"cid", cid,
		"url", store.URL(BlobsPrefix+cid+".mp4"),
		"input_size", size,
		"output_size", counter.load(),
		"tracks", len(res.Tracks),
		"duration_ms", time.Since(startTime).Milliseconds(),
	)
	return cid, nil
}

// ImportResult is what a finished pipeline-to-store run yields, for publishing
// records of it.
type ImportResult struct {
	Tracks     []TrackBlob // never empty
	SigningKey string
}

// DurationMS is the length of the longest track.
func (r *ImportResult) DurationMS() int64 { return tracksDurationMS(r.Tracks) }

// buildTracks runs src through the pipeline into store, one blob and metafile
// per track. counter tallies bytes written (for a progress reporter).
func buildTracks(ctx context.Context, span trace.Span, store blob.Store, src io.ReaderAt, size int64, staging, repoDID string, metadata *placestream.MetadataConfiguration, counter *byteCounter) (*ImportResult, error) {
	// Ephemeral per-upload signing key. Generated here as muxing starts,
	// used to C2PA-sign every segment, and dropped when this function
	// returns — so once the upload is processed nobody can mint more
	// signatures under its did:key.
	signer, err := newUploadSignerWithMetadata(time.Now(), repoDID, metadata)
	if err != nil {
		recordErr(span, stageSigner, err)
		return nil, fmt.Errorf("create upload signer: %w", err)
	}
	span.SetAttributes(attribute.String("signing_did", signer.DIDKey))

	split := newTrackSplitter(ctx, store, staging)
	defer split.Close()
	probe, err := streamThroughMuxl(ctx, src, size, signer.SignerInput, func(ev *muxl.MuxlEvent) error {
		for _, chunk := range ev.Tracks {
			counter.n.Add(int64(len(chunk)))
		}
		return split.Observe(ev)
	})
	if err != nil {
		recordErr(span, stagePipeline, err)
		return nil, err
	}
	span.SetAttributes(
		attribute.Int64("output_size_bytes", counter.load()),
		attribute.Int64("probe_duration_ms", probe.DurationMS),
		attribute.Int("probe_audio_tracks", len(probe.Audio)),
	)
	if probe.Video != nil {
		span.SetAttributes(
			attribute.String("probe_video_codec", probe.Video.Codec),
			attribute.Int("probe_video_width", probe.Video.Width),
			attribute.Int("probe_video_height", probe.Video.Height),
		)
	}
	spmetrics.VODOutputBytes.Observe(float64(counter.load()))

	tracks, err := split.Finish(ctx)
	if err != nil {
		recordErr(span, stageSplitTracks, err)
		return nil, err
	}
	for i := range tracks {
		// MUXL's catalog has no frame rate; the pipeline's probe does.
		if v := probe.Video; v != nil && tracks[i].ID == v.TrackID {
			tracks[i].FPSNum, tracks[i].FPSDen = v.FPSNum, v.FPSDen
		}
	}
	return &ImportResult{Tracks: tracks, SigningKey: signer.DIDKey}, nil
}

// runVODStage runs a post-pipeline stage with the default stage timeout.
func runVODStage(ctx context.Context, name string, fn func(context.Context) error) error {
	return runVODStageWithin(ctx, name, vodStageTimeout, fn)
}

// runVODStageWithin runs one post-pipeline stage with an entry/exit log, a
// heartbeat while it's in flight, and a hard timeout. The heartbeat turns
// a silent hang into a visible "stage X still running after Ns" trail and
// keeps ticking until fn returns — so a stage that ignores the deadline
// (e.g. completeStaging) is still observable past the timeout. The timeout
// frees the worker when a context-aware stage wedges. The stage error (or
// the context error on timeout) is returned unwrapped; the caller adds the
// stage label and the upload ID is attached upstream.
func runVODStageWithin(ctx context.Context, name string, timeout time.Duration, fn func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	log.Log(ctx, "vod stage starting", "stage", name)

	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(vodStageHeartbeat)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				log.Log(ctx, "vod stage in progress", "stage", name,
					"elapsed_seconds", time.Since(start).Seconds())
			}
		}
	}()

	err := fn(ctx)
	close(done)
	log.Log(ctx, "vod stage finished", "stage", name,
		"elapsed_seconds", time.Since(start).Seconds(), "ok", err == nil)
	return err
}

// completeStaging wraps the writer Complete call in its own span so we
// can see how much of total processing time is spent waiting for the
// storage layer to acknowledge the upload.
func completeStaging(ctx context.Context, staging blob.Writer, stagingKey string) error {
	_, span := vodTracer.Start(ctx, "vod.completeStaging", trace.WithAttributes(
		attribute.String("staging_key", stagingKey),
	))
	defer span.End()
	if err := staging.Complete(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}
	return nil
}

// byteCounter tallies bytes written, for a progress goroutine to read.
type byteCounter struct{ n atomic.Int64 }

func (c *byteCounter) load() int64 { return c.n.Load() }

// reportProgress periodically reads the byte counter and writes a
// percentage to the DB until doneCh closes. The estimate is
// counter.bytes / inputSize, capped at 90 so the remaining stages
// (staging complete, finalize, publish) each have visible increments.
func reportProgress(ctx context.Context, state *statedb.StatefulDB, uploadID string, counter *byteCounter, inputSize int64, doneCh <-chan struct{}, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-doneCh:
			return
		case <-ticker.C:
			if inputSize <= 0 {
				continue
			}
			pct := int(float64(counter.load()) / float64(inputSize) * 100)
			if pct > 90 {
				pct = 90
			}
			if pct < 5 {
				pct = 5
			}
			_ = state.SetUploadProgress(ctx, uploadID, pct)
		}
	}
}

// ProcessToDiscard runs the full VOD media path against a local file —
// gstreamer remux, muxl sign-segment, metafile assembly, AND thumbnail
// generation — exactly as ProcessVOD does, into a throwaway temp store
// that's deleted on return. The only things it skips vs production are the
// S3 staging upload and the record publish (no statedb, CLI, or PDS
// needed), which makes it the engine behind `streamplace vod-test`: a way
// to reproduce pipeline crashes/stalls — including thumbnail-decode hangs —
// against an arbitrary file. Returns the tracks and output bytes.
func ProcessToDiscard(ctx context.Context, src io.ReaderAt, size int64) ([]TrackBlob, int64, error) {
	ctx, span := vodTracer.Start(ctx, "vod.ProcessToDiscard")
	defer span.End()
	dir, err := os.MkdirTemp("", "vod-test-")
	if err != nil {
		return nil, 0, fmt.Errorf("temp dir: %w", err)
	}
	defer os.RemoveAll(dir)
	store, err := blob.NewFileStore(dir)
	if err != nil {
		return nil, 0, fmt.Errorf("file store: %w", err)
	}
	counter := &byteCounter{}
	res, err := buildTracks(ctx, span, store, src, size, StagingPrefix+"vod-test", "", nil, counter)
	if err != nil {
		return nil, counter.load(), err
	}
	cid := primaryTrack(res.Tracks).CID
	metafile, err := readMetafile(ctx, store, cid)
	if err != nil {
		return nil, counter.load(), err
	}

	// Thumbnail is non-fatal in production; here we run it unbounded so a
	// hang is observable (the per-step timing logs inside generateThumbnail
	// show where it wedges). Failures are logged, not returned.
	if thumb, terr := generateThumbnail(ctx, store, cid, metafile); terr != nil {
		log.Warn(ctx, "vod-test: thumbnail generation failed", "error", terr)
	} else {
		log.Log(ctx, "vod-test: thumbnail generated", "bytes", len(thumb))
	}
	return res.Tracks, counter.load(), nil
}

// recordErr is a small helper to attach the standard error attributes
// to a span + bump the per-stage counter. Both spans and counters need
// to be kept in sync for dashboards to work.
func recordErr(span trace.Span, stage string, err error) {
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
	span.SetAttributes(attribute.String("error_stage", stage))
	spmetrics.VODProcessErrorsTotal.WithLabelValues(stage).Inc()
}

// streamThroughMuxl streams the remuxed fMP4 into the signer and hands each
// event it emits to observe, in order.
func streamThroughMuxl(ctx context.Context, src io.ReaderAt, size int64, signerInput muxl.SignerInput, observe func(*muxl.MuxlEvent) error) (media.VODResult, error) {
	ctx, span := vodTracer.Start(ctx, "vod.streamThroughMuxl", trace.WithAttributes(
		attribute.Int64("source_size_bytes", size),
	))
	defer span.End()

	g, ctx := errgroup.WithContext(ctx)
	pr, pw := io.Pipe()
	stop := context.AfterFunc(ctx, func() { _ = pr.CloseWithError(context.Cause(ctx)) })
	defer stop()
	var result media.VODResult
	g.Go(func() error {
		var err error
		result, err = media.RunVODPipeline(ctx, src, size, pw)
		_ = pw.CloseWithError(err)
		if err != nil {
			return fmt.Errorf("gstreamer pipeline: %w", err)
		}
		return nil
	})
	events := make(chan *muxl.MuxlEvent, 1)
	g.Go(func() error {
		defer close(events)
		// Stop the signer via its input, never by abandoning its event parser mid-write.
		err := muxl.RunMuxlSignSegment(context.WithoutCancel(ctx), pr, signerInput, nil, nil, events)
		_ = pr.CloseWithError(err)
		if err != nil {
			return fmt.Errorf("muxl sign-segment: %w", err)
		}
		return nil
	})
	var observeErr error
	for ev := range events {
		if observeErr != nil {
			continue // the signer flushes buffered fragments before closing its output
		}
		if observeErr = observe(ev); observeErr != nil {
			_ = pr.CloseWithError(observeErr)
		}
	}
	err := g.Wait()
	if observeErr != nil {
		err = observeErr
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "pipeline")
	}
	return result, err
}

// openSource returns a Reader + size for the upload via the supplied
// Store. The returned closer must be called when the caller is done
// with the source.
//
// The upload's Location field (a backend-specific URL/path) is
// translated to a Store-relative key via store.ParseLocation. If the
// configured Store can't claim the Location — e.g. the upload was
// stored in S3 but the deployment is now serving file-only — the open
// fails with a clear error.
func openSource(ctx context.Context, store blob.Store, in Input) (io.ReaderAt, int64, func(), error) {
	ctx, span := vodTracer.Start(ctx, "vod.openSource", trace.WithAttributes(
		attribute.String("backend", in.Backend),
		attribute.String("location", in.Location),
	))
	defer span.End()
	key, ok := store.ParseLocation(in.Location)
	if !ok {
		err := fmt.Errorf("store does not own upload location %q (backend %s)", in.Location, in.Backend)
		span.RecordError(err)
		return nil, 0, nil, err
	}
	span.SetAttributes(attribute.String("key", key))
	rdr, err := store.Open(ctx, key)
	if err != nil {
		span.RecordError(err)
		return nil, 0, nil, fmt.Errorf("open upload: %w", err)
	}
	size := rdr.Size()
	span.SetAttributes(attribute.Int64("size_bytes", size))
	log.Debug(ctx, "opened upload via Store", "url", store.URL(key), "size", size)
	return rdr, size, func() { _ = rdr.Close() }, nil
}
