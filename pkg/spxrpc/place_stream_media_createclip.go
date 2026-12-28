package spxrpc

import (
	"bytes"
	"cmp"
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
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/log"
	placestream "stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/statedb"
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
		if err := s.indexTrack(ctx, tr); err != nil {
			log.Warn(ctx, "createClip: failed to index track locally", "uri", tr.Ref.Uri, "error", err)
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
	resolved, err := s.resolveVideoBlobs(ctx, uri)
	if err != nil {
		return nil, err
	}
	if err := s.gateVideoBlob(ctx, resolved.blobs...); err != nil {
		return nil, err
	}
	meta, err := s.cachedMetafile(ctx, resolved.blobs)
	if err != nil {
		return nil, err
	}

	// This node evidently has the video, but listings of the clip only find that
	// out from an indexed origin.
	for _, tr := range meta.Tracks {
		if err := s.model.UpsertOwnMediaOrigin(ctx, s.cli.ServerDID(), tr.BlobCID, meta.FlatHeaderSize+tr.BlobSize, "video/mp4"); err != nil {
			log.Warn(ctx, "createClip: failed to index the video's origin", "blob", tr.BlobCID, "error", err)
		}
	}

	if clip := videoRec.Source.MediaDefs_SourceTracksClip; clip != nil {
		return s.reclipTracks(ctx, callerDID, ownerDID, videoRec, meta, startMS, endMS, body)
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
	res, err := vod.PublishVODClip(ctx, s.statefulDB, s.playbackStore, callerDID, rootURI, meta.BlobCID, absStart, absEnd, title, deref(body.Description))
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	res.SourceStreamerDID = streamerDID
	return res, nil
}

// reclipTracks clips a clip of someone's tracks: a shorter range of the same
// tracks.
func (s *Server) reclipTracks(ctx context.Context, callerDID, ownerDID string, videoRec *placestream.Video, meta *vod.Metafile, startMS, endMS int64, body *placestream.MediaCreateClip_Input) (*vod.PublishClipResult, error) {
	clip := videoRec.Source.MediaDefs_SourceTracksClip
	start, end := mapClipPresentationToOriginalMS(meta, clip.Start, clip.End, startMS, endMS)
	if end <= start {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "requested range falls outside the source clip")
	}
	streamerDID, policy := s.effectiveVideoRangeClippingPolicy(ctx, ownerDID, videoRec, meta, &start, &end, true)
	if err := s.checkClipAllowed(ctx, callerDID, streamerDID, policy); err != nil {
		return nil, err
	}
	title := cmp.Or(strings.TrimSpace(deref(body.Title)), strings.TrimSpace(videoRec.Title))
	res, err := s.Recordings.PublishTracksClip(ctx, callerDID, &vod.TrackRange{Tracks: clip.Tracks, StartMS: start, EndMS: end, PrimaryCID: meta.BlobCID}, livestreamRefs(videoRec), title, deref(body.Description))
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	res.SourceStreamerDID = streamerDID
	return res, nil
}

// livestreamRefs lists the livestreams a video is connected to.
func livestreamRefs(rec *placestream.Video) []comatproto.RepoStrongRef {
	var out []comatproto.RepoStrongRef
	for _, c := range rec.Connections {
		if c.Video_Connection == nil || c.Video_Connection.Ref == nil {
			continue
		}
		if uri, err := syntax.ParseATURI(c.Video_Connection.Ref.Uri); err == nil && uri.Collection().String() == constants.PLACE_STREAM_LIVESTREAM {
			out = append(out, *c.Video_Connection.Ref)
		}
	}
	return out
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

	// What was streamed up to now has to be in the recording's tracks for the
	// clip to be a range of them.
	if s.ATSync != nil && s.ATSync.FlushLiveRecording != nil {
		if err := s.ATSync.FlushLiveRecording(ctx, streamerDID); err != nil {
			log.Warn(ctx, "createClip: failed to flush the live recording", "error", err)
		}
	}
	unlock, err := s.statefulDB.GetNamedLock(statedb.StreamMediaLock(streamerDID))
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusServiceUnavailable, "ClipUnavailable")
	}
	defer unlock()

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

	title := strings.TrimSpace(deref(body.Title))
	matches, err := s.model.GetLivestreamsForRepoInRange(streamerDID, start, end)
	if err != nil {
		log.Warn(ctx, "createClip: failed to look up the clip's livestreams", "error", err)
	}
	var livestreams []comatproto.RepoStrongRef
	for i := range matches {
		livestreams = append(livestreams, comatproto.RepoStrongRef{LexiconTypeID: "com.atproto.repo.strongRef", Uri: matches[i].URI, Cid: matches[i].CID})
		if title != "" {
			continue
		}
		if view, err := matches[i].ToLivestreamView(); err == nil {
			if rec, ok := view.Record.Val.(*placestream.Livestream); ok {
				title = strings.TrimSpace(rec.Title)
			}
		}
	}

	rng, err := s.Recordings.RecordedRange(ctx, streamerDID, clip)
	if err != nil {
		log.Warn(ctx, "createClip: failed to find the clip in the recording's tracks", "error", err)
	}
	var res *vod.PublishClipResult
	if rng != nil {
		res, err = s.Recordings.PublishTracksClip(ctx, callerDID, rng, livestreams, title, deref(body.Description))
	} else {
		// The streamer doesn't publish the whole stream, so the clip gets records
		// of just its part.
		res, err = s.Recordings.PublishLiveClip(ctx, vod.LiveClipInput{
			CallerDID: callerDID, StreamerDID: streamerDID,
			Livestreams: livestreams, Clip: clip, Title: title, Description: deref(body.Description),
			Transcribe: func(ctx context.Context, video string, audio *comatproto.RepoStrongRef, length time.Duration) []comatproto.RepoStrongRef {
				return s.mm.PublishClipTranscripts(ctx, streamerDID, video, audio, clip.Start(), length)
			},
		})
	}
	if errors.Is(err, vod.ErrClipNotFound) {
		return nil, echo.NewHTTPError(http.StatusNotFound, "ClipNotFound")
	}
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	res.SourceStreamerDID = streamerDID
	return res, nil
}

// indexTrack indexes a track record this node just published, without waiting
// for the firehose to bring it back.
func (s *Server) indexTrack(ctx context.Context, tr vod.PublishedTrack) error {
	uri, err := syntax.ParseATURI(tr.Ref.Uri)
	if err != nil {
		return err
	}
	switch rec := tr.Record.(type) {
	case *placestream.MediaTrack:
		return s.model.UpsertMediaTrack(ctx, *rec, uri)
	case *ingdasl.MuxlTrack:
		var buf bytes.Buffer
		if err := rec.MarshalCBOR(&buf); err != nil {
			return err
		}
		return s.model.UpsertMuxlTrack(ctx, *rec, uri, tr.Ref.Cid, buf.Bytes())
	}
	return nil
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
	origStart, origEnd := mapServedPresentationToOriginalMS(collectServedSegments(ref, nil, nil), ref.Timescale, presStartMS, presEndMS)
	if origEnd <= origStart {
		return presStartMS, presEndMS
	}
	return origStart, origEnd
}

type servedSegment struct {
	origStartTicks int64
	durationTicks  int64
}

// collectServedSegments returns the original start tick and duration of each segment
// that vod.FilterSegments includes for [startMS, endMS), honoring StartTicks on jump-cut VODs.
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
		if seg.StartTicks != nil {
			segStart = int64(*seg.StartTicks)
		}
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
