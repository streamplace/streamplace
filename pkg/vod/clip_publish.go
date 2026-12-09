package vod

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/xrpc"
	glex "github.com/streamplace/glex/runtime"

	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/spid"
	"stream.place/streamplace/pkg/statedb"
)

// PublishedTrack pairs a published place.stream.media.track URI/CID with its record.
type PublishedTrack struct {
	URI    string
	CID    string
	Record *placestream.MediaTrack
}

// PublishClipResult carries the published place.stream.video identity and any tracks created for it.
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

	uri, cid, err := putVideoRecord(ctx, client, callerDID, video)
	if err != nil {
		return nil, err
	}
	return &PublishClipResult{URI: uri, CID: cid, Record: video}, nil
}

// LiveClipPublishInput specifies the target livestream(s) and wall-clock bounds of a zero-copy livestream clip.
type LiveClipPublishInput struct {
	CallerDID         string
	StreamerDID       string
	Start             time.Time
	End               time.Time
	PrimaryLivestream string
	Livestreams       []string
	LivestreamRefs    []comatproto.RepoStrongRef
	Clip              *Clip
	Title             string
	Description       string
}

// PublishLiveClip writes a zero-copy #sourceLivestream place.stream.video record into callerDID's repo,
// referencing the streamer's place.stream.livestream record(s) and wall-clock timestamps without creating
// standalone MUXL content blobs or media.track records.
func PublishLiveClip(ctx context.Context, state *statedb.StatefulDB, in LiveClipPublishInput) (*PublishClipResult, error) {
	if in.Clip == nil || len(in.Clip.parts) == 0 {
		return nil, ErrClipNotFound
	}
	client, err := getUserXRPCClient(ctx, state, in.CallerDID)
	if err != nil {
		return nil, fmt.Errorf("get user xrpc client: %w", err)
	}

	durationMS := in.End.Sub(in.Start).Milliseconds()
	if meta, _, merr := in.Clip.BuildVirtualMetafile(ctx); merr == nil && meta != nil {
		if probe := metafileToVODResult(meta); probe.DurationMS > 0 {
			durationMS = probe.DurationMS
		}
	}

	startMillis := in.Start.UnixMilli()
	if first := in.Clip.StartMs(); first > 0 && first < startMillis {
		startMillis = first
	}
	endMillis := in.End.UnixMilli()
	if last := in.Clip.EndMs(); last > endMillis {
		endMillis = last
	}
	if endMillis <= startMillis {
		endMillis = startMillis + max(durationMS, 1000)
	}

	srcLive := &placestream.MediaDefs_SourceLivestream{
		LexiconTypeID: "place.stream.media.defs#sourceLivestream",
		Streamer:      in.StreamerDID,
		Start:         time.UnixMilli(startMillis).UTC().Format(time.RFC3339Nano),
		End:           time.UnixMilli(endMillis).UTC().Format(time.RFC3339Nano),
	}
	if in.PrimaryLivestream != "" {
		primary := in.PrimaryLivestream
		srcLive.Livestream = &primary
	}
	if len(in.Livestreams) > 0 {
		srcLive.Livestreams = append([]string(nil), in.Livestreams...)
	}

	video := buildClipVideoRecord(in.Title, in.Description, durationMS)
	video.Source = placestream.Video_Source{
		MediaDefs_SourceLivestream: srcLive,
	}
	if len(in.LivestreamRefs) > 0 {
		conns := make([]placestream.Video_Connections_Elem, 0, len(in.LivestreamRefs))
		for i := range in.LivestreamRefs {
			ref := in.LivestreamRefs[i]
			if ref.Uri == "" || ref.Cid == "" {
				continue
			}
			conns = append(conns, placestream.Video_Connections_Elem{
				Video_Connection: &placestream.Video_Connection{
					LexiconTypeID: "place.stream.video#connection",
					Ref:           &ref,
				},
			})
		}
		if len(conns) > 0 {
			video.Connections = conns
		}
	}

	if midBytes, merr := in.Clip.MidpointSegmentBytes(ctx); merr == nil && len(midBytes) > 0 {
		var thumbBuf bytes.Buffer
		if terr := media.SegmentThumbnail(ctx, midBytes, &thumbBuf, thumbnailFormat); terr != nil {
			log.Warn(ctx, "publishLiveClip: midpoint thumbnail render failed; publishing without thumb", "error", terr)
		} else {
			var uploadOut comatproto.RepoUploadBlob_Output
			if uerr := client.Do(ctx, xrpc.Procedure, thumbnailMimeType, "com.atproto.repo.uploadBlob", nil, bytes.NewReader(thumbBuf.Bytes()), &uploadOut); uerr != nil {
				log.Warn(ctx, "publishLiveClip: thumbnail upload failed; publishing without thumb", "error", uerr)
			} else {
				video.Thumb = &uploadOut.Blob
			}
		}
	}

	uri, cid, err := putVideoRecord(ctx, client, in.CallerDID, video)
	if err != nil {
		return nil, err
	}
	return &PublishClipResult{
		URI:               uri,
		CID:               cid,
		Record:            video,
		SourceStreamerDID: in.StreamerDID,
	}, nil
}

// NewVODClip returns a *Clip over [firstIdx, firstIdx+count) canonical MUXL segments of a stored VOD blob.
func NewVODClip(ctx context.Context, store blob.Store, blobCID string, meta *Metafile, firstIdx, count int) (*Clip, error) {
	if count <= 0 || meta == nil {
		return nil, ErrClipNotFound
	}
	var firstTrack *MetafileTrack
	var firstID string
	for tid := range meta.Tracks {
		tr := meta.Tracks[tid]
		if len(tr.Segments) == 0 {
			continue
		}
		if firstID == "" || len(tid) < len(firstID) || (len(tid) == len(firstID) && tid < firstID) {
			firstID = tid
			firstTrack = &tr
		}
	}
	if firstTrack == nil || firstIdx < 0 || firstIdx >= len(firstTrack.Segments) {
		return nil, ErrClipNotFound
	}
	if firstIdx+count > len(firstTrack.Segments) {
		count = len(firstTrack.Segments) - firstIdx
	}

	key := BlobsPrefix + blobCID + ".mp4"
	r, err := store.Open(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("open content blob: %w", err)
	}
	totalSize := r.Size()
	_ = r.Close()

	startOff := meta.FlatHeaderSize + firstTrack.Segments[firstIdx].Offset
	endOff := totalSize
	if firstIdx+count < len(firstTrack.Segments) {
		endOff = meta.FlatHeaderSize + firstTrack.Segments[firstIdx+count].Offset
	}
	if startOff < 0 || endOff <= startOff || endOff > totalSize {
		return nil, ErrClipNotFound
	}
	return &Clip{
		store: store,
		parts: []clipPart{{key: key, off: startOff, size: endOff - startOff}},
	}, nil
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

func putVideoRecord(ctx context.Context, client XRPCClient, did string, video *placestream.Video) (string, string, error) {
	return putVideoRecordWithRkey(ctx, client, did, spid.TIDClock.Next().String(), video)
}

func putVideoRecordWithRkey(ctx context.Context, client XRPCClient, did, rkey string, video *placestream.Video) (string, string, error) {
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
