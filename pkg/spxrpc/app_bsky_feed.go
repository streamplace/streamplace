package spxrpc

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"stream.place/streamplace/pkg/appbsky"
	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/model"
)

var FeedSkeletonRE = regexp.MustCompile(`^at://did:(web|plc):([a-z0-9\.\-]+)/app.bsky.feed.generator/([a-z0-9\.\-]+)$`)

func parseFeedSkeleton(did string) (string, string, error) {
	matches := FeedSkeletonRE.FindStringSubmatch(did)
	if len(matches) != 4 {
		return "", "", echo.NewHTTPError(http.StatusBadRequest, fmt.Sprintf("invalid feed parameter: %s", did))
	}
	return fmt.Sprintf("did:%s:%s", matches[1], matches[2]), matches[3], nil
}

const FeedLiveStreams = "live-streams"
const FeedAllStreams = "all-streams"

func (s *Server) handleAppBskyFeedGetFeedSkeleton(ctx context.Context, inCursor string, feed string, limit int) (*appbsky.FeedGetFeedSkeleton_Output, error) {
	_, name, err := parseFeedSkeleton(feed)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	query := model.AnnouncedLivestreamsQuery{
		Limit:        min(limit, 100),
		Before:       time.Now().Add(48 * time.Hour),
		HiddenLabels: atproto.FeedHiddenLabels(),
	}
	if inCursor != "" {
		parts := strings.Split(inCursor, "::")
		if len(parts) != 2 {
			return nil, echo.NewHTTPError(http.StatusBadRequest, "invalid cursor format")
		}
		ts, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil {
			return nil, echo.NewHTTPError(http.StatusBadRequest, "invalid cursor timestamp")
		}
		query.Before, query.BeforePostCID = time.Unix(0, ts), parts[1]
	}
	switch name {
	case FeedAllStreams:
	case FeedLiveStreams:
		segs, err := s.localDB.MostRecentSegments()
		if err != nil {
			return nil, echo.NewHTTPError(http.StatusInternalServerError, fmt.Sprintf("failed to get recent segments: %v", err))
		}
		query.LatestOf = make([]string, len(segs))
		for i, seg := range segs {
			query.LatestOf[i] = seg.RepoDID
		}
	default:
		return nil, echo.NewHTTPError(http.StatusBadRequest, fmt.Sprintf("invalid feed name: %s", name))
	}
	livestreams, err := s.model.ListAnnouncedLivestreams(ctx, query)
	if err != nil {
		return nil, echo.NewHTTPError(http.StatusInternalServerError, fmt.Sprintf("failed to list livestreams: %v", err))
	}
	res := appbsky.FeedGetFeedSkeleton_Output{
		Feed: make([]appbsky.FeedDefs_SkeletonFeedPost, len(livestreams)),
	}
	for i, ls := range livestreams {
		res.Feed[i].Post = ls.PostURI
	}
	if len(livestreams) > 0 {
		last := livestreams[len(livestreams)-1]
		cursor := fmt.Sprintf("%d::%s", last.CreatedAt.UnixNano(), last.PostCID)
		res.Cursor = &cursor
	}
	return &res, nil
}
