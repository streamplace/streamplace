package vod

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/livehls"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/statedb"
)

// Redaction removes part of a streamer's media from everything this node keeps
// of it. Its caller holds StreamMediaLock for the streamer.
type Redaction struct {
	*Recordings
	DID  string
	Mode string // one of constants.RedactMode*
	// Hit picks the segments to redact, given when each starts and ends on its
	// track's timeline.
	Hit func(seg MetafileSegment, startMS, endMS int64) bool

	// Segments counts the segments redacted.
	Segments int
	// Replaced lists what each blob that had to go was replaced with: nothing
	// when all of it was cut out.
	Replaced map[string]Replacement

	// cutFrom and cutTo are the wall-clock time the redacted segments cover.
	cutFrom, cutTo int64

	fresh     map[string]bool // the CIDs of what replaced them
	cert, key []byte
}

// Replacement is what became of a blob, and the range redacted in terms of how
// long it had played.
type Replacement struct {
	Tracks         []TrackBlob
	StartMS, EndMS int64
}

// Cut widens [from, to) to all that was redacted for it, as segments are
// redacted whole.
func (r *Redaction) Cut(from, to time.Time) (time.Time, time.Time) {
	if r.cutTo == 0 {
		return from, to
	}
	return time.UnixMilli(min(from.UnixMilli(), r.cutFrom)), time.UnixMilli(max(to.UnixMilli(), r.cutTo))
}

func (r *Redaction) widen(fromMs, toMs int64) {
	if r.cutTo == 0 {
		r.cutFrom, r.cutTo = fromMs, toMs
	}
	r.cutFrom, r.cutTo = min(r.cutFrom, fromMs), max(r.cutTo, toMs)
}

// HitWallClock picks the segments that overlap [from, to) of the livestream
// they were recorded from.
func HitWallClock(from, to time.Time) func(MetafileSegment, int64, int64) bool {
	return func(seg MetafileSegment, startMS, endMS int64) bool {
		return seg.WallStartMs != 0 && seg.WallStartMs < to.UnixMilli() && seg.WallStartMs+endMS-startMS > from.UnixMilli()
	}
}

func (r *Redaction) signer(mm *media.MediaManager) error {
	if r.Mode == constants.RedactModeBoth || r.cert != nil {
		return nil
	}
	var err error
	if r.cert, r.key, err = mm.RedactionSigner(); err != nil {
		return fmt.Errorf("prepare redaction signer: %w", err)
	}
	return nil
}

// touches reports whether the redaction can change a track of a kind.
func (r *Redaction) touches(kind string) bool {
	switch r.Mode {
	case constants.RedactModeAudio:
		return kind == "audio" || kind == "text"
	case constants.RedactModeVideo:
		return kind == "video"
	}
	return true
}

// Recorded redacts the tracks of the streamer's recordings that cover any of
// [from, to), and updates their records.
func (r *Redaction) Recorded(ctx context.Context, mm *media.MediaManager, from, to time.Time) error {
	rows, err := r.State.RecordedTracksInRange(ctx, r.DID, from, to)
	if err != nil {
		return err
	}
	for len(rows) > 0 {
		session := rows[0].Session
		n := slices.IndexFunc(rows, func(row *statedb.RecordedTrack) bool { return row.Session != session })
		if n < 0 {
			n = len(rows)
		}
		if err := r.session(ctx, mm, session, rows[0].EndedAt != nil); err != nil {
			return fmt.Errorf("redact recording %s: %w", session, err)
		}
		rows = rows[n:]
	}
	return nil
}

