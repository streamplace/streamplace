package media

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	"stream.place/streamplace/pkg/livehls"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/muxl"
)

// liveWindowSize is how many recent segments per track the in-memory live-HLS
// window keeps — the sliding window served to players. Bounds per-stream
// memory; older segments fall out of the playlist (DVR depth is a later,
// storage-backed feature).
const liveWindowSize = 12

// liveWindowMinDuration is the least media the count window may shrink to.
// Segments are cut at keyframes, so a scene-cut-heavy passage arrives as a
// run of one- or two-frame segments; counting those against the 12 would
// drop whole seconds at once and leave a player a few seconds behind live
// with nothing to fetch (404s — the stall at the same spot every replay).
const liveWindowMinDuration = 10 * time.Second

// liveWindowMinFragment joins signed segments shorter than this into one
// playlist fragment (they concatenate blindly and each starts at a
// keyframe). Serving a scene-cut passage one keyframe per fragment costs a
// player a round trip per 40ms of video; half a second is enough to keep a
// buffer fed and delays the live edge by at most that during the passage.
const liveWindowMinFragment = 500 * time.Millisecond

// liveWindowRetention ages segments out by wall-clock arrival time, independent
// of liveWindowSize. The count window only evicts as new segments push old ones
// out, so when a stream stalls or ends its last segments would otherwise sit in
// the window forever and a retrying player replays them endlessly. With time
// eviction the window empties this long after the last segment, and the window
// is then dropped from the map (so the stream reads as offline). Generous
// enough not to cut a briefly-lagging player.
const liveWindowRetention = 30 * time.Second

// newLiveWindow makes a live-HLS window with the node's window settings.
func newLiveWindow() *livehls.Writer {
	return livehls.NewWriter(livehls.WithWindow(liveWindowSize), livehls.WithMinDuration(liveWindowMinDuration), livehls.WithMinFragment(liveWindowMinFragment), livehls.WithRetention(liveWindowRetention))
}

// GetLiveWindow returns the streamer's live-HLS window, or nil if it has no
// live segments — either none observed yet, or all aged out (a stalled/ended
// stream). In the latter case the window is dropped from the map so it's freed
// and the stream reads as offline; it's recreated if the stream resumes.
func (mm *MediaManager) GetLiveWindow(did string) *livehls.Writer {
	w, _ := mm.LiveWindowState(did)
	return w
}

// LiveWindowState is GetLiveWindow plus whether the window's latest segment
// was published (the stream is live to the public) rather than pre-live, read
// under one lock: a window and a flag fetched separately can straddle the
// stream going public and pair a preview window with the public flag.
func (mm *MediaManager) LiveWindowState(did string) (*livehls.Writer, bool) {
	mm.liveWindowsMut.Lock()
	defer mm.liveWindowsMut.Unlock()
	w := mm.liveWindows[did]
	if w != nil {
		hasSegments, expired := w.Status()
		if expired {
			delete(mm.liveWindows, did)
			delete(mm.liveWindowPublished, did)
			delete(mm.liveWindowLatest, did)
			delete(mm.prelivePlayback, did)
		}
		if !hasSegments {
			return nil, false
		}
	}
	return w, mm.liveWindowPublished[did]
}

// LiveWindowPublished reports whether the streamer's latest windowed segment
// was published (the stream is live to the public) rather than pre-live.
func (mm *MediaManager) LiveWindowPublished(did string) bool {
	mm.liveWindowsMut.Lock()
	defer mm.liveWindowsMut.Unlock()
	return mm.liveWindowPublished[did]
}

// ErrPlaybackStartedElsewhere refuses a pre-live playback session that a
// newer one of the streamer's has replaced.
var ErrPlaybackStartedElsewhere = errors.New("pre-live playback started elsewhere")

// prelivePlay is the one playback a pre-live stream plays to: an owner
// session, and within it the WebRTC connection, if any, that holds it.
type prelivePlay struct{ session, conn string }

