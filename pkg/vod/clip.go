package vod

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"time"

	"crypto/sha256"
	"encoding/hex"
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
	clippingPolicy string
	data           []byte
	key            string
	off, size      int64
}

// ClipSegmentSpan describes one surviving canonical segment included in a Clip.
type ClipSegmentSpan struct {
	StartMs    int64
	DurationMs int64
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
	c := &Clip{store: store}
	recorded := map[int64]bool{}
	if state != nil && store != nil {
		// Open objects first: one that completes after this check is then
		// in the completed listing below, rather than missed by both.
		if !moderation {
			if err := checkOpenRecording(ctx, state, did, fromMs, toMs, buffered); err != nil {
				return nil, err
			}
		}
		objs, err := state.ListS3SegmentsInRange(ctx, did, from, to)
		if err != nil {
			return nil, fmt.Errorf("list recordings: %w", err)
		}
		for _, obj := range objs {
			// Segments are taken one by one: an object stores them in
			// arrival order, which needn't be start-time order.
			var off int64
			for _, seg := range obj.Segments {
				if seg.StartMs >= fromMs && seg.StartMs <= toMs {
					c.parts = append(c.parts, clipPart{startMs: seg.StartMs, key: obj.Key, off: off, size: seg.Size})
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
	sort.SliceStable(c.parts, func(i, j int) bool { return c.parts[i].startMs < c.parts[j].startMs })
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

// FilterTrailingAllowedParts trims c to the latest contiguous suffix of segments whose
// S2PA-burned clippingPolicy satisfies allow. If the newest segment in c is disallowed,
// that error is returned immediately so active restrictions are enforced strictly while
// an earlier restricted prefix does not poison subsequent live buffer requests.
func (c *Clip) FilterTrailingAllowedParts(ctx context.Context, allow func(policy string) error) (*Clip, error) {
	if len(c.parts) == 0 {
		return nil, ErrClipNotFound
	}
	if _, err := c.ClippingPolicy(ctx); err != nil {
		return nil, err
	}
	firstAllowed := len(c.parts)
	var lastErr error
	for i := len(c.parts) - 1; i >= 0; i-- {
		pol := c.parts[i].clippingPolicy
		if pol == "" {
			pol = constants.DefaultClippingPolicy
		}
		if err := allow(pol); err != nil {
			lastErr = err
			break
		}
		firstAllowed = i
	}
	if firstAllowed == len(c.parts) {
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, ErrClipNotFound
	}
	return c.SliceParts(firstAllowed, len(c.parts)-firstAllowed)
}

// checkOpenRecording fails with ErrClipUnavailable when the range reaches into
// a recording object still being uploaded whose segments this node can't
// vouch for. Only segments this node ingested itself are known to be gap-free
// (replication can drop some), and the ingesting node holds all of them in
// memory until the object completes (see MediaManager.RetainSegments). So the
// buffer covers the range if it reaches back to the object's first segment or
// the range's start, and every segment from there on is local.
func checkOpenRecording(ctx context.Context, state *statedb.StatefulDB, did string, fromMs, toMs int64, buffered []media.BufferedSegment) error {
	open, err := state.LatestOpenS3Segment(ctx, did, time.Now().Add(-s3.MaxOpenObjectAge))
	if err != nil {
		return fmt.Errorf("find open recording: %w", err)
	}
	if open == nil || open.StartedAt.UnixMilli() > toMs {
		return nil
	}
	need := max(open.StartedAt.UnixMilli(), fromMs)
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

// HeaderWithSegments synthesizes the clip's flat-MP4 faststart header and returns
// each surviving segment's wall-clock start and presentation duration in one pass.
func (c *Clip) HeaderWithSegments(ctx context.Context) ([]byte, []ClipSegmentSpan, error) {
	r, closeParts, err := c.open(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer closeParts()

	pr, pw := io.Pipe()
	type metaRes struct {
		meta *Metafile
		err  error
	}
	resCh := make(chan metaRes, 1)
	go func() {
		mb := newFragmentMetafileBuilder(ctx, nil)
		eventCh := make(chan *muxl.MuxlEvent, 16)
		prodErr := make(chan error, 1)
		go func() {
			prodErr <- muxl.RunMuxlUnwrapEvents(ctx, pr, eventCh)
			close(eventCh)
		}()
		var obsErr error
		for ev := range eventCh {
			if e := mb.Observe(ev, sortedTrackIDs(ev)); e != nil && obsErr == nil {
				obsErr = e
			}
		}
		perr := <-prodErr
		if perr == nil {
			perr = obsErr
		}
		_, _ = io.Copy(io.Discard, pr)
		_ = pr.CloseWithError(perr)
		if perr != nil {
			resCh <- metaRes{err: perr}
			return
		}
		resCh <- metaRes{meta: mb.Finalize("", c.BodySize())}
	}()

	header, herr := synthFlatHeader(ctx, io.TeeReader(r, pw))
	_ = pw.CloseWithError(herr)
	mres := <-resCh
	if herr != nil {
		return nil, nil, herr
	}
	return header, c.SegmentSpans(mres.meta), nil
}

// PartCount returns the number of canonical segments included in the clip.
func (c *Clip) PartCount() int {
	return len(c.parts)
}

// BodySize is the byte length of the clip's segments.
func (c *Clip) BodySize() int64 {
	var n int64
	for _, p := range c.parts {
		n += p.size
	}
	return n
}

// StartMs is the start timestamp (Unix ms) of the first segment in the clip.
func (c *Clip) StartMs() int64 {
	if len(c.parts) == 0 {
		return 0
	}
	return c.parts[0].startMs
}

// EndMs is the start timestamp (Unix ms) of the last segment in the clip.
func (c *Clip) EndMs() int64 {
	if len(c.parts) == 0 {
		return 0
	}
	return c.parts[len(c.parts)-1].startMs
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

// PartsFingerprint digests the clip's backing segment coordinates so virtual metafiles
// self-invalidate whenever any underlying segment is added, compacted, or redacted.
func (c *Clip) PartsFingerprint() string {
	h := sha256.New()
	for _, p := range c.parts {
		if p.key != "" {
			fmt.Fprintf(h, "%d:%s:%d:%d;", p.startMs, p.key, p.off, p.size)
		} else {
			sum := sha256.Sum256(p.data)
			fmt.Fprintf(h, "%d:mem:%d:%x;", p.startMs, p.size, sum[:8])
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// MidpointSegmentBytes reads the single canonical MUXL segment near the middle of c,
// suitable for in-memory thumbnail rendering without materializing a VOD blob.
func (c *Clip) MidpointSegmentBytes(ctx context.Context) ([]byte, error) {
	if len(c.parts) == 0 {
		return nil, ErrClipNotFound
	}
	p := c.parts[len(c.parts)/2]
	if p.key == "" {
		return p.data, nil
	}
	if c.store == nil {
		return nil, ErrClipNotFound
	}
	r, err := c.store.Open(ctx, p.key)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	buf := make([]byte, p.size)
	if _, err := r.ReadAt(buf, p.off); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return buf, nil
}

// SliceParts returns a sub-Clip containing parts[firstIdx : firstIdx+count].
func (c *Clip) SliceParts(firstIdx, count int) (*Clip, error) {
	if firstIdx < 0 || count <= 0 || firstIdx >= len(c.parts) {
		return nil, ErrClipNotFound
	}
	end := min(len(c.parts), firstIdx+count)
	sub := make([]clipPart, end-firstIdx)
	copy(sub, c.parts[firstIdx:end])
	return &Clip{store: c.store, parts: sub}, nil
}

// SegmentSpans returns the surviving segments' wall-clock starts and presentation durations
// in playback order, using meta's reference track durations when available.
func (c *Clip) SegmentSpans(meta *Metafile) []ClipSegmentSpan {
	if c == nil || len(c.parts) == 0 {
		return nil
	}
	var refTrack *MetafileTrack
	if meta != nil {
		for tid := range meta.Tracks {
			tr := meta.Tracks[tid]
			if len(tr.Segments) != len(c.parts) || tr.Timescale == 0 {
				continue
			}
			if tr.Type == "video" {
				tCopy := tr
				refTrack = &tCopy
				break
			}
			if refTrack == nil {
				tCopy := tr
				refTrack = &tCopy
			}
		}
	}
	spans := make([]ClipSegmentSpan, len(c.parts))
	for i, p := range c.parts {
		durMS := int64(2000)
		if refTrack != nil {
			durMS = max(int64(1), int64(math.Round(float64(refTrack.Segments[i].DurationTicks)*1e3/float64(refTrack.Timescale))))
		} else if i+1 < len(c.parts) {
			if gap := c.parts[i+1].startMs - p.startMs; gap > 0 && gap <= 15_000 {
				durMS = gap
			}
		}
		spans[i] = ClipSegmentSpan{StartMs: p.startMs, DurationMs: durMS}
	}
	return spans
}

// MapPresentationRange maps a clip-local playback span [startMS, endMS) across c's surviving
// segments (accounting for jump-cuts where excised segments are absent from c.parts) back
// onto wall-clock timestamps suitable for FindClip.
func (c *Clip) MapPresentationRange(meta *Metafile, startMS, endMS int64) (time.Time, time.Time, bool) {
	spans := c.SegmentSpans(meta)
	if len(spans) == 0 || endMS <= startMS {
		return time.Time{}, time.Time{}, false
	}
	firstIdx := -1
	lastIdx := -1
	var presCur int64
	for i, sp := range spans {
		presEnd := presCur + sp.DurationMs
		if presEnd > startMS && presCur < endMS {
			if firstIdx < 0 {
				firstIdx = i
			}
			lastIdx = i
		}
		presCur = presEnd
	}
	if firstIdx < 0 || lastIdx < firstIdx {
		return time.Time{}, time.Time{}, false
	}
	fromMs := spans[firstIdx].StartMs
	toMs := spans[lastIdx].StartMs + max(spans[lastIdx].DurationMs-1, int64(1))
	if lastIdx+1 < len(spans) && spans[lastIdx+1].StartMs > spans[lastIdx].StartMs {
		toMs = min(toMs, spans[lastIdx+1].StartMs-1)
	}
	if toMs <= fromMs {
		toMs = fromMs + 1
	}
	return time.UnixMilli(fromMs).UTC(), time.UnixMilli(toMs).UTC(), true
}

// BuildVirtualMetafile unwraps c's canonical MUXL stream in memory to produce a playback
// Metafile (fragment-relative byte offsets into c's virtual body) and per-track init segments.
func (c *Clip) BuildVirtualMetafile(ctx context.Context) (*Metafile, map[string][]byte, error) {
	r, closeParts, err := c.open(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer closeParts()

	mb := newFragmentMetafileBuilder(ctx, nil)
	inits := map[string][]byte{}
	eventCh := make(chan *muxl.MuxlEvent, 16)
	producerErr := make(chan error, 1)
	go func() {
		producerErr <- muxl.RunMuxlUnwrapEvents(ctx, r, eventCh)
		close(eventCh)
	}()

	var obsErr error
	for ev := range eventCh {
		if ev.Type == "init" {
			for tid, initBytes := range ev.TrackInits {
				inits[tid] = append([]byte(nil), initBytes...)
			}
		}
		if e := mb.Observe(ev, sortedTrackIDs(ev)); e != nil && obsErr == nil {
			obsErr = e
		}
	}
	if perr := <-producerErr; perr != nil {
		return nil, nil, fmt.Errorf("unwrap virtual clip: %w", perr)
	}
	if obsErr != nil {
		return nil, nil, fmt.Errorf("observe virtual clip: %w", obsErr)
	}
	meta := mb.Finalize("", c.BodySize())
	if policy, perr := c.ClippingPolicy(ctx); perr == nil {
		meta.ClippingPolicy = policy
		for tid, tr := range meta.Tracks {
			if len(tr.Segments) == len(c.parts) {
				for i := range c.parts {
					if cp := c.parts[i].clippingPolicy; cp != "" {
						tr.Segments[i].ClippingPolicy = cp
					}
				}
				meta.Tracks[tid] = tr
			}
		}
	}
	return meta, inits, nil
}

type clipBlobReader struct {
	parts   []clipReaderSpan
	closers []io.Closer
	size    int64
}

type clipReaderSpan struct {
	vOff int64
	size int64
	data []byte
	r    blob.Reader
	rOff int64
}

func (r *clipBlobReader) Size() int64 { return r.size }

func (r *clipBlobReader) Close() error {
	closeAll(r.closers)
	r.closers = nil
	return nil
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
		if sp.r != nil {
			n, err := sp.r.ReadAt(p[:toRead], sp.rOff+localOff)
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
	opened := map[string]blob.Reader{}
	var closers []io.Closer
	spans := make([]clipReaderSpan, 0, len(c.parts))
	var vOff int64
	for _, p := range c.parts {
		if p.key == "" {
			spans = append(spans, clipReaderSpan{vOff: vOff, size: p.size, data: p.data})
			vOff += p.size
			continue
		}
		r, ok := opened[p.key]
		if !ok {
			var err error
			r, err = c.store.Open(ctx, p.key)
			if err != nil {
				closeAll(closers)
				return nil, fmt.Errorf("open recording %s: %w", p.key, err)
			}
			opened[p.key] = r
			closers = append(closers, r)
		}
		spans = append(spans, clipReaderSpan{vOff: vOff, size: p.size, r: r, rOff: p.off})
		vOff += p.size
	}
	return &clipBlobReader{parts: spans, closers: closers, size: vOff}, nil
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
