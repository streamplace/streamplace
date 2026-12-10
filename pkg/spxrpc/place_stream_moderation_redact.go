package spxrpc

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/labstack/echo/v4"

	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/model"
	placestream "stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/s3"
	"stream.place/streamplace/pkg/vod"
)

func (s *Server) handlePlaceStreamModerationRedactMedia(ctx context.Context, body *placestream.ModerationRedactMedia_Input) (*placestream.ModerationRedactMedia_Output, error) {
	if body.Streamer == "" {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "streamer is required")
	}
	switch body.Mode {
	case constants.RedactModeBoth, constants.RedactModeAudio, constants.RedactModeVideo:
	default:
		return nil, echo.NewHTTPError(http.StatusBadRequest, "mode must be 'both', 'audio', or 'video'")
	}

	streamerDID, err := s.resolveStreamer(ctx, strings.TrimSpace(body.Streamer))
	if err != nil {
		return nil, err
	}

	modCtx, err := s.GetDelegatedModerationContext(ctx, streamerDID, "redactMedia")
	if err != nil {
		return nil, err
	}
	ctx = log.WithLogValues(ctx, "func", "redactMedia", "streamer", streamerDID, "moderator", modCtx.ModeratorDID, "mode", body.Mode)

	if s.playbackStore == nil {
		return nil, echo.NewHTTPError(http.StatusServiceUnavailable, "playback store not configured")
	}

	// Branch 1: Redact a root VOD (videoUri + startMs + endMs).
	if body.VideoUri != nil && strings.TrimSpace(*body.VideoUri) != "" {
		return s.redactVODMedia(ctx, streamerDID, strings.TrimSpace(*body.VideoUri), body)
	}

	// Branch 2: Redact a livestream / DVR recording range (start + end wall-clock timestamps).
	if body.Start == nil || body.End == nil {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "start and end are required when videoUri is omitted")
	}
	start, err := time.Parse(time.RFC3339, *body.Start)
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "start must be a datetime")
	}
	end, err := time.Parse(time.RFC3339, *body.End)
	if err != nil || !end.After(start) {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "end must be a datetime after start")
	}

	// Drain queued recorder work before taking the per-streamer redaction lock.
	if err := s.flushActiveLiveRecording(ctx, streamerDID, end); err != nil {
		return nil, err
	}

	if s.statefulDB != nil {
		unlock, lerr := s.statefulDB.GetNamedLock("media-redact:" + streamerDID)
		if lerr != nil {
			return nil, echo.NewHTTPError(http.StatusServiceUnavailable, "failed to acquire redaction lock")
		}
		defer unlock()
	}

	if err := s.flushAndVerifyNoOverlappingOpenRecording(ctx, streamerDID, end); err != nil {
		return nil, err
	}

	liveCount, affectedLivestreams, liveErr := vod.RedactLiveSegmentsUnlocked(ctx, s.statefulDB, s.playbackStore, s.mm, streamerDID, start, end, body.Mode)
	if liveErr != nil && !errors.Is(liveErr, vod.ErrClipNotFound) {
		return nil, echo.NewHTTPError(http.StatusInternalServerError, liveErr.Error())
	}

	// Propagate redaction to any already-finalized livestream VODs covering [start, end].
	vodCount, vodErr := s.redactConnectedLivestreamVODsLocked(ctx, streamerDID, start, end, body.Mode, affectedLivestreams)
	if vodErr != nil {
		return nil, vodErr
	}
	if liveCount == 0 && vodCount == 0 {
		return nil, echo.NewHTTPError(http.StatusNotFound, "NotFound")
	}

	s.liveClipCache.clear()
	count := max(liveCount, vodCount)
	log.Log(ctx, "redacted livestream media segments", "redactedSegments", count, "liveSegments", liveCount, "vodSegments", vodCount)
	return &placestream.ModerationRedactMedia_Output{
		RedactedSegments: int64(count),
	}, nil
}

