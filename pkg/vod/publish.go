package vod

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/bluesky-social/indigo/xrpc"
	glex "github.com/streamplace/glex/runtime"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"stream.place/streamplace/pkg/comatproto"

	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/spid"
	"stream.place/streamplace/pkg/statedb"
)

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

// publishParams holds the processing results to persist on the Upload row.
type publishParams struct {
	state      *statedb.StatefulDB
	in         Input
	cid        string
	size       int64
	probe      media.VODResult
	signingKey string
}

// Processing is private. Persist the trusted probe and content CID for later
// creator publication, but do not announce the blob or publish tracks yet.
func publishRecords(ctx context.Context, p publishParams) error {
	ctx, span := vodTracer.Start(ctx, "vod.publishRecords", trace.WithAttributes(
		attribute.String("cid", p.cid),
		attribute.String("did", p.in.RepoDID),
	))
	defer span.End()

	// Serialize the probe so publishDraft can publish the track records later
	// without re-probing the blob.
	probeJSON, err := marshalProbe(p.probe)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "marshal_probe")
		return fmt.Errorf("marshal probe: %w", err)
	}

	if err := p.state.SetUploadProcessed(ctx, p.in.UploadID, p.probe.DurationMS, p.cid, p.signingKey, probeJSON, p.size); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "store_results")
		return fmt.Errorf("store processing results: %w", err)
	}

	span.SetStatus(codes.Ok, "")
	log.Log(ctx, "stored processing results (tracks deferred to publish)",
		"uploadId", p.in.UploadID, "cid", p.cid, "duration_ms", p.probe.DurationMS)
	return nil
}

// probeJSONShape mirrors media.VODResult's track fields, for serialization to
// the Upload row's probe_json column. Only the fields publishTrack consumes.
type probeJSONShape struct {
	DurationMS int64           `json:"durationMs"`
	Video      *videoProbeJSON `json:"video,omitempty"`
	Audio      *audioProbeJSON `json:"audio,omitempty"`
}
type videoProbeJSON struct {
	Codec  string `json:"codec"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	FPSNum int    `json:"fpsNum"`
	FPSDen int    `json:"fpsDen"`
}
type audioProbeJSON struct {
	Codec       string `json:"codec"`
	Rate        int    `json:"rate"`
	Channels    int    `json:"channels"`
	MPEGVersion int    `json:"mpegVersion"`
}

func marshalProbe(p media.VODResult) (string, error) {
	out := probeJSONShape{DurationMS: p.DurationMS}
	if p.Video != nil {
		out.Video = &videoProbeJSON{
			Codec: p.Video.Codec, Width: p.Video.Width, Height: p.Video.Height,
			FPSNum: p.Video.FPSNum, FPSDen: p.Video.FPSDen,
		}
	}
	if p.Audio != nil {
		out.Audio = &audioProbeJSON{
			Codec: p.Audio.Codec, Rate: p.Audio.Rate, Channels: p.Audio.Channels,
			MPEGVersion: p.Audio.MPEGVersion,
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// unmarshalProbe reverses marshalProbe.
func unmarshalProbe(s string) (media.VODResult, error) {
	if s == "" {
		return media.VODResult{}, nil
	}
	var pjs probeJSONShape
	if err := json.Unmarshal([]byte(s), &pjs); err != nil {
		return media.VODResult{}, fmt.Errorf("unmarshal probe: %w", err)
	}
	res := media.VODResult{DurationMS: pjs.DurationMS}
	if pjs.Video != nil {
		res.Video = &media.VODVideoTrack{
			Codec: pjs.Video.Codec, Width: pjs.Video.Width, Height: pjs.Video.Height,
			FPSNum: pjs.Video.FPSNum, FPSDen: pjs.Video.FPSDen,
		}
	}
	if pjs.Audio != nil {
		res.Audio = &media.VODAudioTrack{
			Codec: pjs.Audio.Codec, Rate: pjs.Audio.Rate, Channels: pjs.Audio.Channels,
			MPEGVersion: pjs.Audio.MPEGVersion,
		}
	}
	return res, nil
}

// PublishNodeOrigin commits a standalone node's hosting attestation keyed by CID.
// Stations publish from shared intent instead; callers handle local indexing.
func PublishNodeOrigin(ctx context.Context, cli *config.CLI, cid string, size int64) error {
	if cli.StationDID != "" {
		return fmt.Errorf("station origins must be published from shared intent")
	}

	ctx, span := vodTracer.Start(ctx, "vod.publishOrigin", trace.WithAttributes(
		attribute.String("cid", cid),
		attribute.Int64("size", size),
	))
	defer span.End()

	rec := &placestream.MediaOrigin{
		LexiconTypeID: constants.PLACE_STREAM_MEDIA_ORIGIN,
		Blob:          cid,
		Size:          size,
		MimeType:      transferMimeType,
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
// user's repo. trackID is the 1-indexed track within the MUXL
// container ("1" for video, "2" for audio in our standard layout).
// blobSize is the byte size of the shared MUXL container blob;
// durationMS is the source duration in milliseconds (same for every
// track of one upload since they all read from the same container).
// signingKey is the did:key whose ephemeral private half C2PA-signed
// this upload's segments — the same key signs every track of an upload.
// Exactly one of videoMeta / audioMeta should be non-nil; the other
// is ignored.
func publishTrack(ctx context.Context, client XRPCClient, did, cid string, blobSize, durationMS int64, trackID, mediaType, signingKey string, videoMeta *media.VODVideoTrack, audioMeta *media.VODAudioTrack) (*comatproto.RepoStrongRef, error) {
	ctx, span := vodTracer.Start(ctx, "vod.publishTrack", trace.WithAttributes(
		attribute.String("cid", cid),
		attribute.String("track_id", trackID),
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
				TrackId:       trackID,
				MediaType:     mediaType,
				SigningKey:    &signingKey,
			},
		},
		Metadata: &placestream.MediaTrack_Metadata{
			MediaTrack_CommonMetadata: meta,
		},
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
