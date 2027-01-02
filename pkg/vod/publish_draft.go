package vod

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/xrpc"
	glex "github.com/streamplace/glex/runtime"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"stream.place/streamplace/pkg/comatproto"

	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/statedb"
)

// ErrDraftNotFound / ErrDraftNotReady let the publishDraft XRPC handler map
// PublishDraft failures onto the right HTTP status (404 / 409) without
// reaching into this package's internals.
var (
	ErrDraftNotFound = errors.New("draft not found")
	ErrDraftNotReady = errors.New("draft is not ready to publish")
)

// PublishDraft promotes a ready draft VOD to a public place.stream.video
// record in the author's repo, then deletes the draft. It mirrors
// PublishVideo's tail: the draft's editable fields (title, description, tags,
// activity, connections, content warnings/rights, thumb) plus its
// server-authoritative fields (source, durationMs) are carried over into the
// video record, createdAt is set server-side, and a thumbnail is backfilled
// from the content blob (via the draft row's ContentCID) when the draft
// carries none. After a successful putRecord the draft row is deleted.
//
// did is the authenticated user; draftURI is the ats:// URI of their draft.
func PublishDraft(ctx context.Context, state *statedb.StatefulDB, store blob.Store, did, draftURI string) (string, string, error) {
	ctx = log.WithLogValues(ctx, "func", "PublishDraft", "did", did, "draftUri", draftURI)
	ctx, span := vodTracer.Start(ctx, "vod.PublishDraft", trace.WithAttributes(
		attribute.String("did", did),
		attribute.String("draft_uri", draftURI),
	))
	defer span.End()

	dv, err := state.GetDraft(ctx, draftURI)
	if err != nil {
		span.RecordError(err)
		return "", "", fmt.Errorf("get draft: %w", err)
	}
	if dv == nil || dv.UserDID != did {
		return "", "", ErrDraftNotFound
	}
	rec, err := unmarshalDraftRecord(dv.Data)
	if err != nil {
		span.RecordError(err)
		return "", "", err
	}
	if rec.Status != "ready" {
		span.SetStatus(codes.Error, "not ready")
		return "", "", fmt.Errorf("%w: status is %q", ErrDraftNotReady, rec.Status)
	}

	// Build the public video record from the draft. The draft's editable
	// fields map 1:1; source/durationMs come straight from the CBOR body (the
	// server filled them at SetDraftReady time). createdAt is set here, as
	// PublishVideo does.
	video := &placestream.Video{
		LexiconTypeID: constants.PLACE_STREAM_VIDEO,
		Title:         rec.Title,
		Description:   rec.Description,
		DurationMs:    derefInt64(rec.DurationMs),
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
	}
	video.DescriptionFacets = rec.DescriptionFacets
	video.Tags = rec.Tags
	video.Connections = draftConnectionsToVideo(rec.Connections)
	video.Activity = draftActivityToVideo(rec.Activity)
	video.ContentWarnings = rec.ContentWarnings
	video.ContentRights = rec.ContentRights
	video.Thumb = rec.Thumb

	// Publish the track records now (deferred from processing time so they
	// don't leak before the video record), from what processing stored on the
	// tied Upload row, and build the video's source from the fresh strongRefs.
	// If there's no Upload row (e.g. a draft whose upload predates this
	// change, or a draft created outside the upload flow), fall back to
	// carrying over any source the draft already carries.
	client, err := getUserXRPCClient(ctx, state, did)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "get_client")
		return "", "", fmt.Errorf("get user xrpc client: %w", err)
	}
	sourceTracks, terr := publishTracksFromUpload(ctx, state, client, did, dv)
	if terr != nil {
		span.RecordError(terr)
		span.SetStatus(codes.Error, "publish_tracks")
		return "", "", fmt.Errorf("publish tracks: %w", terr)
	}
	if sourceTracks != nil {
		video.Source = placestream.Video_Source{
			MediaDefs_SourceTracks: sourceTracks,
		}
	} else if rec.Source != nil && rec.Source.MediaDefs_SourceTracks != nil {
		// Legacy fallback: a draft that already carries source (e.g. published
		// via the old at-ready-time path). Carry it over.
		video.Source = placestream.Video_Source{
			MediaDefs_SourceTracks: rec.Source.MediaDefs_SourceTracks,
		}
	} else if rec.Source != nil && rec.Source.MediaDefs_SourceClip != nil {
		video.Source = placestream.Video_Source{
			MediaDefs_SourceClip: rec.Source.MediaDefs_SourceClip,
		}
	}

	// Reuse the draft's tid as the published video's rkey. The draft is
	// deleted after a successful publish, so there's no collision, and sharing
	// the tid lets a single /upload/video/<tid> route render either a draft
	// (ats://) or its published VOD (at://) by the same key.
	rkey, err := draftTID(draftURI)
	if err != nil {
		span.RecordError(err)
		return "", "", err
	}

	// Backfill a thumbnail when the draft didn't carry one, using the content
	// blob (MUXL CID on the draft row). Non-fatal: publish without it on any
	// failure, matching PublishVideo's behavior.
	if video.Thumb == nil && dv.ContentCID != "" {
		thumb, terr := generateAndUploadThumbnail(ctx, client, store, dv.ContentCID)
		if terr != nil {
			log.Warn(ctx, "publishDraft: thumbnail backfill failed; publishing without thumb", "error", terr)
		} else {
			video.Thumb = thumb
		}
	}
	span.SetAttributes(attribute.Bool("thumb_present", video.Thumb != nil))

	inp := comatproto.RepoPutRecord_Input{
		Collection: constants.PLACE_STREAM_VIDEO,
		Record:     &glex.LexiconTypeDecoder{Val: video},
		Rkey:       rkey,
		Repo:       did,
	}
	out := comatproto.RepoPutRecord_Output{}
	if err := client.Do(ctx, xrpc.Procedure, "application/json", "com.atproto.repo.putRecord", map[string]any{}, inp, &out); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "put_record")
		return "", "", fmt.Errorf("putRecord video: %w", err)
	}
	span.SetAttributes(attribute.String("uri", out.Uri), attribute.String("cid", out.Cid))
	log.Log(ctx, "published video record from draft",
		"uri", out.Uri, "draftUri", draftURI, "title", video.Title)

	// Draft fulfilled — delete it now that the public record exists.
	if _, err := state.DeleteDraft(ctx, draftURI); err != nil {
		// The video was published successfully; a delete failure here leaves a
		// stale draft the user can just discard. Log and proceed.
		log.Warn(ctx, "publishDraft: failed to delete draft after publish", "draftUri", draftURI, "error", err)
	}

	return out.Uri, out.Cid, nil
}

