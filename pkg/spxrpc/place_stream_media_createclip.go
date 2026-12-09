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
	"github.com/streamplace/oatproxy/pkg/oatproxy"

	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/log"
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

	// Re-clipping a #sourceLivestream clip flattens 1-hop onto the original livestream wall-clock timeline.
	if videoRec.Source.MediaDefs_SourceLivestream != nil {
		parent := videoRec.Source.MediaDefs_SourceLivestream
		pStart, serr := time.Parse(time.RFC3339, parent.Start)
		pEnd, eerr := time.Parse(time.RFC3339, parent.End)
		if serr != nil || eerr != nil || !pEnd.After(pStart) {
			return nil, echo.NewHTTPError(http.StatusUnprocessableEntity, "invalid parent sourceLivestream timestamps")
		}
		subStart := pStart.Add(time.Duration(startMS) * time.Millisecond)
		subEnd := pStart.Add(time.Duration(endMS) * time.Millisecond)
		if subEnd.After(pEnd) {
			subEnd = pEnd
		}
		if !subEnd.After(subStart) {
			return nil, echo.NewHTTPError(http.StatusBadRequest, "requested range falls outside the source clip")
		}
		title := strings.TrimSpace(deref(body.Title))
		if title == "" {
			title = strings.TrimSpace(videoRec.Title)
		}
		return s.publishLiveClipRange(ctx, callerDID, parent.Streamer, subStart, subEnd, title, deref(body.Description))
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
		absStart, absEnd = mapClipPresentationToOriginalMS(meta, parent.Start, parent.End, startMS, endMS)
		if absEnd <= absStart {
			return nil, echo.NewHTTPError(http.StatusBadRequest, "requested range falls outside the source clip")
		}
	} else {
		if videoRec.DurationMs > 0 && absEnd > videoRec.DurationMs {
			if absStart >= videoRec.DurationMs {
				return nil, echo.NewHTTPError(http.StatusBadRequest, "startMs exceeds source video duration")
			}
			absEnd = videoRec.DurationMs
		}
		absStart, absEnd = mapPresentationToOriginalMS(meta, absStart, absEnd)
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
	return s.publishLiveClipRange(ctx, callerDID, strings.TrimSpace(*body.Streamer), start, end, strings.TrimSpace(deref(body.Title)), deref(body.Description))
}

