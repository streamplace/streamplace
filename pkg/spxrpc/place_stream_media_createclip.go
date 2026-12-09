package spxrpc

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/labstack/echo/v4"
	"github.com/streamplace/oatproxy/pkg/oatproxy"

	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/model"
	placestream "stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/vod"
)

func (s *Server) handlePlaceStreamMediaCreateClip(ctx context.Context, body *placestream.MediaCreateClip_Input) (*placestream.MediaCreateClip_Output, error) {
	session, _ := oatproxy.GetOAuthSession(ctx)
	if session == nil {
		return nil, echo.NewHTTPError(http.StatusUnauthorized, "AuthenticationRequired")
	}
	callerDID := session.DID
	ctx = log.WithLogValues(ctx, "func", "createClip", "caller", callerDID)

	if banned, err := s.accountBanned(callerDID); err != nil {
		return nil, echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	} else if banned {
		return nil, echo.NewHTTPError(http.StatusForbidden, "account is not permitted to create clips")
	}
	if s.playbackStore == nil {
		return nil, echo.NewHTTPError(http.StatusServiceUnavailable, "playback store not configured")
	}

	hasVideo := body.Video != nil && strings.TrimSpace(*body.Video) != ""
	hasStreamer := body.Streamer != nil && strings.TrimSpace(*body.Streamer) != ""
	if hasVideo == hasStreamer {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "specify either video or streamer")
	}

	var res *vod.PublishClipResult
	var err error
	if hasVideo {
		res, err = s.createVODClip(ctx, callerDID, body)
	} else {
		res, err = s.createLiveClip(ctx, callerDID, body)
	}
	if err != nil {
		return nil, err
	}

	for _, tr := range res.Tracks {
		if tr.Record != nil {
			if tURI, uerr := syntax.ParseATURI(tr.URI); uerr == nil {
				if ierr := s.model.UpsertMediaTrack(ctx, *tr.Record, tURI); ierr != nil {
					log.Warn(ctx, "createClip: failed to index media.track locally", "uri", tr.URI, "error", ierr)
				}
			}
		}
	}
	if res.Record != nil {
		if vURI, uerr := syntax.ParseATURI(res.URI); uerr == nil {
			if ierr := s.model.UpsertClipVideo(ctx, *res.Record, vURI, res.SourceStreamerDID); ierr != nil {
				log.Warn(ctx, "createClip: failed to index video locally", "uri", res.URI, "error", ierr)
			}
		}
	}

	log.Log(ctx, "clip published", "uri", res.URI, "cid", res.CID)
	return &placestream.MediaCreateClip_Output{Uri: res.URI, Cid: res.CID}, nil
}

func (s *Server) createVODClip(ctx context.Context, callerDID string, body *placestream.MediaCreateClip_Input) (*vod.PublishClipResult, error) {
	if body.StartMs == nil || body.EndMs == nil {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "startMs and endMs are required for video clips")
	}
	startMS, endMS := *body.StartMs, *body.EndMs
	if startMS < 0 || endMS <= startMS || endMS-startMS > vod.MaxClipDuration.Milliseconds() {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "bounds must satisfy 0 <= startMs < endMs and span at most "+vod.MaxClipDuration.String())
	}

	aturi, err := s.normalizeURI(ctx, strings.TrimSpace(*body.Video))
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "video must be a valid AT-URI: "+err.Error())
	}
	if aturi.Collection() != videoCollection {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "video must reference a place.stream.video record")
	}
	uri, ownerDID := aturi.String(), aturi.Authority().String()
	if err := s.gateVideo(ctx, uri, ownerDID); err != nil {
		return nil, err
	}
	videoRec, err := s.loadVideoRecord(ctx, uri)
	if err != nil {
		return nil, err
	}
	resolved, err := s.resolveVideoBlob(ctx, uri)
	if err != nil {
		return nil, err
	}
	if err := s.gateVideoBlob(ctx, resolved.blobCID); err != nil {
		return nil, err
	}
	meta, err := s.cachedMetafile(ctx, resolved.blobCID)
	if err != nil {
		return nil, err
	}
	if s.cli != nil && s.model != nil {
		_ = s.model.UpsertOwnMediaOrigin(ctx, s.cli.ServerDID(), resolved.blobCID, meta.FlatHeaderSize+meta.BlobSize, "video/mp4")
	}

	// Flatten clip-of-clip onto the root sourceTracks video so playback stays 1-hop.
	rootURI := uri
	absStart := startMS
	absEnd := endMS
	if videoRec.Source.MediaDefs_SourceClip != nil {
		parent := videoRec.Source.MediaDefs_SourceClip
		rootURI = parent.Video
		absStart = parent.Start + startMS
		absEnd = min(parent.End, parent.Start+endMS)
		if absEnd <= absStart {
			return nil, echo.NewHTTPError(http.StatusBadRequest, "requested range falls outside the source clip")
		}
	} else if videoRec.DurationMs > 0 && absEnd > videoRec.DurationMs {
		if absStart >= videoRec.DurationMs {
			return nil, echo.NewHTTPError(http.StatusBadRequest, "startMs exceeds source video duration")
		}
		absEnd = videoRec.DurationMs
	}

	streamerDID, policy := s.effectiveVideoRangeClippingPolicy(ctx, ownerDID, videoRec, meta, &absStart, &absEnd, true)
	if err := s.checkClipAllowed(ctx, callerDID, streamerDID, policy); err != nil {
		return nil, err
	}

	title := strings.TrimSpace(deref(body.Title))
	if title == "" {
		title = strings.TrimSpace(videoRec.Title)
	}
	res, err := vod.PublishVODClip(ctx, s.statefulDB, s.playbackStore, callerDID, rootURI, resolved.blobCID, absStart, absEnd, title, deref(body.Description))
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	res.SourceStreamerDID = streamerDID
	return res, nil
}

