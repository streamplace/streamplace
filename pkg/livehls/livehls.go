// Package livehls is the in-memory "muxl HLS for livestreams" window: it turns
// the muxl event stream (init + canonical segments) into a sliding window of
// recent segments held in memory, plus the HLS playlists that address them.
//
// Nothing is written to the filesystem. The canonical .m4s segments are the
// durable unit (archived elsewhere, by ValidateMP4); this window only keeps
// the most recent few for live playback and serves them straight from RAM:
//
//   - per-track init segment (ftyp+moov) — the EXT-X-MAP target
//   - a windowed ring of recent canonical segments, addressed by a monotonic
//     media-sequence number
//
// The segment bytes are appended verbatim, so any C2PA/S2PA signature over a
// segment is preserved and a player fetches exactly what was signed. Playback
// is plain fMP4 HLS — EXT-X-MAP for the init plus one URI per segment — with
// an advancing EXT-X-MEDIA-SEQUENCE and no EXT-X-ENDLIST until
// [Writer.Finalize] (which turns the live playlist into a VOD playlist).
//
// Typical use, driven off the muxl event stream a stream's segments arrive on
// (locally signed or replicated from another node):
//
//	w := livehls.NewWriter(livehls.WithWindow(6))
//	w.Observe(initEvent)
//	for ev := range segmentEvents {
//	    w.Observe(ev)
//	}
//	// serve w.MasterPlaylist(...), w.MediaPlaylist(...), w.InitSegment(tid),
//	// w.SegmentData(tid, seq) over HTTP.
package livehls

import (
	"bytes"
	"fmt"
	"math"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"stream.place/streamplace/pkg/muxl"
)

// Segment is one canonical segment held in the live window: a track's
// verbatim [c2pa?][muxl][moof][mdat] bytes plus the timing the playlist needs.
type Segment struct {
	// Seq is the monotonic media-sequence number, assigned in arrival order
	// and never reused — the value a player addresses the segment by and the
	// basis for EXT-X-MEDIA-SEQUENCE.
	Seq           uint64
	DurationTicks uint64
	SampleCount   uint32
	// Start is the segment's wall-clock start time (the segment record's
	// startTime), or the zero time when the feeder did not know it (see
	// [Writer.ObserveAt]). Of a joined fragment, the start of its first piece.
	Start time.Time
	// FirstDecode is the tfdt (baseMediaDecodeTime, in the track timescale)
	// of the segment's first sample.
	FirstDecode uint64
	data        []byte
	byteSize    int
	// SourceStarts records the wall-clock start times (Unix ms) of the signed
	// canonical segments joined into this fragment, so older DVR segments whose
	// in-memory data was pruned can be served on demand from storage.
	SourceStarts []int64
	// Discontinuity flags a timeline jump before this fragment (e.g. excised segments).
	Discontinuity bool
	// Rev increments when a segment's track bytes are rewritten in-place by redaction.
	Rev     uint32
	initIdx int
	// addedAt is the wall-clock time the segment was observed; segments older
	// than the Writer's retention are evicted so a stalled/ended stream's
	// window empties instead of a player replaying it forever.
	addedAt time.Time
	// open is a fragment still being assembled from signed segments (see
	// WithMinFragment); it is not advertised or served until it closes.
	open bool
	// pieces is how many signed segments the fragment is made of.
	pieces int
}

// Size is the segment's byte length.
func (s Segment) Size() int {
	if len(s.data) > 0 {
		return len(s.data)
	}
	return s.byteSize
}

// Track is the per-track config plus its (windowed) in-memory segments.
type Track struct {
	Type       string
	Codec      string
	Timescale  uint32
	Width      uint32
	Height     uint32
	Channels   uint32
	SampleRate uint32
	// Group is an audio track's alternateGroup: tracks sharing one carry the
	// same sound in different codecs, and the lowest group is the full mix
	// (0 when the stream doesn't distinguish its audio). Higher groups are
	// stems for WebRTC viewers; HLS plays the full mix only.
	Group uint32

	Segments []Segment

	// init is the latest per-track ftyp+moov (EXT-X-MAP target); inits retains
	// distinct revisions observed on the track so older DVR segments always pair
	// with the ftyp+moov (e.g. avcC SPS/PPS) they were muxed with.
	init                 []byte
	inits                [][]byte
	curInit              int
	lastTFDT             uint64
	lastDur              uint64
	tfdtSeen             bool
	nextSeq              uint64
	discontinuitySeq     int
	pendingDiscontinuity bool
	archived             bool
}

// MaxDVRWindow is the furthest back any live stream can be rewound.
const MaxDVRWindow = 24 * time.Hour