func (s *Server) publishLiveClipRange(ctx context.Context, callerDID, streamerArg string, start, end time.Time, title, description string) (*vod.PublishClipResult, error) {
	streamerDID, err := s.resolveStreamer(ctx, streamerArg)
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

	var primaryURI string
	var livestreamURIs []string
	var livestreamRefs []comatproto.RepoStrongRef
	seenURI := map[string]bool{}
	if s.model != nil {
		matches, lerr := s.model.GetLivestreamsForRepoInRange(streamerDID, start, end)
		if lerr == nil {
			for i := range matches {
				ls := &matches[i]
				if ls.URI == "" || seenURI[ls.URI] {
					continue
				}
				seenURI[ls.URI] = true
				livestreamURIs = append(livestreamURIs, ls.URI)
				primaryURI = ls.URI
				if ls.CID != "" {
					livestreamRefs = append(livestreamRefs, comatproto.RepoStrongRef{Uri: ls.URI, Cid: ls.CID})
				}
				if title == "" {
					if view, verr := ls.ToLivestreamView(); verr == nil {
						if rec, ok := view.Record.Val.(*placestream.Livestream); ok {
							title = strings.TrimSpace(rec.Title)
						}
					}
				}
			}
		}
		if len(livestreamURIs) == 0 {
			if ls, lerr := s.model.GetLatestLivestreamForRepo(streamerDID); lerr == nil && ls != nil && ls.URI != "" {
				primaryURI = ls.URI
				livestreamURIs = []string{ls.URI}
				if ls.CID != "" {
					livestreamRefs = []comatproto.RepoStrongRef{{Uri: ls.URI, Cid: ls.CID}}
				}
				if title == "" {
					if view, verr := ls.ToLivestreamView(); verr == nil {
						if rec, ok := view.Record.Val.(*placestream.Livestream); ok {
							title = strings.TrimSpace(rec.Title)
						}
					}
				}
			}
		}
	}

	res, err := vod.PublishLiveClip(ctx, s.statefulDB, vod.LiveClipPublishInput{
		CallerDID:         callerDID,
		StreamerDID:       streamerDID,
		Start:             start,
		End:               end,
		PrimaryLivestream: primaryURI,
		Livestreams:       livestreamURIs,
		LivestreamRefs:    livestreamRefs,
		Clip:              clip,
		Title:             title,
		Description:       description,
	})
	if err != nil {
		if errors.Is(err, vod.ErrClipNotFound) {
			return nil, echo.NewHTTPError(http.StatusNotFound, "ClipNotFound")
		}
		return nil, echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	return res, nil
}

// mapPresentationToOriginalMS translates a player presentation range [presStartMS, presEndMS]
// on a jump-cut VOD into original pre-redaction timeline milliseconds using MetafileSegment.StartTicks.
// For unredacted VODs (StartTicks == nil), returns [presStartMS, presEndMS] unchanged.
func mapPresentationToOriginalMS(meta *vod.Metafile, presStartMS, presEndMS int64) (int64, int64) {
	ref := referenceMetafileTrack(meta)
	if ref == nil || ref.Timescale == 0 {
		return presStartMS, presEndMS
	}
	hasStartTicks := false
	for _, seg := range ref.Segments {
		if seg.StartTicks != nil {
			hasStartTicks = true
			break
		}
	}
	if !hasStartTicks {
		return presStartMS, presEndMS
	}
	return mapSegmentsPresentationToOriginalMS(ref.Segments, ref.Timescale, presStartMS, presEndMS)
}

func mapClipPresentationToOriginalMS(meta *vod.Metafile, clipStartMS, clipEndMS, subStartMS, subEndMS int64) (int64, int64) {
	ref := referenceMetafileTrack(meta)
	if ref == nil || ref.Timescale == 0 {
		return clipStartMS + subStartMS, min(clipEndMS, clipStartMS+subEndMS)
	}
	hasStartTicks := false
	for _, seg := range ref.Segments {
		if seg.StartTicks != nil {
			hasStartTicks = true
			break
		}
	}
	if !hasStartTicks {
		return clipStartMS + subStartMS, min(clipEndMS, clipStartMS+subEndMS)
	}
	s, e := clipStartMS, clipEndMS
	served, _ := filterSegments(ref.Segments, ref.Timescale, &s, &e)
	if len(served) == 0 {
		return 0, 0
	}
	return mapSegmentsPresentationToOriginalMS(served, ref.Timescale, subStartMS, subEndMS)
}

func mapSegmentsPresentationToOriginalMS(segments []vod.MetafileSegment, timescale uint32, presStartMS, presEndMS int64) (int64, int64) {
	ts := float64(timescale)
	presStartTicks := int64(float64(presStartMS) / 1e3 * ts)
	presEndTicks := int64(float64(presEndMS) / 1e3 * ts)

	var presCursor int64
	var origCursor int64
	origStartTicks := int64(-1)
	origEndTicks := int64(-1)

	for _, seg := range segments {
		origSegStart := origCursor
		if seg.StartTicks != nil {
			origSegStart = int64(*seg.StartTicks)
		}
		dur := int64(seg.DurationTicks)
		presSegEnd := presCursor + dur

		if origStartTicks < 0 && presStartTicks < presSegEnd {
			delta := max(int64(0), presStartTicks-presCursor)
			origStartTicks = origSegStart + delta
		}
		if origEndTicks < 0 && presEndTicks <= presSegEnd {
			delta := max(int64(0), presEndTicks-presCursor)
			origEndTicks = origSegStart + delta
			break
		}
		presCursor = presSegEnd
		origCursor = origSegStart + dur
	}
	if len(segments) > 0 {
		last := segments[len(segments)-1]
		lastOrigStart := origCursor - int64(last.DurationTicks)
		if last.StartTicks != nil {
			lastOrigStart = int64(*last.StartTicks)
		}
		lastOrigEnd := lastOrigStart + int64(last.DurationTicks)
		if origStartTicks < 0 {
			origStartTicks = lastOrigStart
		}
		if origEndTicks < 0 {
			origEndTicks = lastOrigEnd
		}
	}
	if origStartTicks < 0 || origEndTicks <= origStartTicks {
		return presStartMS, presEndMS
	}
	return int64(float64(origStartTicks) * 1e3 / ts), int64(float64(origEndTicks) * 1e3 / ts)
}

func referenceMetafileTrack(meta *vod.Metafile) *vod.MetafileTrack {
	if meta == nil {
		return nil
	}
	for tid := range meta.Tracks {
		tr := meta.Tracks[tid]
		if tr.Type == "video" && len(tr.Segments) > 0 {
			return &tr
		}
	}
	for tid := range meta.Tracks {
		tr := meta.Tracks[tid]
		if len(tr.Segments) > 0 {
			return &tr
		}
	}
	return nil
}

type servedSegment struct {
	origStartTicks int64
	durationTicks  int64
}

// collectServedSegments returns the original start tick and duration of each segment
// that filterSegments includes for [startMS, endMS).
func collectServedSegments(ref *vod.MetafileTrack, startMS, endMS *int64) []servedSegment {
	if ref == nil || ref.Timescale == 0 || len(ref.Segments) == 0 {
		return nil
	}
	tsf := float64(ref.Timescale)
	startTicks := int64(0)
	endTicks := int64(1 << 62)
	if startMS != nil {
		startTicks = int64(float64(*startMS) / 1e3 * tsf)
	}
	if endMS != nil {
		endTicks = int64(float64(*endMS) / 1e3 * tsf)
	}
	out := make([]servedSegment, 0, len(ref.Segments))
	cursor := int64(0)
	for _, seg := range ref.Segments {
		segStart := cursor
		segEnd := segStart + int64(seg.DurationTicks)
		if (startMS == nil && endMS == nil) || (segEnd > startTicks && segStart < endTicks) {
			out = append(out, servedSegment{
				origStartTicks: segStart,
				durationTicks:  int64(seg.DurationTicks),
			})
		}
		cursor += int64(seg.DurationTicks)
	}
	return out
}

// mapClipPresentationToOriginalMS translates preview-relative [subStartMS, subEndMS]
// on a #sourceClip back to parent VOD milliseconds using the clip's served segments.
func mapClipPresentationToOriginalMS(meta *vod.Metafile, clipStartMS, clipEndMS, subStartMS, subEndMS int64) (int64, int64) {
	ref := referenceMetafileTrack(meta)
	if ref == nil || ref.Timescale == 0 {
		return clipStartMS + subStartMS, min(clipEndMS, clipStartMS+subEndMS)
	}
	s, e := clipStartMS, clipEndMS
	served := collectServedSegments(ref, &s, &e)
	if len(served) == 0 {
		return 0, 0
	}
	return mapServedPresentationToOriginalMS(served, ref.Timescale, subStartMS, subEndMS)
}

func mapServedPresentationToOriginalMS(served []servedSegment, timescale uint32, presStartMS, presEndMS int64) (int64, int64) {
	if len(served) == 0 || timescale == 0 || presEndMS <= presStartMS {
		return 0, 0
	}
	ts := float64(timescale)
	presStartTicks := int64(float64(presStartMS) / 1e3 * ts)
	presEndTicks := int64(float64(presEndMS) / 1e3 * ts)

	var presCursor int64
	origStartTicks := int64(-1)
	origEndTicks := int64(-1)
	for _, seg := range served {
		presSegEnd := presCursor + seg.durationTicks
		if origStartTicks < 0 && presStartTicks < presSegEnd {
			delta := max(int64(0), presStartTicks-presCursor)
			origStartTicks = seg.origStartTicks + delta
		}
		if origEndTicks < 0 && presEndTicks <= presSegEnd {
			delta := max(int64(0), presEndTicks-presCursor)
			origEndTicks = seg.origStartTicks + delta
			break
		}
		presCursor = presSegEnd
	}
	if origStartTicks < 0 {
		return 0, 0
	}
	if origEndTicks < 0 {
		last := served[len(served)-1]
		origEndTicks = last.origStartTicks + last.durationTicks
	}
	if origEndTicks <= origStartTicks {
		return 0, 0
	}
	return int64(math.Round(float64(origStartTicks) * 1e3 / ts)), int64(math.Round(float64(origEndTicks) * 1e3 / ts))
}
