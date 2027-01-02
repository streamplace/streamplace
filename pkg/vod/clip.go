package vod

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"sync"
	"time"

	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/muxl"
	"stream.place/streamplace/pkg/s3"
	"stream.place/streamplace/pkg/statedb"
)

// MaxClipDuration is the longest span one clip may cover.
const MaxClipDuration = time.Hour

var (
	// ErrClipNotFound: this node holds no segments of the stream in the range.
	ErrClipNotFound = errors.New("no segments in the requested range")
	// ErrClipUnavailable: part of the range is in a recording object still
	// being uploaded by another node, which alone holds those segments.
	ErrClipUnavailable = errors.New("part of the requested range is still being recorded on another node")
)

// clipPart is one canonical segment: bytes held in memory, or a byte range of
// a completed recording object.
type clipPart struct {
	startMs        int64
	trackID        uint32
	clippingPolicy string
	data           []byte
	key            string
	off, size      int64
}

// Clip is a stream between two instants, as the canonical segments starting
// in that span, drawn from wherever this node holds them. The segments are
// blindly concatenatable MUXL, so the clip's MP4 is a synthesized faststart
// header followed by their bytes verbatim, C2PA signatures included.
type Clip struct {
	store blob.Store
	parts []clipPart
}

// SegmentBuffer is a node's in-memory buffer of recent segments; a
// *media.MediaManager.
type SegmentBuffer interface {
	BufferedSegments(did string) []media.BufferedSegment
}

// FindClip collects the segments of did's stream that start in [from, to]:
// from completed recordings (skipped when state or store is nil) and from the
// node's in-memory buffer, which holds what isn't readable from a recording
// yet. Recordings only hold published segments. A moderation clip is
// best-effort evidence: it also takes pre-live segments from memory, and
// takes whatever this node has of an open recording rather than refusing a
// range it can't vouch for.
func FindClip(ctx context.Context, state *statedb.StatefulDB, store blob.Store, buf SegmentBuffer, did string, from, to time.Time, moderation bool) (*Clip, error) {
	fromMs, toMs := from.UnixMilli(), to.UnixMilli()
	buffered := buf.BufferedSegments(did)
	bufferedAt := make(map[int64]bool, len(buffered))
	for _, seg := range buffered {
		ms := seg.Start.UnixMilli()
		if ms >= fromMs && ms <= toMs && (seg.Published || moderation) {
			bufferedAt[ms] = true
		}
	}
	c := &Clip{store: store}
	recorded := map[int64]bool{}
	if state != nil && store != nil {
		// Open objects first: one that completes after this check is then
		// in the completed listing below, rather than missed by both.
		var openFromMs int64
		open, err := state.EarliestOpenSourceS3Segment(ctx, did, time.Now().Add(-s3.MaxOpenObjectAge))
		if err != nil {
			return nil, fmt.Errorf("find open recording: %w", err)
		}
		if open != nil && open.StartedAt.UnixMilli() <= toMs {
			openFromMs = open.StartedAt.UnixMilli()
			if !moderation {
				if err := verifyOpenBuffer(openFromMs, fromMs, toMs, buffered); err != nil {
					return nil, err
				}
			}
		}
		objs, err := state.ListS3SegmentsInRange(ctx, did, from, to)
		if err != nil {
			return nil, fmt.Errorf("list recordings: %w", err)
		}
		for _, obj := range objs {
			if obj.IsRendition {
				continue
			}
			// Segments are taken one by one: an object stores them in
			// arrival order, which needn't be start-time order.
			var off int64
			for _, seg := range obj.Segments {
				if seg.StartMs >= fromMs && seg.StartMs <= toMs {
					// While any sibling source track object is still open at or
					// before seg.StartMs, prefer the complete multi-track
					// buffered segment so a closed track never shadows an open one.
					if openFromMs > 0 && seg.StartMs >= openFromMs && bufferedAt[seg.StartMs] {
						off += seg.Size
						continue
					}
					c.parts = append(c.parts, clipPart{startMs: seg.StartMs, trackID: obj.TrackID, key: obj.Key, off: off, size: seg.Size})
					recorded[seg.StartMs] = true
				}
				off += seg.Size
			}
		}
	}

	for _, seg := range buffered {
		ms := seg.Start.UnixMilli()
		if ms < fromMs || ms > toMs || recorded[ms] || (!seg.Published && !moderation) {
			continue
		}
		c.parts = append(c.parts, clipPart{startMs: ms, clippingPolicy: seg.ClippingPolicy, data: seg.Data, size: int64(len(seg.Data))})
	}
	// Flat MP4 header synthesis expects tracks at the same timestamp in ascending MP4 track ID order.
	sort.SliceStable(c.parts, func(i, j int) bool {
		if c.parts[i].startMs != c.parts[j].startMs {
			return c.parts[i].startMs < c.parts[j].startMs
		}
		return c.parts[i].trackID < c.parts[j].trackID
	})
	if len(c.parts) == 0 {
		return nil, ErrClipNotFound
	}
	return c, nil
}