func (s *Server) flushActiveLiveRecording(ctx context.Context, streamerDID string, end time.Time) error {
	if s.ATSync != nil && s.ATSync.FlushLiveRecording != nil {
		if err := s.ATSync.FlushLiveRecording(ctx, streamerDID); err != nil {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "failed to flush active recording: "+err.Error())
		}
		return nil
	}
	if s.ATSync != nil && s.ATSync.LivestreamEnded != nil {
		s.ATSync.LivestreamEnded(ctx, streamerDID)
		deadline := time.Now().Add(2 * time.Second)
		for s.statefulDB != nil && time.Now().Before(deadline) {
			openSeg, oerr := s.statefulDB.LatestOpenS3Segment(ctx, streamerDID, time.Now().Add(-s3.MaxOpenObjectAge))
			if oerr != nil || openSeg == nil || openSeg.StartedAt.After(end) {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	return nil
}

func (s *Server) flushAndVerifyNoOverlappingOpenRecording(ctx context.Context, streamerDID string, end time.Time) error {
	if s.statefulDB == nil {
		return nil
	}
	openSeg, err := s.statefulDB.LatestOpenS3Segment(ctx, streamerDID, time.Now().Add(-s3.MaxOpenObjectAge))
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	if openSeg != nil && !openSeg.StartedAt.After(end) {
		if ferr := s.flushActiveLiveRecording(ctx, streamerDID, end); ferr != nil {
			return ferr
		}
		openSeg, err = s.statefulDB.LatestOpenS3Segment(ctx, streamerDID, time.Now().Add(-s3.MaxOpenObjectAge))
		if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
		}
		if openSeg != nil && !openSeg.StartedAt.After(end) {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "ClipUnavailable")
		}
	}
	return nil
}

func (s *Server) redactVODMedia(ctx context.Context, streamerDID, rawVideoURI string, body *placestream.ModerationRedactMedia_Input) (*placestream.ModerationRedactMedia_Output, error) {
	if body.StartMs == nil || body.EndMs == nil {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "startMs and endMs are required when videoUri is provided")
	}
	startMS, endMS := *body.StartMs, *body.EndMs
	if startMS < 0 || endMS <= startMS {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "bounds must satisfy 0 <= startMs < endMs")
	}

	aturi, err := s.normalizeURI(ctx, rawVideoURI)
	if err != nil || aturi.Collection() != videoCollection {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "videoUri must be a valid place.stream.video AT-URI")
	}
	if aturi.Authority().String() != streamerDID {
		return nil, echo.NewHTTPError(http.StatusForbidden, "videoUri does not belong to streamer")
	}
	uri := aturi.String()

	if s.statefulDB != nil {
		unlock, lerr := s.statefulDB.GetNamedLock("media-redact:" + streamerDID)
		if lerr != nil {
			return nil, echo.NewHTTPError(http.StatusServiceUnavailable, "failed to acquire redaction lock")
		}
		defer unlock()
	}

	videoRec, err := s.loadVideoRecord(ctx, uri)
	if err != nil {
		return nil, err
	}
	if videoRec.Source.MediaDefs_SourceTracks == nil {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "redaction targets source VODs; clips update automatically when their source is redacted")
	}
	oldBlobCID, err := s.firstTrackBlob(ctx, videoRec.Source.MediaDefs_SourceTracks)
	if err != nil {
		return nil, err
	}
	oldMeta, err := s.cachedMetafile(ctx, oldBlobCID)
	if err != nil {
		return nil, err
	}

	origStartMS, origEndMS := mapPresentationToOriginalMS(oldMeta, startMS, endMS)
	res, err := s.executeRedactVODLocked(ctx, streamerDID, aturi, videoRec, oldBlobCID, oldMeta, origStartMS, origEndMS, body.Mode)
	if err != nil {
		return nil, err
	}

	// Propagate redaction to live-rec/ recordings when this VOD is a replay of a livestream.
	if lsURIs := livestreamConnections(videoRec, streamerDID); len(lsURIs) > 0 {
		if liveFrom, liveTo, ok := s.resolveVODRedactionWallSpan(ctx, lsURIs, res, origStartMS, origEndMS); ok {
			if _, _, lerr := vod.RedactLiveSegmentsUnlocked(ctx, s.statefulDB, s.playbackStore, s.mm, streamerDID, liveFrom, liveTo, body.Mode); lerr != nil && !errors.Is(lerr, vod.ErrClipNotFound) {
				return nil, echo.NewHTTPError(http.StatusInternalServerError, lerr.Error())
			}
			s.liveClipCache.clear()
		}
	}

	log.Log(ctx, "redacted VOD media", "uri", uri, "oldBlobCid", oldBlobCID, "newBlobCid", res.NewBlobCID, "redactedSegments", res.RedactedSegments)
	vURI := res.VideoURI
	bCID := res.NewBlobCID
	return &placestream.ModerationRedactMedia_Output{
		RedactedSegments: int64(res.RedactedSegments),
		VideoUri:         &vURI,
		BlobCid:          &bCID,
	}, nil
}