// ClaimPrelivePlayback makes session (a TID, so newer sorts later) the
// streamer's one pre-live playback unless a newer one holds it, and reports
// whether it holds it. conn, a time-ordered WebRTC connection ID, must also be
// the session's newest: WebRTC media goes wherever the offer says, so a session
// gets one connection; HLS ("") always answers its session's bound client.
func (mm *MediaManager) ClaimPrelivePlayback(did, session, conn string) bool {
	mm.liveWindowsMut.Lock()
	defer mm.liveWindowsMut.Unlock()
	cur := mm.prelivePlayback[did]
	if session == "" || session < cur.session || (session == cur.session && conn != "" && conn < cur.conn) {
		return false
	}
	if session > cur.session {
		cur = prelivePlay{session: session}
	}
	if conn != "" {
		cur.conn = conn
	}
	if mm.prelivePlayback == nil {
		mm.prelivePlayback = map[string]prelivePlay{}
	}
	mm.prelivePlayback[did] = cur
	return true
}

// feedLiveWindow re-derives the per-track event stream from a stored canonical
// segment and folds it into the streamer's live-HLS window. Called for every
// validated segment — local or replicated — so a node serves live HLS for any
// stream whose segments flow through its ValidateMP4. Best-effort: window
// errors are logged, never fatal to ingest.
//
// Unpublished (pre-live) segments are folded in too, and the window remembers
// whether its latest segment was published. The getLive* handlers keep an
// unpublished window to the streamer's own playback session (see spxrpc's
// getPlaybackSession) — the HLS counterpart of WebRTC's viewer == streamer
// gate — and answer StreamNotLive to everyone else. A window serves one
// visibility for life: the stream going public, or back to preview, starts
// a new one, so a request still holding the old writer never reads bytes of
// the other visibility appended after it was authorized.
type liveWindowFeedQueue struct {
	mu      sync.Mutex
	pending []func()
	running bool
}

type liveWindowRedaction struct {
	fromMs    int64
	toMs      int64
	excise    bool
	replInits map[int64]map[string][]byte
}

// enqueueLiveWindowFeed serializes live-HLS window feeds per streamer off the
// critical path so segments always enter livehls.Writer in distributeSegment order.
func (mm *MediaManager) enqueueLiveWindowFeed(did string, fn func()) {
	mm.liveWindowsMut.Lock()
	if mm.liveWindowQueues == nil {
		mm.liveWindowQueues = map[string]*liveWindowFeedQueue{}
	}
	q := mm.liveWindowQueues[did]
	if q == nil {
		q = &liveWindowFeedQueue{}
		mm.liveWindowQueues[did] = q
	}
	mm.liveWindowsMut.Unlock()

	q.mu.Lock()
	q.pending = append(q.pending, fn)
	if q.running {
		q.mu.Unlock()
		return
	}
	q.running = true
	q.mu.Unlock()

	go func() {
		for {
			q.mu.Lock()
			if len(q.pending) == 0 {
				q.running = false
				q.mu.Unlock()
				return
			}
			next := q.pending[0]
			q.pending[0] = nil
			q.pending = q.pending[1:]
			q.mu.Unlock()
			next()
		}
	}()
}

func (mm *MediaManager) feedLiveWindow(ctx context.Context, did string, segment []byte, start time.Time, published bool) {
	mm.feedLiveWindowInternal(ctx, did, segment, start, published, nil, 0, true)
}

func (mm *MediaManager) feedLiveWindowWithDVR(ctx context.Context, did string, segment []byte, start time.Time, published bool, dvrEnabled *bool, dvrWindowSeconds int64) {
	mm.feedLiveWindowInternal(ctx, did, segment, start, published, dvrEnabled, dvrWindowSeconds, true)
}

