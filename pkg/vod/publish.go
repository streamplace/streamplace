package vod

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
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
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/spid"
	"stream.place/streamplace/pkg/statedb"
)

// maxRepoVideoBytes is app.bsky.embed.video's maxSize.
const maxRepoVideoBytes = 100_000_000

// publishToRepo uploads a processed app.bsky.video upload's MP4 to the user's
// repo and publishes its track records, which reference that blob.
func publishToRepo(ctx context.Context, state *statedb.StatefulDB, store blob.Store, uploadID, did, contentKey string) error {
	r, err := store.Open(ctx, contentKey)
	if err != nil {
		return fmt.Errorf("open content blob: %w", err)
	}
	defer r.Close()
	if r.Size() > maxRepoVideoBytes {
		return fmt.Errorf("processed video is %d bytes, over the %d byte limit", r.Size(), maxRepoVideoBytes)
	}
	client, err := getUserXRPCClient(ctx, state, did)
	if err != nil {
		return err
	}
	var out comatproto.RepoUploadBlob_Output
	if err := client.Do(ctx, xrpc.Procedure, "video/mp4", "com.atproto.repo.uploadBlob", nil, io.NewSectionReader(r, 0, r.Size()), &out); err != nil {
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
	cid        string
	size       int64
	mimeType   string
	probe      media.VODResult
	signingKey string
}

// publishRecords does the post-processing record publish. With tracks
// deferred to publishDraft time, this now:
//
//  1. place.stream.media.origin in the SERVER's repo (we attest that this
//     blob is fetchable from us). Idempotent: rkey is the CID.
//  2. Stores the probe metadata + signing key + duration + CID on the Upload
//     row so publishDraft can publish the place.stream.media.track records
//     (and build the video's source) at publish time.
//
// Track records are intentionally NOT published here: with drafts, the video
// record isn't visible until the user publishes, so publishing tracks at
// processing time would leak half-published content. publishDraft publishes
// them when the video record is created.
func publishRecords(ctx context.Context, p publishParams) error {
	ctx, span := vodTracer.Start(ctx, "vod.publishRecords", trace.WithAttributes(
		attribute.String("cid", p.cid),
		attribute.String("did", p.in.RepoDID),
	))
	defer span.End()

	if err := PublishOrigin(ctx, p.cli, p.cid, p.size, p.mimeType); err != nil {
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
	if p.state != nil {
		if err := p.state.IndexOwnMediaOrigin(ctx, p.cid, p.size, p.mimeType); err != nil {
			log.Error(ctx, "failed to index own media.origin locally", "cid", p.cid, "error", err)
		}
	}

	// Serialize the probe so publishDraft can publish the track records later
	// without re-probing the blob.
	probeJSON, err := json.Marshal(p.probe)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "marshal_probe")
		return fmt.Errorf("marshal probe: %w", err)
	}

	if err := p.state.SetUploadProcessed(ctx, p.in.UploadID, p.probe.DurationMS, p.cid, p.signingKey, string(probeJSON), p.size); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "store_results")
		return fmt.Errorf("store processing results: %w", err)
	}

	span.SetStatus(codes.Ok, "")
	log.Log(ctx, "stored processing results (tracks deferred to publish)",
		"uploadId", p.in.UploadID, "cid", p.cid, "duration_ms", p.probe.DurationMS)
	return nil
}

func unmarshalProbe(s string) (media.VODResult, error) {
	if s == "" {
		return media.VODResult{}, nil
	}
	var p struct {
		media.VODResult
		LegacyAudio *media.VODAudioTrack `json:"audio"`
	}
	if err := json.Unmarshal([]byte(s), &p); err != nil {
		return media.VODResult{}, fmt.Errorf("unmarshal probe: %w", err)
	}
	// Older uploads stored one audio object and implicitly used video ID 1 and audio ID 2.
	if p.Video != nil && p.Video.TrackID == 0 {
		p.Video.TrackID = 1
	}
	if p.LegacyAudio != nil {
		p.LegacyAudio.TrackID = 2
		p.Audio = []media.VODAudioTrack{*p.LegacyAudio}
	}
	return p.VODResult, nil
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
	if err := atproto.CommitServerRepoRecord(ctx, cli, constants.PLACE_STREAM_MEDIA_ORIGIN, cid, rec); err != nil {
		span.RecordError(err)
		return err
	}
	log.Log(ctx, "published media.origin",
		"collection", constants.PLACE_STREAM_MEDIA_ORIGIN,
		"rkey", cid,
		"size", size,
	)
	return nil
}

// publishTrack creates one place.stream.media.track record in the
// user's repo for the MUXL container cid. trackID identifies the
// stream within it. repoBlob, when set, is the container's copy in the
// user's repo. The record is indexed locally right away when state is set.
// Exactly one of videoMeta / audioMeta should be non-nil; the other
// is ignored.
func publishTrack(ctx context.Context, state *statedb.StatefulDB, client XRPCClient, did, cid string, blobSize, durationMS int64, trackID uint32, mediaType, signingKey string, videoMeta *media.VODVideoTrack, audioMeta *media.VODAudioTrack, repoBlob *glex.Blob) (*comatproto.RepoStrongRef, error) {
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

	rec := &placestream.MediaTrack{
		LexiconTypeID: constants.PLACE_STREAM_MEDIA_TRACK,
		Track: placestream.MediaTrack_Track{
			MediaDefs_MuxlTrack: &placestream.MediaDefs_MuxlTrack{
				LexiconTypeID: "place.stream.media.defs#muxlTrack",
				Blob:          cid,
				Size:          &blobSize,
				TrackId:       strconv.FormatUint(uint64(trackID), 10),
				MediaType:     mediaType,
				SigningKey:    &signingKey,
			},
		},
		Metadata: &placestream.MediaTrack_Metadata{
			MediaTrack_CommonMetadata: meta,
		},
		RepoBlob: repoBlob,
	}

	rkey := spid.TIDClock.Next().String()
	inp := comatproto.RepoPutRecord_Input{
		Collection: constants.PLACE_STREAM_MEDIA_TRACK,
		Record:     &glex.LexiconTypeDecoder{Val: rec},
		Rkey:       rkey,
		Repo:       did,
	}
	out := comatproto.RepoPutRecord_Output{}
	if err := client.Do(ctx, xrpc.Procedure, "application/json", "com.atproto.repo.putRecord", map[string]any{}, inp, &out); err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("putRecord track %s: %w", mediaType, err)
	}
	span.SetAttributes(
		attribute.String("uri", out.Uri),
		attribute.String("cid", out.Cid),
	)
	log.Log(ctx, "published media.track",
		"mediaType", mediaType,
		"trackId", trackID,
		"uri", out.Uri,
	)
	if state == nil {
		// An import publishes without a statedb; the firehose indexes it.
	} else if uri, err := syntax.ParseATURI(out.Uri); err != nil {
		log.Warn(ctx, "putRecord returned an invalid track URI", "uri", out.Uri, "error", err)
	} else if err := state.IndexMediaTrack(ctx, *rec, uri); err != nil {
		log.Error(ctx, "failed to index published media.track locally", "uri", out.Uri, "error", err)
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
