package vod

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/bluesky-social/indigo/xrpc"
	glex "github.com/streamplace/glex/runtime"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"stream.place/streamplace/pkg/comatproto"

	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/spid"
	"stream.place/streamplace/pkg/statedb"
)

// maxRepoVideoBytes is app.bsky.embed.video's maxSize.
const maxRepoVideoBytes = 100_000_000

// publishToRepo assembles a flat MP4 from the processed tracks, uploads it to
// the user's repo, and publishes track records referencing that blob.
func publishToRepo(ctx context.Context, state *statedb.StatefulDB, store blob.Store, uploadID, did string, tracks []TrackBlob) error {
	metas := make([]*Metafile, len(tracks))
	for i, t := range tracks {
		m, err := readMetafile(ctx, store, t.CID)
		if err != nil {
			return fmt.Errorf("read metafile %s: %w", t.CID, err)
		}
		metas[i] = m
	}
	clip, err := NewVODClip(store, MergeMetafiles(metas), nil, nil)
	if err != nil {
		return fmt.Errorf("assemble flat mp4: %w", err)
	}
	header, err := clip.Header(ctx)
	if err != nil {
		return fmt.Errorf("synthesize flat header: %w", err)
	}
	totalSize := int64(len(header)) + clip.BodySize()
	if totalSize > maxRepoVideoBytes {
		return fmt.Errorf("processed video is %d bytes, over the %d byte limit", totalSize, maxRepoVideoBytes)
	}
	tmp, err := os.CreateTemp("", "bsky-video-*.mp4")
	if err != nil {
		return fmt.Errorf("create temp mp4: %w", err)
	}
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
	}()
	if _, err := tmp.Write(header); err != nil {
		return fmt.Errorf("write flat header: %w", err)
	}
	if err := clip.WriteSegments(ctx, tmp); err != nil {
		return fmt.Errorf("write flat segments: %w", err)
	}
	client, err := getUserXRPCClient(ctx, state, did)
	if err != nil {
		return err
	}
	var out comatproto.RepoUploadBlob_Output
	if err := client.Do(ctx, xrpc.Procedure, "video/mp4", "com.atproto.repo.uploadBlob", nil, io.NewSectionReader(tmp, 0, totalSize), &out); err != nil {
		return fmt.Errorf("upload video blob: %w", err)
	}
	upload, err := state.GetUpload(ctx, uploadID)
	if err != nil {
		return fmt.Errorf("get upload: %w", err)
	}
	if upload == nil {
		return fmt.Errorf("upload %s not found", uploadID)
	}
	src, err := tracksForUpload(ctx, state, client, did, upload, &out.Blob)
	if err != nil {
		return err
	}
	if src == nil {
		return fmt.Errorf("upload %s has no tracks", uploadID)
	}
	// getJobStatus finds the tracks through the upload row, so recording them is required here.
	b, err := json.Marshal(trackRefsJSON(src.Tracks))
	if err != nil {
		return err
	}
	return state.SetUploadTrackURIs(ctx, uploadID, string(b))
}

// indexPublishedTracks indexes freshly-published track records locally so
// immediate playback and getJobStatus do not wait on the firehose.
func indexPublishedTracks(ctx context.Context, state *statedb.StatefulDB, tracks []PublishedTrack) {
	if state == nil {
		return
	}
	for _, t := range tracks {
		if t.Reused {
			continue
		}
		uri, err := syntax.ParseATURI(t.Ref.Uri)
		if err != nil {
			log.Warn(ctx, "putRecord returned an invalid track URI", "uri", t.Ref.Uri, "error", err)
			continue
		}
		switch rec := t.Record.(type) {
		case *ingdasl.MuxlTrack:
			if err := state.IndexMuxlTrack(ctx, *rec, uri, t.Ref.Cid); err != nil {
				log.Error(ctx, "failed to index published muxl.track locally", "uri", t.Ref.Uri, "error", err)
			}
		case *placestream.MediaTrack:
			if err := state.IndexMediaTrack(ctx, *rec, uri); err != nil {
				log.Error(ctx, "failed to index published media.track locally", "uri", t.Ref.Uri, "error", err)
			}
		}
	}
}

