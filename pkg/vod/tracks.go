package vod

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"time"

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
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/muxl"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/spid"
	"stream.place/streamplace/pkg/statedb"
)

const trackMimeType = "video/mp4"

// TrackBlob is one track of a processed VOD: a content-addressed blob holding
// only that track's canonical segments, and what its record says about it.
type TrackBlob struct {
	ID         uint32 `json:"id"` // MP4 track ID inside the segments
	CID        string `json:"cid"`
	Size       int64  `json:"size"`
	DurationMS int64  `json:"durationMs"`
	Type       string `json:"type"`
	Codec      string `json:"codec"` // WebCodecs string
	Width      uint32 `json:"width,omitempty"`
	Height     uint32 `json:"height,omitempty"`
	FPSNum     int    `json:"fpsNum,omitempty"`
	FPSDen     int    `json:"fpsDen,omitempty"`
	SampleRate uint32 `json:"sampleRate,omitempty"`
	Channels   uint32 `json:"channels,omitempty"`
	Group      uint32 `json:"group,omitempty"` // audio tracks sharing a nonzero group carry the same sound
	Language   string `json:"language,omitempty"`
	Source     uint32 `json:"source,omitempty"` // ID of the track this one was made from, if any
	Signer     string `json:"signer,omitempty"` // did:key that S2PA-signed this track's segments
}

// trackSplitter writes each track of a MUXL event stream to a blob of its own.
type trackSplitter struct {
	ctx     context.Context
	store   blob.Store
	staging string // key prefix of the blobs being written
	meta    *metafileBuilder
	writers map[string]*trackWriter
}

type trackWriter struct {
	key  string
	w    blob.Writer
	hash *bdasl.Writer
	size int64
}

func newTrackSplitter(ctx context.Context, store blob.Store, staging string) *trackSplitter {
	meta := newMetafileBuilder(ctx, store)
	meta.trackOffsets = map[string]int64{}
	return &trackSplitter{ctx: ctx, store: store, staging: staging, meta: meta, writers: map[string]*trackWriter{}}
}

func (s *trackSplitter) Observe(ev *muxl.MuxlEvent) error {
	ids := sortedTrackIDs(ev)
	if err := s.meta.Observe(ev, ids); err != nil {
		return fmt.Errorf("muxl metafile: %w", err)
	}
	if ev.Type != "segment" && ev.Type != "signed-segment" {
		return nil
	}
	for _, id := range ids {
		t := s.writers[id]
		if t == nil {
			key := s.staging + "-" + id + ".mp4"
			w, err := s.store.NewWriter(s.ctx, key, trackMimeType)
			if err != nil {
				return fmt.Errorf("start staging track %s: %w", id, err)
			}
			t = &trackWriter{key: key, w: w, hash: bdasl.NewWriter()}
			s.writers[id] = t
		}
		chunk := ev.Tracks[id]
		if _, err := t.w.Write(chunk); err != nil {
			return fmt.Errorf("write track %s: %w", id, err)
		}
		_, _ = t.hash.Write(chunk)
		t.size += int64(len(chunk))
	}
	return nil
}

// Finish moves every track to its content-addressed key and writes its
// metafile. The tracks come back in track ID order. A track of a kind this
// node doesn't know is dropped: there is no record to publish for it.
func (s *trackSplitter) Finish(ctx context.Context) ([]TrackBlob, error) {
	tracks := make([]TrackBlob, 0, len(s.writers))
	for id, t := range s.writers {
		n, err := strconv.ParseUint(id, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("track id %q: %w", id, err)
		}
		cid := t.hash.CID()
		meta := s.meta.finalizeTrack(id, cid, t.size)
		m := meta.Tracks[id]
		if m.Type == "unknown" {
			log.Warn(ctx, "dropping a VOD track of an unknown kind", "track", id, "bytes", t.size)
			continue
		}
		if err := runVODStage(ctx, stageStagingComplete, func(ctx context.Context) error {
			return completeStaging(ctx, t.w, t.key)
		}); err != nil {
			return nil, fmt.Errorf("complete track %s: %w", id, err)
		}
		if err := runVODStage(ctx, stageContentAddressCopy, func(ctx context.Context) error {
			return s.store.Move(ctx, t.key, BlobsPrefix+cid+".mp4")
		}); err != nil {
			return nil, fmt.Errorf("move track %s: %w", id, err)
		}
		if err := runVODStage(ctx, stageMetafile, func(ctx context.Context) error {
			return writeMetafile(ctx, s.store, cid, meta)
		}); err != nil {
			return nil, fmt.Errorf("write metafile of track %s: %w", id, err)
		}
		tracks = append(tracks, trackBlob(uint32(n), cid, t.size, m))
	}
	if len(tracks) == 0 {
		return nil, errors.New("no media tracks")
	}
	slices.SortFunc(tracks, func(a, b TrackBlob) int { return cmp.Compare(a.ID, b.ID) })
	return tracks, nil
}

