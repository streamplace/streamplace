package spxrpc

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/labstack/echo/v4"
	glex "github.com/streamplace/glex/runtime"

	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/model"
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
	return s.resolveClipSourceStreamerDepth(ctx, uri, 0)
}

func (s *Server) resolveClipSourceStreamerDepth(ctx context.Context, uri string, depth int) (string, bool, error) {
	if s.model == nil || depth > 2 {
		return "", false, nil
	}
	row, err := s.model.GetVideoRowByURI(ctx, uri)
	if err != nil {
		return "", false, err
	}
	if row == nil {
		return "", false, nil
	}
	rec, err := row.ToRecord()
	if err != nil {
		if row.SourceStreamerDID != "" {
			return row.SourceStreamerDID, true, nil
		}
		return "", true, err
	}
	if rec.Source.MediaDefs_SourceClip != nil {
		if pURI, perr := s.normalizeURI(ctx, rec.Source.MediaDefs_SourceClip.Video); perr == nil {
			if parentSrc, parentIndexed, serr := s.resolveClipSourceStreamerDepth(ctx, pURI.String(), depth+1); serr == nil && parentIndexed && parentSrc != "" {
				return parentSrc, true, nil
			}
			return pURI.Authority().String(), true, nil
		}
	}
	if rec.Source.MediaDefs_SourceTracks != nil && s.playbackStore != nil {
		if blobs, berr := s.trackBlobs(ctx, rec.Source.MediaDefs_SourceTracks.Tracks); berr == nil {
			if meta, merr := s.cachedMetafile(ctx, blobs); merr == nil && meta != nil {
				if srcDID, serr := s.verifiedMetaSourceDID(ctx, meta); serr == nil && srcDID != "" {
					if (rec.IsClip != nil && *rec.IsClip) || srcDID != row.RepoDID {
						return srcDID, true, nil
					}
				}
			}
		}
	}
	if row.SourceStreamerDID != "" {
		return row.SourceStreamerDID, true, nil
	}
	if rec.IsClip != nil && *rec.IsClip {
		return row.RepoDID, true, nil
	}
	return "", true, nil
}

func (s *Server) registerModelHooks() {
	if s.model != nil {
		s.model.SetClipPlayableChecker(s.isClipPlayable)
	}
}

func (s *Server) isClipPlayable(ctx context.Context, uri string, rec *placestream.Video) bool {
	if err := s.gateClip(ctx, uri); err != nil {
		return false
	}
	if clip := rec.Source.MediaDefs_SourceClip; clip != nil && clip.Video != "" {
		parentURI := clip.Video
		if pURI, err := s.normalizeURI(ctx, parentURI); err == nil {
			parentURI = pURI.String()
		}
		if err := s.gateClip(ctx, parentURI); err != nil {
			return false
		}
	}
	owner, err := syntax.ParseATURI(uri)
	if err != nil {
		return false
	}
	if s.playbackStore == nil || !isForeign(owner.Authority().String(), rec) {
		return true
	}
	resolved, err := s.resolveVideoBlobs(ctx, uri)
	if err != nil {
		return false
	}
	meta, err := s.cachedMetafile(ctx, resolved.blobs)
	if err != nil {
		// Another node may have it.
		var he *echo.HTTPError
		return errors.As(err, &he) && he.Code == http.StatusNotFound
	}
	if resolved.clipEndMS != nil && !hasSegments(meta, &resolved.clipStartMS, resolved.clipEndMS) {
		return false
	}
	return s.gateClipPolicy(ctx, uri, owner.Authority().String(), resolved, meta) == nil
}

// isForeign reports whether a video plays media that isn't, or may not be, its
// author's own: any clip, and tracks from another repo.
func isForeign(owner string, rec *placestream.Video) bool {
	src := rec.Source.MediaDefs_SourceTracks
	return src == nil || slices.ContainsFunc(src.Tracks, func(ref comatproto.RepoStrongRef) bool {
		return !strings.HasPrefix(ref.Uri, "at://"+owner+"/")
	})
}