func clippingPolicyRank(p string) int {
	switch p {
	case constants.ClippingPolicyOff:
		return 2
	case constants.ClippingPolicyMods:
		return 1
	default:
		return 0
	}
}

// RestrictiveClippingPolicy returns the stricter of two clipping policy values ("off" > "mods" > "everyone").
func RestrictiveClippingPolicy(a, b string) string {
	if clippingPolicyRank(b) > clippingPolicyRank(a) {
		return b
	}
	if a == "" {
		return constants.DefaultClippingPolicy
	}
	return a
}

// PermissiveClippingPolicy returns the more permissive of two clipping policy values ("everyone" < "mods" < "off").
func PermissiveClippingPolicy(a, b string) string {
	if a == "" {
		a = constants.DefaultClippingPolicy
	}
	if b == "" {
		b = constants.DefaultClippingPolicy
	}
	if clippingPolicyRank(b) < clippingPolicyRank(a) {
		return b
	}
	return a
}

// ClippingPolicy resolves the most restrictive S2PA-burned clipping policy across every segment in c.
func (c *Clip) ClippingPolicy(ctx context.Context) (string, error) {
	effective := constants.DefaultClippingPolicy
	opened := map[string]blob.Reader{}
	var closers []io.Closer
	defer func() { closeAll(closers) }()

	for i := range c.parts {
		p := &c.parts[i]
		policy := p.clippingPolicy
		if policy == "" {
			var buf []byte
			if p.key == "" {
				buf = p.data
			} else if c.store != nil {
				r, ok := opened[p.key]
				if !ok {
					var err error
					r, err = c.store.Open(ctx, p.key)
					if err != nil {
						return "", fmt.Errorf("open recording %s: %w", p.key, err)
					}
					opened[p.key] = r
					closers = append(closers, r)
				}
				buf = make([]byte, p.size)
				if _, err := r.ReadAt(buf, p.off); err != nil && !errors.Is(err, io.EOF) {
					return "", fmt.Errorf("read recording %s: %w", p.key, err)
				}
			}
			policy = media.ExtractSegmentClippingPolicy(ctx, buf)
			p.clippingPolicy = policy
		}
		effective = RestrictiveClippingPolicy(effective, policy)
	}
	return effective, nil
}

// FilterTrailingAllowedParts trims c to the latest contiguous suffix of GoPs whose
// S2PA-burned clippingPolicy satisfies allow. Parts sharing a startMs (per-track
// objects of the same GoP) are kept or dropped together under their strictest policy.
func (c *Clip) FilterTrailingAllowedParts(ctx context.Context, allow func(policy string) error) (*Clip, error) {
	if len(c.parts) == 0 {
		return nil, ErrClipNotFound
	}
	if _, err := c.ClippingPolicy(ctx); err != nil {
		return nil, err
	}
	firstAllowed := len(c.parts)
	var lastErr error
	for end := len(c.parts); end > 0; {
		ms := c.parts[end-1].startMs
		start := end - 1
		pol := ""
		for start > 0 && c.parts[start-1].startMs == ms {
			start--
		}
		for i := start; i < end; i++ {
			if p := c.parts[i].clippingPolicy; p != "" {
				pol = RestrictiveClippingPolicy(pol, p)
			}
		}
		if pol == "" {
			pol = constants.DefaultClippingPolicy
		}
		if err := allow(pol); err != nil {
			lastErr = err
			break
		}
		firstAllowed = start
		end = start
	}
	if firstAllowed == len(c.parts) {
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, ErrClipNotFound
	}
	return c.SliceParts(firstAllowed, len(c.parts)-firstAllowed)
}

