package viewlog

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"

	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/statedb"
)

const (
	// liveWindow is one record per video, node and UTC day.
	liveWindow = 24 * time.Hour
	// countedViewRetention must outlast RunIngest's Lookback: a window
	// aggregated after its sessions are pruned would count them again.
	countedViewRetention = 7 * 24 * time.Hour
)

// LiveCounter counts views from the playlist requests this node answers, so a
// view shows up within an interval however the segments are served. See
// docs/view-counts.md.
type LiveCounter struct {
	cli   *config.CLI
	state *statedb.StatefulDB

	mu      sync.Mutex
	pending map[liveSession]struct{}

	// Only the flushing goroutine touches these.
	day         time.Time
	unpublished map[videoDay]struct{}
}

type liveSession struct{ sid, video string }

type videoDay struct {
	video string
	day   time.Time
}

func NewLiveCounter(cli *config.CLI, state *statedb.StatefulDB) *LiveCounter {
	return &LiveCounter{
		cli: cli, state: state,
		pending:     map[liveSession]struct{}{},
		unpublished: map[videoDay]struct{}{},
	}
}

// Count notes that session sid started playing video. Safe on a nil counter
// (live counting is off), and cheap enough for a request handler.
func (c *LiveCounter) Count(video, sid string) {
	if c == nil || video == "" || sid == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pending[liveSession{sid: sid, video: video}] = struct{}{}
}

// Run reports new views every interval until ctx is cancelled, then once more.
func (c *LiveCounter) Run(ctx context.Context, interval time.Duration) {
	flush := func(ctx context.Context) {
		if err := c.flush(ctx, time.Now()); err != nil {
			log.Error(ctx, "viewlog: report live views, will retry", "error", err)
		}
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			flush(context.WithoutCancel(ctx))
			return
		case <-tick.C:
			flush(ctx)
		}
	}
}

// flush stores the pending sessions and republishes the day's record of every
// video that gained one. Whatever fails is kept for the next flush.
func (c *LiveCounter) flush(ctx context.Context, now time.Time) error {
	day := now.UTC().Truncate(liveWindow)
	if !day.Equal(c.day) {
		// At startup, and as a day closes: what was stored but not published.
		oldest := day.Add(-countedViewRetention)
		stored, err := c.state.CountedViewWindows(ctx, c.cli.ServerDID(), oldest)
		if err != nil {
			return fmt.Errorf("list counted views: %w", err)
		}
		for _, v := range stored {
			c.unpublished[videoDay{video: v.VideoURI, day: v.WindowStart.UTC()}] = struct{}{}
		}
		if err := c.state.PruneCountedViews(ctx, oldest); err != nil {
			return fmt.Errorf("prune counted views: %w", err)
		}
		c.day = day
	}

	c.mu.Lock()
	pending := c.pending
	c.pending = map[liveSession]struct{}{}
	c.mu.Unlock()

	views := make([]statedb.CountedView, 0, len(pending))
	for s := range pending {
		views = append(views, statedb.CountedView{SID: s.sid, VideoURI: s.video, Reporter: c.cli.ServerDID(), WindowStart: day})
	}
	if err := c.state.AddCountedViews(ctx, views); err != nil {
		c.mu.Lock()
		maps.Copy(c.pending, pending)
		c.mu.Unlock()
		return fmt.Errorf("store counted views: %w", err)
	}
	for s := range pending {
		c.unpublished[videoDay{video: s.video, day: day}] = struct{}{}
	}

	var errs error
	for vd := range c.unpublished {
		if err := c.publish(ctx, vd); err != nil {
			errs = errors.Join(errs, fmt.Errorf("publish views of %s: %w", vd.video, err))
			continue
		}
		delete(c.unpublished, vd)
	}
	return errs
}

// publish brings the repo's record for one video and day up to the stored
// count. Nothing is committed when the count hasn't grown.
func (c *LiveCounter) publish(ctx context.Context, vd videoDay) error {
	count, err := c.state.CountViews(ctx, c.cli.ServerDID(), vd.video, vd.day)
	if err != nil {
		return err
	}
	rkey, err := viewCountRkey(vd.video, vd.day)
	if err != nil {
		return err
	}
	// The aggregator's record for the window starting at midnight has the bare key.
	rkey += "-sessions"
	published, err := atproto.ServerRepoGetRecord(ctx, c.cli.ServerDID(), constants.PLACE_STREAM_MEDIA_VIEW_COUNT, rkey)
	if err == nil {
		if rec, ok := published.Value.Val.(*placestream.MediaViewCount); ok && rec.Count >= count {
			return nil
		}
	} else if count == 0 {
		return nil // another node got to the session first
	}
	return commitViewCount(ctx, c.cli, rkey, vd.video, count, vd.day, vd.day.Add(liveWindow), nil)
}
