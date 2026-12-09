package media

import (
	"sort"
	"time"
)

// segmentBufferWindow is how long a stream's recent canonical segments are
// kept in memory by default. Moderation/report clips grab the last ~60s (see
// the makeClip / /clip handlers), so this is that window plus margin. A
// stream this node records keeps its segments longer (see RetainSegments).
const segmentBufferWindow = 2 * time.Minute

// segmentBufferMinAverage bounds a buffer's memory against pathologically
// short segments: a buffer holds at most its retention divided by this many
// segments (240 for the default window), keeping the newest.
const segmentBufferMinAverage = 500 * time.Millisecond

// BufferedSegment is one canonical segment held in memory.
type BufferedSegment struct {
	Start     time.Time // media start time
	Published bool
	// Local is set for a segment ingested by this node rather than replicated
	// to it. A node sees every segment of a stream it ingests, so a run of
	// local segments has no gaps; replication can drop some.
	Local          bool
	ClippingPolicy string
	Data           []byte // bare canonical .m4s bytes; never modified once buffered
	addedAt        time.Time
}

// segmentBuffer is a stream's time-bounded run of recent segments. All
// access goes through MediaManager (guarded by segBuffersMut), so it needs
// no lock of its own.
type segmentBuffer struct {
	retain time.Duration
	segs   []BufferedSegment
}

// bufferSegment appends a canonical segment to the stream's buffer. Called
// for every validated segment — published or not, local or replicated — so
// whatever this node has seen of a stream recently can be clipped. The bytes
// are copied since the caller reuses its buffer. Every buffer is evicted
// here, so a stream that ended is freed once its segments age out even if
// nothing reads its buffer again.
func (mm *MediaManager) bufferSegment(did string, start time.Time, published, local bool, segment []byte) {
	mm.bufferSegmentWithPolicy(did, start, published, local, "", segment)
}

func (mm *MediaManager) bufferSegmentWithPolicy(did string, start time.Time, published, local bool, clippingPolicy string, segment []byte) {
	now := time.Now()
	mm.segBuffersMut.Lock()
	defer mm.segBuffersMut.Unlock()
	b := mm.segmentBufferLocked(did)
	b.segs = append(b.segs, BufferedSegment{
		Start:          start,
		Published:      published,
		Local:          local,
		ClippingPolicy: clippingPolicy,
		Data:           append([]byte(nil), segment...),
		addedAt:        now,
	})
	for other, ob := range mm.segBuffers {
		ob.evict(now)
		if len(ob.segs) == 0 {
			delete(mm.segBuffers, other)
		}
	}
}

// RetainSegments keeps the stream's segments in memory for at least d
// instead of the default window. A node recording a stream uses it to hold
// the segments of the object it is still uploading, which can't be read back
// until the upload completes.
func (mm *MediaManager) RetainSegments(did string, d time.Duration) {
	mm.segBuffersMut.Lock()
	defer mm.segBuffersMut.Unlock()
	b := mm.segmentBufferLocked(did)
	b.retain = max(b.retain, d)
}

// segmentBufferLocked returns the stream's buffer, creating it if needed.
// Caller holds segBuffersMut.
func (mm *MediaManager) segmentBufferLocked(did string) *segmentBuffer {
	// Lazily initialize: distributeSegment runs under MediaManager values
	// built by several constructors besides MakeMediaManager (isolated
	// ingest/whip/rtmp workers, tests), not all of which seed the map.
	if mm.segBuffers == nil {
		mm.segBuffers = map[string]*segmentBuffer{}
	}
	b := mm.segBuffers[did]
	if b == nil {
		b = &segmentBuffer{retain: segmentBufferWindow}
		mm.segBuffers[did] = b
	}
	return b
}

// evict drops segments older than the retention and enforces the count cap
// (keeping the newest). Caller holds segBuffersMut.
func (b *segmentBuffer) evict(now time.Time) {
	cutoff := now.Add(-b.retain)
	drop := 0
	for drop < len(b.segs) && b.segs[drop].addedAt.Before(cutoff) {
		drop++
	}
	if maxSegs := int(b.retain / segmentBufferMinAverage); len(b.segs)-drop > maxSegs {
		drop = len(b.segs) - maxSegs
	}
	if drop > 0 {
		b.segs = append(b.segs[:0:0], b.segs[drop:]...)
	}
}

// BufferedSegmentAt returns the in-memory bare canonical segment bytes at exact media startMs, or nil.
func (mm *MediaManager) BufferedSegmentAt(did string, startMs int64) []byte {
	now := time.Now()
	mm.segBuffersMut.Lock()
	defer mm.segBuffersMut.Unlock()
	b := mm.segBuffers[did]
	if b == nil {
		return nil
	}
	b.evict(now)
	for i := range b.segs {
		if b.segs[i].Start.UnixMilli() == startMs {
			return b.segs[i].Data
		}
	}
	return nil
}

// MutateBufferedSegments updates or deletes in-memory buffered segments whose Start.UnixMilli()
// falls in [fromMs, toMs]. For each matching segment, fn returns (newData, keep).
func (mm *MediaManager) MutateBufferedSegments(did string, fromMs, toMs int64, fn func(startMs int64, data []byte) ([]byte, bool)) int {
	mm.segBuffersMut.Lock()
	defer mm.segBuffersMut.Unlock()
	b := mm.segBuffers[did]
	if b == nil {
		return 0
	}
	touched := 0
	kept := b.segs[:0]
	for _, seg := range b.segs {
		ms := seg.Start.UnixMilli()
		if ms < fromMs || ms > toMs {
			kept = append(kept, seg)
			continue
		}
		touched++
		next, keep := fn(ms, seg.Data)
		if keep {
			seg.Data = append([]byte(nil), next...)
			kept = append(kept, seg)
		}
	}
	b.segs = kept
	return touched
}

// BufferedSegments returns the stream's segments held in memory, oldest
// first. A buffer whose segments have all aged out (a stream that ended) is
// dropped so it's freed.
func (mm *MediaManager) BufferedSegments(did string) []BufferedSegment {
	now := time.Now()
	mm.segBuffersMut.Lock()
	defer mm.segBuffersMut.Unlock()
	b := mm.segBuffers[did]
	if b == nil {
		return nil
	}
	b.evict(now)
	if len(b.segs) == 0 {
		delete(mm.segBuffers, did)
		return nil
	}
	out := append([]BufferedSegment(nil), b.segs...)
	sort.Slice(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out
}