func trackBlob(id uint32, cid string, size int64, m MetafileTrack) TrackBlob {
	return TrackBlob{
		ID: id, CID: cid, Size: size, DurationMS: metafileTrackDurationMS(m), Type: m.Type, Codec: m.Codec,
		Width: m.Width, Height: m.Height, SampleRate: m.SampleRate, Channels: m.Channels, Group: m.Group, Language: m.Language,
		Signer: m.SignerKey,
	}
}

// Close discards whatever Finish did not move. Safe to call after it.
func (s *trackSplitter) Close() {
	for id, t := range s.writers {
		if err := t.w.Close(); err != nil {
			log.Warn(s.ctx, "failed to discard a staged VOD track", "track", id, "error", err)
		}
	}
}

// primaryTrack is the track a VOD is known by where only one CID fits: its
// source video, or its first track when it has no video.
func primaryTrack(tracks []TrackBlob) TrackBlob {
	for _, t := range tracks {
		if t.Type == "video" {
			return t
		}
	}
	return tracks[0]
}

func tracksDurationMS(tracks []TrackBlob) int64 {
	var out int64
	for _, t := range tracks {
		out = max(out, t.DurationMS)
	}
	return out
}

// markRenditions sets Source on the tracks of a recording that were made from
// another. Renditions of the source video follow it in track ID order; audio
// tracks in the same group with another codec are re-encodes of the group's
// first track; text is captions of the main audio.
func markRenditions(tracks []TrackBlob) {
	sources := byKind(tracks)
	for i := range tracks {
		t := &tracks[i]
		for _, s := range sources {
			switch {
			case t.Type == "text" && s.Type == "audio":
			case t.Type == "video" && s.Type == "video":
			case t.Type == "audio" && s.Type == "audio" && s.Group == t.Group:
				if s.Codec == t.Codec && s.ID != t.ID {
					continue
				}
			default:
				continue
			}
			if s.ID != t.ID {
				t.Source = s.ID
			}
			break
		}
	}
}

// PublishedTrack is a track record in someone's repo.
type PublishedTrack struct {
	Ref    comatproto.RepoStrongRef
	Record glex.Record
	Blob   TrackBlob // unset for a track that shares its blob
	Reused bool      // true when an existing record was reused rather than written now
}

// errTrackScope means a session predates the ing.dasl.muxl.track scope.
var errTrackScope = errors.New("the account has to sign in again to publish tracks")

// publishTracks publishes a record per track: ing.dasl.muxl.track, or
// place.stream.media.track for a session that can't write those.
func publishTracks(ctx context.Context, client XRPCClient, did, signingKey string, tracks []TrackBlob, published map[string]comatproto.RepoStrongRef) ([]PublishedTrack, error) {
	return publishTracksWithRepoBlob(ctx, client, did, signingKey, tracks, published, nil)
}

func publishTracksWithRepoBlob(ctx context.Context, client XRPCClient, did, signingKey string, tracks []TrackBlob, published map[string]comatproto.RepoStrongRef, repoBlob *glex.Blob) ([]PublishedTrack, error) {
	out, err := publishMuxlTracksWithRepoBlob(ctx, client, did, signingKey, tracks, published, repoBlob)
	if errors.Is(err, errTrackScope) {
		log.Warn(ctx, "publishing place.stream.media.track records", "did", did, "error", err)
		return publishPlaceStreamTracks(ctx, client, did, signingKey, byKind(tracks), repoBlob)
	}
	return out, err
}

// byKind orders tracks so that sources come before the tracks made from them:
// video first, then audio, the main mix before any stems, then text.
func byKind(tracks []TrackBlob) []TrackBlob {
	kinds := []string{"video", "audio", "text"}
	ordered := slices.Clone(tracks)
	slices.SortStableFunc(ordered, func(a, b TrackBlob) int {
		return cmp.Or(slices.Index(kinds, a.Type)-slices.Index(kinds, b.Type), cmp.Compare(a.Group, b.Group))
	})
	return ordered
}

