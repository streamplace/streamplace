package spxrpc

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/labstack/echo/v4"
	"stream.place/streamplace/pkg/psession"
	"stream.place/streamplace/pkg/vod"
)

type videoPlayback struct {
	uri, did                         string
	session                          playbackSession
	resolved                         *resolvedVideo
	meta                             *vod.Metafile
	queryStart, queryEnd, start, end *int64
}

func (s *Server) gateVideo(ctx context.Context, uri, did string) error {
	if labeled, err := s.recordLabeled(uri); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	} else if labeled {
		return echo.NewHTTPError(http.StatusForbidden, "VideoUnavailable")
	}
	if banned, err := s.accountBanned(did); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	} else if banned {
		return echo.NewHTTPError(http.StatusForbidden, "VideoUnavailable")
	}
	if err := s.gateClip(ctx, uri); err != nil {
		return err
	}
	return nil
}

// playbackURI is the request's ?uri=, which must name a record in one of
// collections.
func (s *Server) playbackURI(c echo.Context, collections ...string) (syntax.ATURI, error) {
	rawURI := c.QueryParam("uri")
	if rawURI == "" {
		return "", echo.NewHTTPError(http.StatusBadRequest, "uri is required")
	}
	aturi, err := s.normalizeURI(c.Request().Context(), rawURI)
	if err != nil {
		return "", echo.NewHTTPError(http.StatusBadRequest, "uri must be a valid AT-URI: "+err.Error())
	}
	if col := aturi.Collection().String(); !slices.Contains(collections, col) {
		return "", echo.NewHTTPError(http.StatusBadRequest, fmt.Sprintf("UnsupportedCollection: %s", col))
	}
	return *aturi, nil
}

func (s *Server) resolvePlaybackRequest(c echo.Context, redirect bool) (*videoPlayback, error) {
	aturi, err := s.playbackURI(c, videoCollection)
	if err != nil {
		return nil, err
	}
	return s.resolvePlayback(c, aturi, redirect)
}

// resolvePlayback gates and resolves the place.stream.video, ing.dasl.muxl.track,
// or place.stream.media.track record at aturi for the request's playback session
// and ?start=/?end= bounds.
func (s *Server) resolvePlayback(c echo.Context, aturi syntax.ATURI, redirect bool) (*videoPlayback, error) {
	ctx := c.Request().Context()
	if s.playbackStore == nil {
		return nil, echo.NewHTTPError(http.StatusServiceUnavailable, "playback store not configured")
	}
	start, err := optionalInt64Param(c, "start")
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	end, err := optionalInt64Param(c, "end")
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if start != nil && end != nil && *start >= *end {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "start must be less than end")
	}
	sid := c.QueryParam("sid")
	if sid != "" && !psession.WellFormed(sid) {
		return nil, errBadSession
	}
	uri, did := aturi.String(), aturi.Authority().String()
	if err := s.gateVideo(ctx, uri, did); err != nil {
		return nil, err
	}
	session, err := s.resolveSession(ctx, sid, did, s.sessionClient(c), redirect)
	if err != nil {
		return nil, err
	}
	resolved, meta, err := s.resolvePlayable(ctx, uri, did)
	if err != nil {
		return nil, err
	}
	effectiveStart, effectiveEnd := composePlaybackBounds(meta, resolved.clipStartMS, resolved.clipEndMS, start, end)
	if resolved.clipEndMS != nil && !hasSegments(meta, effectiveStart, effectiveEnd) {
		return nil, echo.NewHTTPError(http.StatusNotFound, "ClipRedacted")
	}
	return &videoPlayback{uri: uri, did: did, session: session, resolved: resolved, meta: meta, queryStart: start, queryEnd: end, start: effectiveStart, end: effectiveEnd}, nil
}

// resolvePlayable finds the media of did's video at uri, refuses media that
// can't be shown there, and merges any locally available trusted derived tracks.
func (s *Server) resolvePlayable(ctx context.Context, uri, did string) (*resolvedVideo, *vod.Metafile, error) {
	resolved, err := s.resolveVideoBlobs(ctx, uri)
	if err != nil {
		return nil, nil, err
	}
	if err := s.gateVideoBlobFor(ctx, did, resolved.blobs...); err != nil {
		return nil, nil, err
	}
	meta, err := s.cachedMetafile(ctx, resolved.blobs)
	if err != nil {
		return nil, nil, err
	}
	if err := s.gateClipPolicy(ctx, uri, did, resolved, meta); err != nil {
		return nil, nil, err
	}
	if derived := s.discoverDerivedBlobs(ctx, did, resolved, meta); len(derived) > 0 {
		allBlobs := make([]string, 0, len(resolved.blobs)+len(derived))
		allBlobs = append(allBlobs, resolved.blobs...)
		allBlobs = append(allBlobs, derived...)
		if merged, err := s.cachedMetafile(ctx, allBlobs); err == nil {
			resolved.blobs = allBlobs
			meta = merged
		}
	}
	return resolved, meta, nil
}

