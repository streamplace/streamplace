package spxrpc

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/labstack/echo/v4"

	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/log"
	placestream "stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/s3"
	"stream.place/streamplace/pkg/statedb"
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
	if s.playbackStore == nil || s.Recordings == nil {
		return nil, echo.NewHTTPError(http.StatusServiceUnavailable, "playback store not configured")
	}

	rd := &redaction{s: s, Redaction: &vod.Redaction{Recordings: s.Recordings, DID: streamerDID, Mode: body.Mode}}
	if body.VideoUri != nil && strings.TrimSpace(*body.VideoUri) != "" {
		if err := rd.pickVideo(ctx, strings.TrimSpace(*body.VideoUri), body.StartMs, body.EndMs); err != nil {
			return nil, err
		}
	} else if err := rd.pickStream(body.Start, body.End); err != nil {
		return nil, err
	}

	unlock, err := s.lockRecordings(ctx, streamerDID, rd.to)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := rd.run(ctx); err != nil {
		var he *echo.HTTPError
		if errors.As(err, &he) {
			return nil, he
		}
		log.Error(ctx, "redaction failed; run it again to finish it", "error", err)
		return nil, echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	if rd.Segments == 0 {
		return nil, echo.NewHTTPError(http.StatusNotFound, "NotFound")
	}
	log.Log(ctx, "redacted media", "from", rd.from, "to", rd.to, "segments", rd.Segments, "blobs", len(rd.Replaced))
	out := &placestream.ModerationRedactMedia_Output{RedactedSegments: int64(rd.Segments)}
	if rd.video != "" {
		out.VideoUri = &rd.video
		if now, ok := rd.Replaced[rd.videoBlob]; ok && len(now.Tracks) > 0 {
			out.BlobCid = &now.Tracks[0].CID
		}
	}
	return out, nil
}

// lockRecordings completes the streamer's open recording if it reaches back
// before to, so that all of it can be rewritten, and locks the recordings.
func (s *Server) lockRecordings(ctx context.Context, did string, to time.Time) (func(), error) {
	unavailable := echo.NewHTTPError(http.StatusServiceUnavailable, "ClipUnavailable")
	for range 3 {
		if s.ATSync != nil && s.ATSync.FlushLiveRecording != nil {
			if err := s.ATSync.FlushLiveRecording(ctx, did); err != nil {
				return nil, echo.NewHTTPError(http.StatusServiceUnavailable, "failed to flush active recording: "+err.Error())
			}
		}
		unlock, err := s.statefulDB.GetNamedLock(statedb.StreamMediaLock(did))
		if err != nil {
			return nil, unavailable
		}
		open, err := s.statefulDB.LatestOpenS3Segment(ctx, did, time.Now().Add(-s3.MaxOpenObjectAge))
		if err == nil && (open == nil || !open.StartedAt.Before(to)) {
			return unlock, nil
		}
		unlock()
		if err != nil {
			return nil, echo.NewHTTPError(http.StatusInternalServerError, err.Error())
		}
	}
	return nil, unavailable
}

// redaction carries one redactMedia request through everything this node has of
// the streamer's media.
type redaction struct {
	*vod.Redaction
	s *Server
	// from and to are the wall-clock time to redact, zero for a video that was
	// never a livestream.
	from, to time.Time
	// video is the video the request names, if any, and videoBlob its source.
	video, videoBlob string
	startMS, endMS   int64 // on its original timeline
	videoHit         func(vod.MetafileSegment, int64, int64) bool
}

func (rd *redaction) pickStream(start, end *string) error {
	if start == nil || end == nil {
		return echo.NewHTTPError(http.StatusBadRequest, "start and end are required when videoUri is omitted")
	}
	var err error
	if rd.from, err = time.Parse(time.RFC3339, *start); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "start must be a datetime")
	}
	if rd.to, err = time.Parse(time.RFC3339, *end); err != nil || !rd.to.After(rd.from) {
		return echo.NewHTTPError(http.StatusBadRequest, "end must be a datetime after start")
	}
	return nil
}