// Writer assembles an in-memory live HLS window from the muxl event stream.
// Safe for concurrent Observe and read/serve.
type Writer struct {
	mu          sync.Mutex
	tracks      map[string]*Track
	order       []string // track ids, sorted
	firstSeq    uint64   // starting sequence for a track first seen in this window
	lastArrival time.Time
	finished    bool
	sealed      bool
	// epoch is the start time of the first segment observed with a start time:
	// the zero of the subtitle rendition's cue timeline (see SubtitleWindow).
	epoch      time.Time
	dvrActive  bool
	dvrEnabled bool
	dvrWindow  time.Duration
	redacted   []redactedRange
	writerConfig
}

type redactedRange struct {
	fromMs     int64
	toMs       int64
	excise     bool
	trackInits map[string][]byte
}

type writerConfig struct {
	window    int           // segments advertised per track; 0 = all retained
	minDur    time.Duration // advertised media duration floor; 0 = count only
	minFrag   time.Duration // minimum fragment duration; 0 = don't join segments
	retention time.Duration // max segment age; 0 = keep 2×window instead
	now       func() time.Time
}

// Option configures a Writer.
type Option func(*Writer)

// WithWindow advertises the newest n segments per track in the media
// playlist (a sliding window), advancing EXT-X-MEDIA-SEQUENCE as older ones
// leave it. Segments that have left the playlist stay fetchable until they
// age out (WithRetention; without one, until 2n segments are held): RFC
// 8216 §6.2.2 wants a segment served for its own duration plus the
// playlist's after its URI is removed, and a player that is a little behind
// otherwise finds the oldest listed segment gone the moment a new one
// arrives. n <= 0 advertises everything retained (an "event"/VOD-style
// window — unbounded memory, avoid for 24/7 streams).
func WithWindow(n int) Option {
	return func(w *Writer) { w.window = n }
}

// WithMinFragment joins signed segments into playlist fragments of at least
// d: a segment shorter than d opens a fragment that the following segments
// are appended to until it spans d, and only then is it advertised. Canonical
// segments concatenate blindly (no container header) and every one starts
// at a keyframe, so the join is a plain byte append and the fragment stays
// independent. The point is a passage the encoder keyframes every few
// frames: served one segment per keyframe it costs a player a round trip
// per 40ms of video, which no buffer survives. Latency cost: a fragment is
// held back until it spans d, so at most d during such a passage and nothing
// otherwise. d <= 0 advertises every segment as it comes.
func WithMinFragment(d time.Duration) Option {
	return func(w *Writer) { w.minFrag = d }
}

// WithMinDuration keeps the count window from shrinking below d of media:
// a segment is only evicted by count while the rest still spans at least
// d. Segments are cut at keyframes, and an encoder that puts a keyframe on
// every scene cut can hand over a run of one- and two-frame segments; with
// a count-only window that run evicts whole seconds of the stream in a
// moment, and a player a few seconds behind live finds its next segment
// gone (404) — the stall at "the same part of the video" every time. Time
// eviction (WithRetention) is unaffected. Needs the track's timescale (from
// the catalog); until it's known the count alone applies.
func WithMinDuration(d time.Duration) Option {
	return func(w *Writer) { w.minDur = d }
}

// WithRetention evicts segments older than d (by wall-clock arrival time),
// independent of the count window. Unlike the count window — which only evicts
// when new segments arrive — this is also applied on reads, so a stalled or
// ended stream's segments age out and its window empties rather than a player
// replaying the last few forever. d <= 0 disables time eviction.
func WithRetention(d time.Duration) Option {
	return func(w *Writer) { w.retention = d }
}

// NewWriter returns an empty in-memory live HLS window.
func NewWriter(opts ...Option) *Writer {
	w := &Writer{tracks: map[string]*Track{}, writerConfig: writerConfig{now: time.Now}}
	for _, opt := range opts {
		opt(w)
	}
	w.lastArrival = w.now()
	return w
}

// Cutover seals the old window for existing readers. Only its configuration
// and next media sequence are carried over, never its segments or init data.
func (w *Writer) Cutover() *Writer {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.sealed = true
	firstSeq := w.firstSeq
	for _, t := range w.tracks {
		firstSeq = max(firstSeq, t.nextSeq)
	}
	copiedRedacted := make([]redactedRange, len(w.redacted))
	for i, r := range w.redacted {
		copiedRedacted[i] = redactedRange{
			fromMs:     r.fromMs,
			toMs:       r.toMs,
			excise:     r.excise,
			trackInits: cloneTrackInits(r.trackInits),
		}
	}
	return &Writer{
		tracks:       map[string]*Track{},
		firstSeq:     firstSeq,
		lastArrival:  w.now(),
		epoch:        w.epoch,
		dvrActive:    w.dvrActive,
		dvrEnabled:   w.dvrEnabled,
		dvrWindow:    w.dvrWindow,
		redacted:     copiedRedacted,
		writerConfig: w.writerConfig,
	}
}

// SetDVR updates whether this live window serves a DVR rewind playlist and its max rewind window.
// A dvrWindow of zero or less, or over MaxDVRWindow, means MaxDVRWindow.
func (w *Writer) SetDVR(enabled bool, dvrWindow time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.dvrActive = true
	w.dvrEnabled = enabled
	if dvrWindow <= 0 || dvrWindow > MaxDVRWindow {
		dvrWindow = MaxDVRWindow
	}
	w.dvrWindow = dvrWindow
	w.evictExpired(w.now())
}