func (s *Server) executeRedactVODLocked(ctx context.Context, streamerDID string, aturi *syntax.ATURI, videoRec *placestream.Video, oldBlobCID string, oldMeta *vod.Metafile, origStartMS, origEndMS int64, mode string) (*vod.RedactVODResult, error) {
	res, err := vod.RedactVOD(ctx, s.cli, s.statefulDB, s.playbackStore, s.mm, vod.RedactVODInput{
		RepoDID:     streamerDID,
		VideoURI:    aturi.String(),
		VideoRecord: videoRec,
		OldBlobCID:  oldBlobCID,
		OldMeta:     oldMeta,
		OrigStartMS: origStartMS,
		OrigEndMS:   origEndMS,
		Mode:        mode,
		SigningKey:  s.activeSigningKey(streamerDID),
	})
	switch {
	case errors.Is(err, vod.ErrClipNotFound):
		return nil, echo.NewHTTPError(http.StatusNotFound, "NotFound")
	case errors.Is(err, vod.ErrRedactAllSegments):
		return nil, echo.NewHTTPError(http.StatusBadRequest, err.Error())
	case err != nil:
		return nil, echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}

	s.evictVideoParts(oldBlobCID)
	if s.cli != nil && s.model != nil {
		_ = s.model.UpsertOwnMediaOrigin(ctx, s.cli.ServerDID(), res.NewBlobCID, res.BlobSize, "video/mp4")
	}
	if s.model != nil {
		for _, tr := range res.Tracks {
			if tr.Record != nil {
				if tURI, uerr := syntax.ParseATURI(tr.URI); uerr == nil {
					_ = s.model.UpsertMediaTrack(ctx, *tr.Record, tURI)
				}
			}
		}
		if res.VideoRecord != nil {
			_ = s.model.UpsertVideo(ctx, *res.VideoRecord, *aturi)
		}
	}
	return res, nil
}

func (s *Server) resolveVODRedactionWallSpan(ctx context.Context, lsURIs []string, res *vod.RedactVODResult, origStartMS, origEndMS int64) (time.Time, time.Time, bool) {
	if res != nil && res.WallStartMs != nil && res.WallEndMs != nil && *res.WallEndMs > *res.WallStartMs {
		return time.UnixMilli(*res.WallStartMs).UTC(), time.UnixMilli(*res.WallEndMs).UTC(), true
	}
	anchorMs := s.livestreamRecordingAnchorMs(ctx, lsURIs)
	if anchorMs <= 0 || origEndMS <= origStartMS {
		return time.Time{}, time.Time{}, false
	}
	return time.UnixMilli(anchorMs + origStartMS).UTC(), time.UnixMilli(anchorMs + origEndMS).UTC(), true
}

func (s *Server) livestreamRecordingAnchorMs(ctx context.Context, lsURIs []string) int64 {
	var anchorMs int64
	if s.statefulDB != nil && len(lsURIs) > 0 {
		if objs, err := s.statefulDB.ListAllS3SegmentsForLivestreams(ctx, lsURIs); err == nil {
			for _, obj := range objs {
				if obj.DVROnly {
					continue
				}
				for _, seg := range obj.Segments {
					if seg.StartMs > 0 && (anchorMs == 0 || seg.StartMs < anchorMs) {
						anchorMs = seg.StartMs
					}
				}
			}
		}
	}
	if anchorMs == 0 && s.model != nil {
		for _, u := range lsURIs {
			if ls, err := s.model.GetLivestream(u); err == nil && ls != nil && !ls.CreatedAt.IsZero() {
				ms := ls.CreatedAt.UnixMilli()
				if anchorMs == 0 || ms < anchorMs {
					anchorMs = ms
				}
			}
		}
	}
	return anchorMs
}

