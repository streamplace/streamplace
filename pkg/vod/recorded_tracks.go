package vod

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/bluesky-social/indigo/xrpc"
	glex "github.com/streamplace/glex/runtime"
	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/bdasl"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/muxl"
	"stream.place/streamplace/pkg/spid"
	"stream.place/streamplace/pkg/statedb"
)

// Recordings keeps the track records of livestream recordings.
type Recordings struct {
	CLI   *config.CLI
	State *statedb.StatefulDB
	Store blob.Store
	// SigningKey is the did:key a streamer signs their segments with.
	SigningKey func(did string) string
	// Published, when set, is told that a streamer's tracks have new records.
	Published func(ctx context.Context, did string)
	// Finished, when set, is told that a recording's tracks have their last
	// records.
	Finished func(ctx context.Context, did string, tracks []*statedb.RecordedTrack)
	// client acts as a streamer; tests replace it.
	client func(ctx context.Context, did string) (XRPCClient, error)
}

func (r *Recordings) clientFor(ctx context.Context, did string) (XRPCClient, error) {
	if r.client != nil {
		return r.client(ctx, did)
	}
	return getUserXRPCClient(ctx, r.State, did)
}

// LiveTracks turns the recording of one ingest session into a growing
// ing.dasl.muxl.track per track, as the recording's objects complete.
type LiveTracks struct {
	*Recordings
	did, session string

	mu            sync.Mutex
	metas         map[string]*metafileBuilder // nil when the stored tracks have to be read again
	tracks        map[string]*liveTrack       // keyed by liveTrackKey(id, isRendition)
	streamStartMs int64
	wallTimeline  map[int64]time.Duration
	wallRefClock  map[int64]captionRefClock
}

type liveTrack struct {
	row   *statedb.RecordedTrack
	desc  recordedTrack
	hash  *bdasl.Writer
	ticks uint64
	seq   int
}

// NewLiveTracks starts the tracks of a new recording of did's stream.
func (r *Recordings) NewLiveTracks(did string) *LiveTracks {
	return &LiveTracks{Recordings: r, did: did, session: spid.TIDClock.Next().String()}
}

// Add takes in a completed recording object and publishes the longer tracks.
func (t *LiveTracks) Add(ctx context.Context, objectID string) error {
	unlock, err := t.State.GetNamedLock(statedb.StreamMediaLock(t.did))
	if err != nil {
		return err
	}
	defer unlock()
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.State.TagS3SegmentSession(ctx, objectID, t.session); err != nil {
		return fmt.Errorf("tag recording object: %w", err)
	}
	stored, err := t.State.RecordedTracksForSession(ctx, t.session)
	if err != nil {
		return err
	}
	if t.metas == nil || !t.matches(stored) {
		// New, or a redaction rewrote what this session had.
		err = t.reload(ctx, stored)
	} else {
		var obj *statedb.S3Segment
		if obj, err = t.State.GetS3Segment(ctx, objectID); err == nil && obj != nil {
			err = t.observe(ctx, obj)
		}
	}
	if err != nil {
		t.metas = nil
		return err
	}
	return t.publish(ctx, t.did, t.rows())
}

func liveTrackKey(id string, isRendition bool) string {
	if isRendition {
		return "r" + id
	}
	return id
}

func (t *LiveTracks) metaKey(obj *statedb.S3Segment) string {
	if obj == nil || obj.TrackID == 0 {
		return ""
	}
	return liveTrackKey(trackIDString(obj.TrackID), obj.IsRendition)
}

func (t *LiveTracks) metaFor(ctx context.Context, obj *statedb.S3Segment) *metafileBuilder {
	if t.metas == nil {
		t.metas = map[string]*metafileBuilder{}
	}
	if t.wallTimeline == nil {
		t.wallTimeline = map[int64]time.Duration{}
	}
	if t.wallRefClock == nil {
		t.wallRefClock = map[int64]captionRefClock{}
	}
	key := t.metaKey(obj)
	if m := t.metas[key]; m != nil {
		m.streamStartWallMs = t.streamStartMs
		return m
	}
	m := newMetafileBuilder(ctx, t.Store)
	m.trackOffsets = map[string]int64{}
	m.streamStartWallMs = t.streamStartMs
	m.timelineByWall = t.wallTimeline
	m.refClockByWall = t.wallRefClock
	t.metas[key] = m
	return m
}

