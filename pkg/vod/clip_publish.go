package vod

import (
	"context"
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
	"stream.place/streamplace/pkg/config"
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
	// SigningKey is the did:key the streamer signs their segments with.
	SigningKey  string
	Livestreams []comatproto.RepoStrongRef
	Clip        *Clip
	Title       string
	Description string
	// Transcribe, when set, publishes the clip's transcripts, given the URI its
	// video record will have, its audio track and its length, and returns them.
	Transcribe func(ctx context.Context, video string, audio *comatproto.RepoStrongRef, length time.Duration) []comatproto.RepoStrongRef
}

// PublishLiveClip stores a clip's segments, signatures included, as tracks of
// their own. The track records, which cover just the clip, go in the
// streamer's repo; the video record that names them goes in the caller's.
func PublishLiveClip(ctx context.Context, cli *config.CLI, state *statedb.StatefulDB, store blob.Store, in LiveClipInput) (*PublishClipResult, error) {
	client, err := getUserXRPCClient(ctx, state, in.CallerDID)
	if err != nil {
		return nil, fmt.Errorf("get user xrpc client: %w", err)
	}
	streamerClient, err := getUserXRPCClient(ctx, state, in.StreamerDID)
	if err != nil {
		return nil, fmt.Errorf("get streamer's xrpc client: %w", err)
	}

	r, closeParts, err := in.Clip.open(ctx)
	if err != nil {
		return nil, err
	}
	defer closeParts()
	blobs, err := splitTracks(ctx, store, StagingPrefix+"clip-"+uuid.NewString(), r)
	if err != nil {
		return nil, err
	}
	for _, t := range blobs {
		if err := PublishOrigin(ctx, cli, t.CID, t.Size, trackMimeType); err != nil {
			return nil, fmt.Errorf("publish clip origin: %w", err)
		}
		if err := state.IndexOwnMediaOrigin(ctx, t.CID, t.Size, trackMimeType); err != nil {
			log.Warn(ctx, "failed to index clip media.origin locally", "cid", t.CID, "error", err)
		}
	}
	return publishClipRecords(ctx, store, client, streamerClient, in, blobs)
}

func publishClipRecords(ctx context.Context, store blob.Store, client, streamerClient XRPCClient, in LiveClipInput, blobs []TrackBlob) (*PublishClipResult, error) {
	tracks, err := publishTracks(ctx, streamerClient, in.StreamerDID, in.SigningKey, blobs)
	if err != nil {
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
	for i := range connections {
		video.Connections = append(video.Connections, placestream.Video_Connections_Elem{
			Video_Connection: &placestream.Video_Connection{LexiconTypeID: "place.stream.video#connection", Ref: &connections[i]},
		})
	}
	if thumb, terr := generateAndUploadThumbnail(ctx, client, store, primaryTrack(blobs).CID); terr != nil {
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

// audioTrack is the published record of the main audio, if there is one.
func audioTrack(blobs []TrackBlob, tracks []PublishedTrack) *comatproto.RepoStrongRef {
	for _, b := range blobs {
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