// pickVideo turns a range of a video into the segments to redact in it, and
// into the time they were streamed if it was a livestream.
func (rd *redaction) pickVideo(ctx context.Context, rawURI string, startMs, endMs *int64) error {
	s := rd.s
	if startMs == nil || endMs == nil {
		return echo.NewHTTPError(http.StatusBadRequest, "startMs and endMs are required when videoUri is provided")
	}
	if *startMs < 0 || *endMs <= *startMs {
		return echo.NewHTTPError(http.StatusBadRequest, "bounds must satisfy 0 <= startMs < endMs")
	}
	uri, err := s.normalizeURI(ctx, rawURI)
	if err != nil || uri.Collection() != videoCollection {
		return echo.NewHTTPError(http.StatusBadRequest, "videoUri must be a valid place.stream.video AT-URI")
	}
	if uri.Authority().String() != rd.DID {
		return echo.NewHTTPError(http.StatusForbidden, "videoUri does not belong to streamer")
	}
	rec, err := s.loadVideoRecord(ctx, uri.String())
	if err != nil {
		return err
	}
	if rec.Source.MediaDefs_SourceTracks == nil {
		return echo.NewHTTPError(http.StatusBadRequest, "redaction targets source VODs; clips update automatically when their source is redacted")
	}
	blobs, err := s.trackBlobs(ctx, rec.Source.MediaDefs_SourceTracks.Tracks)
	if err != nil {
		return err
	}
	meta, err := s.cachedMetafile(ctx, blobs)
	if err != nil {
		return err
	}
	for _, cid := range blobs {
		if own, err := rd.Owns(ctx, cid); err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
		} else if !own {
			return echo.NewHTTPError(http.StatusForbidden, "the media of this video isn't the streamer's")
		}
	}
	start, end := mapPresentationToOriginalMS(meta, *startMs, *endMs)
	rd.video, rd.videoBlob, rd.startMS, rd.endMS = uri.String(), meta.BlobCID, start, end
	rd.videoHit = func(_ vod.MetafileSegment, segStart, segEnd int64) bool { return segStart < end && segEnd > start }

	ref := referenceMetafileTrack(meta)
	if ref == nil {
		return echo.NewHTTPError(http.StatusNotFound, "NotFound")
	}
	segs, _ := vod.FilterSegments(ref.Segments, ref.Timescale, &start, &end)
	if len(segs) == 0 {
		return echo.NewHTTPError(http.StatusNotFound, "NotFound")
	}
	if rd.Mode == constants.RedactModeBoth && len(segs) == len(ref.Segments) {
		return echo.NewHTTPError(http.StatusBadRequest, "cannot cut out all of the video; delete it instead")
	}
	first, last := segs[0], segs[len(segs)-1]
	if first.WallStartMs != 0 && last.WallStartMs != 0 {
		rd.from = time.UnixMilli(first.WallStartMs)
		rd.to = time.UnixMilli(last.WallStartMs).Add(ticksToDuration(last.DurationTicks, ref.Timescale))
	} else if anchor := s.recordingStart(ctx, rec); !anchor.IsZero() {
		rd.from, rd.to = anchor.Add(time.Duration(start)*time.Millisecond), anchor.Add(time.Duration(end)*time.Millisecond)
	}
	return nil
}

// recordingStart is when the recording a video was made from began, for videos
// that don't say when each of their segments was streamed.
func (s *Server) recordingStart(ctx context.Context, rec *placestream.Video) time.Time {
	var uris []string
	for _, ref := range livestreamRefs(rec) {
		uris = append(uris, ref.Uri)
	}
	objs, err := s.statefulDB.ListS3SegmentsForLivestreams(ctx, uris)
	if err != nil || len(objs) == 0 {
		return time.Time{}
	}
	return objs[0].StartedAt
}

// touchedVideo is a video that plays tracks the redaction may replace.
type touchedVideo struct {
	uri    string
	rec    placestream.Video
	tracks []vod.VideoTrack
	blobs  []string // of its tracks, before the redaction
	audio  string   // record of its main audio
	// partial says that this node hasn't indexed all of its tracks.
	partial bool
}

func (rd *redaction) run(ctx context.Context) error {
	s := rd.s
	// Which blobs each video has now, before their records change.
	videos, err := rd.videos(ctx)
	if err != nil {
		return err
	}

	if rd.videoHit != nil {
		rd.Hit = rd.videoHit
		for i := range videos {
			if videos[i].uri == rd.video {
				if err := rd.redactVideo(ctx, &videos[i]); err != nil {
					return err
				}
			}
		}
	}
	// The range counts from the start of that video only. The others have the
	// same media if they were streamed then, or share a blob replaced above.
	rd.Hit = vod.HitWallClock(rd.from, rd.to)
	if !rd.from.IsZero() {
		if err := rd.Stream(ctx, s.mm, rd.from, rd.to); err != nil {
			return err
		}
		if err := rd.Recorded(ctx, s.mm, rd.from, rd.to); err != nil {
			return err
		}
	}
	for i := range videos {
		if videos[i].uri == rd.video || videos[i].partial || !strings.HasPrefix(videos[i].uri, "at://"+rd.DID+"/") {
			continue
		}
		// Another node's copy of a video is that node's to redact.
		if stored, err := rd.Stored(ctx, videos[i].blobs...); err != nil {
			return err
		} else if !stored {
			continue
		}
		if err := rd.redactVideo(ctx, &videos[i]); err != nil {
			return err
		}
	}
	uploads, err := s.statefulDB.ListUploadsForRepo(ctx, rd.DID)
	if err != nil {
		return err
	}
	for i := range uploads {
		if err := rd.Upload(ctx, s.mm, &uploads[i]); err != nil {
			return err
		}
	}
	for cid := range rd.Replaced {
		s.evictVideoParts(cid)
	}
	if rd.Mode != constants.RedactModeVideo {
		if err := rd.transcripts(ctx, videos); err != nil {
			return err
		}
	}
	// Last, so that a redaction that fails partway can be run again.
	return rd.Purge(ctx)
}

