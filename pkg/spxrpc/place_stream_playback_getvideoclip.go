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
	start, end, err := exportRange(playback.start, playback.end)
	if err != nil {
		return err
	}
	videoRec, err := s.loadVideoRecord(ctx, playback.uri)
	if err != nil {
		return err
	}
	streamerDID, policy := s.effectiveVideoRangeClippingPolicy(ctx, playback.did, videoRec, playback.meta, &start, &end, true)
	if err := s.checkClipAllowed(ctx, caller.DID, streamerDID, policy); err != nil {
		return err
	}

	clip, err := vod.NewVODClip(s.playbackStore, playback.meta, &start, &end)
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

// exportRange is the range to export for the bounds that were asked for: from the
// beginning when there is no start, and as much as is allowed when there is no
// end.
func exportRange(from, to *int64) (start, end int64, err error) {
	longest := vod.MaxClipDuration.Milliseconds()
	if from != nil {
		start = *from
	}
	if start < 0 {
		return 0, 0, echo.NewHTTPError(http.StatusBadRequest, "start must be non-negative")
	}
	if to == nil {
		return start, start + longest, nil
	}
	if *to-start > longest {
		return 0, 0, echo.NewHTTPError(http.StatusBadRequest, "clip duration must be at most "+vod.MaxClipDuration.String())
	}
	return start, *to, nil
}