// trackRefJSON is the shape stored in Upload.TrackURIs.
type trackRefJSON struct {
	URI string `json:"uri"`
	CID string `json:"cid"`
}

// XRPCClient is the subset of indigo's xrpc.Client we actually call.
// Pulled out as an interface so tests / dev wrappers can substitute.
// Mirrors pkg/director's XRPCClient for consistency.
type XRPCClient interface {
	Do(ctx context.Context, method string, contentType string, path string, queryParams map[string]any, body any, out any) error
}

// publishParams bundles everything needed to publish the origin + track
// records for a processed VOD and store the results on the Upload row.
type publishParams struct {
	cli        *config.CLI
	state      *statedb.StatefulDB
	in         Input
	tracks     []TrackBlob
	signingKey string
}

// publishRecords does the post-processing record publish. With tracks
// deferred to publishDraft time, this now:
//
//  1. place.stream.media.origin in the SERVER's repo for each track's blob (we
//     attest that it is fetchable from us). Idempotent: rkey is the CID.
//  2. Stores the tracks + signing key + duration on the Upload row so
//     publishDraft can publish the ing.dasl.muxl.track records (and build the
//     video's source) at publish time.
//
// Track records are intentionally NOT published here: with drafts, the video
// record isn't visible until the user publishes, so publishing tracks at
// processing time would leak half-published content. publishDraft publishes
// them when the video record is created.
func publishRecords(ctx context.Context, p publishParams) error {
	ctx, span := vodTracer.Start(ctx, "vod.publishRecords", trace.WithAttributes(
		attribute.Int("tracks", len(p.tracks)),
		attribute.String("did", p.in.RepoDID),
	))
	defer span.End()

	var size int64
	for _, t := range p.tracks {
		size += t.Size
		if err := PublishOrigin(ctx, p.cli, t.CID, t.Size, trackMimeType); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "origin")
			return fmt.Errorf("publish origin: %w", err)
		}

		// The commit above reaches the local index by federating back to us over
		// the firehose, which is a single point of failure: miss that one event and
		// the video plays fine by direct link but never shows up in any listing,
		// with nothing to reconcile it later. Index it directly as well. Not fatal
		// — a VOD that published its records but lost a race with the indexer is
		// still a successful VOD, and the firehose upsert (or a reindex) converges
		// it. Idempotent either way, keyed by URI.
		if err := p.state.IndexOwnMediaOrigin(ctx, t.CID, t.Size, trackMimeType); err != nil {
			log.Error(ctx, "failed to index own media.origin locally", "cid", t.CID, "error", err)
		}
	}

	processed, err := json.Marshal(processedUpload{Tracks: p.tracks})
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "marshal_tracks")
		return fmt.Errorf("marshal tracks: %w", err)
	}

	cid, durationMS := primaryTrack(p.tracks).CID, tracksDurationMS(p.tracks)
	if err := p.state.SetUploadProcessed(ctx, p.in.UploadID, durationMS, cid, p.signingKey, string(processed), size); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "store_results")
		return fmt.Errorf("store processing results: %w", err)
	}

	span.SetStatus(codes.Ok, "")
	log.Log(ctx, "stored processing results (tracks deferred to publish)",
		"uploadId", p.in.UploadID, "cid", cid, "tracks", len(p.tracks), "duration_ms", durationMS)
	return nil
}

// processedUpload is the Upload row's probe_json. An upload processed before
// each track had its own blob has the VODResult fields instead of Tracks.
type processedUpload struct {
	media.VODResult
	Tracks []TrackBlob `json:"tracks,omitempty"`
}

func unmarshalProcessed(s string) (processedUpload, error) {
	if s == "" {
		return processedUpload{}, nil
	}
	var p struct {
		processedUpload
		LegacyAudio *media.VODAudioTrack `json:"audio"`
	}
	if err := json.Unmarshal([]byte(s), &p); err != nil {
		return processedUpload{}, fmt.Errorf("unmarshal processed upload: %w", err)
	}
	// Older uploads stored one audio object and implicitly used video ID 1 and audio ID 2.
	if p.Video != nil && p.Video.TrackID == 0 {
		p.Video.TrackID = 1
	}
	if p.LegacyAudio != nil {
		p.LegacyAudio.TrackID = 2
		p.Audio = []media.VODAudioTrack{*p.LegacyAudio}
	}
	return p.processedUpload, nil
}