// gateClipPolicy refuses to play a video someone made of another streamer's
// media when that streamer's clipping policy doesn't let them, wherever the
// record was written.
func (s *Server) gateClipPolicy(ctx context.Context, uri, owner string, resolved *resolvedVideo, meta *vod.Metafile) error {
	if syntax.ATURI(uri).Collection().String() != videoCollection {
		streamer, policy := s.effectiveVideoRangeClippingPolicy(ctx, owner, nil, meta, nil, nil, true)
		if streamer == owner {
			return nil
		}
		if ref := referenceMetafileTrack(meta); ref != nil && trackMS(ref) > maxTracksClipMS {
			return echo.NewHTTPError(http.StatusForbidden, "ClippingRestricted")
		}
		return s.checkClipAllowed(ctx, owner, streamer, policy)
	}
	rec, err := s.loadVideoRecord(ctx, uri)
	if err != nil {
		return err
	}
	if !isForeign(owner, rec) {
		return nil
	}
	var start *int64
	if resolved.clipEndMS != nil {
		start = &resolved.clipStartMS
	}
	streamer, policy := s.effectiveVideoRangeClippingPolicy(ctx, owner, rec, meta, start, resolved.clipEndMS, true)
	if streamer == owner {
		return nil
	}
	if ref := referenceMetafileTrack(meta); ref != nil {
		plays := trackMS(ref)
		if clip := rec.Source.MediaDefs_SourceTracksClip; clip != nil {
			plays = ref.PlayedMS(clip.End) - ref.PlayedMS(clip.Start)
		} else if resolved.clipEndMS != nil {
			plays = 0 // a range of one of the streamer's own videos can be any length
		}
		if plays > maxTracksClipMS {
			return echo.NewHTTPError(http.StatusForbidden, "ClippingRestricted")
		}
	}
	return s.checkClipAllowed(ctx, owner, streamer, policy)
}

func trackMS(t *vod.MetafileTrack) int64 {
	var ticks uint64
	for _, seg := range t.Segments {
		ticks += seg.DurationTicks
	}
	return ticksToDuration(ticks, t.Timescale).Milliseconds()
}

