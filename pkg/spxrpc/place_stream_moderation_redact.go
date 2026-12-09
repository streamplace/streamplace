package spxrpc

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/labstack/echo/v4"

	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/model"
	placestream "stream.place/streamplace/pkg/placestream"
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

	// Flush any open live-rec/ object so completed recording objects reflect up-to-the-second segments.
	if s.ATSync != nil && s.ATSync.LivestreamEnded != nil {
		s.ATSync.LivestreamEnded(ctx, streamerDID)
		deadline := time.Now().Add(2 * time.Second)
		for s.statefulDB != nil && time.Now().Before(deadline) {
			openSeg, oerr := s.statefulDB.LatestOpenS3Segment(ctx, streamerDID, time.Now().Add(-15*time.Minute))
			if oerr != nil || openSeg == nil {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
	}

	count, err := vod.RedactLiveSegments(ctx, s.statefulDB, s.playbackStore, s.mm, streamerDID, start, end, body.Mode)
	switch {
	case errors.Is(err, vod.ErrClipNotFound):
		return nil, echo.NewHTTPError(http.StatusNotFound, "NotFound")
	case err != nil:
		return nil, echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}

	// Clear cached virtual metafiles for #sourceLivestream clips so subsequent requests rebuild immediately.
	s.liveClipCache.Clear()
	log.Log(ctx, "redacted livestream media segments", "redactedSegments", count)
	return &placestream.ModerationRedactMedia_Output{
		RedactedSegments: int64(count),
	}, nil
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
	signingKey := s.activeSigningKey(streamerDID)

	res, err := vod.RedactVOD(ctx, s.cli, s.statefulDB, s.playbackStore, s.mm, vod.RedactVODInput{
		RepoDID:     streamerDID,
		VideoURI:    uri,
		VideoRecord: videoRec,
		OldBlobCID:  oldBlobCID,
		OldMeta:     oldMeta,
		OrigStartMS: origStartMS,
		OrigEndMS:   origEndMS,
		Mode:        body.Mode,
		SigningKey:  signingKey,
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

	log.Log(ctx, "redacted VOD media", "uri", uri, "oldBlobCid", oldBlobCID, "newBlobCid", res.NewBlobCID, "redactedSegments", res.RedactedSegments)
	vURI := res.VideoURI
	bCID := res.NewBlobCID
	return &placestream.ModerationRedactMedia_Output{
		RedactedSegments: int64(res.RedactedSegments),
		VideoUri:         &vURI,
		BlobCid:          &bCID,
	}, nil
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