// publishMuxlTracks publishes one ing.dasl.muxl.track record per track. A track
// whose content already has a record in published, by CID, keeps that one.
func publishMuxlTracks(ctx context.Context, client XRPCClient, did, signingKey string, tracks []TrackBlob, published map[string]comatproto.RepoStrongRef) ([]PublishedTrack, error) {
	return publishMuxlTracksWithRepoBlob(ctx, client, did, signingKey, tracks, published, nil)
}

func publishMuxlTracksWithRepoBlob(ctx context.Context, client XRPCClient, did, signingKey string, tracks []TrackBlob, published map[string]comatproto.RepoStrongRef, repoBlob *glex.Blob) ([]PublishedTrack, error) {
	createdAt := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	out := make([]PublishedTrack, 0, len(tracks))
	sources := map[uint32]*ingdasl.MuxlTrack_TrackSource{}
	for _, t := range byKind(tracks) {
		rec := trackRecord(t, signingKey, createdAt)
		if src := sources[t.Source]; src != nil {
			rec.DerivedFrom = append(rec.DerivedFrom, ingdasl.MuxlTrack_DerivedFrom_Elem{MuxlTrack_TrackSource: src})
			if t.Signer != "" {
				rec.Signers = []ingdasl.MuxlTrack_Signers_Elem{{MuxlTrack_DidSigner: &ingdasl.MuxlTrack_DidSigner{Did: t.Signer}}}
			} else {
				// Fallback when segment signer wasn't captured; don't attribute to the streamer.
				rec.Signers = nil
			}
		}
		if repoBlob != nil {
			rec.DerivedFrom = append(rec.DerivedFrom, ingdasl.MuxlTrack_DerivedFrom_Elem{
				MuxlTrack_BlobSource: &ingdasl.MuxlTrack_BlobSource{Blob: *repoBlob},
			})
		}
		if ref, ok := published[t.CID]; ok {
			sources[t.ID] = &ingdasl.MuxlTrack_TrackSource{Cid: t.CID, Uri: &ref.Uri}
			out = append(out, PublishedTrack{Ref: ref, Record: rec, Blob: t, Reused: true})
			continue
		}
		ref, err := putTrackRecord(ctx, client, did, constants.MUXL_TRACK, rec)
		var xerr *xrpc.Error
		if len(out) == 0 && errors.As(err, &xerr) && xerr.StatusCode == http.StatusForbidden {
			return nil, fmt.Errorf("%w: %w", errTrackScope, err)
		}
		if err != nil {
			return nil, fmt.Errorf("putRecord %s track %d: %w", t.Type, t.ID, err)
		}
		sources[t.ID] = &ingdasl.MuxlTrack_TrackSource{Cid: t.CID, Uri: &ref.Uri}
		out = append(out, PublishedTrack{Ref: *ref, Record: rec, Blob: t})
		log.Log(ctx, "published muxl.track", "type", t.Type, "trackId", t.ID, "cid", t.CID, "uri", ref.Uri)
	}
	return out, nil
}

// publishPlaceStreamTracks publishes tracks that have a blob each as
// place.stream.media.track records.
func publishPlaceStreamTracks(ctx context.Context, client XRPCClient, did, signingKey string, tracks []TrackBlob, repoBlob *glex.Blob) ([]PublishedTrack, error) {
	out := make([]PublishedTrack, 0, len(tracks))
	for _, t := range tracks {
		var video *media.VODVideoTrack
		var audio *media.VODAudioTrack
		switch t.Type {
		case "video":
			video = &media.VODVideoTrack{Codec: t.Codec, Width: int(t.Width), Height: int(t.Height), FPSNum: t.FPSNum, FPSDen: t.FPSDen}
		case "audio":
			audio = &media.VODAudioTrack{Codec: "mpeg", Rate: int(t.SampleRate), Channels: int(t.Channels)}
			if t.Codec == "opus" {
				audio.Codec = "x-opus"
			}
		}
		pub, err := publishTrack(ctx, client, did, t.CID, t.Size, t.DurationMS, t.ID, t.Type, signingKey, video, audio, repoBlob)
		if err != nil {
			return nil, fmt.Errorf("publish %s track %d: %w", t.Type, t.ID, err)
		}
		pub.Blob = t
		out = append(out, *pub)
	}
	return out, nil
}