func (s *Server) createLiveClip(ctx context.Context, callerDID string, body *placestream.MediaCreateClip_Input) (*vod.PublishClipResult, error) {
	if body.Start == nil || body.End == nil {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "start and end are required for livestream clips")
	}
	start, err := time.Parse(time.RFC3339, *body.Start)
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "start must be a datetime")
	}
	end, err := time.Parse(time.RFC3339, *body.End)
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "end must be a datetime")
	}
	if !end.After(start) || end.Sub(start) > vod.MaxClipDuration {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "end must be after start, by at most "+vod.MaxClipDuration.String())
	}

	streamerDID, err := s.resolveStreamer(ctx, strings.TrimSpace(*body.Streamer))
	if err != nil {
		return nil, err
	}
	if banned, err := s.accountBanned(streamerDID); err != nil {
		return nil, echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	} else if banned {
		return nil, echo.NewHTTPError(http.StatusForbidden, "StreamUnavailable")
	}

	clip, err := vod.FindClip(ctx, s.statefulDB, s.playbackStore, s.mm, streamerDID, start, end, false)
	switch {
	case errors.Is(err, vod.ErrClipNotFound):
		return nil, echo.NewHTTPError(http.StatusNotFound, "ClipNotFound")
	case errors.Is(err, vod.ErrClipUnavailable):
		return nil, echo.NewHTTPError(http.StatusServiceUnavailable, "ClipUnavailable")
	case err != nil:
		return nil, echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	policy, err := clip.ClippingPolicy(ctx)
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	if err := s.checkClipAllowed(ctx, callerDID, streamerDID, policy); err != nil {
		return nil, err
	}

	signingKey := s.activeSigningKey(streamerDID)
	title := strings.TrimSpace(deref(body.Title))
	var livestreamRef *comatproto.RepoStrongRef
	if ls, lerr := s.model.GetLatestLivestreamForRepo(streamerDID); lerr == nil && ls != nil {
		if ls.URI != "" && ls.CID != "" {
			livestreamRef = &comatproto.RepoStrongRef{Uri: ls.URI, Cid: ls.CID}
		}
		if title == "" {
			if view, verr := ls.ToLivestreamView(); verr == nil {
				if rec, ok := view.Record.Val.(*placestream.Livestream); ok {
					title = strings.TrimSpace(rec.Title)
				}
			}
		}
	}

	res, err := vod.PublishLiveClip(ctx, s.cli, s.statefulDB, s.playbackStore, callerDID, streamerDID, signingKey, livestreamRef, clip, title, deref(body.Description))
	if err != nil {
		if errors.Is(err, vod.ErrClipNotFound) {
			return nil, echo.NewHTTPError(http.StatusNotFound, "ClipNotFound")
		}
		return nil, echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	return res, nil
}

func (s *Server) activeSigningKey(repoDID string) string {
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
