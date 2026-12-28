package spxrpc

import (
	"context"
	"net/http"
	"time"

	"github.com/gorilla/websocket"
	"github.com/labstack/echo/v4"

	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/placestream"
)

const (
	viewCountPingInterval = 30 * time.Second
	viewCountWriteTimeout = 10 * time.Second
)

func viewCountsMessage(view *placestream.MediaGetVideo_VideoView) placestream.MediaSubscribeViewCounts_ViewCounts {
	return placestream.MediaSubscribeViewCounts_ViewCounts{
		LexiconTypeID: (&placestream.MediaSubscribeViewCounts_ViewCounts{}).RecordTypeID(),
		Uri:           view.Uri,
		ViewCounts:    view.ViewCounts,
	}
}

// PublishViewCounts sends a video's current view counts to its subscribers.
func (s *Server) PublishViewCounts(ctx context.Context, video string) {
	if s.bus.GetPresenceCount(video) == 0 {
		return
	}
	view, err := s.handlePlaceStreamMediaGetVideo(ctx, video)
	if err != nil {
		log.Warn(ctx, "could not read a video's view counts to publish", "video", video, "error", err)
		return
	}
	s.bus.Publish(view.Uri, viewCountsMessage(view))
}

// handlePlaceStreamMediaSubscribeViewCounts sends a video's view counts on
// connect and whenever a new report of them is indexed.
func (s *Server) handlePlaceStreamMediaSubscribeViewCounts(c echo.Context) error {
	ctx, cancel := context.WithCancel(c.Request().Context())
	defer cancel()
	uri, err := s.normalizeURI(ctx, c.QueryParam("uri"))
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "uri must be a valid AT-URI: "+err.Error())
	}
	if s.WebsocketLimiter != nil {
		ip := c.RealIP()
		if !s.WebsocketLimiter.AddConnection(ip) {
			return echo.NewHTTPError(http.StatusTooManyRequests, "rate limit exceeded")
		}
		defer s.WebsocketLimiter.RemoveConnection(ip)
	}
	// Subscribe before reading the counts, so no report falls in between.
	updates := s.bus.SubscribeViewer(uri.String(), cancel)
	defer s.bus.Unsubscribe(uri.String(), updates)
	view, err := s.handlePlaceStreamMediaGetVideo(ctx, uri.String())
	if err != nil {
		return err
	}
	ws, err := replicationUpgrader.Upgrade(c.Response(), c.Request(), nil)
	if err != nil {
		return err
	}
	defer ws.Close()

	ws.SetReadLimit(512) // clients have nothing to say
	alive := func(string) error { return ws.SetReadDeadline(time.Now().Add(3 * viewCountPingInterval)) }
	ws.SetPongHandler(alive)
	_ = alive("")
	go func() {
		defer cancel()
		for {
			if _, _, err := ws.ReadMessage(); err != nil {
				return
			}
		}
	}()

	send := func(msg any) error {
		_ = ws.SetWriteDeadline(time.Now().Add(viewCountWriteTimeout))
		return ws.WriteJSON(msg)
	}
	if err := send(viewCountsMessage(view)); err != nil {
		return nil
	}
	ping := time.NewTicker(viewCountPingInterval)
	defer ping.Stop()
	for {
		var err error
		select {
		case <-ctx.Done():
			return nil
		case msg := <-updates:
			err = send(msg)
		case <-ping.C:
			err = ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(viewCountWriteTimeout))
		}
		if err != nil {
			return nil
		}
	}
}