func trackRecord(t TrackBlob, signingKey, createdAt string) *ingdasl.MuxlTrack {
	rec := &ingdasl.MuxlTrack{
		LexiconTypeID: constants.MUXL_TRACK,
		Content:       ingdasl.MuxlTrack_Content{MuxlTrack_BdaslContent: &ingdasl.MuxlTrack_BdaslContent{Cid: t.CID, Size: t.Size}},
		DurationMs:    &t.DurationMS,
		CreatedAt:     createdAt,
	}
	if signer := cmp.Or(t.Signer, signingKey); signer != "" {
		rec.Signers = []ingdasl.MuxlTrack_Signers_Elem{{MuxlTrack_DidSigner: &ingdasl.MuxlTrack_DidSigner{Did: signer}}}
	}
	if t.Language != "" {
		rec.Language = &t.Language
	}
	switch t.Type {
	case "video":
		v := &ingdasl.MuxlTrack_Video{Codec: t.Codec, CodedWidth: int64(t.Width), CodedHeight: int64(t.Height)}
		if t.FPSNum > 0 && t.FPSDen > 0 {
			v.Framerate = &ingdasl.MuxlTrack_Video_Framerate{MuxlTrack_Rational: &ingdasl.MuxlTrack_Rational{Num: int64(t.FPSNum), Den: int64(t.FPSDen)}}
		}
		rec.Media.MuxlTrack_Video = v
	case "audio":
		rec.Media.MuxlTrack_Audio = &ingdasl.MuxlTrack_Audio{Codec: t.Codec, SampleRate: int64(t.SampleRate), NumberOfChannels: int64(t.Channels)}
	case "text":
		role := "caption"
		rec.Role = &role
		rec.Media.MuxlTrack_Text = &ingdasl.MuxlTrack_Text{Codec: t.Codec}
	}
	return rec
}

func trackRefs(tracks []PublishedTrack) []comatproto.RepoStrongRef {
	refs := make([]comatproto.RepoStrongRef, len(tracks))
	for i, t := range tracks {
		refs[i] = t.Ref
	}
	return refs
}

func sourceTracks(refs []comatproto.RepoStrongRef) *placestream.MediaDefs_SourceTracks {
	return &placestream.MediaDefs_SourceTracks{
		LexiconTypeID: "place.stream.media.defs#sourceTracks",
		Tracks:        refs,
	}
}

// PublishStationTrack commits a derived ing.dasl.muxl.track record to this
// node's server repo and indexes it locally so playback discovers it immediately.
func PublishStationTrack(ctx context.Context, cli *config.CLI, state *statedb.StatefulDB, rkey string, rec *ingdasl.MuxlTrack) (string, string, error) {
	if rkey == "" {
		rkey = spid.TIDClock.Next().String()
	}
	if err := atproto.CommitServerRepoRecord(ctx, cli, constants.MUXL_TRACK, rkey, rec); err != nil {
		return "", "", fmt.Errorf("commit station muxl.track: %w", err)
	}
	uri := fmt.Sprintf("at://%s/%s/%s", cli.ServerDID(), constants.MUXL_TRACK, rkey)
	cid, data, err := encodeRecord(rec)
	if err != nil {
		return "", "", fmt.Errorf("encode station muxl.track: %w", err)
	}
	if state != nil {
		if err := state.IndexOwnTrack(ctx, rec, uri, cid, data); err != nil {
			log.Error(ctx, "failed to index station muxl.track locally", "uri", uri, "error", err)
		}
	}
	return uri, cid, nil
}

// BuildDerivedTrackRecord builds an ing.dasl.muxl.track record for a transcoded
// track derived from sourceCID (and optional sourceURI).
func BuildDerivedTrackRecord(t TrackBlob, sourceCID, sourceURI, signerDID, createdAt string) *ingdasl.MuxlTrack {
	if createdAt == "" {
		createdAt = time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	}
	rec := trackRecord(t, signerDID, createdAt)
	src := &ingdasl.MuxlTrack_TrackSource{Cid: sourceCID}
	if sourceURI != "" {
		u := sourceURI
		src.Uri = &u
	}
	rec.DerivedFrom = []ingdasl.MuxlTrack_DerivedFrom_Elem{{MuxlTrack_TrackSource: src}}
	return rec
}

// StoreCanonicalTracks splits a stream of bare canonical MUXL segments into
// per-track content-addressed blobs and metafiles in store, returning the stored TrackBlobs.
func StoreCanonicalTracks(ctx context.Context, store blob.Store, staging string, r io.Reader) ([]TrackBlob, error) {
	return splitTracks(ctx, store, staging, r, nil)
}

// ReadMetafile loads a stored blob's playback metafile (blobs/<cid>.json).
func ReadMetafile(ctx context.Context, store blob.Store, cid string) (*Metafile, error) {
	return readMetafile(ctx, store, cid)
}
