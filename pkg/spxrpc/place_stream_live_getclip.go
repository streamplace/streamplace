package spxrpc

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v4"

	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/moderation"
	"stream.place/streamplace/pkg/vod"
)

// The lexgen stub streams its reader with no Content-Length; NewServer
// registers HandleGetClip over it so a client knows the clip's size up front.
func (s *Server) handlePlaceStreamLiveGetClip(ctx context.Context, end string, start string, streamer string) (io.Reader, error) {
	return nil, stubMisrouted("getClip")
}

// HandleGetClip serves place.stream.live.getClip: the streamer's published
// segments starting in [start, end], as a flat MP4. Any signed-in caller may
// clip — an OAuth session, or a service-auth token bound to this method, which
// is how a third-party app holding the rpc scope calls it through its PDS.
func (s *Server) HandleGetClip(c echo.Context) error {
	ctx := c.Request().Context()
	caller := GetCaller(ctx)
	if caller == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "AuthenticationRequired")
	}
	start, err := time.Parse(time.RFC3339, c.QueryParam("start"))
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "start must be a datetime")
	}
	end, err := time.Parse(time.RFC3339, c.QueryParam("end"))
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "end must be a datetime")
	}
	if !end.After(start) || end.Sub(start) > vod.MaxClipDuration {
		return echo.NewHTTPError(http.StatusBadRequest, "end must be after start, by at most "+vod.MaxClipDuration.String())
	}
	did, err := s.resolveStreamer(ctx, c.QueryParam("streamer"))
	if err != nil {
		return err
	}
	if banned, err := s.accountBanned(did); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	} else if banned {
		return echo.NewHTTPError(http.StatusForbidden, "StreamUnavailable")
	}

	clip, err := vod.FindClip(ctx, s.statefulDB, s.playbackStore, s.mm, did, start, end, false)
	switch {
	case errors.Is(err, vod.ErrClipNotFound):
		return echo.NewHTTPError(http.StatusNotFound, "ClipNotFound")
	case errors.Is(err, vod.ErrClipUnavailable):
		return echo.NewHTTPError(http.StatusServiceUnavailable, "ClipUnavailable")
	case err != nil:
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	isRedactPreview := false
	if c.QueryParam("redact") == "1" && caller.DID != "" {
		if caller.DID == did {
			isRedactPreview = true
		} else if s.model != nil {
			if moderation.NewPermissionChecker(s.model).CheckPermission(ctx, caller.DID, did, "redactMedia") == nil {
				isRedactPreview = true
			}
		}
	}
	if !isRedactPreview {
		filtered, ferr := clip.FilterTrailingAllowedParts(ctx, func(policy string) error {
			return s.checkClipAllowed(ctx, caller.DID, did, policy)
		})
		if ferr != nil {
			var he *echo.HTTPError
			if errors.As(ferr, &he) {
				return he
			}
			return echo.NewHTTPError(http.StatusInternalServerError, ferr.Error())
		}
		clip = filtered
	}
	// Hold the stream's buffer long enough for a viewer trimming in the clip editor to publish.
	if s.mm != nil {
		s.mm.RetainSegments(did, 10*time.Minute)
	}
	header, err := clip.Header(ctx)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}

	var segments []vod.ClipSegment
	if clip.Len() <= 256 {
		if segments, err = clip.Segments(ctx); err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
		}
	}

	h := c.Response().Header()
	h.Set("Content-Type", "video/mp4")
	h.Set("Content-Length", strconv.FormatInt(int64(len(header))+clip.BodySize(), 10))
	h.Set("X-Clip-Start", clip.Start().Format(time.RFC3339Nano))
	h.Set("X-Clip-End", clip.LastStart().Format(time.RFC3339Nano))
	expose := "X-Clip-Start, X-Clip-End"
	if len(segments) > 0 {
		h.Set("X-Clip-Segments", formatClipSegmentsHeader(segments))
		expose += ", X-Clip-Segments"
	}
	h.Set("Access-Control-Expose-Headers", expose)
	c.Response().WriteHeader(http.StatusOK)
	if _, err := c.Response().Write(header); err != nil {
		return nil
	}
	if err := clip.WriteSegments(ctx, c.Response()); err != nil {
		// The status is already sent; the short body tells the client.
		log.Warn(ctx, "getClip: writing clip body failed", "streamer", did, "error", err)
	}
	return nil
}

func formatClipSegmentsHeader(spans []vod.ClipSegment) string {
	var b strings.Builder
	b.Grow(len(spans) * 20)
	for i, sp := range spans {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatInt(sp.StartMs, 10))
		b.WriteByte(':')
		b.WriteString(strconv.FormatInt(sp.DurationMs, 10))
	}
	return b.String()
}
