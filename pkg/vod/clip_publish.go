package vod

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/xrpc"
	"github.com/google/uuid"
	glex "github.com/streamplace/glex/runtime"

	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/spid"
	"stream.place/streamplace/pkg/statedb"
)

// PublishClipResult is a published clip: its video record, and any track records made for it.
type PublishClipResult struct {
	URI               string
	CID               string
	Record            *placestream.Video
	Tracks            []PublishedTrack
	SourceStreamerDID string
}

// PublishVODClip writes a zero-copy sourceClip place.stream.video record into callerDID's repo.
func PublishVODClip(ctx context.Context, state *statedb.StatefulDB, store blob.Store, callerDID, rootVideoURI, blobCID string, startMS, endMS int64, title, description string) (*PublishClipResult, error) {
	client, err := getUserXRPCClient(ctx, state, callerDID)
	if err != nil {
		return nil, fmt.Errorf("get user xrpc client: %w", err)
	}

	video := buildClipVideoRecord(title, description, endMS-startMS)
	video.Source = placestream.Video_Source{
		MediaDefs_SourceClip: &placestream.MediaDefs_SourceClip{
			LexiconTypeID: "place.stream.media.defs#sourceClip",
			Video:         rootVideoURI,
			Start:         startMS,
			End:           endMS,
		},
	}

	if blobCID != "" && store != nil {
		targetMS := startMS + (endMS-startMS)/2
		if thumb, terr := generateAndUploadThumbnailAt(ctx, client, store, blobCID, targetMS); terr != nil {
			log.Warn(ctx, "publishVODClip: thumbnail generation failed; publishing without thumb", "error", terr)
		} else {
			video.Thumb = thumb
		}
	}

	uri, cid, err := putVideoRecord(ctx, client, callerDID, spid.TIDClock.Next().String(), video)
	if err != nil {
		return nil, err
	}
	return &PublishClipResult{URI: uri, CID: cid, Record: video}, nil
}

// LiveClipInput is a clip of a livestream to publish.
type LiveClipInput struct {
	CallerDID, StreamerDID string
	Livestreams            []comatproto.RepoStrongRef
	Clip                   *Clip
	Title                  string
	Description            string
	// Transcribe, when set, publishes the clip's transcripts, given the URI its
	// video record will have, its audio track and its length, and returns them.
	Transcribe func(ctx context.Context, video string, audio *comatproto.RepoStrongRef, length time.Duration) []comatproto.RepoStrongRef
}

// PublishLiveClip stores a clip's segments, signatures included, as tracks of
// their own. The track records, which cover just the clip, go in the
// streamer's repo; the video record that names them goes in the caller's.
func (r *Recordings) PublishLiveClip(ctx context.Context, in LiveClipInput) (*PublishClipResult, error) {
	client, err := r.clientFor(ctx, in.CallerDID)
	if err != nil {
		return nil, fmt.Errorf("get user xrpc client: %w", err)
	}
	streamerClient, err := r.clientFor(ctx, in.StreamerDID)
	if err != nil {
		return nil, fmt.Errorf("get streamer's xrpc client: %w", err)
	}

	segments, closeParts, err := in.Clip.open(ctx)
	if err != nil {
		return nil, err
	}
	defer closeParts()
	blobs, err := splitTracks(ctx, r.Store, StagingPrefix+"clip-"+uuid.NewString(), segments, in.Clip.recorded())
	if err != nil {
		return nil, err
	}
	for _, t := range blobs {
		if err := r.host(ctx, t.CID, t); err != nil {
			return nil, err
		}
	}
	// A redaction of the stream only finds clips that have these records.
	tracks, err := publishMuxlTracks(ctx, streamerClient, in.StreamerDID, r.SigningKey(in.StreamerDID), blobs, nil)
	if err != nil {
		return nil, fmt.Errorf("publish the clip's tracks for the streamer: %w", err)
	}
	if err := r.remember(ctx, in.StreamerDID, in.Clip, tracks); err != nil {
		return nil, err
	}

	video := buildClipVideoRecord(in.Title, in.Description, tracksDurationMS(blobs))
	video.Source.MediaDefs_SourceTracks = sourceTracks(trackRefs(tracks))
	rkey := spid.TIDClock.Next().String()
	connections := in.Livestreams
	if in.Transcribe != nil {
		uri := fmt.Sprintf("at://%s/%s/%s", in.CallerDID, constants.PLACE_STREAM_VIDEO, rkey)
		connections = append(slices.Clone(connections), in.Transcribe(ctx, uri, audioTrack(blobs, tracks), time.Duration(video.DurationMs)*time.Millisecond)...)
	}
	video.Connections = videoConnections(connections)
	if thumb, terr := generateAndUploadThumbnail(ctx, client, r.Store, primaryTrack(blobs).CID); terr != nil {
		log.Warn(ctx, "publishLiveClip: thumbnail generation failed; publishing without thumb", "error", terr)
	} else {
		video.Thumb = thumb
	}

	uri, cid, err := putVideoRecord(ctx, client, in.CallerDID, rkey, video)
	if err != nil {
		return nil, err
	}
	return &PublishClipResult{URI: uri, CID: cid, Record: video, Tracks: tracks, SourceStreamerDID: in.StreamerDID}, nil
}

