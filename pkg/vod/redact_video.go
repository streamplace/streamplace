package vod

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/bluesky-social/indigo/xrpc"
	glex "github.com/streamplace/glex/runtime"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/statedb"
)

// VideoTrack is a track a video lists.
type VideoTrack struct {
	Ref  comatproto.RepoStrongRef
	Blob string
	// Record is nil for a place.stream.media.track, which can share its blob
	// with the video's other tracks.
	Record *ingdasl.MuxlTrack
}

// inherit gives a track that replaces another what only its record said.
func inherit(t, old TrackBlob) TrackBlob {
	t.FPSNum, t.FPSDen, t.Source = old.FPSNum, old.FPSDen, old.Source
	return t
}

// Video redacts one of the streamer's own videos: the tracks it lists, their
// records, and its own record. changed says that the tracks already aren't the
// ones the video's record was written for. It returns the tracks the video has
// now, or nil when the redaction doesn't touch it.
func (r *Redaction) Video(ctx context.Context, mm *media.MediaManager, uri string, video *placestream.Video, tracks []VideoTrack, changed bool) ([]PublishedTrack, error) {
	for _, t := range tracks {
		now, err := r.Blob(ctx, mm, t.Blob)
		if err != nil {
			return nil, fmt.Errorf("redact %s: %w", t.Ref.Uri, err)
		}
		changed = changed || len(now) != 1 || now[0].CID != t.Blob
	}
	if !changed {
		return nil, nil
	}
	client, err := r.clientFor(ctx, r.DID)
	if err != nil {
		return nil, err
	}
	var out []PublishedTrack
	shared := map[string]bool{}
	for _, t := range tracks {
		now, err := r.Blob(ctx, mm, t.Blob)
		if err != nil {
			return nil, err
		}
		var pub []PublishedTrack
		switch {
		case t.Record != nil:
			pub, err = r.updateTrack(ctx, client, t, now)
		case shared[t.Blob]:
		default:
			// Its tracks have a blob each now, so they get new records.
			shared[t.Blob] = true
			for _, b := range now {
				if err := r.host(ctx, b.CID, b); err != nil {
					return nil, err
				}
			}
			pub, err = publishTracks(ctx, client, r.DID, "", now, nil)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, pub...)
	}
	if len(out) == 0 {
		return out, nil // all of it was cut out
	}
	blobs := make([]TrackBlob, len(out))
	for i, t := range out {
		blobs[i] = t.Blob
	}
	video.Source = placestream.Video_Source{MediaDefs_SourceTracks: sourceTracks(trackRefs(out))}
	video.DurationMs = tracksDurationMS(blobs)
	if r.Mode != constants.RedactModeAudio {
		thumb, err := generateAndUploadThumbnail(ctx, client, r.Store, primaryTrack(blobs).CID)
		if err != nil {
			log.Warn(ctx, "a redacted video has no thumbnail now", "uri", uri, "error", err)
		}
		video.Thumb = thumb
	}
	if _, _, err := putVideoRecord(ctx, client, r.DID, rkeyOf(uri), video); err != nil {
		return nil, err
	}
	return out, nil
}

// updateTrack makes a track's record name what replaced its content.
func (r *Redaction) updateTrack(ctx context.Context, client XRPCClient, t VideoTrack, now []TrackBlob) ([]PublishedTrack, error) {
	if len(now) == 0 {
		return nil, deleteRecord(ctx, client, syntax.ATURI(t.Ref.Uri))
	}
	b, rec := now[0], *t.Record
	stale := b.CID != t.Blob
	rec.Content = ingdasl.MuxlTrack_Content{MuxlTrack_BdaslContent: &ingdasl.MuxlTrack_BdaslContent{Cid: b.CID, Size: b.Size}}
	rec.DurationMs = &b.DurationMS
	rec.DerivedFrom = slices.Clone(rec.DerivedFrom)
	for i, from := range rec.DerivedFrom {
		if src := from.MuxlTrack_TrackSource; src != nil {
			if was, ok := r.Replaced[src.Cid]; ok && len(was.Tracks) > 0 {
				moved := *src
				moved.Cid = was.Tracks[0].CID
				rec.DerivedFrom[i].MuxlTrack_TrackSource = &moved
				stale = true
			}
		}
	}
	if !stale {
		return []PublishedTrack{{Ref: t.Ref, Record: t.Record, Blob: b}}, nil
	}
	if b.CID != t.Blob {
		key, err := r.State.OwnMediaOriginKey(ctx, t.Blob)
		if err != nil {
			return nil, err
		}
		if err := r.host(ctx, key, b); err != nil {
			return nil, err
		}
	}
	in := comatproto.RepoPutRecord_Input{Collection: constants.MUXL_TRACK, Record: &glex.LexiconTypeDecoder{Val: &rec}, Rkey: rkeyOf(t.Ref.Uri), Repo: r.DID}
	var out comatproto.RepoPutRecord_Output
	if err := client.Do(ctx, xrpc.Procedure, "application/json", "com.atproto.repo.putRecord", map[string]any{}, in, &out); err != nil {
		return nil, fmt.Errorf("putRecord %s: %w", t.Ref.Uri, err)
	}
	ref := t.Ref
	ref.Cid = out.Cid
	return []PublishedTrack{{Ref: ref, Record: &rec, Blob: b}}, nil
}

// uploadTracks lists the blobs of a processed upload: just the CID of the one its
// tracks shared, for an upload from before each had its own.
func uploadTracks(u *statedb.Upload) ([]TrackBlob, error) {
	p, err := unmarshalProcessed(u.ProbeJSON)
	if err != nil {
		return nil, err
	}
	if len(p.Tracks) == 0 {
		return []TrackBlob{{CID: u.ContentCID}}, nil
	}
	return p.Tracks, nil
}

// Upload redacts a processed upload that may not be published yet.
func (r *Redaction) Upload(ctx context.Context, mm *media.MediaManager, u *statedb.Upload) error {
	if u.ProcessingStatus != "done" || u.ContentCID == "" {
		return nil
	}
	tracks, err := uploadTracks(u)
	if err != nil {
		return err
	}
	cids := make([]string, len(tracks))
	for i, t := range tracks {
		cids[i] = t.CID
	}
	if stored, err := r.Stored(ctx, cids...); err != nil || !stored {
		return err
	}
	var now []TrackBlob
	changed := false
	for _, t := range tracks {
		blobs, err := r.Blob(ctx, mm, t.CID)
		if err != nil {
			return fmt.Errorf("redact upload %s: %w", u.ID, err)
		}
		changed = changed || len(blobs) != 1 || blobs[0].CID != t.CID
		for _, b := range blobs {
			now = append(now, inherit(b, t))
		}
	}
	if !changed {
		return nil
	}
	if len(now) == 0 {
		return r.State.SetUploadFailed(ctx, u.ID, "everything in this video was redacted")
	}
	var size int64
	for _, t := range now {
		size += t.Size
		if err := r.host(ctx, t.CID, t); err != nil {
			return err
		}
	}
	probe, err := json.Marshal(processedUpload{Tracks: now})
	if err != nil {
		return err
	}
	if err := r.State.SetUploadProcessed(ctx, u.ID, tracksDurationMS(now), primaryTrack(now).CID, u.SigningKey, string(probe), size); err != nil {
		return err
	}
	if tracks[0].Type == "" {
		// Its records shared the old blob.
		if err := r.State.SetUploadTrackURIs(ctx, u.ID, ""); err != nil {
			return err
		}
	}
	return r.State.SyncDraftFromUpload(ctx, u.ID)
}