// hasSegments reports whether there is anything to play in [startMS, endMS). The
// picture decides, if there is one: sound is cut at other places, so a sliver of
// it can be left at either end.
func hasSegments(meta *vod.Metafile, startMS, endMS *int64) bool {
	ref := referenceMetafileTrack(meta)
	if ref == nil {
		return false
	}
	segs, _ := vod.FilterSegments(ref.Segments, ref.Timescale, startMS, endMS)
	return len(segs) > 0
}

// playedMS is how long a video plays before atMS of its original timeline.
func playedMS(meta *vod.Metafile, atMS int64) int64 {
	if ref := referenceMetafileTrack(meta); ref != nil {
		return ref.PlayedMS(atMS)
	}
	return atMS
}

// composePlaybackBounds translates presentation-timeline query bounds (start, end)
// onto the parent blob's original timeline for #sourceClip records and jump-cut VODs.
func composePlaybackBounds(meta *vod.Metafile, clipStartMS int64, clipEndMS, queryStart, queryEnd *int64) (*int64, *int64) {
	if meta == nil || (queryStart == nil && queryEnd == nil) {
		return composeClipBounds(clipStartMS, clipEndMS, queryStart, queryEnd)
	}
	ref := referenceMetafileTrack(meta)
	if ref == nil || ref.Timescale == 0 {
		return composeClipBounds(clipStartMS, clipEndMS, queryStart, queryEnd)
	}
	hasStartTicks := false
	for _, seg := range ref.Segments {
		if seg.StartTicks != nil {
			hasStartTicks = true
			break
		}
	}
	if !hasStartTicks && clipEndMS == nil {
		return composeClipBounds(clipStartMS, clipEndMS, queryStart, queryEnd)
	}

	var served []servedSegment
	if clipEndMS != nil {
		s, e := clipStartMS, *clipEndMS
		served = collectServedSegments(ref, &s, &e)
	} else {
		served = collectServedSegments(ref, nil, nil)
	}
	if len(served) == 0 {
		return composeClipBounds(clipStartMS, clipEndMS, queryStart, queryEnd)
	}
	var totalTicks int64
	for _, seg := range served {
		totalTicks += seg.durationTicks
	}
	presDurMS := int64(math.Round(float64(totalTicks) * 1e3 / float64(ref.Timescale)))

	qStart := int64(0)
	if queryStart != nil && *queryStart > 0 {
		qStart = *queryStart
	}
	qEnd := presDurMS
	if queryEnd != nil {
		qEnd = *queryEnd
	}
	if qEnd <= qStart {
		empty := int64(0)
		return &empty, &empty
	}

	origStart, origEnd := mapServedPresentationToOriginalMS(served, ref.Timescale, qStart, qEnd)
	if origEnd <= origStart {
		last := served[len(served)-1]
		empty := int64(math.Round(float64(last.origStartTicks+last.durationTicks) * 1e3 / float64(ref.Timescale)))
		return &empty, &empty
	}
	var startPtr, endPtr *int64
	if queryStart != nil || clipStartMS > 0 {
		startPtr = &origStart
	}
	if queryEnd != nil || clipEndMS != nil {
		endPtr = &origEnd
	}
	return startPtr, endPtr
}

func (s *Server) ResolveServableVideo(ctx context.Context, did, rkey, sid string) (*vod.ServableVideo, error) {
	aturi, err := s.normalizeURI(ctx, fmt.Sprintf("at://%s/%s/%s", did, videoCollection, rkey))
	if err != nil {
		return nil, err
	}
	if aturi.Authority().String() != did || aturi.Collection() != videoCollection || aturi.RecordKey().String() != rkey {
		return nil, errBadSession
	}
	if err := s.gateVideo(ctx, aturi.String(), did); err != nil {
		return nil, err
	}
	// VOD sessions are public-scope and unbound to an HTTP client.
	session, err := s.verifySession(ctx, sid, did, "")
	if err != nil {
		return nil, err
	}
	_, meta, err := s.resolvePlayable(ctx, aturi.String(), did)
	if err != nil {
		return nil, err
	}
	out := &vod.ServableVideo{OwnerDID: did, SID: session.ID, Tracks: make(map[string]vod.ServableTrack, len(meta.Tracks))}
	for id, track := range meta.Tracks {
		ranges := make([]vod.ByteRange, len(track.Segments))
		for i, seg := range track.Segments {
			ranges[i] = vod.ByteRange{Offset: meta.FlatHeaderSize + seg.Offset, Size: seg.Size}
		}
		out.Tracks[id] = vod.ServableTrack{BlobCID: track.BlobCID, Segments: ranges}
	}
	return out, nil
}
