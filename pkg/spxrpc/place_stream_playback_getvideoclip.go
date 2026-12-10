package spxrpc

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/labstack/echo/v4"

	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/vod"
)

func (s *Server) handlePlaceStreamPlaybackGetVideoClip(ctx context.Context, end int, start int, uri string) (io.Reader, error) {
	return nil, stubMisrouted("getVideoClip")
}

// HandleGetVideoClip serves place.stream.playback.getVideoClip: a standalone
// faststart MP4 sliced from a VOD or clip record on MUXL segment boundaries.
func (s *Server) HandleGetVideoClip(c echo.Context) error {
	ctx := c.Request().Context()
	caller := GetCaller(ctx)
	if caller == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "AuthenticationRequired")
	}

	playback, err := s.resolvePlaybackRequest(c, false)
	if err != nil {
		return err
	}
	videoRec, err := s.loadVideoRecord(ctx, playback.uri)
	if err != nil {
		return err
	}
	streamerDID, policy := s.effectiveVideoRangeClippingPolicy(ctx, playback.did, videoRec, playback.meta, playback.start, playback.end, true)
	if err := s.checkClipAllowed(ctx, caller.DID, streamerDID, policy); err != nil {
		return err
	}
	if (playback.queryStart != nil && *playback.queryStart < 0) || (playback.start != nil && *playback.start < 0) {
		return echo.NewHTTPError(http.StatusBadRequest, "start must be non-negative")
	}
	if playback.queryStart != nil && playback.queryEnd != nil {
		if *playback.queryEnd-*playback.queryStart > vod.MaxClipDuration.Milliseconds() {
			return echo.NewHTTPError(http.StatusBadRequest, "clip duration must be at most "+vod.MaxClipDuration.String())
		}
	} else if playback.start != nil && playback.end != nil && *playback.end-*playback.start > vod.MaxClipDuration.Milliseconds() {
		return echo.NewHTTPError(http.StatusBadRequest, "clip duration must be at most "+vod.MaxClipDuration.String())
	}

	firstIdx, count, ok := clipSegmentRange(playback.meta, playback.start, playback.end)
	if !ok {
		return echo.NewHTTPError(http.StatusNotFound, "ClipNotFound")
	}

	var clip *vod.Clip
	if playback.resolved.liveClip != nil {
		clip, err = playback.resolved.liveClip.SliceParts(firstIdx, count)
	} else {
		clip, err = vod.NewVODClip(ctx, s.playbackStore, playback.resolved.blobCID, playback.meta, firstIdx, count)
	}
	switch {
	case errors.Is(err, vod.ErrClipNotFound):
		return echo.NewHTTPError(http.StatusNotFound, "ClipNotFound")
	case err != nil:
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	header, err := clip.Header(ctx)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}

	h := c.Response().Header()
	h.Set("Content-Type", "video/mp4")
	h.Set("Content-Length", strconv.FormatInt(int64(len(header))+clip.BodySize(), 10))
	c.Response().WriteHeader(http.StatusOK)
	if _, err := c.Response().Write(header); err != nil {
		return nil
	}
	if err := clip.WriteSegments(ctx, c.Response()); err != nil {
		log.Warn(ctx, "getVideoClip: writing clip body failed", "uri", playback.uri, "error", err)
	}
	return nil
}

func clipSegmentRange(meta *vod.Metafile, startMS, endMS *int64) (int, int, bool) {
	ref := referenceMetafileTrack(meta)
	if ref == nil {
		return 0, 0, false
	}
	segs, _ := filterSegments(ref.Segments, ref.Timescale, startMS, endMS)
	if len(segs) == 0 {
		return 0, 0, false
	}
	firstIdx := 0
	for i, seg := range ref.Segments {
		if seg.Offset == segs[0].Offset {
			firstIdx = i
			break
		}
	}
	var ticks uint64
	for _, seg := range segs {
		ticks += seg.DurationTicks
	}
	if ref.Timescale > 0 && ticks*1000/uint64(ref.Timescale) > uint64(vod.MaxClipDuration.Milliseconds()) {
		maxSegs := 0
		var accum uint64
		limitTicks := uint64(vod.MaxClipDuration.Milliseconds()) * uint64(ref.Timescale) / 1000
		for _, seg := range segs {
			if accum >= limitTicks && maxSegs > 0 {
				break
			}
			accum += seg.DurationTicks
			maxSegs++
		}
		segs = segs[:maxSegs]
	}
	return firstIdx, len(segs), true
}
