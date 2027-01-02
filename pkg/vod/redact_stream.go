package vod

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/google/uuid"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/s3"
	"stream.place/streamplace/pkg/statedb"
)

// maxSegmentGap is the longest a segment can plausibly be: a later start than
// that is after a break in the stream.
const maxSegmentGap = 15 * time.Second

// streamCut redacts the segments of a live stream that overlap a time range.
type streamCut struct {
	r              *Redaction
	fromMs, toMs   int64
	starts         []int64 // of every segment this node has, sorted
	hits           map[int64]bool
	firstMs, endMs int64 // the time the hit segments cover, inclusive
	inits          map[int64]map[string][]byte
}

// Stream redacts the segments of the live stream that overlap [from, to): those
// in memory, and those in completed recording objects.
func (r *Redaction) Stream(ctx context.Context, mm *media.MediaManager, from, to time.Time) error {
	if err := r.signer(mm); err != nil {
		return err
	}
	objs, err := r.State.ListCompletedS3SegmentsForRepo(ctx, r.DID)
	if err != nil {
		return fmt.Errorf("list recordings: %w", err)
	}
	buffered := mm.BufferedSegments(r.DID)
	c := &streamCut{
		r: r, fromMs: from.UnixMilli(), toMs: to.UnixMilli(), firstMs: from.UnixMilli(), endMs: to.UnixMilli() - 1,
		hits: map[int64]bool{}, inits: map[int64]map[string][]byte{},
	}
	for _, seg := range buffered {
		c.starts = append(c.starts, seg.Start.UnixMilli())
	}
	for _, obj := range objs {
		for _, seg := range obj.Segments {
			c.starts = append(c.starts, seg.StartMs)
		}
	}
	slices.Sort(c.starts)

	inMemory := map[int64][]byte{}
	for _, seg := range buffered {
		ms := seg.Start.UnixMilli()
		if c.overlaps(ctx, ms, func() ([]byte, error) { return seg.Data, nil }) {
			if inMemory[ms], err = c.redact(ctx, ms, seg.Data); err != nil {
				return err
			}
		}
	}
	mm.MutateBufferedSegments(r.DID, c.firstMs, c.endMs, func(startMs int64, data []byte) ([]byte, bool) {
		if redacted, hit := inMemory[startMs]; hit {
			return redacted, len(redacted) > 0
		}
		return data, true
	})
	// The live window drops the range at once, and again once storage has told
	// which older segments it reaches back to.
	mm.RedactLiveWindowWithInits(r.DID, c.firstMs, c.endMs, r.Mode == constants.RedactModeBoth, c.inits)
	for i := range objs {
		if err := c.object(ctx, &objs[i]); err != nil {
			return fmt.Errorf("redact recording %s: %w", objs[i].Key, err)
		}
	}
	mm.RedactLiveWindowWithInits(r.DID, c.firstMs, c.endMs, r.Mode == constants.RedactModeBoth, c.inits)
	r.Segments = max(r.Segments, len(c.hits))
	return nil
}

// overlaps reports whether the segment that starts at startMs is in the range.
func (c *streamCut) overlaps(ctx context.Context, startMs int64, read func() ([]byte, error)) bool {
	if startMs >= c.fromMs || startMs >= c.toMs {
		return startMs < c.toMs
	}
	if c.fromMs-startMs >= maxSegmentGap.Milliseconds() {
		return false
	}
	return c.segmentEnd(ctx, startMs, read) > c.fromMs
}

// segmentEnd is when the segment that starts at startMs ends, at the latest.
func (c *streamCut) segmentEnd(ctx context.Context, startMs int64, read func() ([]byte, error)) int64 {
	next, _ := slices.BinarySearch(c.starts, startMs+1)
	if next < len(c.starts) && c.starts[next]-startMs <= maxSegmentGap.Milliseconds() {
		return c.starts[next]
	}
	if data, err := read(); err == nil {
		if ms, err := media.SegmentDurationMs(ctx, data); err == nil {
			return startMs + ms
		}
	}
	return startMs + maxSegmentGap.Milliseconds()
}