func (r *Redaction) session(ctx context.Context, mm *media.MediaManager, session string, ended bool) error {
	rows, err := r.State.RecordedTracksForSession(ctx, session)
	if err != nil {
		return err
	}
	if !ended {
		// The recording's objects are redacted already; read the tracks again
		// from them. The session making it notices, and does the same.
		live := &LiveTracks{Recordings: r.Recordings, did: r.DID, session: session}
		if err := live.reload(ctx, rows); err != nil {
			return err
		}
		return r.publish(ctx, r.DID, live.rows())
	}
	kept := rows[:0]
	for _, row := range rows {
		tracks, err := r.Blob(ctx, mm, row.CID)
		if err != nil {
			return err
		}
		if len(tracks) == 0 {
			if err := r.unpublish(ctx, row); err != nil {
				return err
			}
			continue
		}
		if tracks[0].CID != row.CID {
			var desc recordedTrack
			if err := json.Unmarshal([]byte(row.Track), &desc); err != nil {
				return err
			}
			desc.Blob = inherit(tracks[0], desc.Blob)
			data, err := json.Marshal(desc)
			if err != nil {
				return err
			}
			row.CID, row.Track = tracks[0].CID, string(data)
		}
		kept = append(kept, row)
	}
	// Older versions of the tracks are made of the recording's objects.
	if err := r.State.DeleteRecordedTrackParts(ctx, session); err != nil {
		return err
	}
	if err := r.State.SaveRecordedTracks(ctx, kept, nil); err != nil {
		return err
	}
	return r.publish(ctx, r.DID, kept)
}

// Stored reports whether all of the blobs are on this node, those that were
// redacted already included.
func (r *Redaction) Stored(ctx context.Context, cids ...string) (bool, error) {
	for _, cid := range cids {
		if _, ok := r.Replaced[cid]; ok {
			continue
		}
		f, err := r.Store.Open(ctx, BlobsPrefix+cid+".json")
		if errors.Is(err, blob.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("look for %s: %w", cid, err)
		}
		f.Close()
	}
	return true, nil
}

// Owns reports whether a blob is the streamer's own media: its segments are
// signed for their account, or this node made it from their stream or upload.
// The records that name it don't show that, as anyone can write one that names
// somebody else's. They only count for media signed for nobody (an admin's
// import), and only if nobody else has one.
func (r *Redaction) Owns(ctx context.Context, cid string) (bool, error) {
	meta, err := readMetafile(ctx, r.Store, cid)
	if err != nil {
		return false, err
	}
	if meta.SourceDID == "" {
		// A metafile from before they said so.
		f, err := r.Store.Open(ctx, BlobsPrefix+cid+".mp4")
		if err != nil {
			return false, err
		}
		defer f.Close()
		PopulateMetafileFromReader(ctx, f, f.Size(), meta)
	}
	if meta.SourceDID != "" && meta.SourceDID == r.DID {
		return true, nil
	}
	rows, err := r.State.RecordedTracksByCID(ctx, r.DID, []string{cid})
	if err != nil || len(rows) > 0 {
		return err == nil, err
	}
	uploads, err := r.State.ListUploadsForRepo(ctx, r.DID)
	if err != nil {
		return false, err
	}
	for i := range uploads {
		tracks, err := uploadTracks(&uploads[i])
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(tracks, func(t TrackBlob) bool { return t.CID == cid }) {
			return true, nil
		}
	}
	if meta.SourceDID != "" {
		return false, nil
	}
	owners, err := r.State.MediaTrackOwners(ctx, cid)
	return len(owners) == 1 && owners[0] == r.DID, err
}

// Blob redacts a stored blob and returns the tracks that replace it: none when
// all of it was cut out, and the blob's own when nothing was hit or the media
// isn't the streamer's. The old blob
// is left for Purge, once no record names it.
func (r *Redaction) Blob(ctx context.Context, mm *media.MediaManager, cid string) ([]TrackBlob, error) {
	if done, ok := r.Replaced[cid]; ok {
		return done.Tracks, nil
	}
	fresh := r.fresh[cid]
	meta, err := readMetafile(ctx, r.Store, cid)
	if err != nil {
		return nil, err
	}
	same := make([]TrackBlob, 0, len(meta.Tracks))
	for _, id := range sortTrackIDs(slices.Collect(maps.Keys(meta.Tracks))) {
		n, _ := parseTrackID(id)
		t := trackBlob(n, cid, meta.BlobSize, meta.Tracks[id])
		t.DurationMS = metafileTrackDurationMS(meta.Tracks[id])
		same = append(same, t)
	}
	if fresh || !slices.ContainsFunc(same, func(t TrackBlob) bool { return r.touches(t.Type) }) {
		return same, nil
	}
	spans := gopSpans(meta)
	hits := make([]bool, len(spans))
	var done Replacement
	n := 0
	for i, s := range spans {
		if hits[i] = r.Hit(s.seg, s.startMS, s.endMS); !hits[i] {
			continue
		}
		if n == 0 {
			done.StartMS = s.playedMS
		}
		done.EndMS = s.playedMS + s.endMS - s.startMS
		n++
	}
	if n == 0 {
		return same, nil
	}
	if own, err := r.Owns(ctx, cid); err != nil || !own {
		return same, err
	}
	r.Segments = max(r.Segments, n)
	for i, s := range spans {
		if hits[i] && s.seg.WallStartMs != 0 {
			r.widen(s.seg.WallStartMs, s.seg.WallStartMs+s.endMS-s.startMS)
		}
	}
	if r.Mode != constants.RedactModeBoth || n < len(spans) {
		if err := r.signer(mm); err != nil {
			return nil, err
		}
		if done.Tracks, err = r.rewrite(ctx, meta, spans, hits); err != nil {
			return nil, err
		}
	}
	if r.Replaced == nil {
		r.Replaced, r.fresh = map[string]Replacement{}, map[string]bool{}
	}
	r.Replaced[cid] = done
	for _, t := range done.Tracks {
		r.fresh[t.CID] = true
	}
	return done.Tracks, nil
}