// DVREnabled reports whether DVR rewind is currently enabled on this window.
func (w *Writer) DVREnabled() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.dvrActive && w.dvrEnabled
}

// DVRStart is the start time of the oldest footage every rewindable track
// lists, or zero when there is none.
func (w *Writer) DVRStart() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	var start int64
	for _, t := range w.tracks {
		if !w.trackDVR(t) {
			continue
		}
		if segs := w.advertised(t); len(segs) > 0 && len(segs[0].SourceStarts) > 0 {
			start = max(start, segs[0].SourceStarts[0])
		}
	}
	if start == 0 {
		return time.Time{}
	}
	return time.UnixMilli(start)
}

// Observe folds one muxl event into the window. An "init" event supplies the
// per-track init segments and catalog; "segment"/"signed-segment" events
// append each track's canonical-segment bytes (copied — the caller may reuse
// its buffer) and evict beyond the window.
func (w *Writer) Observe(ev *muxl.MuxlEvent) error {
	return w.observe(ev, time.Time{}, true)
}

// ObserveAt is Observe with the wall-clock start time of a segment event's
// segment (the segment record's startTime). It anchors the live subtitle
// rendition (see [Writer.SubtitleWindow]) to the media timeline, and finds DVR
// segments in storage once their in-memory bytes age out. The zero time means
// unknown, and a window fed no start times offers no subtitles.
func (w *Writer) ObserveAt(ev *muxl.MuxlEvent, start time.Time) error {
	return w.observe(ev, start, true)
}

// ObserveUnarchived folds non-archived rendition addenda (e.g. live transcoded qualities)
// into the live sliding window without advertising them in storage-backed DVR rewind.
func (w *Writer) ObserveUnarchived(ev *muxl.MuxlEvent) error {
	return w.observe(ev, time.Time{}, false)
}

// ObserveUnarchivedAt is ObserveUnarchived with the source segment's media start time,
// allowing RedactRange to purge matching transcoded rendition fragments immediately.
func (w *Writer) ObserveUnarchivedAt(ev *muxl.MuxlEvent, start time.Time) error {
	return w.observe(ev, start, false)
}

func (w *Writer) observe(ev *muxl.MuxlEvent, start time.Time, archived bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.sealed {
		return nil
	}

	switch ev.Type {
	case "init":
		for tid, initBytes := range ev.TrackInits {
			t := w.track(tid)
			cp := append([]byte(nil), initBytes...)
			t.init = cp
			idx := t.ensureInit(cp)
			if n := len(t.Segments); n > 0 && idx != t.curInit && t.Segments[n-1].open {
				t.Segments[n-1].open = false
			}
			t.curInit = idx
			if archived {
				t.archived = true
			}
		}
		if ev.Catalog != nil {
			w.applyCatalog(ev.Catalog)
		}

	case "segment", "signed-segment":
		now := w.now()
		if w.epoch.IsZero() {
			w.epoch = start
		}
		w.lastArrival = now
		hasStart := !start.IsZero()
		startMs := start.UnixMilli()
		var isRedacted, isExcised bool
		var replInits map[string][]byte
		if hasStart {
			isRedacted, isExcised, replInits = w.redactionFor(startMs)
		}
		for _, tid := range sortedKeys(ev.Tracks) {
			t := w.track(tid)
			if archived {
				t.archived = true
			}
			// Reject late canonical or rendition feeds for excised ranges, and any
			// unarchived rendition feed whose source timestamp was redacted.
			if isRedacted && (isExcised || !t.archived) {
				if n := len(t.Segments); n > 0 {
					if t.Segments[n-1].open {
						t.Segments[n-1].open = false
					}
					t.pendingDiscontinuity = true
				}
				continue
			}
			segInitIdx := t.curInit
			if isRedacted && len(replInits[tid]) > 0 {
				segInitIdx = t.ensureInit(replInits[tid])
			}
			chunk := ev.Tracks[tid]
			disc := t.pendingDiscontinuity
			t.pendingDiscontinuity = false
			if tfdt, ok := muxl.FirstTFDT(chunk); ok {
				if t.tfdtSeen {
					expected := t.lastTFDT + t.lastDur
					tolerance := max(t.lastDur/2, uint64(t.Timescale))
					if tolerance == 0 {
						tolerance = 1
					}
					if tfdt < t.lastTFDT || (t.lastDur > 0 && (tfdt+tolerance < expected || tfdt > expected+tolerance)) {
						disc = true
					}
				}
				t.lastTFDT = tfdt
				t.lastDur = ev.Durations[tid]
				t.tfdtSeen = true
			}
			if n := len(t.Segments); n > 0 && t.Segments[n-1].open && (disc || t.Segments[n-1].initIdx != segInitIdx) {
				t.Segments[n-1].open = false
			}
			if n := len(t.Segments); n > 0 && t.Segments[n-1].open {
				// Grow the open fragment; it closes once it spans minFrag.
				f := &t.Segments[n-1]
				f.DurationTicks += ev.Durations[tid]
				f.SampleCount += ev.SampleCounts[tid]
				if isRedacted {
					f.data = nil
					f.Rev++
				} else if f.data != nil {
					f.data = append(f.data, chunk...)
				}
				if hasStart {
					f.SourceStarts = append(f.SourceStarts, startMs)
				}
				f.pieces++
				f.open = w.minFrag > 0 && f.seconds(t.Timescale) < w.minFrag.Seconds()
				continue
			}
			var starts []int64
			if hasStart {
				starts = []int64{startMs}
			}
			var segData []byte
			var segRev uint32
			if isRedacted {
				segRev = 1
			} else {
				segData = append([]byte(nil), chunk...)
			}
			seg := Segment{
				Seq:           t.nextSeq,
				DurationTicks: ev.Durations[tid],
				SampleCount:   ev.SampleCounts[tid],
				Start:         start,
				FirstDecode:   firstDecode(ev, tid),
				data:          segData,
				byteSize:      len(chunk),
				SourceStarts:  starts,
				Discontinuity: disc && len(t.Segments) > 0,
				Rev:           segRev,
				initIdx:       segInitIdx,
				addedAt:       now,
				pieces:        1,
			}
			// A timescale is needed to measure it; until the catalog has
			// arrived every segment stands alone.
			seg.open = w.minFrag > 0 && t.Timescale > 0 && seg.seconds(t.Timescale) < w.minFrag.Seconds()
			t.Segments = append(t.Segments, seg)
			t.nextSeq++
			if (!w.trackDVR(t)) && w.retention <= 0 && w.window > 0 {
				// No time-based retention: hold a window's worth of grace
				// behind the advertised playlist, then let go.
				if first, _ := w.advertisedRange(t); first > w.window {
					drop := first - w.window
					w.dropLeading(t, drop)
				}
			}
		}
		w.evictExpired(now)

	default:
		return fmt.Errorf("livehls: unexpected event type %q", ev.Type)
	}
	return nil
}