// PublishOrigin attests that this server has the blob with the given
// CID. The record's rkey is the CID, so retries of the same processed
// VOD overwrite the existing record rather than accumulating dupes.
//
// Indexing is deliberately NOT done here: server-repo commits federate
// through the same firehose path as everything else, and the
// place.stream.media.origin case in pkg/atproto/sync.go handles the
// upsert into the local model. Keeping publish and index separate
// means this package can run as a standalone microservice without
// dragging the indexer along.
func PublishOrigin(ctx context.Context, cli *config.CLI, cid string, size int64, mimeType string) error {
	return publishOriginAt(ctx, cli, cid, cid, size, mimeType)
}

// publishOriginAt is PublishOrigin with another record key: that of a record
// which follows a track as its content changes.
func publishOriginAt(ctx context.Context, cli *config.CLI, rkey, cid string, size int64, mimeType string) error {
	ctx, span := vodTracer.Start(ctx, "vod.publishOrigin", trace.WithAttributes(
		attribute.String("cid", cid),
		attribute.Int64("size", size),
	))
	defer span.End()

	rec := &placestream.MediaOrigin{
		LexiconTypeID: constants.PLACE_STREAM_MEDIA_ORIGIN,
		Blob:          cid,
		Size:          size,
		MimeType:      mimeType,
	}
	if err := atproto.CommitServerRepoRecord(ctx, cli, constants.PLACE_STREAM_MEDIA_ORIGIN, rkey, rec); err != nil {
		span.RecordError(err)
		return err
	}
	log.Log(ctx, "published media.origin",
		"collection", constants.PLACE_STREAM_MEDIA_ORIGIN,
		"rkey", rkey,
		"cid", cid,
		"size", size,
	)
	return nil
}

// publishTrack creates one place.stream.media.track record in the
// user's repo: for an upload processed into one blob for all its tracks, or a
// session that can't write ing.dasl.muxl.track. trackID identifies the stream within the MUXL container.
// blobSize is the byte size of the shared MUXL container blob;
// durationMS is the source duration in milliseconds (same for every
// track of one upload since they all read from the same container).
// signingKey is the did:key whose ephemeral private half C2PA-signed
// this upload's segments — the same key signs every track of an upload.
// Exactly one of videoMeta / audioMeta should be non-nil; the other
// is ignored.
func publishTrack(ctx context.Context, client XRPCClient, did, cid string, blobSize, durationMS int64, trackID uint32, mediaType, signingKey string, videoMeta *media.VODVideoTrack, audioMeta *media.VODAudioTrack, repoBlob *glex.Blob) (*PublishedTrack, error) {
	ctx, span := vodTracer.Start(ctx, "vod.publishTrack", trace.WithAttributes(
		attribute.String("cid", cid),
		attribute.Int64("track_id", int64(trackID)),
		attribute.String("media_type", mediaType),
	))
	defer span.End()

	meta := &placestream.MediaTrack_CommonMetadata{
		LexiconTypeID: "place.stream.media.track#commonMetadata",
		DurationMs:    &durationMS,
	}
	if videoMeta != nil {
		// An upload's probe names the codec by caps ("x-h264"), a finalized
		// livestream's by its catalog string ("avc1.640028").
		codec, ok := media.VideoCodecForCaps("video/" + videoMeta.Codec)
		if !ok {
			codec, ok = media.VideoCodecForCatalog(videoMeta.Codec)
		}
		if !ok {
			return nil, fmt.Errorf("video codec %q has no place.stream name", videoMeta.Codec)
		}
		meta.Video = &placestream.Segment_Video{
			Codec:  codec.Name,
			Width:  int64(videoMeta.Width),
			Height: int64(videoMeta.Height),
		}
		if videoMeta.FPSDen > 0 {
			meta.Video.Framerate = &placestream.Segment_Framerate{
				Num: int64(videoMeta.FPSNum),
				Den: int64(videoMeta.FPSDen),
			}
		}
	}
	if audioMeta != nil {
		meta.Audio = &placestream.Segment_Audio{
			Codec:    audioCodecForLexicon(audioMeta),
			Rate:     int64(audioMeta.Rate),
			Channels: int64(audioMeta.Channels),
		}
	}

	var sigKeyPtr *string
	if signingKey != "" {
		sigKeyPtr = &signingKey
	}
	rec := &placestream.MediaTrack{
		LexiconTypeID: constants.PLACE_STREAM_MEDIA_TRACK,
		Track: placestream.MediaTrack_Track{
			MediaDefs_MuxlTrack: &placestream.MediaDefs_MuxlTrack{
				LexiconTypeID: "place.stream.media.defs#muxlTrack",
				Blob:          cid,
				Size:          &blobSize,
				TrackId:       strconv.FormatUint(uint64(trackID), 10),
				MediaType:     mediaType,
				SigningKey:    sigKeyPtr,
			},
		},
		Metadata: &placestream.MediaTrack_Metadata{
			MediaTrack_CommonMetadata: meta,
		},
		RepoBlob: repoBlob,
	}

	ref, err := putTrackRecord(ctx, client, did, constants.PLACE_STREAM_MEDIA_TRACK, rec)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("putRecord track %s: %w", mediaType, err)
	}
	span.SetAttributes(
		attribute.String("uri", ref.Uri),
		attribute.String("cid", ref.Cid),
	)
	log.Log(ctx, "published media.track",
		"mediaType", mediaType,
		"trackId", trackID,
		"uri", ref.Uri,
	)
	return &PublishedTrack{Ref: *ref, Record: rec}, nil
}