// gopSpan is one GoP of a blob: the bytes from its lowest track's segment to
// the next, and when it starts and ends.
type gopSpan struct {
	off, size      int64
	seg            MetafileSegment
	startMS, endMS int64
	exact          bool  // startMS isn't rounded down
	playedMS       int64 // the durations of the GoPs before it
}

func gopSpans(meta *Metafile) []gopSpan {
	ids := sortTrackIDs(slices.Collect(maps.Keys(meta.Tracks)))
	first, timing := meta.Tracks[ids[0]], meta.Tracks[ids[0]]
	for _, id := range ids {
		if t := meta.Tracks[id]; t.Type == "video" && len(t.Segments) == len(first.Segments) {
			timing = t
			break
		}
	}
	spans := make([]gopSpan, len(first.Segments))
	end := meta.FlatHeaderSize
	for _, t := range meta.Tracks {
		for _, seg := range t.Segments {
			end = max(end, meta.FlatHeaderSize+seg.Offset+seg.Size)
		}
	}
	for i := len(spans) - 1; i >= 0; i-- {
		off := meta.FlatHeaderSize + first.Segments[i].Offset
		spans[i] = gopSpan{off: off, size: end - off, seg: timing.Segments[i]}
		end = off
	}
	var at uint64
	for i, seg := range timing.Segments {
		start := at
		if seg.StartTicks != nil {
			start = *seg.StartTicks
		}
		spans[i].startMS, spans[i].endMS = ticksMS(start, timing.Timescale), ticksMS(start+seg.DurationTicks, timing.Timescale)
		spans[i].exact = start*1000%uint64(max(timing.Timescale, 1)) == 0
		spans[i].playedMS = ticksMS(at, timing.Timescale)
		at += seg.DurationTicks
	}
	return spans
}

func (r *Redaction) rewrite(ctx context.Context, meta *Metafile, spans []gopSpan, hits []bool) ([]TrackBlob, error) {
	src, err := r.Store.Open(ctx, BlobsPrefix+meta.BlobCID+".mp4")
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", meta.BlobCID, err)
	}
	defer src.Close()
	// Metafiles used not to say when each segment decodes.
	for _, t := range meta.Tracks {
		for i := range t.Segments {
			if seg := &t.Segments[i]; !seg.DecodeTimeKnown {
				seg.FirstDecodeTicks, seg.DecodeTimeKnown = livehls.ReadFirstTFDT(src, meta.FlatHeaderSize+seg.Offset, seg.Size)
			}
		}
	}
	split := newTrackSplitter(ctx, r.Store, StagingPrefix+"redact-"+uuid.NewString())
	defer split.Close()
	for id, t := range meta.Tracks {
		if len(t.Segments) > 0 {
			base := t.Segments[0].FirstDecodeTicks
			if s := t.Segments[0].StartTicks; s != nil {
				base -= *s
			}
			split.meta.startTimeline(id, base)
		}
	}
	pr, pw := io.Pipe()
	defer pr.Close()
	go func() {
		pw.CloseWithError(func() error {
			for i, s := range spans {
				if hits[i] && r.Mode == constants.RedactModeBoth {
					continue
				}
				data := make([]byte, s.size)
				if _, err := src.ReadAt(data, s.off); err != nil && !errors.Is(err, io.EOF) {
					return err
				}
				if hits[i] {
					if data, err = media.RedactCanonicalSegment(ctx, data, r.Mode, r.DID, r.cert, r.key); err != nil {
						return err
					}
				}
				if _, err := pw.Write(data); err != nil {
					return err
				}
			}
			return nil
		}())
	}()
	if err := unwrapEach(ctx, pr, split.Observe); err != nil {
		return nil, err
	}
	if len(split.writers) == 0 {
		return nil, nil
	}
	tracks, err := split.Finish(ctx)
	if err != nil {
		return nil, err
	}
	for i := range tracks {
		if err := carryOver(ctx, r.Store, meta, &tracks[i]); err != nil {
			return nil, err
		}
	}
	return tracks, nil
}