func (w *Writer) dropLeading(t *Track, drop int) {
	if drop <= 0 {
		return
	}
	if drop > len(t.Segments) {
		drop = len(t.Segments)
	}
	for i := 0; i < drop; i++ {
		if t.Segments[i].Discontinuity {
			t.discontinuitySeq++
		}
	}
	t.Segments = append(t.Segments[:0:0], t.Segments[drop:]...)
	if len(t.Segments) > 0 && t.Segments[0].Discontinuity {
		t.Segments[0].Discontinuity = false
		t.discontinuitySeq++
	}
}

func (w *Writer) trackDVR(t *Track) bool {
	return w.dvrActive && w.dvrEnabled && t.archived
}

// evictExpired drops segments older than the retention window (leading entries,
// since they're in arrival order). Caller holds w.mu. No-op when retention is
// unset. Called both on Observe and on reads so a stalled stream — which sends
// no more events to trigger Observe — still ages out and empties.
func (w *Writer) evictExpired(now time.Time) {
	if w.dvrActive && w.dvrEnabled {
		// If the stream itself stalled/ended past w.retention, drop everything so
		// Status() reports expired and the stream reads as offline.
		if w.retention > 0 && now.Sub(w.lastArrival) >= w.retention {
			for _, t := range w.tracks {
				w.dropLeading(t, len(t.Segments))
			}
			return
		}
		keepInRAM := 24
		if w.window > 0 && 2*w.window > keepInRAM {
			keepInRAM = 2 * w.window
		}
		for _, t := range w.tracks {
			if !t.archived {
				if w.retention > 0 {
					cutoff := now.Add(-w.retention)
					drop := 0
					for drop < len(t.Segments) && t.Segments[drop].addedAt.Before(cutoff) {
						drop++
					}
					if drop > 0 {
						w.dropLeading(t, drop)
					}
				}
				continue
			}
			dvrCutoff := now.Add(-w.dvrWindow)
			dvrCutoffMs := dvrCutoff.UnixMilli()
			drop := 0
			for drop < len(t.Segments) {
				s := &t.Segments[drop]
				expired := s.addedAt.Before(dvrCutoff)
				if len(s.SourceStarts) > 0 {
					expired = s.SourceStarts[len(s.SourceStarts)-1] < dvrCutoffMs && s.addedAt.Before(dvrCutoff)
				}
				if !expired {
					break
				}
				drop++
			}
			w.dropLeading(t, drop)
			// Newest first: everything behind a pruned segment is pruned.
			for i := len(t.Segments) - keepInRAM - 1; i >= 0; i-- {
				if len(t.Segments[i].SourceStarts) == 0 {
					continue
				}
				if t.Segments[i].data == nil {
					break
				}
				t.Segments[i].data = nil
			}
		}
		return
	}
	if w.retention <= 0 {
		return
	}
	cutoff := now.Add(-w.retention)
	for _, t := range w.tracks {
		drop := 0
		for drop < len(t.Segments) && t.Segments[drop].addedAt.Before(cutoff) {
			drop++
		}
		if drop > 0 {
			w.dropLeading(t, drop)
		}
	}
}