// SliceParts returns a sub-Clip over [firstIdx, firstIdx+count) parts of c.
func (c *Clip) SliceParts(firstIdx, count int) (*Clip, error) {
	if firstIdx < 0 || count <= 0 || firstIdx >= len(c.parts) {
		return nil, ErrClipNotFound
	}
	end := min(len(c.parts), firstIdx+count)
	sub := make([]clipPart, end-firstIdx)
	copy(sub, c.parts[firstIdx:end])
	return &Clip{store: c.store, parts: sub}, nil
}

// checkOpenRecording fails with ErrClipUnavailable when the range reaches into
// a recording object still being uploaded whose segments this node can't
// vouch for. Only segments this node ingested itself are known to be gap-free
// (replication can drop some), and the ingesting node holds all of them in
// memory until the object completes (see MediaManager.RetainSegments). So the
// buffer covers the range if it reaches back to the object's first segment or
// the range's start, and every segment from there on is local.
func verifyOpenBuffer(openStartMs, fromMs, toMs int64, buffered []media.BufferedSegment) error {
	need := max(openStartMs, fromMs)
	if len(buffered) == 0 || buffered[0].Start.UnixMilli() > need {
		return ErrClipUnavailable
	}
	for _, seg := range buffered {
		if ms := seg.Start.UnixMilli(); ms >= need && ms <= toMs && !seg.Local {
			return ErrClipUnavailable
		}
	}
	return nil
}

// Header synthesizes the clip's flat-MP4 faststart header. The MP4 is the
// header followed by WriteSegments: len(header) + BodySize() bytes.
func (c *Clip) Header(ctx context.Context) ([]byte, error) {
	r, closeParts, err := c.open(ctx)
	if err != nil {
		return nil, err
	}
	defer closeParts()
	return synthFlatHeader(ctx, r)
}

// BodySize is the byte length of the clip's segments.
func (c *Clip) BodySize() int64 {
	var n int64
	for _, p := range c.parts {
		n += p.size
	}
	return n
}

// Start is the media start time of the clip's first segment.
func (c *Clip) Start() time.Time {
	if len(c.parts) == 0 {
		return time.Time{}
	}
	return time.UnixMilli(c.parts[0].startMs).UTC()
}

// LastStart is the media start time of the clip's last segment.
func (c *Clip) LastStart() time.Time {
	if len(c.parts) == 0 {
		return time.Time{}
	}
	return time.UnixMilli(c.parts[len(c.parts)-1].startMs).UTC()
}

// WriteSegments writes the clip's segments, the body of its MP4.
func (c *Clip) WriteSegments(ctx context.Context, w io.Writer) error {
	r, closeParts, err := c.open(ctx)
	if err != nil {
		return err
	}
	defer closeParts()
	_, err = io.Copy(w, r)
	return err
}

// WriteMP4 writes the clip as a complete flat MP4.
func (c *Clip) WriteMP4(ctx context.Context, w io.Writer) error {
	header, err := c.Header(ctx)
	if err != nil {
		return err
	}
	if _, err := w.Write(header); err != nil {
		return err
	}
	return c.WriteSegments(ctx, w)
}

// ClipSegment is when a segment of a clip was streamed, and how long it plays.
type ClipSegment struct {
	StartMs, DurationMs int64
}

// Segments lists the clip's segments in playback order.
func (c *Clip) Segments(ctx context.Context) ([]ClipSegment, error) {
	r, closeParts, err := c.open(ctx)
	if err != nil {
		return nil, err
	}
	defer closeParts()
	mb := newMetafileBuilder(ctx, nil)
	mb.wallStart = recordedAt(c.recorded())
	if err := unwrapEach(ctx, r, func(ev *muxl.MuxlEvent) error { return mb.Observe(ev, sortedTrackIDs(ev)) }); err != nil {
		return nil, err
	}
	var out []ClipSegment
	for _, s := range gopSpans(mb.Finalize("", c.BodySize())) {
		out = append(out, ClipSegment{StartMs: s.seg.WallStartMs, DurationMs: s.endMS - s.startMS})
	}
	return out, nil
}