// redact returns what replaces a segment: nothing when it is cut out.
func (c *streamCut) redact(ctx context.Context, startMs int64, data []byte) ([]byte, error) {
	c.hits[startMs] = true
	c.firstMs, c.endMs = min(c.firstMs, startMs), max(c.endMs, startMs)
	c.r.widen(startMs, c.segmentEnd(ctx, startMs, func() ([]byte, error) { return data, nil }))
	if c.r.Mode == constants.RedactModeBoth {
		return nil, nil
	}
	out, err := media.RedactCanonicalSegment(ctx, data, c.r.Mode, c.r.DID, c.r.cert, c.r.key)
	if err != nil {
		return nil, err
	}
	if inits, err := media.ExtractTrackInits(ctx, out); err == nil && len(inits) > 0 {
		c.inits[startMs] = inits
	}
	return out, nil
}

// object rewrites a recording object without the segments in the range, or
// deletes it if there are no others.
func (c *streamCut) object(ctx context.Context, obj *statedb.S3Segment) error {
	state, store := c.r.State, c.r.Store
	r, err := store.Open(ctx, obj.Key)
	if errors.Is(err, blob.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	defer r.Close()
	read := func(off, size int64) ([]byte, error) {
		data := make([]byte, size)
		if _, err := r.ReadAt(data, off); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		return data, nil
	}
	hits := make([]bool, len(obj.Segments))
	var off int64
	for i, seg := range obj.Segments {
		at := off
		off += seg.Size
		hits[i] = c.overlaps(ctx, seg.StartMs, func() ([]byte, error) { return read(at, seg.Size) })
	}
	if !slices.Contains(hits, true) {
		return nil
	}

	prefix := fmt.Sprintf("live-rec/%s/", c.r.DID)
	if obj.IsRendition {
		prefix = fmt.Sprintf("live-rec/%s/r%d/", c.r.DID, obj.TrackID)
	} else if obj.TrackID > 0 {
		prefix = fmt.Sprintf("live-rec/%s/%d/", c.r.DID, obj.TrackID)
	}
	key := fmt.Sprintf("%s%s-redacted-%s.m4s", prefix, time.Now().UTC().Format("2006-01-02T15-04-05"), uuid.NewString()[:8])
	w, err := store.NewWriter(ctx, key, "video/iso.segment")
	if err != nil {
		return err
	}
	defer w.Close()
	var kept []s3.RecordedSegment
	var size int64
	changed := false
	off = 0
	for i, seg := range obj.Segments {
		data, err := read(off, seg.Size)
		if err != nil {
			return err
		}
		off += seg.Size
		if hits[i] {
			orig := data
			if data, err = c.redact(ctx, seg.StartMs, data); err != nil {
				return err
			}
			if !bytes.Equal(orig, data) {
				changed = true
			}
		}
		if len(data) == 0 {
			changed = true
			continue
		}
		if _, err := w.Write(data); err != nil {
			return err
		}
		size += int64(len(data))
		kept = append(kept, s3.RecordedSegment{StartMs: seg.StartMs, Size: int64(len(data))})
	}
	if !changed {
		return nil
	}
	if len(kept) == 0 {
		if err := deleteObject(ctx, store, obj.Key); err != nil {
			return err
		}
		return state.DeleteS3SegmentIfKey(ctx, obj.ID, obj.Key)
	}
	if err := w.Complete(); err != nil {
		return err
	}
	if err := state.CompareAndSwapS3SegmentObject(ctx, obj.ID, obj.Key, key, size, kept); err != nil {
		_ = store.Delete(ctx, key)
		return err
	}
	if err := deleteObject(ctx, store, obj.Key); err != nil {
		// Go back to the old object, so that running the redaction again finds it.
		if serr := state.CompareAndSwapS3SegmentObject(ctx, obj.ID, key, obj.Key, obj.Size, obj.Segments); serr == nil {
			_ = store.Delete(ctx, key)
		}
		return err
	}
	return nil
}