func putTrackRecord(ctx context.Context, client XRPCClient, did, collection string, rec glex.Record) (*comatproto.RepoStrongRef, error) {
	inp := comatproto.RepoPutRecord_Input{
		Collection: collection,
		Record:     &glex.LexiconTypeDecoder{Val: rec},
		Rkey:       spid.TIDClock.Next().String(),
		Repo:       did,
	}
	out := comatproto.RepoPutRecord_Output{}
	if err := client.Do(ctx, xrpc.Procedure, "application/json", "com.atproto.repo.putRecord", map[string]any{}, inp, &out); err != nil {
		return nil, err
	}
	return &comatproto.RepoStrongRef{
		LexiconTypeID: "com.atproto.repo.strongRef",
		Uri:           out.Uri,
		Cid:           out.Cid,
	}, nil
}

// getUserXRPCClient resolves the user's stored OAuth session, refreshes
// it if expiring, and returns an authenticated xrpc client targeting
// the user's PDS. Mirrors the pattern used by finalize_livestream and
// stream_session.
func getUserXRPCClient(ctx context.Context, state *statedb.StatefulDB, did string) (XRPCClient, error) {
	session, err := state.GetSessionByDID(did)
	if err != nil {
		return nil, fmt.Errorf("get oauth session for %s: %w", did, err)
	}
	if session == nil {
		return nil, fmt.Errorf("no oauth session for %s", did)
	}
	session, err = state.OATProxy.RefreshIfNeeded(session)
	if err != nil {
		return nil, fmt.Errorf("refresh oauth session for %s: %w", did, err)
	}
	client, err := state.OATProxy.GetXrpcClient(session)
	if err != nil {
		return nil, fmt.Errorf("get xrpc client for %s: %w", did, err)
	}
	return client, nil
}

// audioCodecForLexicon maps a parsebin caps name to one of the values
// allowed by the place.stream.segment#audio.codec enum
// ({"opus", "aac"}). When the chain transcoded the input audio to AAC,
// the probe reports codec="mpeg" with MPEGVersion=4 — that's AAC.
func audioCodecForLexicon(a *media.VODAudioTrack) string {
	switch a.Codec {
	case "x-opus":
		return "opus"
	case "mpeg":
		// MPEG-4 AAC (and MPEG-2 AAC) are both AAC for our purposes.
		return "aac"
	default:
		// Fall through to AAC; we transcoded everything else to AAC.
		return "aac"
	}
}
