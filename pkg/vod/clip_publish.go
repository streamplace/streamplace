package vod

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/xrpc"
	"github.com/google/uuid"
	glex "github.com/streamplace/glex/runtime"

	"stream.place/streamplace/pkg/bdasl"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/muxl"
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

// PublishLiveClip materializes a livestream Clip into the playback blob store (preserving live C2PA signatures)
// and publishes media.origin, media.track, and place.stream.video records.
func PublishLiveClip(ctx context.Context, cli *config.CLI, state *statedb.StatefulDB, store blob.Store, callerDID, streamerDID, signingKey string, livestreamRef *comatproto.RepoStrongRef, clip *Clip, title, description string) (*PublishClipResult, error) {
	client, err := getUserXRPCClient(ctx, state, callerDID)
	if err != nil {
		return nil, fmt.Errorf("get user xrpc client: %w", err)
	}

	stagingKey := StagingPrefix + "clip-" + uuid.NewString() + ".mp4"
	defer func() { _ = store.Delete(ctx, stagingKey) }()

	r, closeParts, err := clip.open(ctx)
	if err != nil {
		return nil, err
	}
	staging, err := store.NewWriter(ctx, stagingKey, "video/mp4")
	if err != nil {
		closeParts()
		return nil, fmt.Errorf("open clip staging writer: %w", err)
	}
	defer staging.Close()

	hasher := bdasl.NewWriter()
	counter := &countingWriter{}
	mb := newFragmentMetafileBuilder(ctx, store)
	tee := io.TeeReader(r, io.MultiWriter(hasher, counter, staging))

	eventCh := make(chan *muxl.MuxlEvent, 16)
	producerErr := make(chan error, 1)
	go func() {
		producerErr <- muxl.RunMuxlUnwrapEvents(ctx, tee, eventCh)
		close(eventCh)
	}()

	var obsErr error
	for ev := range eventCh {
		if e := mb.Observe(ev, sortedTrackIDs(ev)); e != nil && obsErr == nil {
			obsErr = e
		}
	}
	perr := <-producerErr
	closeParts()
	if perr != nil {
		return nil, fmt.Errorf("muxl unwrap clip: %w", perr)
	}
	if obsErr != nil {
		return nil, fmt.Errorf("build clip metafile: %w", obsErr)
	}
	if err := staging.Complete(); err != nil {
		return nil, fmt.Errorf("complete clip staging: %w", err)
	}

	muxlCID := hasher.CID()
	fragSize := counter.load()
	if fragSize == 0 {
		return nil, ErrClipNotFound
	}
	flatHeader, err := synthFlatHeaderForObjects(ctx, store, []string{stagingKey})
	if err != nil {
		return nil, fmt.Errorf("synthesize clip flat header: %w", err)
	}
	blobSize := int64(len(flatHeader)) + fragSize
	contentKey := BlobsPrefix + muxlCID + ".mp4"
	if err := assembleContentBlob(ctx, store, flatHeader, []string{stagingKey}, contentKey); err != nil {
		return nil, fmt.Errorf("assemble clip content blob: %w", err)
	}
	rkey := spid.TIDClock.Next().String()
	clipURI := fmt.Sprintf("at://%s/%s/%s", callerDID, constants.PLACE_STREAM_VIDEO, rkey)
	metafile := mb.Finalize(muxlCID, fragSize)
	metafile.FlatHeaderSize = int64(len(flatHeader))
	metafile.SourceDID = streamerDID
	metafile.SourceSigningKey = signingKey
	metafile.IsClip = true
	metafile.ClipURI = clipURI
	populateMetafileFromStore(ctx, store, muxlCID, metafile)
	if err := writeMetafile(ctx, store, muxlCID, metafile); err != nil {
		return nil, fmt.Errorf("write clip metafile: %w", err)
	}

	if err := PublishOrigin(ctx, cli, muxlCID, blobSize, "video/mp4"); err != nil {
		return nil, fmt.Errorf("publish clip origin: %w", err)
	}
	if state != nil {
		if err := state.IndexOwnMediaOrigin(ctx, muxlCID, blobSize, "video/mp4"); err != nil {
			log.Warn(ctx, "failed to index clip media.origin locally", "cid", muxlCID, "error", err)
		}
	}

	probe := metafileToVODResult(metafile)
	var trackRefs []comatproto.RepoStrongRef
	var publishedTracks []PublishedTrack
	if probe.Video != nil {
		ref, rec, err := publishTrackWithRecord(ctx, client, callerDID, muxlCID, blobSize, probe.DurationMS, probe.Video.TrackID, "video", signingKey, probe.Video, nil)
		if err != nil {
			return nil, err
		}
		trackRefs = append(trackRefs, *ref)
		publishedTracks = append(publishedTracks, PublishedTrack{URI: ref.Uri, CID: ref.Cid, Record: rec})
	}
	for i := range probe.Audio {
		a := &probe.Audio[i]
		ref, rec, err := publishTrackWithRecord(ctx, client, callerDID, muxlCID, blobSize, probe.DurationMS, a.TrackID, "audio", signingKey, nil, a)
		if err != nil {
			return nil, err
		}
		trackRefs = append(trackRefs, *ref)
		publishedTracks = append(publishedTracks, PublishedTrack{URI: ref.Uri, CID: ref.Cid, Record: rec})
	}
	if len(trackRefs) == 0 {
		return nil, ErrClipNotFound
	}

	video := buildClipVideoRecord(title, description, probe.DurationMS)
	video.Source = placestream.Video_Source{
		MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{
			LexiconTypeID: "place.stream.media.defs#sourceTracks",
			Tracks:        trackRefs,
		},
	}
	if livestreamRef != nil && livestreamRef.Uri != "" && livestreamRef.Cid != "" {
		refCopy := *livestreamRef
		video.Connections = []placestream.Video_Connections_Elem{
			{
				Video_Connection: &placestream.Video_Connection{
					LexiconTypeID: "place.stream.video#connection",
					Ref:           &refCopy,
				},
			},
		}
	}
	if thumb, terr := generateAndUploadThumbnailAt(ctx, client, store, muxlCID, -1); terr != nil {
		log.Warn(ctx, "publishLiveClip: thumbnail generation failed; publishing without thumb", "error", terr)
	} else {
		video.Thumb = thumb
	}

	uri, cid, err := putVideoRecordWithRkey(ctx, client, callerDID, rkey, video)
	if err != nil {
		return nil, err
	}
	return &PublishClipResult{
		URI:               uri,
		CID:               cid,
		Record:            video,
		Tracks:            publishedTracks,
		SourceStreamerDID: streamerDID,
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
	video := &placestream.Video{
		LexiconTypeID: constants.PLACE_STREAM_VIDEO,
		Title:         title,
		DurationMs:    durationMS,
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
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