// remember notes when the tracks of a clip were streamed, so that a redaction of
// the stream finds them.
func (r *Recordings) remember(ctx context.Context, did string, clip *Clip, tracks []PublishedTrack) error {
	session := spid.TIDClock.Next().String()
	now := time.Now().UTC()
	var rows []*statedb.RecordedTrack
	for _, t := range tracks {
		meta, err := readMetafile(ctx, r.Store, t.Blob.CID)
		if err != nil {
			return err
		}
		meta.Tracks = nil
		desc, err := json.Marshal(recordedTrack{Blob: t.Blob, Meta: *meta})
		if err != nil {
			return err
		}
		rows = append(rows, &statedb.RecordedTrack{
			URI: t.Ref.Uri, RepoDID: did, Session: session, TrackID: t.Blob.ID,
			CID: t.Blob.CID, RecordCID: t.Ref.Cid, PublishedCID: t.Blob.CID, Type: t.Blob.Type, Group: t.Blob.Group, Track: string(desc),
			StartMs: clip.Start().UnixMilli(), EndMs: clip.LastStart().Add(maxSegmentGap).UnixMilli(),
			CreatedAt: now, UpdatedAt: now, EndedAt: &now,
		})
	}
	return r.State.SaveRecordedTracks(ctx, rows, nil)
}

// audioTrack is the published record of the main audio, if there is one.
func audioTrack(blobs []TrackBlob, tracks []PublishedTrack) *comatproto.RepoStrongRef {
	for _, b := range byKind(blobs) {
		if b.Type != "audio" {
			continue
		}
		for i := range tracks {
			if tracks[i].Blob.CID == b.CID {
				return &tracks[i].Ref
			}
		}
	}
	return nil
}

// NewVODClip returns the segments of a stored video that overlap [startMS,
// endMS) as a Clip: its source video, and one encoding of each audio track.
func NewVODClip(store blob.Store, meta *Metafile, startMS, endMS *int64) (*Clip, error) {
	ids := exportTracks(meta)
	segs := make([][]MetafileSegment, len(ids))
	gops := 0
	for i, id := range ids {
		segs[i], _ = FilterSegments(meta.Tracks[id].Segments, meta.Tracks[id].Timescale, startMS, endMS)
		gops = max(gops, len(segs[i]))
	}
	c := &Clip{store: store}
	for gop := range gops {
		for i, id := range ids {
			if gop < len(segs[i]) {
				seg := segs[i][gop]
				c.parts = append(c.parts, clipPart{key: BlobsPrefix + meta.Tracks[id].BlobCID + ".mp4", off: meta.FlatHeaderSize + seg.Offset, size: seg.Size})
			}
		}
	}
	if len(c.parts) == 0 {
		return nil, ErrClipNotFound
	}
	return c, nil
}

// exportTracks picks the tracks of a downloaded MP4, in track ID order: one
// video, and one encoding of each audio group, AAC where there is one.
func exportTracks(meta *Metafile) []string {
	var video string
	audio := map[uint32]string{}
	for _, id := range sortTrackIDs(slices.Collect(maps.Keys(meta.Tracks))) {
		switch t := meta.Tracks[id]; {
		case len(t.Segments) == 0:
		case t.Type == "video" && video == "":
			video = id
		case t.Type == "audio":
			if cur, ok := audio[t.Group]; !ok || (meta.Tracks[cur].Codec == "opus" && t.Codec != "opus") {
				audio[t.Group] = id
			}
		}
	}
	ids := slices.Collect(maps.Values(audio))
	if video != "" {
		ids = append(ids, video)
	}
	return sortTrackIDs(ids)
}

func buildClipVideoRecord(title, description string, durationMS int64) *placestream.Video {
	title = strings.TrimSpace(title)
	if title == "" {
		title = "Clip"
	}
	if durationMS < 1 {
		durationMS = 1
	}
	isClip := true
	video := &placestream.Video{
		LexiconTypeID: constants.PLACE_STREAM_VIDEO,
		Title:         title,
		DurationMs:    durationMS,
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
		IsClip:        &isClip,
	}
	if d := strings.TrimSpace(description); d != "" {
		video.Description = &d
	}
	return video
}