// Status reports whether the window holds segments, and whether an empty
// window has aged out. A new window is kept while its first feed is in flight.
func (w *Writer) Status() (hasSegments, expired bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	w.evictExpired(now)
	for _, t := range w.tracks {
		if len(t.Segments) > 0 {
			return true, false
		}
	}
	return false, w.retention > 0 && now.Sub(w.lastArrival) >= w.retention
}

// advertised is the slice of a track's retained segments the media playlist
// lists: closed fragments only, the newest `window` of them, extended back
// as far as needed to span minDur. Caller holds w.mu.
func (w *Writer) advertised(t *Track) []Segment {
	start, end := w.advertisedRange(t)
	return t.Segments[start:end]
}

// advertisedRange is advertised as indexes into t.Segments. Caller holds w.mu.
func (w *Writer) advertisedRange(t *Track) (start, end int) {
	end = len(t.Segments)
	for end > 0 && t.Segments[end-1].open {
		end--
	}
	if w.trackDVR(t) || w.window <= 0 || end <= w.window {
		return 0, end
	}
	start = end - w.window
	if w.minDur > 0 && t.Timescale > 0 {
		span := 0.0
		for i := end - 1; i >= 0; i-- {
			span += t.Segments[i].seconds(t.Timescale)
			if span >= w.minDur.Seconds() {
				if i < start {
					start = i
				}
				break
			}
			if i == 0 {
				start = 0
			}
		}
	}
	return start, end
}

// Finalize marks the stream complete; subsequent media playlists carry
// EXT-X-ENDLIST and the VOD playlist type. A fragment still open is closed
// as it is — the tail of the stream, however short, is worth serving.
func (w *Writer) Finalize() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.finished = true
	for _, t := range w.tracks {
		if n := len(t.Segments); n > 0 {
			t.Segments[n-1].open = false
		}
	}
}

// TrackIDs returns the known track ids in sorted order.
func (w *Writer) TrackIDs() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.order...)
}

// VideoTrack describes one video track of the window: a variant of the
// master playlist.
type VideoTrack struct {
	ID     string
	Codec  string
	Width  uint32
	Height uint32
}

// VideoTracks lists the window's video tracks in master-playlist order.
func (w *Writer) VideoTracks() []VideoTrack {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []VideoTrack
	for _, tid := range w.order {
		t := w.tracks[tid]
		if t == nil || t.Type != "video" {
			continue
		}
		out = append(out, VideoTrack{ID: tid, Codec: t.Codec, Width: t.Width, Height: t.Height})
	}
	return out
}

// Track returns a snapshot of the track's current windowed segments (segment
// byte payloads are shared, not copied), or nil if unknown.
func (w *Writer) Track(trackID string) *Track {
	w.mu.Lock()
	defer w.mu.Unlock()
	t := w.tracks[trackID]
	if t == nil {
		return nil
	}
	cp := *t
	cp.Segments = append([]Segment(nil), w.advertised(t)...)
	cp.init = nil
	return &cp
}

// InitSegment returns the latest per-track init (ftyp+moov) bytes — the EXT-X-MAP
// target — or nil if unknown.
func (w *Writer) InitSegment(trackID string) []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	if t := w.tracks[trackID]; t != nil {
		return t.init
	}
	return nil
}

// InitSegmentRev returns a specific init revision for trackID, or nil if out of range.
func (w *Writer) InitSegmentRev(trackID string, rev int) []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	t := w.tracks[trackID]
	if t == nil || rev < 0 || rev >= len(t.inits) {
		return nil
	}
	return t.inits[rev]
}

// SegmentData returns the bytes of the segment with media-sequence seq for
// trackID, or nil if it's unknown, still being assembled, or has aged out.
// Segments that have left the playlist but not aged out are still served
// (see WithWindow).
func (w *Writer) SegmentData(trackID string, seq uint64) []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.evictExpired(w.now())
	t := w.tracks[trackID]
	if t == nil {
		return nil
	}
	for _, s := range t.Segments {
		if s.Seq == seq && !s.open {
			return s.data
		}
	}
	return nil
}

// SegmentSources returns the canonical segment start timestamps (Unix ms) backing
// media-sequence seq on trackID when the segment is part of the window, or nil if unknown/aged out.
func (w *Writer) SegmentSources(trackID string, seq uint64) []int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.evictExpired(w.now())
	t := w.tracks[trackID]
	if t == nil || !t.archived {
		return nil
	}
	for _, s := range t.Segments {
		if s.Seq == seq && !s.open {
			return append([]int64(nil), s.SourceStarts...)
		}
	}
	return nil
}