// unmarshalDraftRecord CBOR-decodes a draft record body. (Sibling of
// statedb.unmarshalDraft, exposed here so PublishDraft stays in pkg/vod.)
func unmarshalDraftRecord(data []byte) (*placestream.VodDraftVideo, error) {
	var rec placestream.VodDraftVideo
	if err := rec.UnmarshalCBOR(bytes.NewReader(data)); err != nil {
		return nil, fmt.Errorf("unmarshal draft CBOR: %w", err)
	}
	return &rec, nil
}

// draftTID extracts the record key (tid) from a draft's ats:// URI. The URI is
// ats://{did}/place.stream.vod.drafts/self/{did}/place.stream.vod.draftVideo/{tid},
// so the tid is the final path segment. Used to reuse the draft's tid as the
// published video's rkey.
func draftTID(atsURI string) (string, error) {
	idx := strings.LastIndex(atsURI, "/")
	if idx < 0 || idx == len(atsURI)-1 {
		return "", fmt.Errorf("draft URI has no rkey: %s", atsURI)
	}
	return atsURI[idx+1:], nil
}

// publishTracksFromUpload publishes the track records for a draft's tied
// upload, deferred from processing time to publish time, and returns them as
// the video record's source. Returns (nil, nil) if the draft has no tied
// upload (so the caller can fall back to a carried-over source).
func publishTracksFromUpload(ctx context.Context, state *statedb.StatefulDB, client XRPCClient, did string, dv *statedb.DraftVideo) (*placestream.MediaDefs_SourceTracks, error) {
	if dv.OriginUploadID == "" {
		return nil, nil
	}
	upload, err := state.GetUpload(ctx, dv.OriginUploadID)
	if err != nil {
		return nil, fmt.Errorf("get upload: %w", err)
	}
	if upload == nil {
		return nil, nil
	}
	return tracksForUpload(ctx, state, client, did, upload, nil)
}