// videos lists the streamer's videos, and the clips others made that have
// tracks of their own.
func (rd *redaction) videos(ctx context.Context) ([]touchedVideo, error) {
	rows, err := rd.s.model.GetVideosForRepos(ctx, []string{rd.DID})
	if err != nil {
		return nil, err
	}
	var out []touchedVideo
	for _, row := range rows {
		rec, err := row.ToRecord()
		if err != nil || rec.Source.MediaDefs_SourceTracks == nil {
			continue
		}
		v := touchedVideo{uri: row.URI, rec: rec}
		for _, ref := range rec.Source.MediaDefs_SourceTracks.Tracks {
			track, err := rd.s.model.GetMediaTrackByURI(ctx, ref.Uri)
			if err != nil {
				return nil, err
			}
			if track == nil || track.Blob == "" {
				v.partial = true
				continue
			}
			t := vod.VideoTrack{Ref: comatproto.RepoStrongRef{LexiconTypeID: "com.atproto.repo.strongRef", Uri: ref.Uri, Cid: track.CID}, Blob: track.Blob}
			decoded, err := track.ToRecord()
			if err != nil {
				return nil, err
			}
			t.Record, _ = decoded.(*ingdasl.MuxlTrack)
			if info, err := track.Info(); err == nil && info.MediaType == "audio" && v.audio == "" {
				v.audio = ref.Uri
			}
			v.tracks, v.blobs = append(v.tracks, t), append(v.blobs, t.Blob)
		}
		out = append(out, v)
	}
	return out, nil
}

func (rd *redaction) redactVideo(ctx context.Context, v *touchedVideo) error {
	// The recording's tracks may have been redacted since they were listed.
	moved := false
	for i, t := range v.tracks {
		row, err := rd.s.model.GetMediaTrackByURI(ctx, t.Ref.Uri)
		if err != nil {
			return err
		}
		if row == nil || row.CID == t.Ref.Cid || t.Record == nil {
			continue
		}
		decoded, err := row.ToRecord()
		if err != nil {
			return err
		}
		v.tracks[i].Ref.Cid, v.tracks[i].Blob = row.CID, row.Blob
		v.tracks[i].Record, _ = decoded.(*ingdasl.MuxlTrack)
		moved = true
	}
	now, err := rd.Video(ctx, rd.s.mm, v.uri, &v.rec, v.tracks, moved)
	if err != nil || now == nil {
		return err
	}
	for _, t := range now {
		if err := rd.s.indexTrack(ctx, t); err != nil {
			return err
		}
		if rec, ok := t.Record.(*ingdasl.MuxlTrack); ok && rec.Media.MuxlTrack_Audio != nil && v.audio == "" {
			v.audio = t.Ref.Uri
		}
	}
	return rd.s.model.UpsertVideo(ctx, v.rec, syntax.ATURI(v.uri))
}

// transcripts takes the redacted words out of the captions and transcripts of
// the stream, and of every video that lost some audio.
func (rd *redaction) transcripts(ctx context.Context, videos []touchedVideo) error {
	w := rd.s.mm.CaptionRecords()
	if w == nil {
		return nil
	}
	var errs []error
	if !rd.from.IsZero() {
		streams, err := rd.s.model.GetLivestreamsForRepoInRange(rd.DID, rd.from, rd.to)
		if err != nil {
			return err
		}
		var uris []string
		for _, ls := range streams {
			uris = append(uris, ls.URI)
		}
		from, to := rd.Cut(rd.from, rd.to)
		errs = append(errs, w.Redact(ctx, rd.DID, uris, from, to))
		if audio, err := rd.s.statefulDB.LiveAudioTrack(ctx, rd.DID); err == nil && audio != nil {
			w.Flush(rd.DID)
		}
	}
	for _, v := range videos {
		var lost vod.Replacement
		for _, cid := range v.blobs {
			if was, ok := rd.Replaced[cid]; ok {
				lost = was
				break
			}
		}
		if lost.EndMS == 0 {
			continue
		}
		var audio *comatproto.RepoStrongRef
		if row, err := rd.s.model.GetMediaTrackByURI(ctx, v.audio); err == nil && row != nil {
			audio = &comatproto.RepoStrongRef{LexiconTypeID: "com.atproto.repo.strongRef", Uri: row.URI, Cid: row.CID}
		}
		_, err := w.Rewrite(ctx, rd.DID, v.uri, audio, lost.StartMS, lost.EndMS, rd.Mode == constants.RedactModeBoth)
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