// RedactRange excises (when excise is true or on unarchived rendition tracks) or cache-busts
// in-memory bytes (when excise is false on archived tracks) for fragments overlapping [fromMs, toMs].
func (w *Writer) RedactRange(fromMs, toMs int64, excise bool) int {
	return w.RedactRangeWithInits(fromMs, toMs, excise, nil)
}

// RedactRangeWithInits behaves like RedactRange and, for non-excise track redactions,
// attaches any replacement per-track init segments (keyed by sourceStartMs -> trackID -> init)
// so rewritten fragments serve their matching EXT-X-MAP decoder setup.
func (w *Writer) RedactRangeWithInits(fromMs, toMs int64, excise bool, replInits map[int64]map[string][]byte) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	fallbackInits := latestReplacementInits(replInits)
	w.recordRedaction(fromMs, toMs, excise, fallbackInits)
	touched := 0
	for tid, t := range w.tracks {
		if !excise && t.archived {
			for i := range t.Segments {
				if overlapsRange(t.Segments[i].SourceStarts, fromMs, toMs) {
					t.Segments[i].data = nil
					t.Segments[i].Rev++
					if replInit := replacementInitForSegment(t.Segments[i].SourceStarts, tid, replInits, fallbackInits); len(replInit) > 0 {
						t.Segments[i].initIdx = t.ensureInit(replInit)
					}
					touched++
				}
			}
			continue
		}
		kept := t.Segments[:0]
		cutPrev := false
		cutAfterKept := false
		for _, s := range t.Segments {
			matches := overlapsRange(s.SourceStarts, fromMs, toMs) || (!t.archived && len(s.SourceStarts) == 0)
			if matches {
				if s.Discontinuity && len(kept) == 0 {
					t.discontinuitySeq++
				}
				if len(kept) > 0 {
					cutAfterKept = true
				}
				cutPrev = true
				touched++
				continue
			}
			if cutPrev {
				if len(kept) == 0 {
					t.discontinuitySeq++
				} else {
					s.Discontinuity = true
				}
				cutPrev = false
			}
			kept = append(kept, s)
		}
		if cutPrev && len(kept) > 0 {
			t.pendingDiscontinuity = true
		}
		if cutAfterKept && len(kept) > 0 {
			// Excising a non-leading fragment would leave a gap in surviving Seq numbers
			// while HLS numbers playlist entries consecutively from EXT-X-MEDIA-SEQUENCE.
			// Advance onto a fresh consecutive sequence range starting at nextSeq.
			base := t.nextSeq
			for i := range kept {
				kept[i].Seq = base + uint64(i)
			}
			t.nextSeq = base + uint64(len(kept))
		}
		t.Segments = kept
	}
	return touched
}

func (t *Track) ensureInit(initBytes []byte) int {
	for i, prev := range t.inits {
		if bytes.Equal(prev, initBytes) {
			return i
		}
	}
	idx := len(t.inits)
	t.inits = append(t.inits, append([]byte(nil), initBytes...))
	return idx
}

func cloneTrackInits(in map[string][]byte) map[string][]byte {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string][]byte, len(in))
	for k, v := range in {
		if len(v) > 0 {
			out[k] = append([]byte(nil), v...)
		}
	}
	return out
}

func latestReplacementInits(byStart map[int64]map[string][]byte) map[string][]byte {
	if len(byStart) == 0 {
		return nil
	}
	var bestKey int64
	first := true
	for k, m := range byStart {
		if len(m) == 0 {
			continue
		}
		if first || k > bestKey {
			bestKey = k
			first = false
		}
	}
	if first {
		return nil
	}
	return cloneTrackInits(byStart[bestKey])
}

func replacementInitForSegment(starts []int64, tid string, byStart map[int64]map[string][]byte, fallback map[string][]byte) []byte {
	for _, ms := range starts {
		if m := byStart[ms]; len(m[tid]) > 0 {
			return m[tid]
		}
	}
	return fallback[tid]
}

func (w *Writer) recordRedaction(fromMs, toMs int64, excise bool, trackInits map[string][]byte) {
	for i, r := range w.redacted {
		if r.fromMs == fromMs && r.toMs == toMs && r.excise == excise {
			if len(trackInits) > 0 {
				w.redacted[i].trackInits = cloneTrackInits(trackInits)
			}
			return
		}
	}
	w.redacted = append(w.redacted, redactedRange{
		fromMs:     fromMs,
		toMs:       toMs,
		excise:     excise,
		trackInits: cloneTrackInits(trackInits),
	})
}

func (w *Writer) redactionFor(startMs int64) (redacted, excise bool, trackInits map[string][]byte) {
	for _, r := range w.redacted {
		if startMs >= r.fromMs && startMs <= r.toMs {
			redacted = true
			if r.excise {
				return true, true, nil
			}
			if len(r.trackInits) > 0 {
				trackInits = r.trackInits
			}
		}
	}
	return redacted, false, trackInits
}