// carryOver copies to a redacted track's metafile what its bytes alone don't
// say, from the segments it still has of the original.
func carryOver(ctx context.Context, store blob.Store, old *Metafile, t *TrackBlob) error {
	meta, err := readMetafile(ctx, store, t.CID)
	if err != nil {
		return err
	}
	id := trackIDString(t.ID)
	was, track := old.Tracks[id], meta.Tracks[id]
	starts := make([]uint64, len(was.Segments))
	var at uint64
	for i, seg := range was.Segments {
		if starts[i] = at; seg.StartTicks != nil {
			starts[i] = *seg.StartTicks
		}
		at += seg.DurationTicks
	}
	next := 0 // the first segment of the original not passed yet
	var played, start, end uint64
	for i := range track.Segments {
		seg := &track.Segments[i]
		match := next
		for match < len(was.Segments) && was.Segments[match].FirstDecodeTicks != seg.FirstDecodeTicks {
			match++
		}
		switch {
		case match < len(was.Segments):
			from := was.Segments[match]
			next = match + 1
			start, seg.WallStartMs = starts[match], from.WallStartMs
			if from.CaptionReferenceScale != 0 {
				seg.CaptionReferenceTicks, seg.CaptionReferenceScale = from.CaptionReferenceTicks, from.CaptionReferenceScale
				seg.CaptionOffsetNanos = from.CaptionOffsetNanos
			}
		case i > 0:
			// A silent or black segment can come out in several pieces.
			start = end
			if prev := track.Segments[i-1]; prev.WallStartMs != 0 {
				seg.WallStartMs = prev.WallStartMs + ticksMS(prev.DurationTicks, track.Timescale)
			}
		}
		if seg.StartTicks = nil; start != played {
			place := start
			seg.StartTicks = &place
			seg.Discontinuity = seg.Discontinuity || (i > 0 && start > end+seg.DurationTicks/4+1)
		}
		played += seg.DurationTicks
		end = start + seg.DurationTicks
	}
	meta.Tracks[id] = track
	if meta.SourceDID == "" {
		meta.SourceDID, meta.SourceSigningKey = old.SourceDID, old.SourceSigningKey
	}
	return writeMetafile(ctx, store, t.CID, meta)
}

// Purge deletes the blobs the redaction replaced, and what was made from them.
func (r *Redaction) Purge(ctx context.Context) error {
	for cid := range r.Replaced {
		keys := []string{BlobsPrefix + cid + ".mp4", BlobsPrefix + cid + ".json"}
		boards, err := r.Store.List(ctx, StoryboardPrefix+cid+"/")
		if err != nil {
			return fmt.Errorf("list storyboards of %s: %w", cid, err)
		}
		for _, key := range append(keys, boards...) {
			if err := deleteObject(ctx, r.Store, key); err != nil {
				return err
			}
		}
	}
	return nil
}

// deleteObject deletes an object that nothing will point to any more, so it tries
// a few times: a later run wouldn't know of it.
func deleteObject(ctx context.Context, store blob.Store, key string) error {
	var err error
	for _, wait := range []time.Duration{0, time.Second, 3 * time.Second} {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		if err = store.Delete(ctx, key); err == nil || errors.Is(err, blob.ErrNotFound) {
			return nil
		}
	}
	return fmt.Errorf("delete %s: %w", key, err)
}