func (t *LiveTracks) rows() []*statedb.RecordedTrack {
	rows := make([]*statedb.RecordedTrack, 0, len(t.tracks))
	for _, lt := range t.tracks {
		rows = append(rows, lt.row)
	}
	slices.SortFunc(rows, func(a, b *statedb.RecordedTrack) int {
		if a.IsRendition != b.IsRendition {
			if !a.IsRendition {
				return -1
			}
			return 1
		}
		return int(a.TrackID) - int(b.TrackID)
	})
	return rows
}

func (t *LiveTracks) matches(stored []*statedb.RecordedTrack) bool {
	if len(stored) != len(t.tracks) {
		return false
	}
	for _, row := range stored {
		lt := t.tracks[liveTrackKey(trackIDString(row.TrackID), row.IsRendition)]
		if lt == nil || lt.hash.CID() != row.CID {
			return false
		}
	}
	return true
}

// reload works the tracks out again from the recording's objects, under the
// records they already have.
func (t *LiveTracks) reload(ctx context.Context, stored []*statedb.RecordedTrack) error {
	t.metas = map[string]*metafileBuilder{}
	t.tracks = map[string]*liveTrack{}
	t.wallTimeline = map[int64]time.Duration{}
	t.wallRefClock = map[int64]captionRefClock{}
	t.streamStartMs = 0
	old := map[string]*statedb.RecordedTrack{}
	oldPlaces := map[string]map[int64]uint64{}
	for _, row := range stored {
		key := liveTrackKey(trackIDString(row.TrackID), row.IsRendition)
		old[key] = row
		if row.StartMs > 0 && (t.streamStartMs == 0 || row.StartMs < t.streamStartMs) {
			t.streamStartMs = row.StartMs
		}
		places, err := t.places(ctx, row)
		if err != nil {
			return err
		}
		oldPlaces[key] = places
	}
	if err := t.State.DeleteRecordedTrackParts(ctx, t.session); err != nil {
		return err
	}
	objs, err := t.State.S3SegmentsForSession(ctx, t.session)
	if err != nil {
		return err
	}
	for i := range objs {
		for _, seg := range objs[i].Segments {
			if seg.StartMs > 0 && (t.streamStartMs == 0 || seg.StartMs < t.streamStartMs) {
				t.streamStartMs = seg.StartMs
			}
		}
	}
	seeded := map[string]bool{}
	for i := range objs {
		mb := t.metaFor(ctx, &objs[i])
		key := t.metaKey(&objs[i])
		if !seeded[key] {
			seeded[key] = true
			for rowKey, row := range old {
				if row.IsRendition != objs[i].IsRendition {
					continue
				}
				if objs[i].TrackID != 0 && row.TrackID != objs[i].TrackID {
					continue
				}
				id := trackIDString(row.TrackID)
				mb.startTimeline(id, row.BaseTicks)
				if mb.placed == nil {
					mb.placed = map[string]map[int64]uint64{}
				}
				mb.placed[id] = oldPlaces[rowKey]
			}
		}
		if err := t.observeAs(ctx, &objs[i], old); err != nil {
			return err
		}
	}
	for rowKey, row := range old {
		if t.tracks[rowKey] == nil {
			if err := t.unpublish(ctx, row); err != nil {
				return err
			}
		}
	}
	return nil
}

// places is where each segment of a track is on its timeline, by the time it was
// streamed.
func (t *LiveTracks) places(ctx context.Context, row *statedb.RecordedTrack) (map[int64]uint64, error) {
	_, parts, err := t.State.RecordedTrackVersion(ctx, row.CID)
	if err != nil {
		return nil, err
	}
	places := map[int64]uint64{}
	var at uint64
	for _, part := range parts {
		segs, err := decodeSegments(part.Segments)
		if err != nil {
			return nil, fmt.Errorf("decode segments of track %s: %w", row.URI, err)
		}
		for _, seg := range segs {
			start := at
			if seg.StartTicks != nil {
				start = *seg.StartTicks
			}
			if _, ok := places[seg.WallStartMs]; !ok {
				places[seg.WallStartMs] = start
			}
			at += seg.DurationTicks
		}
	}
	return places, nil
}

func (t *LiveTracks) observe(ctx context.Context, obj *statedb.S3Segment) error {
	return t.observeAs(ctx, obj, nil)
}