func (mm *MediaManager) feedLiveWindowInternal(ctx context.Context, did string, segment []byte, start time.Time, published bool, dvrEnabled *bool, dvrWindowSeconds int64, archived bool) {
	// Segments are fed from concurrent goroutines, so the window's state
	// change and the choice of writer happen under one lock. Nor is arrival
	// order segment order: ignore older segments of the other visibility.
	// An addendum without a timestamp cannot switch an existing window.
	mm.liveWindowsMut.Lock()
	if mm.liveWindows == nil {
		mm.liveWindows = map[string]*livehls.Writer{}
	}
	if mm.liveWindowPublished == nil {
		mm.liveWindowPublished = map[string]bool{}
	}
	if mm.liveWindowLatest == nil {
		mm.liveWindowLatest = map[string]time.Time{}
	}
	w := mm.liveWindows[did]
	flips := published != mm.liveWindowPublished[did]
	if flips && w != nil && (start.IsZero() || start.Before(mm.liveWindowLatest[did])) {
		mm.liveWindowsMut.Unlock()
		log.Debug(ctx, "dropping segment that arrived after the stream changed visibility", "did", did, "start", start, "published", published)
		return
	}
	if w == nil || flips {
		if w == nil {
			w = newLiveWindow()
		} else {
			w = w.Cutover()
		}
		for _, r := range mm.liveWindowRedactions[did] {
			w.RedactRangeWithInits(r.fromMs, r.toMs, r.excise, r.replInits)
		}
		mm.liveWindows[did] = w
	}
	mm.liveWindowPublished[did] = published
	if start.After(mm.liveWindowLatest[did]) {
		mm.liveWindowLatest[did] = start
	}
	mm.liveWindowsMut.Unlock()
	if dvrEnabled != nil && published {
		w.SetDVR(*dvrEnabled, time.Duration(min(dvrWindowSeconds, int64(livehls.MaxDVRWindow/time.Second)))*time.Second)
	}
	eventCh := make(chan *muxl.MuxlEvent, 8)
	errCh := make(chan error, 1)
	go func() {
		err := muxl.RunMuxlUnwrapEvents(ctx, bytes.NewReader(segment), eventCh)
		close(eventCh)
		errCh <- err
	}()
	for ev := range eventCh {
		var obsErr error
		if archived {
			obsErr = w.ObserveAt(ev, start)
		} else {
			obsErr = w.ObserveUnarchivedAt(ev, start)
		}
		if obsErr != nil {
			log.Error(ctx, "live-hls: window observe failed", "streamer", did, "error", obsErr)
		}
	}
	if err := <-errCh; err != nil {
		log.Error(ctx, "live-hls: window feed failed", "streamer", did, "error", err)
	}
}

// RedactLiveWindow excises or cache-busts segments in streamer's active live-HLS window
// and remembers the range so queued or transcoded feeds cannot re-insert redacted media.
func (mm *MediaManager) RedactLiveWindow(did string, fromMs, toMs int64, excise bool) int {
	return mm.RedactLiveWindowWithInits(did, fromMs, toMs, excise, nil)
}

// RedactLiveWindowWithInits behaves like RedactLiveWindow and attaches replacement per-track
// init segments for non-excise track redactions so DVR HLS pairs rewritten fragments with
// their new decoder setup.
func (mm *MediaManager) RedactLiveWindowWithInits(did string, fromMs, toMs int64, excise bool, replInits map[int64]map[string][]byte) int {
	mm.liveWindowsMut.Lock()
	if mm.liveWindowRedactions == nil {
		mm.liveWindowRedactions = map[string][]liveWindowRedaction{}
	}
	cutoffMs := time.Now().Add(-24 * time.Hour).UnixMilli()
	kept := mm.liveWindowRedactions[did][:0]
	for _, r := range mm.liveWindowRedactions[did] {
		if r.toMs >= cutoffMs {
			kept = append(kept, r)
		}
	}
	mm.liveWindowRedactions[did] = append(kept, liveWindowRedaction{
		fromMs:    fromMs,
		toMs:      toMs,
		excise:    excise,
		replInits: replInits,
	})
	w := mm.liveWindows[did]
	mm.liveWindowsMut.Unlock()
	if w == nil {
		return 0
	}
	return w.RedactRangeWithInits(fromMs, toMs, excise, replInits)
}