// gateClip rejects playback or re-clipping when a clip has been gated by its source streamer.
func (s *Server) gateClip(ctx context.Context, uri string) error {
	if s.model == nil {
		return nil
	}
	hasGate, err := s.model.HasClipGateForURI(ctx, uri)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	if !hasGate {
		return nil
	}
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

// effectiveVideoClippingPolicy computes the governing streamer DID and UI-level clipping policy
// for a VOD or clip, layering the source streamer's record override on top of the S2PA manifest.
func (s *Server) effectiveVideoClippingPolicy(ctx context.Context, ownerDID string, videoRec *placestream.Video, meta *vod.Metafile) (string, string) {
	if videoRec != nil && videoRec.Source.MediaDefs_SourceTracksClip != nil {
		start, end := videoRec.Source.MediaDefs_SourceTracksClip.Start, videoRec.Source.MediaDefs_SourceTracksClip.End
		return s.effectiveVideoRangeClippingPolicy(ctx, ownerDID, videoRec, meta, &start, &end, true)
	}
	if videoRec != nil && videoRec.Source.MediaDefs_SourceClip != nil {
		start, end := videoRec.Source.MediaDefs_SourceClip.Start, videoRec.Source.MediaDefs_SourceClip.End
		return s.effectiveVideoRangeClippingPolicy(ctx, ownerDID, videoRec, meta, &start, &end, true)
	}
	return s.effectiveVideoRangeClippingPolicy(ctx, ownerDID, videoRec, meta, nil, nil, false)
}

// effectiveVideoRangeClippingPolicy resolves the governing streamer DID and effective clipping policy
// for a specific [startMS, endMS] range (or the entire video when strictRange is true and bounds are nil).
// Unless the original streamer has set an explicit record-level override, every segment overlapping the
// requested range is checked and the strictest policy wins.
func (s *Server) effectiveVideoRangeClippingPolicy(ctx context.Context, ownerDID string, videoRec *placestream.Video, meta *vod.Metafile, startMS, endMS *int64, strictRange bool) (string, string) {
	streamerDID, override, hasOverride := s.resolveGoverningVideoPolicy(ctx, ownerDID, videoRec, meta, 0)
	if hasOverride {
		return streamerDID, override
	}
	basePolicy := constants.DefaultClippingPolicy
	if meta != nil && media.IsValidClippingPolicy(meta.ClippingPolicy) {
		basePolicy = meta.ClippingPolicy
	}
	if meta == nil || !meta.HasSegmentClippingPolicies() {
		return streamerDID, basePolicy
	}
	ref := referenceMetafileTrack(meta)
	if ref == nil || len(ref.Segments) == 0 {
		return streamerDID, basePolicy
	}
	// The summary covers the segments that declare a policy. The others have the default.
	basePolicy = constants.DefaultClippingPolicy
	if !strictRange {
		perm := ""
		for _, seg := range ref.Segments {
			cp := seg.ClippingPolicy
			if !media.IsValidClippingPolicy(cp) {
				cp = basePolicy
			}
			if perm == "" {
				perm = cp
			} else {
				perm = vod.PermissiveClippingPolicy(perm, cp)
			}
		}
		if perm != "" {
			return streamerDID, perm
		}
		return streamerDID, basePolicy
	}
	segs, _ := vod.FilterSegments(ref.Segments, ref.Timescale, startMS, endMS)
	if len(segs) == 0 {
		segs = ref.Segments
	}
	effective := constants.DefaultClippingPolicy
	for _, seg := range segs {
		cp := seg.ClippingPolicy
		if !media.IsValidClippingPolicy(cp) {
			cp = basePolicy
		}
		effective = vod.RestrictiveClippingPolicy(effective, cp)
	}
	return streamerDID, effective
}

func (s *Server) resolveGoverningVideoPolicy(ctx context.Context, ownerDID string, videoRec *placestream.Video, meta *vod.Metafile, depth int) (string, string, bool) {
	if videoRec == nil || depth > 2 {
		if meta != nil && meta.SourceDID != "" && meta.SourceDID != ownerDID {
			return meta.SourceDID, "", false
		}
		return ownerDID, "", false
	}

	if videoRec.Source.MediaDefs_SourceClip != nil {
		if pURI, err := s.normalizeURI(ctx, videoRec.Source.MediaDefs_SourceClip.Video); err == nil {
			parentOwner := pURI.Authority().String()
			var parentRec *placestream.Video
			var parentRow *model.Video
			if s.model != nil {
				parentRow, _ = s.model.GetVideoRowByURI(ctx, pURI.String())
				if parentRow != nil {
					if rec, rerr := parentRow.ToRecord(); rerr == nil {
						parentRec = &rec
					}
				}
			}
			parentMeta := meta
			if parentMeta == nil && parentRec != nil && parentRec.Source.MediaDefs_SourceTracks != nil && s.playbackStore != nil {
				if blobs, berr := s.trackBlobs(ctx, parentRec.Source.MediaDefs_SourceTracks.Tracks); berr == nil {
					parentMeta, _ = s.cachedMetafile(ctx, blobs)
				}
			}
			streamer, ov, hasOv := s.resolveGoverningVideoPolicy(ctx, parentOwner, parentRec, parentMeta, depth+1)
			if parentRow != nil && parentRow.SourceStreamerDID != "" && streamer == parentOwner && parentRow.SourceStreamerDID != parentOwner {
				streamer = parentRow.SourceStreamerDID
				ov = ""
				hasOv = false
			}
			if !hasOv && ownerDID == streamer && videoRec.ClippingPolicy != nil && media.IsValidClippingPolicy(*videoRec.ClippingPolicy) {
				return streamer, *videoRec.ClippingPolicy, true
			}
			return streamer, ov, hasOv
		}
		if meta != nil && meta.SourceDID != "" {
			return meta.SourceDID, "", false
		}
		return ownerDID, "", false
	}

	if meta != nil && meta.SourceDID != "" && ((videoRec.IsClip != nil && *videoRec.IsClip) || meta.SourceDID != ownerDID) {
		if ownerDID == meta.SourceDID && videoRec.ClippingPolicy != nil && media.IsValidClippingPolicy(*videoRec.ClippingPolicy) {
			return meta.SourceDID, *videoRec.ClippingPolicy, true
		}
		return meta.SourceDID, "", false
	}

	if videoRec.ClippingPolicy != nil && media.IsValidClippingPolicy(*videoRec.ClippingPolicy) {
		return ownerDID, *videoRec.ClippingPolicy, true
	}
	return ownerDID, "", false
}

func referenceMetafileTrack(meta *vod.Metafile) *vod.MetafileTrack {
	if meta == nil {
		return nil
	}
	for _, tid := range videoTrackIDs(meta) {
		tr := meta.Tracks[tid]
		if len(tr.Segments) > 0 {
			return &tr
		}
	}
	for _, tid := range tracksOfType(meta, "audio") {
		tr := meta.Tracks[tid]
		if len(tr.Segments) > 0 {
			return &tr
		}
	}
	return nil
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
		if resolved, rerr := s.resolveVideoBlobs(ctx, view.Uri); rerr == nil && resolved != nil {
			meta, _ = s.cachedMetafile(ctx, resolved.blobs)
		}
	}
	if srcDID, _, serr := s.resolveClipSourceStreamer(ctx, view.Uri); serr == nil && srcDID != "" {
		view.SourceStreamerDid = &srcDID
	}
	_, policy := s.effectiveVideoClippingPolicy(ctx, view.Author.Did, videoRec, meta)
	view.ClippingPolicy = &policy
}
