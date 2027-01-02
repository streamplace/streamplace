package vod

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/s3"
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
	span.SetAttributes(attribute.Int("object_count", len(segs)))
	log.Log(ctx, "finalizing livestream VOD", "objects", len(segs))

	sourceTracks, renditionTracks, err := finalizeRecordingGroups(ctx, store, StagingPrefix+in.UploadID, segs)
	if err != nil {
		recordErr(span, "split_tracks", err)
		return "", err
	}
	allTracks := append(slices.Clone(sourceTracks), renditionTracks...)
	markRenditions(allTracks)
	if len(sourceTracks) == 0 {
		sourceTracks = renditionTracks
		renditionTracks = nil
	}

	primary := primaryTrack(sourceTracks)
	cid := primary.CID
	span.SetAttributes(attribute.String("cid", cid), attribute.Int("track_count", len(sourceTracks)), attribute.Int("rendition_count", len(renditionTracks)))

	if err := runVODStage(ctx, stagePublish, func(ctx context.Context) error {
		return publishRecords(ctx, publishParams{
			cli:        cli,
			state:      state,
			in:         Input{UploadID: in.UploadID, RepoDID: in.RepoDID},
			tracks:     sourceTracks,
			signingKey: in.SigningKey,
		})
	}); err != nil {
		recordErr(span, stagePublish, err)
		return "", fmt.Errorf("publish records: %w", err)
	}

	// Publish station-owned transcoded renditions to the server repo so playback
	// discovers them as soon as the VOD is published.
	if len(renditionTracks) > 0 && cli != nil && cli.ServerHost != "" && atproto.ServerRepo != nil {
		for _, rt := range renditionTracks {
			if err := PublishOrigin(ctx, cli, rt.CID, rt.Size, trackMimeType); err != nil {
				log.Warn(ctx, "finalize: failed to publish rendition origin", "cid", rt.CID, "error", err)
				continue
			}
			if state != nil {
				_ = state.IndexOwnMediaOrigin(ctx, rt.CID, rt.Size, trackMimeType)
			}
			rec := BuildDerivedTrackRecord(rt, primary.CID, "", rt.Signer, "")
			if _, _, err := PublishStationTrack(ctx, cli, state, "", rec); err != nil {
				log.Warn(ctx, "finalize: failed to publish station rendition track", "cid", rt.CID, "error", err)
			}
		}
	}

	span.SetStatus(codes.Ok, "")
	log.Log(ctx, "livestream VOD finalized", "cid", cid, "tracks", len(sourceTracks), "renditions", len(renditionTracks), "objects", len(segs))
	return cid, nil
}

type recordingGroupKey struct {
	isRendition bool
	trackID     uint32
}

// finalizeRecordingGroups concatenates per-track recording objects independently
// by (isRendition, TrackID), separating source tracks from station-transcoded renditions.
func finalizeRecordingGroups(ctx context.Context, store blob.Store, staging string, segs []statedb.S3Segment) (sourceTracks, renditionTracks []TrackBlob, err error) {
	byGroup := map[recordingGroupKey][]statedb.S3Segment{}
	for _, s := range segs {
		k := recordingGroupKey{isRendition: s.IsRendition, trackID: s.TrackID}
		byGroup[k] = append(byGroup[k], s)
	}
	keysList := make([]recordingGroupKey, 0, len(byGroup))
	for k := range byGroup {
		keysList = append(keysList, k)
	}
	slices.SortFunc(keysList, func(a, b recordingGroupKey) int {
		if a.isRendition != b.isRendition {
			if !a.isRendition {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.trackID, b.trackID)
	})

	var streamStartWallMs int64
	for _, s := range segs {
		for _, seg := range s.Segments {
			if seg.StartMs > 0 && (streamStartWallMs == 0 || seg.StartMs < streamStartWallMs) {
				streamStartWallMs = seg.StartMs
			}
		}
	}
	timelineByWall := map[int64]time.Duration{}
	refClockByWall := map[int64]captionRefClock{}

	for _, k := range keysList {
		group := byGroup[k]
		keys := make([]string, len(group))
		var recorded []s3.RecordedSegment
		for i, s := range group {
			keys[i] = s.Key
			recorded = append(recorded, s.Segments...)
		}
		prefix := staging
		if k.isRendition {
			prefix = fmt.Sprintf("%s-r%d", staging, k.trackID)
		} else if k.trackID > 0 {
			prefix = fmt.Sprintf("%s-t%d", staging, k.trackID)
		}
		tracks, err := splitRecordingsWithTimeline(ctx, store, prefix, keys, recorded, streamStartWallMs, timelineByWall, refClockByWall)
		if err != nil {
			return nil, nil, fmt.Errorf("track group %d: %w", k.trackID, err)
		}
		if k.isRendition {
			renditionTracks = append(renditionTracks, tracks...)
		} else {
			sourceTracks = append(sourceTracks, tracks...)
		}
	}
	slices.SortFunc(sourceTracks, func(a, b TrackBlob) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(renditionTracks, func(a, b TrackBlob) int { return cmp.Compare(a.ID, b.ID) })
	return sourceTracks, renditionTracks, nil
}

// splitRecordings copies each track of the recorded objects, in order, into a
// blob of its own.
func splitRecordings(ctx context.Context, store blob.Store, staging string, keys []string, recorded []s3.RecordedSegment) ([]TrackBlob, error) {
	return splitRecordingsWithTimeline(ctx, store, staging, keys, recorded, 0, nil, nil)
}

func splitRecordingsWithTimeline(ctx context.Context, store blob.Store, staging string, keys []string, recorded []s3.RecordedSegment, streamStartWallMs int64, timelineByWall map[int64]time.Duration, refClockByWall map[int64]captionRefClock) ([]TrackBlob, error) {
	readers, closers, err := openFragmentReaders(ctx, store, keys)
	if err != nil {
		return nil, err
	}
	defer closeAll(closers)
	return splitTracksWithTimeline(ctx, store, staging, io.MultiReader(readers...), recorded, streamStartWallMs, timelineByWall, refClockByWall)
}

// splitTracks copies each track of a stream of canonical segments into a blob
// of its own. recorded says when each segment was streamed.
func splitTracks(ctx context.Context, store blob.Store, staging string, r io.Reader, recorded []s3.RecordedSegment) ([]TrackBlob, error) {
	return splitTracksWithTimeline(ctx, store, staging, r, recorded, 0, nil, nil)
}

func splitTracksWithTimeline(ctx context.Context, store blob.Store, staging string, r io.Reader, recorded []s3.RecordedSegment, streamStartWallMs int64, timelineByWall map[int64]time.Duration, refClockByWall map[int64]captionRefClock) ([]TrackBlob, error) {
	split := newTrackSplitter(ctx, store, staging)
	defer split.Close()
	split.meta.wallStart = recordedAt(recorded)
	split.meta.streamStartWallMs = streamStartWallMs
	split.meta.timelineByWall = timelineByWall
	split.meta.refClockByWall = refClockByWall
	if err := unwrapEach(ctx, r, split.Observe); err != nil {
		return nil, err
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