// FeedLiveRenditions folds an addendum of signed rendition tracks (see
// MintVideoRenditions) into the streamer's live-HLS window. Each rendition
// is its own track there — a variant in the master playlist — with its
// own media sequence, so an addendum arriving a beat after its source
// segment (the transcoder's round trip) is fine. start is the source
// segment's start time (zero when unknown): a pre-live addendum that lands
// after the stream went public is dropped like its source would be.
func (mm *MediaManager) FeedLiveRenditions(ctx context.Context, did string, addendum []byte, start time.Time, published bool) {
	if len(addendum) == 0 {
		return
	}
	mm.feedLiveWindowInternal(ctx, did, addendum, start, published, nil, 0, false)
}

// LiveRenditionNames lists the renditions the streamer's live window
// currently carries besides the source, highest first, named the way the
// player and the transcode profiles name them ("720p"): what a viewer of
// this node can actually pick, whether the streamer sent them alongside
// the source, the node transcoded them or received them from the origin.
// Empty when the stream has no window or no renditions yet.
func (mm *MediaManager) LiveRenditionNames(did string) []string {
	w := mm.GetLiveWindow(did)
	if w == nil {
		return nil
	}
	return renditionNames(w.VideoTracks())
}

// recording reports whether the stream is being recorded where this node can
// read it: past its own buffer, that is all it can rewind to.
func (mm *MediaManager) recording(ctx context.Context, did string) bool {
	if mm.RecordedSince == nil {
		return false
	}
	ok, err := mm.RecordedSince(ctx, did, time.Now().Add(-segmentBufferWindow))
	if err != nil {
		log.Warn(ctx, "can't tell whether the stream is recorded, going on as if it is", "streamer", did, "error", err)
		return true
	}
	return ok
}

// LiveDVRStart is the time of the oldest footage of the public stream viewers
// can rewind to here, or zero when they can't.
func (mm *MediaManager) LiveDVRStart(did string) time.Time {
	w, published := mm.LiveWindowState(did)
	if w == nil || !published {
		return time.Time{}
	}
	return w.DVRStart()
}

// RenditionName is the name a rendition of these dimensions goes by
// ("720p"): the ladder's name, which is the short edge, so a portrait
// source's 360×640 rendition is "360p" wherever it is generated,
// advertised or requested.
func RenditionName(width, height uint32) string {
	return fmt.Sprintf("%dp", renditionEdge(width, height))
}

func renditionEdge(width, height uint32) uint32 {
	if width > 0 && width < height {
		return width
	}
	return height
}

// renditionNames names the video tracks, highest first, once per name, but
// for the source's: the first track, whose fallbacks in other codecs go by
// its name. A name needs an H.264 track, as WebRTC plays a name only then
// (see bus.PacketizedSegment.Renditions).
func renditionNames(tracks []livehls.VideoTrack) []string {
	type named struct {
		id   uint64
		edge uint32
		name string
		h264 bool
	}
	var rs []named
	for _, t := range tracks {
		id, err := strconv.ParseUint(t.ID, 10, 32)
		if err != nil || t.Height == 0 {
			continue
		}
		c, _ := VideoCodecForCatalog(t.Codec)
		rs = append(rs, named{id: id, edge: renditionEdge(t.Width, t.Height), name: RenditionName(t.Width, t.Height), h264: c.Name == VideoH264.Name})
	}
	if len(rs) == 0 {
		return nil
	}
	source := slices.MinFunc(rs, func(a, b named) int { return cmp.Compare(a.id, b.id) }).name
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].edge > rs[j].edge })
	var names []string
	for _, r := range rs {
		if r.h264 && r.name != source && !slices.Contains(names, r.name) {
			names = append(names, r.name)
		}
	}
	return names
}