func putVideoRecord(ctx context.Context, client XRPCClient, did, rkey string, video *placestream.Video) (string, string, error) {
	inp := comatproto.RepoPutRecord_Input{
		Collection: constants.PLACE_STREAM_VIDEO,
		Record:     &glex.LexiconTypeDecoder{Val: video},
		Rkey:       rkey,
		Repo:       did,
	}
	var out comatproto.RepoPutRecord_Output
	if err := client.Do(ctx, xrpc.Procedure, "application/json", "com.atproto.repo.putRecord", map[string]any{}, inp, &out); err != nil {
		return "", "", fmt.Errorf("putRecord video: %w", err)
	}
	return out.Uri, out.Cid, nil
}

// TrackRange is a time range of the published tracks of a recording.
type TrackRange struct {
	Tracks         []comatproto.RepoStrongRef
	StartMS, EndMS int64
	// PrimaryCID is the content of the source video, or of the first track.
	PrimaryCID string
}

// RecordedRange finds the published tracks of one recording of did's stream
// that have every segment of clip, or returns nil.
func (r *Recordings) RecordedRange(ctx context.Context, did string, clip *Clip) (*TrackRange, error) {
	first, last := clip.Start(), clip.LastStart()
	rows, err := r.State.RecordedTracksInRange(ctx, did, first, last)
	if err != nil {
		return nil, err
	}
	bySession := map[string][]*statedb.RecordedTrack{}
	for _, row := range rows {
		if !strings.HasPrefix(row.URI, "at://"+did+"/") {
			continue
		}
		if row.PublishedCID == row.CID && row.StartMs <= first.UnixMilli() && row.EndMs > last.UnixMilli() {
			bySession[row.Session] = append(bySession[row.Session], row)
		}
	}
	for _, session := range bySession {
		primary := session[0]
		if i := slices.IndexFunc(session, func(row *statedb.RecordedTrack) bool { return row.Type == "video" }); i >= 0 {
			primary = session[i]
		}
		meta, err := readMetafile(ctx, r.Store, primary.CID)
		if err != nil {
			return nil, err
		}
		out := &TrackRange{PrimaryCID: primary.CID, StartMS: -1}
		found := 0
		for _, s := range gopSpans(meta) {
			if s.seg.WallStartMs < first.UnixMilli() || s.seg.WallStartMs > last.UnixMilli() {
				continue
			}
			if out.StartMS < 0 {
				out.StartMS = s.startMS
				if !s.exact {
					out.StartMS++ // rounded down, it would be in the segment before
				}
			}
			out.EndMS = s.endMS
			found++
		}
		if found < clip.Len() {
			continue
		}
		for _, row := range session {
			out.Tracks = append(out.Tracks, comatproto.RepoStrongRef{LexiconTypeID: "com.atproto.repo.strongRef", Uri: row.URI, Cid: row.RecordCID})
		}
		return out, nil
	}
	return nil, nil
}

// PublishTracksClip writes a video record in callerDID's repo that plays a range
// of a streamer's own track records.
func (r *Recordings) PublishTracksClip(ctx context.Context, callerDID string, rng *TrackRange, livestreams []comatproto.RepoStrongRef, title, description string) (*PublishClipResult, error) {
	client, err := r.clientFor(ctx, callerDID)
	if err != nil {
		return nil, fmt.Errorf("get user xrpc client: %w", err)
	}
	meta, err := readMetafile(ctx, r.Store, rng.PrimaryCID)
	if err != nil {
		return nil, err
	}
	var plays int64
	for _, t := range meta.Tracks {
		plays = max(plays, t.PlayedMS(rng.EndMS)-t.PlayedMS(rng.StartMS))
	}
	video := buildClipVideoRecord(title, description, plays)
	video.Source.MediaDefs_SourceTracksClip = &placestream.MediaDefs_SourceTracksClip{
		LexiconTypeID: "place.stream.media.defs#sourceTracksClip", Tracks: rng.Tracks, Start: rng.StartMS, End: rng.EndMS,
	}
	video.Connections = videoConnections(livestreams)
	if thumb, terr := generateAndUploadThumbnailAt(ctx, client, r.Store, rng.PrimaryCID, (rng.StartMS+rng.EndMS)/2); terr != nil {
		log.Warn(ctx, "publishTracksClip: thumbnail generation failed; publishing without thumb", "error", terr)
	} else {
		video.Thumb = thumb
	}
	uri, cid, err := putVideoRecord(ctx, client, callerDID, spid.TIDClock.Next().String(), video)
	if err != nil {
		return nil, err
	}
	return &PublishClipResult{URI: uri, CID: cid, Record: video}, nil
}

func videoConnections(refs []comatproto.RepoStrongRef) []placestream.Video_Connections_Elem {
	var out []placestream.Video_Connections_Elem
	for i := range refs {
		out = append(out, placestream.Video_Connections_Elem{
			Video_Connection: &placestream.Video_Connection{LexiconTypeID: "place.stream.video#connection", Ref: &refs[i]},
		})
	}
	return out
}