func overlapsRange(starts []int64, fromMs, toMs int64) bool {
	for _, ms := range starts {
		if ms >= fromMs && ms <= toMs {
			return true
		}
	}
	return false
}

// PrimaryAudioTrackID returns the track ID of the primary audio track,
// preferring AAC (broadest HLS support) over other codecs. Returns ""
// if no audio track exists. The selection mirrors MasterPlaylist's logic.
func (w *Writer) PrimaryAudioTrackID() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.primaryAudio()
}

// mainAudioTracks lists the full mix's audio tracks (the lowest Group), in
// order. Caller holds w.mu.
func (w *Writer) mainAudioTracks() []string {
	var main []string
	var group uint32
	for _, tid := range w.order {
		t := w.tracks[tid]
		if t == nil || t.Type != "audio" {
			continue
		}
		switch {
		case len(main) == 0 || t.Group < group:
			main, group = []string{tid}, t.Group
		case t.Group == group:
			main = append(main, tid)
		}
	}
	return main
}

// primaryAudio picks the default audio rendition from the full mix: AAC
// (broadest HLS support — Safari has no Opus), else the first track. A
// segment may carry both after codec completion. "" without audio. Caller
// holds w.mu.
func (w *Writer) primaryAudio() string {
	main := w.mainAudioTracks()
	for _, tid := range main {
		if strings.HasPrefix(w.tracks[tid].Codec, "mp4a") {
			return tid
		}
	}
	if len(main) > 0 {
		return main[0]
	}
	return ""
}

// MediaPlaylist renders the live HLS media playlist for trackID. initURL is
// the EXT-X-MAP target (the per-track init); segURI maps a segment's
// media-sequence number to its URI. Returns "" for an unknown track.
func (w *Writer) MediaPlaylist(trackID, initURL string, segURI func(seq uint64) string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.evictExpired(w.now())
	t := w.tracks[trackID]
	if t == nil {
		return ""
	}

	segs := w.advertised(t)
	maxDur := 0.0
	for _, s := range segs {
		if d := s.seconds(t.Timescale); d > maxDur {
			maxDur = d
		}
	}
	target := int(math.Ceil(maxDur))
	if target < 1 {
		target = 1
	}
	mediaSeq := t.nextSeq
	if len(segs) > 0 {
		mediaSeq = segs[0].Seq
	} else if len(t.Segments) > 0 {
		mediaSeq = t.Segments[0].Seq // the first fragment is still open
	}

	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:7\n")
	fmt.Fprintf(&b, "#EXT-X-TARGETDURATION:%d\n", target)
	fmt.Fprintf(&b, "#EXT-X-MEDIA-SEQUENCE:%d\n", mediaSeq)
	if t.discontinuitySeq > 0 {
		fmt.Fprintf(&b, "#EXT-X-DISCONTINUITY-SEQUENCE:%d\n", t.discontinuitySeq)
	}
	b.WriteString("#EXT-X-INDEPENDENT-SEGMENTS\n")
	if w.finished {
		b.WriteString("#EXT-X-PLAYLIST-TYPE:VOD\n")
	} else if w.trackDVR(t) {
		var totalDur float64
		for _, s := range segs {
			totalDur += s.seconds(t.Timescale)
		}
		if totalDur > float64(3*target) {
			startOffset := math.Max(6.0, float64(3*target))
			fmt.Fprintf(&b, "#EXT-X-START:TIME-OFFSET=-%.1f\n", startOffset)
		}
	}
	mapURL := func(idx int) string {
		if len(t.inits) <= 1 {
			return initURL
		}
		revTag := fmt.Sprintf("init-%d", idx)
		if strings.Contains(initURL, "seg=init") {
			return strings.Replace(initURL, "seg=init", "seg="+revTag, 1)
		}
		if ext := path.Ext(initURL); ext != "" {
			return strings.TrimSuffix(initURL, ext) + fmt.Sprintf("-%d%s", idx, ext)
		}
		return fmt.Sprintf("%s-%d", initURL, idx)
	}
	firstInit := t.curInit
	if len(segs) > 0 {
		firstInit = segs[0].initIdx
	}
	fmt.Fprintf(&b, "#EXT-X-MAP:URI=%q\n", mapURL(firstInit))
	for i, s := range segs {
		if s.Discontinuity && i > 0 {
			b.WriteString("#EXT-X-DISCONTINUITY\n")
		}
		if i > 0 && s.initIdx != segs[i-1].initIdx {
			fmt.Fprintf(&b, "#EXT-X-MAP:URI=%q\n", mapURL(s.initIdx))
		}
		uri := segURI(s.Seq)
		if s.Rev > 0 && strings.HasSuffix(uri, ".m4s") {
			uri = strings.TrimSuffix(uri, ".m4s") + fmt.Sprintf("r%d.m4s", s.Rev)
		}
		fmt.Fprintf(&b, "#EXTINF:%.6f,\n%s\n", s.seconds(t.Timescale), uri)
	}
	if w.finished {
		b.WriteString("#EXT-X-ENDLIST\n")
	}
	return b.String()
}