func (s *Server) redactConnectedLivestreamVODsLocked(ctx context.Context, streamerDID string, start, end time.Time, mode string, affectedLivestreams []string) (int, error) {
	if s.model == nil {
		return 0, nil
	}
	candidateLS := map[string]bool{}
	for _, u := range affectedLivestreams {
		if u != "" {
			candidateLS[u] = true
		}
	}
	if matches, err := s.model.GetLivestreamsForRepoInRange(streamerDID, start, end); err == nil {
		for i := range matches {
			if matches[i].URI != "" {
				candidateLS[matches[i].URI] = true
			}
		}
	}
	videos, err := s.model.GetVideosForRepos(ctx, []string{streamerDID})
	if err != nil {
		return 0, echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	startMs, endMs := start.UnixMilli(), end.UnixMilli()
	totalRedacted := 0
	handledBlobs := map[string]bool{}
	// Old blob CID -> its redacted replacement, so every upload sharing that blob is repointed.
	replaced := map[string]*vod.RedactVODResult{}

	for _, row := range videos {
		rec, rerr := row.ToRecord()
		if rerr != nil || rec.Source.MediaDefs_SourceTracks == nil || (rec.IsClip != nil && *rec.IsClip) {
			continue
		}
		conns := livestreamConnections(&rec, streamerDID)
		if len(conns) == 0 {
			continue
		}
		aturi, perr := syntax.ParseATURI(row.URI)
		if perr != nil {
			continue
		}
		oldBlobCID, berr := s.firstTrackBlob(ctx, rec.Source.MediaDefs_SourceTracks)
		if berr != nil {
			continue
		}
		handledBlobs[oldBlobCID] = true
		oldMeta, merr := s.cachedMetafile(ctx, oldBlobCID)
		if merr != nil {
			continue
		}

		origStartMS, origEndMS, matched := wallRangeToVODOrigMS(oldMeta, startMs, endMs)
		if !matched {
			overlapsLS := false
			for _, u := range conns {
				if candidateLS[u] {
					overlapsLS = true
					break
				}
			}
			if !overlapsLS {
				continue
			}
			anchorMs := s.livestreamRecordingAnchorMs(ctx, conns)
			if anchorMs <= 0 || endMs <= anchorMs {
				continue
			}
			origStartMS = max(int64(0), startMs-anchorMs)
			origEndMS = endMs - anchorMs
			if origEndMS <= origStartMS {
				continue
			}
		}

		res, xerr := s.executeRedactVODLocked(ctx, streamerDID, &aturi, &rec, oldBlobCID, oldMeta, origStartMS, origEndMS, mode)
		if xerr != nil {
			var he *echo.HTTPError
			if errors.As(xerr, &he) && he.Code == http.StatusNotFound {
				continue
			}
			return totalRedacted, xerr
		}
		handledBlobs[res.NewBlobCID] = true
		replaced[oldBlobCID] = res
		totalRedacted += res.RedactedSegments
	}

	// Also redact any finalized livestream VOD drafts (unpublished Upload rows) holding overlapping segments.
	if s.statefulDB != nil {
		if uploads, uerr := s.statefulDB.ListUploadsForRepo(ctx, streamerDID); uerr == nil {
			for _, u := range uploads {
				if u.ProcessingStatus != "done" || u.ContentCID == "" {
					continue
				}
				if prev := replaced[u.ContentCID]; prev != nil {
					if err := vod.RepointUpload(ctx, s.statefulDB, u.ID, u.SigningKey, prev); err != nil {
						return totalRedacted, echo.NewHTTPError(http.StatusInternalServerError, err.Error())
					}
					continue
				}
				if handledBlobs[u.ContentCID] {
					continue
				}
				oldMeta, merr := s.cachedMetafile(ctx, u.ContentCID)
				if merr != nil {
					continue
				}
				origStartMS, origEndMS, matched := wallRangeToVODOrigMS(oldMeta, startMs, endMs)
				if !matched {
					continue
				}
				signingKey := u.SigningKey
				if signingKey == "" {
					signingKey = oldMeta.SourceSigningKey
				}
				res, xerr := vod.RedactVOD(ctx, s.cli, s.statefulDB, s.playbackStore, s.mm, vod.RedactVODInput{
					RepoDID:     streamerDID,
					UploadID:    u.ID,
					OldBlobCID:  u.ContentCID,
					OldMeta:     oldMeta,
					OrigStartMS: origStartMS,
					OrigEndMS:   origEndMS,
					Mode:        mode,
					SigningKey:  signingKey,
				})
				if errors.Is(xerr, vod.ErrClipNotFound) {
					continue
				}
				if errors.Is(xerr, vod.ErrRedactAllSegments) {
					return totalRedacted, echo.NewHTTPError(http.StatusBadRequest, xerr.Error())
				}
				if xerr != nil {
					return totalRedacted, echo.NewHTTPError(http.StatusInternalServerError, xerr.Error())
				}
				s.evictVideoParts(u.ContentCID)
				if s.cli != nil && s.model != nil {
					_ = s.model.UpsertOwnMediaOrigin(ctx, s.cli.ServerDID(), res.NewBlobCID, res.BlobSize, "video/mp4")
				}
				handledBlobs[u.ContentCID] = true
				handledBlobs[res.NewBlobCID] = true
				replaced[u.ContentCID] = res
				totalRedacted += res.RedactedSegments
			}
		}
	}
	return totalRedacted, nil
}

func wallRangeToVODOrigMS(meta *vod.Metafile, wallStartMs, wallEndMs int64) (int64, int64, bool) {
	ref := referenceMetafileTrack(meta)
	if ref == nil || ref.Timescale == 0 {
		return 0, 0, false
	}
	ts := float64(ref.Timescale)
	var cursor uint64
	hasWall := false
	var minOrigTicks, maxOrigTicks uint64
	matched := false
	for _, seg := range ref.Segments {
		segOrigStart := cursor
		if seg.StartTicks != nil {
			segOrigStart = *seg.StartTicks
		}
		segOrigEnd := segOrigStart + seg.DurationTicks
		cursor = segOrigEnd
		if seg.WallStartMs == nil {
			continue
		}
		hasWall = true
		ws := *seg.WallStartMs
		we := ws + max(int64(1), int64(float64(seg.DurationTicks)*1e3/ts))
		if we > wallStartMs && ws < wallEndMs {
			if !matched || segOrigStart < minOrigTicks {
				minOrigTicks = segOrigStart
			}
			if !matched || segOrigEnd > maxOrigTicks {
				maxOrigTicks = segOrigEnd
			}
			matched = true
		}
	}
	if !hasWall || !matched {
		return 0, 0, false
	}
	origStartMS := int64(math.Ceil(float64(minOrigTicks) * 1e3 / ts))
	origEndMS := max(origStartMS+1, int64(math.Floor(float64(maxOrigTicks)*1e3/ts)))
	return origStartMS, origEndMS, true
}

func (s *Server) activeSigningKey(repoDID string) string {
	if s.model == nil {
		return ""
	}
	keys, err := s.model.GetSigningKeysForRepo(repoDID)
	if err != nil {
		return ""
	}
	var bestActive *model.SigningKey
	var bestAny *model.SigningKey
	for i := range keys {
		k := &keys[i]
		if bestAny == nil || k.CreatedAt.After(bestAny.CreatedAt) {
			bestAny = k
		}
		if k.RevokedAt != nil {
			continue
		}
		if bestActive == nil || k.CreatedAt.After(bestActive.CreatedAt) {
			bestActive = k
		}
	}
	if bestActive != nil {
		return bestActive.DID
	}
	if bestAny != nil {
		return bestAny.DID
	}
	return ""
}