// tracksForUpload is a finished upload's source: its track records,
// published on first use from the tracks and signing key stored at
// processing time, and remembered on the upload row so that publishing the
// same upload again (the operator repairing a video record, a retried
// publish) reuses the same records rather than minting a second set. nil
// when the upload has no probed streams. repoBlob, when set, is referenced by
// each published track record.
func tracksForUpload(ctx context.Context, state *statedb.StatefulDB, client XRPCClient, did string, upload *statedb.Upload, repoBlob *glex.Blob) (*placestream.MediaDefs_SourceTracks, error) {
	if refs, err := SourceTracksFromUpload(upload); err != nil {
		return nil, err
	} else if len(refs) > 0 {
		return sourceTracks(refs), nil
	}
	processed, err := unmarshalProcessed(upload.ProbeJSON)
	if err != nil {
		return nil, err
	}
	var tracks []PublishedTrack
	if len(processed.Tracks) > 0 {
		var published map[string]comatproto.RepoStrongRef
		if published, err = recordedRefs(ctx, state, did, processed.Tracks); err != nil {
			return nil, err
		}
		tracks, err = publishTracksWithRepoBlob(ctx, client, did, upload.SigningKey, processed.Tracks, published, repoBlob)
	} else if upload.ContentCID == "" {
		return nil, fmt.Errorf("upload %s has no content_cid", upload.ID)
	} else {
		tracks, err = publishSharedBlobTracks(ctx, client, did, upload.ContentCID, upload.BlobSize, upload.SigningKey, processed.VODResult, repoBlob)
	}
	if err != nil || len(tracks) == 0 {
		return nil, err
	}
	indexPublishedTracks(ctx, state, tracks)
	source := sourceTracks(trackRefs(tracks))
	log.Log(ctx, "published track records (deferred to publish)",
		"uploadId", upload.ID, "cid", upload.ContentCID, "tracks", len(source.Tracks))
	if b, err := json.Marshal(trackRefsJSON(source.Tracks)); err == nil {
		if err := state.SetUploadTrackURIs(ctx, upload.ID, string(b)); err != nil {
			log.Warn(ctx, "could not remember published track records on the upload", "uploadId", upload.ID, "error", err)
		}
	}
	return source, nil
}

// recordedRefs finds the records that tracks of a finished livestream already
// have, by CID, from when it was live.
func recordedRefs(ctx context.Context, state *statedb.StatefulDB, did string, tracks []TrackBlob) (map[string]comatproto.RepoStrongRef, error) {
	cids := make([]string, len(tracks))
	for i, t := range tracks {
		cids[i] = t.CID
	}
	rows, err := state.RecordedTracksByCID(ctx, did, cids)
	if err != nil {
		return nil, err
	}
	refs := make(map[string]comatproto.RepoStrongRef, len(rows))
	for _, row := range rows {
		refs[row.CID] = comatproto.RepoStrongRef{LexiconTypeID: "com.atproto.repo.strongRef", Uri: row.URI, Cid: row.RecordCID}
	}
	return refs, nil
}

// publishSharedBlobTracks publishes one place.stream.media.track record per
// probed A/V stream of the blob at cid; none when the probe found none.
func publishSharedBlobTracks(ctx context.Context, client XRPCClient, did, cid string, blobSize int64, signingKey string, probe media.VODResult, repoBlob *glex.Blob) ([]PublishedTrack, error) {
	tracks := make([]PublishedTrack, 0, 1+len(probe.Audio))
	if probe.Video != nil {
		track, err := publishTrack(ctx, client, did, cid, blobSize, probe.DurationMS, probe.Video.TrackID, "video", signingKey, probe.Video, nil, repoBlob)
		if err != nil {
			return nil, fmt.Errorf("publish video track: %w", err)
		}
		tracks = append(tracks, *track)
	}
	for i := range probe.Audio {
		audio := &probe.Audio[i]
		track, err := publishTrack(ctx, client, did, cid, blobSize, probe.DurationMS, audio.TrackID, "audio", signingKey, nil, audio, repoBlob)
		if err != nil {
			return nil, fmt.Errorf("publish audio track %d: %w", audio.TrackID, err)
		}
		tracks = append(tracks, *track)
	}
	return tracks, nil
}

func trackRefsJSON(tracks []comatproto.RepoStrongRef) []trackRefJSON {
	out := make([]trackRefJSON, 0, len(tracks))
	for _, t := range tracks {
		out = append(out, trackRefJSON{URI: t.Uri, CID: t.Cid})
	}
	return out
}

func derefInt64(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

// draftConnectionsToVideo maps the draft's connections union slice to the video
// record's connections slice (both wrap place.stream.video#connection).
func draftConnectionsToVideo(in []placestream.VodDraftVideo_Connections_Elem) []placestream.Video_Connections_Elem {
	if len(in) == 0 {
		return nil
	}
	out := make([]placestream.Video_Connections_Elem, 0, len(in))
	for _, c := range in {
		if c.Video_Connection == nil {
			continue
		}
		out = append(out, placestream.Video_Connections_Elem(c))
	}
	return out
}

// draftActivityToVideo maps the draft's activity union to the video record's.
func draftActivityToVideo(in *placestream.VodDraftVideo_Activity) *placestream.Video_Activity {
	if in == nil {
		return nil
	}
	if in.Defs_ActivityGame != nil {
		return &placestream.Video_Activity{Defs_ActivityGame: in.Defs_ActivityGame}
	}
	if in.Defs_ActivityLabel != nil {
		return &placestream.Video_Activity{Defs_ActivityLabel: in.Defs_ActivityLabel}
	}
	return nil
}