// observeAs adds an object's segments to the tracks. A track that is new here
// takes over the record it has in old, if any.
func (t *LiveTracks) observeAs(ctx context.Context, obj *statedb.S3Segment, old map[string]*statedb.RecordedTrack) error {
	r, err := t.Store.Open(ctx, obj.Key)
	if err != nil {
		return fmt.Errorf("open recording %s: %w", obj.Key, err)
	}
	defer r.Close()

	for _, seg := range obj.Segments {
		if seg.StartMs > 0 && (t.streamStartMs == 0 || seg.StartMs < t.streamStartMs) {
			t.streamStartMs = seg.StartMs
		}
	}
	mb := t.metaFor(ctx, obj)
	added := map[string][]recordedSegment{}
	mb.trackSegments = map[string][]MetafileSegment{}
	mb.runningOffset, mb.wallStart = 0, recordedAt(obj.Segments)
	var off int64
	err = unwrapEach(ctx, io.NewSectionReader(r, 0, r.Size()), func(ev *muxl.MuxlEvent) error {
		ids := sortedTrackIDs(ev)
		if err := mb.Observe(ev, ids); err != nil || !isSegmentEvent(ev) {
			return err
		}
		for _, id := range ids {
			lt, err := t.track(id, obj.IsRendition, old)
			if err != nil {
				return err
			}
			chunk := ev.Tracks[id]
			_, _ = lt.hash.Write(chunk)
			segs := mb.trackSegments[id]
			seg := segs[len(segs)-1]
			lt.ticks += seg.DurationTicks
			added[id] = append(added[id], recordedSegment{MetafileSegment: seg, ObjectOffset: off})
			off += int64(len(chunk))
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("read recording %s: %w", obj.Key, err)
	}

	meta := mb.Finalize("", 0)
	var parts []statedb.RecordedTrackPart
	for id, segs := range added {
		key := liveTrackKey(id, obj.IsRendition)
		lt := t.tracks[key]
		m := meta.Tracks[id]
		if m.Type == "unknown" {
			delete(t.tracks, key)
			continue
		}
		first, last := segs[0], segs[len(segs)-1]
		m.Segments = nil
		lt.desc.Meta = *meta
		lt.desc.Meta.Tracks = map[string]MetafileTrack{id: m}
		lt.desc.Blob = trackBlob(lt.row.TrackID, lt.hash.CID(), last.Offset+last.Size, m)
		lt.desc.Blob.DurationMS = ticksMS(lt.ticks, m.Timescale)
		if lt.row.StartMs == 0 {
			lt.row.StartMs, lt.row.BaseTicks = first.WallStartMs, first.FirstDecodeTicks
			if first.StartTicks != nil && first.FirstDecodeTicks >= *first.StartTicks {
				lt.row.BaseTicks -= *first.StartTicks
			}
		}
		lt.row.EndMs = last.WallStartMs + ticksMS(last.DurationTicks, m.Timescale)
		lt.row.CID, lt.row.Type, lt.row.Group = lt.desc.Blob.CID, m.Type, m.Group
		lt.row.UpdatedAt = time.Now().UTC()
		desc, err := json.Marshal(lt.desc)
		if err != nil {
			return err
		}
		lt.row.Track = string(desc)
		data, err := encodeSegments(segs)
		if err != nil {
			return err
		}
		parts = append(parts, statedb.RecordedTrackPart{TrackURI: lt.row.URI, Seq: lt.seq, CID: lt.row.CID, Size: lt.desc.Blob.Size, ObjectID: obj.ID, Segments: data})
		lt.seq++
	}
	return t.State.SaveRecordedTracks(ctx, t.rows(), parts)
}

func (t *LiveTracks) track(id string, isRendition bool, old map[string]*statedb.RecordedTrack) (*liveTrack, error) {
	key := liveTrackKey(id, isRendition)
	if lt := t.tracks[key]; lt != nil {
		return lt, nil
	}
	n, err := parseTrackID(id)
	if err != nil {
		return nil, err
	}
	row := old[key]
	if row == nil {
		now := time.Now().UTC()
		repoAuthority := t.did
		if isRendition && t.CLI != nil && t.CLI.ServerHost != "" && atproto.ServerRepo != nil {
			repoAuthority = t.CLI.ServerDID()
		}
		row = &statedb.RecordedTrack{
			URI:     fmt.Sprintf("at://%s/%s/%s", repoAuthority, constants.MUXL_TRACK, spid.TIDClock.Next()),
			RepoDID: t.did, Session: t.session, TrackID: n, IsRendition: isRendition, CreatedAt: now, UpdatedAt: now,
		}
	}
	lt := &liveTrack{row: row, hash: bdasl.NewWriter()}
	if t.tracks == nil {
		t.tracks = map[string]*liveTrack{}
	}
	t.tracks[key] = lt
	return lt, nil
}

// publish writes the records of tracks whose content has changed since they
// were last published, and the origin records that say this node has it.
func (r *Recordings) publish(ctx context.Context, did string, rows []*statedb.RecordedTrack) error {
	blobs := make([]TrackBlob, len(rows))
	stale := false
	for i, row := range rows {
		var desc recordedTrack
		if err := json.Unmarshal([]byte(row.Track), &desc); err != nil {
			return fmt.Errorf("decode recorded track %s: %w", row.URI, err)
		}
		blobs[i] = desc.Blob
		stale = stale || row.CID != row.PublishedCID
	}
	if !stale {
		return nil
	}
	markRenditions(blobs)
	var streamerWrites, stationWrites []recordWrite
	var streamerIdx, stationIdx []int
	for i, row := range rows {
		isStation := syntax.ATURI(row.URI).Authority().String() != did
		defaultSigner := ""
		if !isStation && r.SigningKey != nil {
			defaultSigner = r.SigningKey(did)
		}
		rec := trackRecord(blobs[i], defaultSigner, row.CreatedAt.Format("2006-01-02T15:04:05.000Z"))
		foundSource := blobs[i].Source == 0 && !row.IsRendition
		for j, src := range blobs {
			if rows[j].IsRendition {
				continue
			}
			if src.ID == blobs[i].Source || (row.IsRendition && src.Type == "video") {
				foundSource = true
				rec.DerivedFrom = []ingdasl.MuxlTrack_DerivedFrom_Elem{{MuxlTrack_TrackSource: &ingdasl.MuxlTrack_TrackSource{Cid: src.CID, Uri: &rows[j].URI}}}
				if blobs[i].Signer != "" {
					rec.Signers = []ingdasl.MuxlTrack_Signers_Elem{{MuxlTrack_DidSigner: &ingdasl.MuxlTrack_DidSigner{Did: blobs[i].Signer}}}
				} else {
					rec.Signers = nil
				}
				break
			}
		}
		if isStation && !foundSource {
			// Wait until the source track is present so derivedFrom has a valid reference.
			continue
		}
		w := recordWrite{uri: row.URI, rec: rec, exists: row.RecordCID != ""}
		if isStation {
			stationWrites = append(stationWrites, w)
			stationIdx = append(stationIdx, i)
		} else {
			streamerWrites = append(streamerWrites, w)
			streamerIdx = append(streamerIdx, i)
		}
	}
	if len(streamerWrites) > 0 {
		client, err := r.clientFor(ctx, did)
		if err != nil {
			return err
		}
		if err := writeRecords(ctx, client, did, streamerWrites); err != nil {
			return fmt.Errorf("write track records: %w", err)
		}
		for k, idx := range streamerIdx {
			row := rows[idx]
			cid, data, err := encodeRecord(streamerWrites[k].rec)
			if err != nil {
				return err
			}
			if err := r.host(ctx, rkeyOf(row.URI), blobs[idx]); err != nil {
				return err
			}
			if err := r.State.IndexOwnTrack(ctx, streamerWrites[k].rec, row.URI, cid, data); err != nil {
				return fmt.Errorf("index track record: %w", err)
			}
			row.RecordCID, row.PublishedCID = cid, row.CID
		}
	}
	for k, idx := range stationIdx {
		row := rows[idx]
		w := stationWrites[k]
		if err := atproto.CommitServerRepoRecord(ctx, r.CLI, constants.MUXL_TRACK, rkeyOf(row.URI), w.rec); err != nil {
			return fmt.Errorf("commit station track record: %w", err)
		}
		cid, data, err := encodeRecord(w.rec)
		if err != nil {
			return err
		}
		if err := r.host(ctx, rkeyOf(row.URI), blobs[idx]); err != nil {
			return err
		}
		if err := r.State.IndexOwnTrack(ctx, w.rec, row.URI, cid, data); err != nil {
			return fmt.Errorf("index station track record: %w", err)
		}
		row.RecordCID, row.PublishedCID = cid, row.CID
	}
	if err := r.State.SaveRecordedTracks(ctx, rows, nil); err != nil {
		return err
	}
	log.Log(ctx, "published recorded tracks", "did", did, "tracks", len(rows), "duration_ms", tracksDurationMS(blobs))
	if r.Published != nil {
		r.Published(ctx, did)
	}
	return nil
}

// host attests that this node has a track, in one origin record for all of the
// versions of it.
func (r *Recordings) host(ctx context.Context, rkey string, b TrackBlob) error {
	if err := r.State.IndexOwnMediaOriginAt(ctx, rkey, b.CID, b.Size, trackMimeType); err != nil {
		return err
	}
	if err := publishOriginAt(ctx, r.CLI, rkey, b.CID, b.Size, trackMimeType); err != nil {
		return fmt.Errorf("publish origin: %w", err)
	}
	return nil
}

// unpublish deletes the record of a track that has nothing left in it.
func (r *Recordings) unpublish(ctx context.Context, row *statedb.RecordedTrack) error {
	if row.RecordCID != "" {
		aturi := syntax.ATURI(row.URI)
		if aturi.Authority().String() != row.RepoDID && r.CLI != nil && atproto.ServerRepo != nil {
			if err := atproto.DeleteServerRepoRecord(ctx, r.CLI, constants.MUXL_TRACK, rkeyOf(row.URI)); err != nil {
				return fmt.Errorf("delete station track record: %w", err)
			}
		} else {
			client, err := r.clientFor(ctx, row.RepoDID)
			if err != nil {
				return err
			}
			if err := deleteRecord(ctx, client, aturi); err != nil {
				return fmt.Errorf("delete track record: %w", err)
			}
		}
	}
	return r.State.DeleteRecordedTrack(ctx, row.URI)
}

// Finish ends a recording: each track's bytes move out of the recording's
// objects into a blob of its own, which has the CID its record names.
func (r *Recordings) Finish(ctx context.Context, did, session string) error {
	unlock, err := r.State.GetNamedLock(statedb.StreamMediaLock(did))
	if err != nil {
		return err
	}
	defer unlock()
	rows, err := r.State.RecordedTracksForSession(ctx, session)
	if err != nil {
		return err
	}
	view := &recordedStore{Store: r.Store, state: r.State}
	if rs, ok := r.Store.(*recordedStore); ok {
		view = rs
	}
	for _, row := range rows {
		if row.EndedAt != nil {
			continue
		}
		meta, clip, err := view.version(ctx, row.CID)
		if err != nil {
			return err
		}
		if meta == nil {
			return fmt.Errorf("recorded track %s has no content", row.URI)
		}
		if err := storeTrack(ctx, view.Store, row.CID, clip); err != nil {
			return fmt.Errorf("store track %s: %w", row.URI, err)
		}
		meta.Recording = false
		if err := writeMetafile(ctx, view.Store, row.CID, meta); err != nil {
			return err
		}
	}
	if err := r.publish(ctx, did, rows); err != nil {
		// Records name content that goes away with the recording's objects, so
		// keep trying, unless there are none.
		recorded := slices.ContainsFunc(rows, func(row *statedb.RecordedTrack) bool { return row.RecordCID != "" })
		if recorded && time.Since(rows[0].UpdatedAt) < 24*time.Hour {
			return err
		}
		log.Warn(ctx, "ending a recording without publishing its tracks", "did", did, "error", err)
	}
	now := time.Now().UTC()
	for _, row := range rows {
		if row.EndedAt == nil {
			row.EndedAt = &now
		}
	}
	if err := r.State.SaveRecordedTracks(ctx, rows, nil); err != nil {
		return err
	}
	if r.Finished != nil && len(rows) > 0 {
		r.Finished(ctx, did, rows)
	}
	return nil
}

func storeTrack(ctx context.Context, store blob.Store, cid string, clip *Clip) error {
	w, err := store.NewWriter(ctx, BlobsPrefix+cid+".mp4", trackMimeType)
	if err != nil {
		return err
	}
	defer w.Close()
	hash := bdasl.NewWriter()
	if err := clip.WriteSegments(ctx, io.MultiWriter(w, hash)); err != nil {
		return err
	}
	if got := hash.CID(); got != cid {
		return fmt.Errorf("content is %s, not %s", got, cid)
	}
	return w.Complete()
}

// DropObjects deletes a finished recording's objects that were only kept for
// DVR, and with them the older versions of its tracks.
func (r *Recordings) DropObjects(ctx context.Context, did, session string) error {
	unlock, err := r.State.GetNamedLock(statedb.StreamMediaLock(did))
	if err != nil {
		return err
	}
	defer unlock()
	objs, err := r.State.S3SegmentsForSession(ctx, session)
	if err != nil {
		return err
	}
	if err := r.State.DeleteRecordedTrackParts(ctx, session); err != nil {
		return err
	}
	for _, obj := range objs {
		if !obj.DVROnly {
			continue
		}
		// The object first: without its row, a later sweep wouldn't find it.
		if err := r.Store.Delete(ctx, obj.Key); err != nil && !errors.Is(err, blob.ErrNotFound) {
			return err
		}
		if err := r.State.DeleteS3SegmentIfKey(ctx, obj.ID, obj.Key); err != nil && !errors.Is(err, statedb.ErrStaleS3Segment) {
			return err
		}
	}
	return nil
}

// unwrapEach calls fn with each event of a stream of canonical segments.
func unwrapEach(ctx context.Context, r io.Reader, fn func(*muxl.MuxlEvent) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	events := make(chan *muxl.MuxlEvent, 16)
	unwrapped := make(chan error, 1)
	go func() {
		unwrapped <- muxl.RunMuxlUnwrapEvents(ctx, r, events)
		close(events)
	}()
	var fnErr error
	for ev := range events {
		if fnErr != nil {
			continue
		}
		if fnErr = fn(ev); fnErr != nil {
			cancel()
		}
	}
	err := <-unwrapped
	if fnErr != nil {
		return fnErr
	}
	if err != nil {
		return fmt.Errorf("muxl unwrap: %w", err)
	}
	return nil
}

func isSegmentEvent(ev *muxl.MuxlEvent) bool {
	return ev.Type == "segment" || ev.Type == "signed-segment"
}

func ticksMS(ticks uint64, timescale uint32) int64 {
	if timescale == 0 {
		return 0
	}
	return int64(ticks * 1000 / uint64(timescale))
}

type recordWrite struct {
	uri    string
	rec    *ingdasl.MuxlTrack
	exists bool
}

// writeRecords writes records in one commit where the PDS allows it.
func writeRecords(ctx context.Context, client XRPCClient, did string, writes []recordWrite) error {
	type write struct {
		Type       string                   `json:"$type"`
		Collection string                   `json:"collection"`
		Rkey       string                   `json:"rkey"`
		Value      *glex.LexiconTypeDecoder `json:"value"`
	}
	body := struct {
		Repo   string  `json:"repo"`
		Writes []write `json:"writes"`
	}{Repo: did}
	for _, w := range writes {
		op := "com.atproto.repo.applyWrites#create"
		if w.exists {
			op = "com.atproto.repo.applyWrites#update"
		}
		body.Writes = append(body.Writes, write{op, constants.MUXL_TRACK, rkeyOf(w.uri), &glex.LexiconTypeDecoder{Val: w.rec}})
	}
	var out struct{}
	err := client.Do(ctx, xrpc.Procedure, "application/json", "com.atproto.repo.applyWrites", map[string]any{}, body, &out)
	var xerr *xrpc.Error
	if err == nil || !errors.As(err, &xerr) || xerr.StatusCode != http.StatusBadRequest {
		return err
	}
	// A record this node believes is missing may be there, or the reverse,
	// when an earlier answer was lost. putRecord doesn't mind.
	log.Warn(ctx, "applyWrites refused, putting the records one by one", "did", did, "error", err)
	for _, w := range writes {
		in := comatproto.RepoPutRecord_Input{Collection: constants.MUXL_TRACK, Record: &glex.LexiconTypeDecoder{Val: w.rec}, Rkey: rkeyOf(w.uri), Repo: did}
		if err := client.Do(ctx, xrpc.Procedure, "application/json", "com.atproto.repo.putRecord", map[string]any{}, in, &comatproto.RepoPutRecord_Output{}); err != nil {
			return err
		}
	}
	return nil
}

func encodeRecord(rec *ingdasl.MuxlTrack) (string, []byte, error) {
	var buf bytes.Buffer
	if err := rec.MarshalCBOR(&buf); err != nil {
		return "", nil, err
	}
	cid, err := spid.GetCIDFromBytes(buf.Bytes())
	if err != nil {
		return "", nil, err
	}
	return cid.String(), buf.Bytes(), nil
}

func trackIDString(id uint32) string { return strconv.FormatUint(uint64(id), 10) }

func parseTrackID(id string) (uint32, error) {
	n, err := strconv.ParseUint(id, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("track id %q: %w", id, err)
	}
	return uint32(n), nil
}

func rkeyOf(uri string) string { return uri[strings.LastIndexByte(uri, '/')+1:] }