// recorded is the clip's segments as a recording object of just them would
// index them.
func (c *Clip) recorded() []s3.RecordedSegment {
	out := make([]s3.RecordedSegment, len(c.parts))
	for i, p := range c.parts {
		out[i] = s3.RecordedSegment{StartMs: p.startMs, Size: p.size}
	}
	return out
}

// Len is the number of distinct segment timestamps (GoPs) in the clip.
func (c *Clip) Len() int {
	n := 0
	for i, p := range c.parts {
		if i == 0 || p.startMs != c.parts[i-1].startMs {
			n++
		}
	}
	return n
}

// clipBlobReader opens a recording when it is first read from: a long stream has
// hundreds, and a range of it needs one or two.
type clipBlobReader struct {
	ctx   context.Context
	store blob.Store
	parts []clipReaderSpan
	size  int64

	mu     sync.Mutex
	opened map[string]blob.Reader
}

type clipReaderSpan struct {
	clipPart
	vOff int64
}

func (r *clipBlobReader) Size() int64 { return r.size }

func (r *clipBlobReader) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, o := range r.opened {
		o.Close()
	}
	r.opened = nil
	return nil
}

func (r *clipBlobReader) recording(key string) (blob.Reader, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if o := r.opened[key]; o != nil {
		return o, nil
	}
	o, err := r.store.Open(r.ctx, key)
	if err != nil {
		return nil, fmt.Errorf("open recording %s: %w", key, err)
	}
	if r.opened == nil {
		r.opened = map[string]blob.Reader{}
	}
	r.opened[key] = o
	return o, nil
}

func (r *clipBlobReader) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= r.size {
		return 0, io.EOF
	}
	idx := sort.Search(len(r.parts), func(i int) bool {
		return r.parts[i].vOff+r.parts[i].size > off
	})
	var total int
	curOff := off
	for idx < len(r.parts) && len(p) > 0 {
		sp := r.parts[idx]
		localOff := curOff - sp.vOff
		avail := sp.size - localOff
		toRead := int64(len(p))
		if toRead > avail {
			toRead = avail
		}
		if sp.key != "" {
			rec, err := r.recording(sp.key)
			if err != nil {
				return total, err
			}
			n, err := rec.ReadAt(p[:toRead], sp.off+localOff)
			total += n
			p = p[n:]
			curOff += int64(n)
			if err != nil && !errors.Is(err, io.EOF) {
				return total, err
			}
			if int64(n) < toRead {
				return total, io.EOF
			}
		} else {
			copy(p[:toRead], sp.data[localOff:localOff+toRead])
			total += int(toRead)
			p = p[toRead:]
			curOff += toRead
		}
		idx++
	}
	if len(p) > 0 {
		return total, io.EOF
	}
	return total, nil
}

// OpenReader exposes the clip's concatenated bare canonical segments as a random-access blob.Reader.
func (c *Clip) OpenReader(ctx context.Context) (blob.Reader, error) {
	spans := make([]clipReaderSpan, len(c.parts))
	var size int64
	for i, p := range c.parts {
		spans[i] = clipReaderSpan{clipPart: p, vOff: size}
		size += p.size
	}
	return &clipBlobReader{ctx: ctx, store: c.store, parts: spans, size: size}, nil
}

// open returns a reader over the clip's segment bytes, in order, and a func
// closing the recordings it opened.
func (c *Clip) open(ctx context.Context) (io.Reader, func(), error) {
	readers := make([]io.Reader, 0, len(c.parts))
	var closers []io.Closer
	opened := map[string]blob.Reader{}
	for _, p := range c.parts {
		if p.key == "" {
			readers = append(readers, bytes.NewReader(p.data))
			continue
		}
		r, ok := opened[p.key]
		if !ok {
			var err error
			if r, err = c.store.Open(ctx, p.key); err != nil {
				closeAll(closers)
				return nil, nil, fmt.Errorf("open recording %s: %w", p.key, err)
			}
			opened[p.key] = r
			closers = append(closers, r)
		}
		readers = append(readers, io.NewSectionReader(r, p.off, p.size))
	}
	return io.MultiReader(readers...), func() { closeAll(closers) }, nil
}
