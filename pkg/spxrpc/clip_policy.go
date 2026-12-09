package spxrpc

import (
	"context"
	"net/http"

	"github.com/labstack/echo/v4"
	glex "github.com/streamplace/glex/runtime"

	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/moderation"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/vod"
)

// checkClipAllowed enforces the resolved clipping policy ("everyone", "mods", or "off")
// for callerDID against streamerDID.
func (s *Server) checkClipAllowed(ctx context.Context, callerDID, streamerDID, policy string) error {
	switch policy {
	case constants.ClippingPolicyOff:
		return echo.NewHTTPError(http.StatusForbidden, "ClippingDisabled")
	case constants.ClippingPolicyMods:
		if callerDID == "" || s.model == nil {
			return echo.NewHTTPError(http.StatusForbidden, "ClippingRestricted")
		}
		permChecker := moderation.NewPermissionChecker(s.model)
		if err := permChecker.CheckPermission(ctx, callerDID, streamerDID, "createClip"); err != nil {
			return echo.NewHTTPError(http.StatusForbidden, "ClippingRestricted")
		}
		return nil
	default:
		return nil
	}
}

// resolveClipSourceStreamer reports the source streamer DID when uri is an indexed clip,
// or ("", true, nil) when uri is an indexed non-clip VOD, or ("", false, nil) when unindexed.
func (s *Server) resolveClipSourceStreamer(ctx context.Context, uri string) (string, bool, error) {
	if s.model == nil {
		return "", false, nil
	}
	row, err := s.model.GetVideoRowByURI(ctx, uri)
	if err != nil {
		return "", false, err
	}
	if row == nil {
		return "", false, nil
	}
	if row.SourceStreamerDID != "" {
		return row.SourceStreamerDID, true, nil
	}
	rec, err := row.ToRecord()
	if err != nil {
		return "", true, err
	}
	if rec.Source.MediaDefs_SourceClip != nil {
		if pURI, perr := s.normalizeURI(ctx, rec.Source.MediaDefs_SourceClip.Video); perr == nil {
			return pURI.Authority().String(), true, nil
		}
	}
	if rec.Source.MediaDefs_SourceTracks != nil && s.playbackStore != nil {
		if blobCID, berr := s.firstTrackBlob(ctx, rec.Source.MediaDefs_SourceTracks); berr == nil {
			if meta, merr := s.cachedMetafile(ctx, blobCID); merr == nil && meta != nil {
				if meta.IsClip || (meta.SourceDID != "" && meta.SourceDID != row.RepoDID) {
					return meta.SourceDID, true, nil
				}
			}
		}
	}
	return "", true, nil
}

// gateClip rejects playback or re-clipping when a clip has been gated by its source streamer.
func (s *Server) gateClip(ctx context.Context, uri string) error {
	sourceDID, indexed, err := s.resolveClipSourceStreamer(ctx, uri)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	if !indexed || sourceDID == "" {
		return nil
	}
	gated, err := s.model.IsClipGated(ctx, uri, sourceDID)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	if gated {
		return echo.NewHTTPError(http.StatusForbidden, "ClipGated")
	}
	return nil
}

// effectiveVideoClippingPolicy computes the governing streamer DID and clipping policy
// for a VOD or clip, layering the source streamer's record override on top of the S2PA manifest.
func (s *Server) effectiveVideoClippingPolicy(ctx context.Context, ownerDID string, videoRec *placestream.Video, meta *vod.Metafile) (string, string) {
	policy := constants.DefaultClippingPolicy
	if meta != nil && media.IsValidClippingPolicy(meta.ClippingPolicy) {
		policy = meta.ClippingPolicy
	}
	if videoRec == nil {
		return ownerDID, policy
	}

	if videoRec.Source.MediaDefs_SourceClip != nil {
		parentOwner := ownerDID
		var parentRec *placestream.Video
		if pURI, err := s.normalizeURI(ctx, videoRec.Source.MediaDefs_SourceClip.Video); err == nil {
			parentOwner = pURI.Authority().String()
			if s.model != nil {
				parentRec, _ = s.model.GetVideoByURI(ctx, pURI.String())
			}
		}
		if parentRec != nil && parentRec.ClippingPolicy != nil && media.IsValidClippingPolicy(*parentRec.ClippingPolicy) {
			policy = *parentRec.ClippingPolicy
		}
		return parentOwner, policy
	}

	if meta != nil && (meta.IsClip || (meta.SourceDID != "" && meta.SourceDID != ownerDID)) && meta.SourceDID != "" {
		if ownerDID == meta.SourceDID && videoRec.ClippingPolicy != nil && media.IsValidClippingPolicy(*videoRec.ClippingPolicy) {
			policy = *videoRec.ClippingPolicy
		}
		return meta.SourceDID, policy
	}

	if videoRec.ClippingPolicy != nil && media.IsValidClippingPolicy(*videoRec.ClippingPolicy) {
		policy = *videoRec.ClippingPolicy
	}
	return ownerDID, policy
}

// populateVideoClippingView enriches a hydrated VideoView with its effective clippingPolicy
// and any metafile-backed sourceStreamerDid.
func (s *Server) populateVideoClippingView(ctx context.Context, view *placestream.MediaGetVideo_VideoView) {
	if view == nil || view.Record == nil {
		return
	}
	videoRec, err := glex.RecordAs[placestream.Video](view.Record.Val)
	if err != nil || videoRec == nil {
		return
	}
	var meta *vod.Metafile
	if s.playbackStore != nil {
		if resolved, rerr := s.resolveVideoBlob(ctx, view.Uri); rerr == nil && resolved != nil {
			meta, _ = s.cachedMetafile(ctx, resolved.blobCID)
		}
	}
	if view.SourceStreamerDid == nil {
		if srcDID, _, serr := s.resolveClipSourceStreamer(ctx, view.Uri); serr == nil && srcDID != "" {
			view.SourceStreamerDid = &srcDID
		}
	}
	_, policy := s.effectiveVideoClippingPolicy(ctx, view.Author.Did, videoRec, meta)
	view.ClippingPolicy = &policy
}
