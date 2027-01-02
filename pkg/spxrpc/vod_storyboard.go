package spxrpc

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"github.com/labstack/echo/v4"

	"stream.place/streamplace/pkg/bdasl"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/vod"
)

var errStoryboardNotFound = xrpcError(http.StatusNotFound, "StoryboardNotFound", "the video has no storyboard yet")

func (s *Server) handlePlaceStreamPlaybackGetVideoStoryboard(ctx context.Context, uri string) (*placestream.PlaybackGetVideoStoryboard_Output, error) {
	return nil, stubMisrouted("getVideoStoryboard")
}

func (s *Server) handlePlaceStreamPlaybackGetVideoStoryboardSheet(ctx context.Context, cid string, sheet int) (io.Reader, error) {
	return nil, stubMisrouted("getVideoStoryboardSheet")
}

// HandleGetVideoStoryboard answers with the video's storyboard, or schedules
// its generation and answers StoryboardNotFound.
func (s *Server) HandleGetVideoStoryboard(c echo.Context) error {
	ctx := c.Request().Context()
	playback, err := s.resolvePlaybackRequest(c, false)
	if err != nil {
		return err
	}
	cid := vod.StoryboardCID(playback.meta)
	// A recording still growing gets a storyboard once it is whole.
	if cid == "" || playback.meta.Recording {
		return errStoryboardNotFound
	}
	sb, err := s.loadStoryboard(ctx, playback.resolved.blobs, cid)
	if errors.Is(err, blob.ErrNotFound) {
		if s.statefulDB != nil {
			if err := s.statefulDB.EnqueueVODStoryboard(ctx, cid); err != nil {
				log.Error(ctx, "playback: enqueue storyboard failed", "cid", cid, "error", err)
			}
		}
		return errStoryboardNotFound
	}
	if err != nil {
		log.Error(ctx, "playback: read storyboard failed", "cid", cid, "error", err)
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	out := &placestream.PlaybackGetVideoStoryboard_Output{
		Interval: int64(sb.Interval),
		OffsetMs: storyboardOffsetMS(playback),
		Width:    int64(sb.Width),
		Height:   int64(sb.Height),
		Cols:     int64(sb.Cols),
		Rows:     int64(sb.Rows),
		Count:    int64(sb.Count),
		Sheets:   make([]string, sb.Sheets),
	}
	for i := range out.Sheets {
		out.Sheets[i] = "/xrpc/place.stream.playback.getVideoStoryboardSheet?" + url.Values{"cid": {cid}, "sheet": {strconv.Itoa(i)}}.Encode()
	}
	c.Response().Header().Set("Cache-Control", "public, max-age=300")
	return c.JSON(http.StatusOK, out)
}

// HandleGetVideoStoryboardSheet serves one sprite sheet, gated like the blob
// it was rendered from.
func (s *Server) HandleGetVideoStoryboardSheet(c echo.Context) error {
	ctx := c.Request().Context()
	cid := c.QueryParam("cid")
	if _, err := bdasl.Parse(cid); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "cid must be a BDASL CID")
	}
	sheet, err := strconv.Atoi(c.QueryParam("sheet"))
	if err != nil || sheet < 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "sheet must be a non-negative integer")
	}
	if err := s.gateVideoBlob(ctx, cid); err != nil {
		return err
	}
	if s.playbackStore == nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "playback store not configured")
	}
	r, err := s.playbackStore.Open(ctx, vod.StoryboardSheetKey(cid, sheet))
	if errors.Is(err, blob.ErrNotFound) {
		return errStoryboardNotFound
	}
	if err != nil {
		log.Error(ctx, "playback: open storyboard sheet failed", "cid", cid, "sheet", sheet, "error", err)
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	defer r.Close()
	return serveBlobRange(c, r, "image/jpeg")
}

// loadStoryboard reads cid's storyboard once it exists, then keeps it with
// the video's other cached playback parts.
func (s *Server) loadStoryboard(ctx context.Context, blobs []string, cid string) (*vod.Storyboard, error) {
	parts, err := s.videoParts(ctx, blobs)
	if err != nil {
		return nil, err
	}
	if sb := parts.storyboard.Load(); sb != nil {
		return sb, nil
	}
	sb, err := vod.ReadStoryboard(ctx, s.playbackStore, cid)
	if err != nil {
		return nil, err
	}
	parts.storyboard.Store(sb)
	return sb, nil
}

// storyboardOffsetMS is where a clip's playback time 0, the start of its first
// served video segment, falls on the blob's timeline.
func storyboardOffsetMS(playback *videoPlayback) int64 {
	videos := videoTrackIDs(playback.meta)
	if playback.start == nil || len(videos) == 0 {
		return 0
	}
	track := playback.meta.Tracks[videos[0]]
	served, _ := vod.FilterSegments(track.Segments, track.Timescale, playback.start, playback.end)
	if len(served) == 0 {
		return 0
	}
	var ticks uint64
	for _, seg := range track.Segments {
		if seg.Offset == served[0].Offset {
			break
		}
		ticks += seg.DurationTicks
	}
	return ticksToDuration(ticks, track.Timescale).Milliseconds()
}