// MasterPlaylist renders the HLS master playlist. trackURL maps a track id to
// its media-playlist URL. The full mix's audio tracks become EXT-X-MEDIA
// renditions in the "audio" group (the primary one default, any other codec a
// selectable alternate); stems are left out; video tracks become
// EXT-X-STREAM-INF variants.
func (w *Writer) MasterPlaylist(trackURL func(trackID string) string) string {
	return w.MasterPlaylistWithSubtitles(trackURL, nil)
}

// MasterPlaylistWithSubtitles is MasterPlaylist plus a SubtitlesGroup of
// WebVTT renditions that every video variant references. No subtitles
// renders exactly MasterPlaylist.
func (w *Writer) MasterPlaylistWithSubtitles(trackURL func(trackID string) string, subs []SubtitleRendition) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.evictExpired(w.now())

	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-INDEPENDENT-SEGMENTS\n")

	primaryAudio := w.primaryAudio()
	var audioCodec string
	haveAudio := primaryAudio != ""
	for _, tid := range w.mainAudioTracks() {
		t := w.tracks[tid]
		def := "NO"
		if tid == primaryAudio {
			def = "YES"
			audioCodec = t.Codec
		}
		fmt.Fprintf(&b, "#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=%q,NAME=%q,DEFAULT=%s,AUTOSELECT=YES,CHANNELS=%q,URI=%q\n",
			"audio", t.Codec, def, strconv.Itoa(int(maxU32(t.Channels, 2))), trackURL(tid))
	}
	for _, s := range subs {
		b.WriteString(s.MediaLine() + "\n")
	}
	hasArchivedVideo := false
	if w.dvrActive && w.dvrEnabled {
		for _, tid := range w.order {
			if t := w.tracks[tid]; t != nil && t.Type == "video" && t.archived {
				hasArchivedVideo = true
				break
			}
		}
	}
	for _, tid := range w.order {
		t := w.tracks[tid]
		if t.Type != "video" {
			continue
		}
		if hasArchivedVideo && !t.archived {
			continue
		}
		codecs := t.Codec
		if audioCodec != "" {
			codecs = t.Codec + "," + audioCodec
		}
		bw := t.peakBitrate()
		attrs := ""
		if haveAudio {
			attrs += fmt.Sprintf("AUDIO=%q,", "audio")
		}
		if len(subs) > 0 {
			attrs += fmt.Sprintf("SUBTITLES=%q,", SubtitlesGroup)
		}
		fmt.Fprintf(&b, "#EXT-X-STREAM-INF:%sBANDWIDTH=%d,CODECS=%q,RESOLUTION=%dx%d\n", attrs, bw, codecs, t.Width, t.Height)
		b.WriteString(trackURL(tid) + "\n")
	}
	return b.String()
}

// --- internals ---

func (w *Writer) track(tid string) *Track {
	t := w.tracks[tid]
	if t == nil {
		t = &Track{Type: "unknown", nextSeq: w.firstSeq}
		w.tracks[tid] = t
		w.order = append(w.order, tid)
		sort.Strings(w.order)
	}
	return t
}

// applyCatalog fills per-track config from the muxl catalog.
func (w *Writer) applyCatalog(cat *muxl.MuxlCatalog) {
	if cat.Video != nil {
		for _, c := range cat.Video.Renditions {
			t := w.track(strconv.FormatUint(uint64(c.TrackID()), 10))
			t.Type = "video"
			t.Codec = c.Codec
			t.Timescale = c.Timescale()
			t.Width = c.CodedWidth
			t.Height = c.CodedHeight
		}
	}
	if cat.Audio != nil {
		for _, c := range cat.Audio.Renditions {
			t := w.track(strconv.FormatUint(uint64(c.TrackID()), 10))
			t.Type = "audio"
			t.Codec = c.Codec
			t.Timescale = c.Timescale()
			t.Channels = c.NumberOfChannels
			t.SampleRate = c.SampleRate
			t.Group = c.AlternateGroup
		}
	}
}

func (s Segment) seconds(timescale uint32) float64 {
	if timescale == 0 {
		return 0
	}
	return float64(s.DurationTicks) / float64(timescale)
}

// peakBitrate estimates BANDWIDTH (bits/sec) from the windowed segments.
func (t *Track) peakBitrate() int {
	var bytes int64
	var ticks uint64
	for _, s := range t.Segments {
		bytes += int64(s.Size())
		ticks += s.DurationTicks
	}
	if ticks == 0 || t.Timescale == 0 {
		return 0
	}
	secs := float64(ticks) / float64(t.Timescale)
	return int(float64(bytes*8) / secs)
}

func sortedKeys(m map[string][]byte) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func maxU32(a, b uint32) uint32 {
	if a > b {
		return a
	}
	return b
}
