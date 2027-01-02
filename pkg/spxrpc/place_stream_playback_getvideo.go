package spxrpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/labstack/echo/v4"

	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/cdn"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/livehls"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/vod"
)

// videoCollection is the record getVideoPlaylist plays besides bare
// ing.dasl.muxl.track or place.stream.media.track records. The lexicon accepts
// any AT-URI so we have room to grow into other playable record types.
const videoCollection = "place.stream.video"

// --- stubs for the auto-generated wrappers in stubs.go ------------------
//
// The lexgen-generated stubs always status-200 + hard-code Content-Type
// via c.Stream, neither of which works for these endpoints
// (Range / 206 Partial Content on getVideoBlob, vnd.apple.mpegurl on
// getVideoPlaylist). We register custom echo routes in NewServer that
// override the stubs; these methods exist only to satisfy the build.

// stubMisrouted returns the "auto-stub fired" error. Factored out into
// a function whose return value isn't statically a known non-nil so
// the auto-generated wrapper's `if err != nil` check doesn't trip
// staticcheck's SA4023 (always-true comparison).
func stubMisrouted(name string) error {
	if name == "" {
		return nil
	}
	return echo.NewHTTPError(http.StatusInternalServerError,
		name+" auto-stub should have been overridden by NewServer; this is a wiring bug")
}

func (s *Server) handlePlaceStreamPlaybackGetVideoBlob(ctx context.Context, cid string, did string, sid string) (io.Reader, error) {
	return nil, stubMisrouted("getVideoBlob")
}

func (s *Server) handlePlaceStreamPlaybackGetVideoPlaylist(ctx context.Context, captions string, end int, sid string, start int, track string, uri string) (io.Reader, error) {
	return nil, stubMisrouted("getVideoPlaylist")
}

// --- getVideoBlob -------------------------------------------------------

// HandleGetVideoBlob serves a content-addressed playback blob (primary
// fMP4 or per-track init segment, indistinguishable from the
// endpoint's POV) with HTTP Range support.
//
// Strips the cosmetic `.m4s` / `.mp4` suffix on the way in: ffmpeg's
// HLS demuxer checks the URL extension against an allowlist
// (`allowed_segment_extensions`) before fetching segments. The
// playlist generator appends `.m4s` to every URL it emits so
// ffmpeg-based players don't refuse them; the handler ignores the
// suffix entirely.
//
// `did` is the owning account, carried by the playlist. For a known
// content blob it's verified against the MediaTrack index — a DID that
// doesn't own a track in the blob is rejected — and a ban on that
// account makes the blob unavailable. The blob is still served purely
// by CID; the (did, cid) pairing is just what makes labeler enforcement
// spoof-resistant. Per-track init segments aren't in any MediaTrack and
// serve unguarded (they're useless without the gated content blob).
func (s *Server) HandleGetVideoBlob(c echo.Context) error {
	ctx := c.Request().Context()
	cid := strings.TrimSuffix(c.QueryParam("cid"), ".m4s")
	cid = strings.TrimSuffix(cid, ".mp4")
	if cid == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "cid is required")
	}
	parsedDID, err := syntax.ParseDID(c.QueryParam("did"))
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "did is required and must be a valid DID")
	}
	did := parsedDID.String()

	if err := s.gateVideoBlobFor(ctx, did, cid); err != nil {
		return err
	}
	if err := s.gateDirectClipBlob(ctx, cid, did); err != nil {
		return err
	}

	if s.playbackStore == nil {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "playback store not configured")
	}
	key := vod.BlobsPrefix + cid + ".mp4"
	r, err := s.playbackStore.Open(ctx, key)
	if err != nil {
		if errors.Is(err, blob.ErrNotFound) {
			return echo.NewHTTPError(http.StatusNotFound, "BlobNotFound")
		}
		log.Error(ctx, "playback: open blob failed", "cid", cid, "error", err)
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	defer r.Close()
	rangeStart, rangeEnd := parseRangeForLog(c.Request().Header.Get("Range"), r.Size())
	s.logSegmentRequest(c, cid, did, s.accountedSession(ctx, c.QueryParam("sid"), did, s.sessionClient(c)), rangeStart, rangeEnd, false)
	return serveBlobRange(c, r, "video/mp4")
}

// Gate shared content on its verified source or track owners without letting an
// unrelated banned third party spoof a track record to DoS another author's blob.
// Init segments and unknown CIDs have no tracks and serve unguarded.
func (s *Server) gateVideoBlob(ctx context.Context, cids ...string) error {
	return s.gateVideoBlobFor(ctx, "", cids...)
}

func (s *Server) gateVideoBlobFor(ctx context.Context, requestDID string, cids ...string) error {
	for _, cid := range cids {
		tracks, err := s.model.GetMediaTracksByBlob(ctx, cid)
		if err != nil {
			log.Error(ctx, "playback: GetMediaTracksByBlob failed", "cid", cid, "error", err)
			return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
		}
		if len(tracks) == 0 {
			continue
		}

		// Cryptographic S2PA provenance wins when present: ban on the verified creator,
		// so a banned third party pointing a spoofed track record at cid cannot poison it.
		var meta *vod.Metafile
		var sourceDID string
		if s.playbackStore != nil {
			var err error
			meta, err = s.cachedMetafile(ctx, []string{cid})
			if err != nil {
				var he *echo.HTTPError
				if !errors.As(err, &he) || he.Code != http.StatusNotFound {
					return err
				}
			} else if meta != nil {
				sourceDID, err = s.verifiedMetaSourceDID(ctx, meta)
				if err != nil {
					return err
				}
			}
		}
		if sourceDID != "" {
			if banned, err := s.accountBanned(sourceDID); err != nil {
				return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
			} else if banned {
				return echo.NewHTTPError(http.StatusForbidden, "VideoUnavailable")
			}
			continue
		}

		// Ephemeral-key VOD uploads carry SourceDID in the ingest-written metafile
		// even without a registered place.stream.key. Enforce bans on that uploader
		// DID (and the requested DID) so an unrelated non-banned track claim cannot
		// bypass the uploader's ban, nor can a banned third party poison an upload.
		if meta != nil && meta.SourceDID != "" {
			if banned, err := s.accountBanned(meta.SourceDID); err != nil {
				return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
			} else if banned {
				return echo.NewHTTPError(http.StatusForbidden, "VideoUnavailable")
			}
			if requestDID != "" && requestDID != meta.SourceDID {
				if banned, err := s.accountBanned(requestDID); err != nil {
					return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
				} else if banned {
					return echo.NewHTTPError(http.StatusForbidden, "VideoUnavailable")
				}
			}
			continue
		}

		// Unsigned blobs with no ingest provenance fail closed if any claiming track is banned.
		for _, t := range tracks {
			banned, err := s.accountBanned(t.RepoDID)
			if err != nil {
				return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
			}
			if banned {
				return echo.NewHTTPError(http.StatusForbidden, "VideoUnavailable")
			}
		}
	}
	return nil
}

func (s *Server) verifiedMetaSourceDID(ctx context.Context, meta *vod.Metafile) (string, error) {
	if meta == nil || meta.SourceDID == "" {
		return "", nil
	}
	if meta.SourceSigningKey != "" {
		if s.ATSync != nil {
			_, _ = s.ATSync.SyncBlueskyRepoCached(ctx, meta.SourceDID)
		}
		hasKey, err := s.model.HasRepoSigningKey(meta.SourceSigningKey, meta.SourceDID)
		if err != nil {
			log.Error(ctx, "playback: HasRepoSigningKey failed", "did", meta.SourceSigningKey, "repoDID", meta.SourceDID, "error", err)
			return "", echo.NewHTTPError(http.StatusInternalServerError, err.Error())
		}
		if !hasKey {
			return "", nil
		}
	}
	return meta.SourceDID, nil
}

// gateDirectClipBlob enforces record-specific clip gates on direct getVideoBlob?cid=...&did=...
// requests using indexed records and verified segment provenance: when two clip records reference the same
// content hash, hiding one rejects that record while leaving any ungated sibling clip or full VOD playable.
func (s *Server) gateDirectClipBlob(ctx context.Context, cid, did string) error {
	if s.playbackStore == nil || s.model == nil {
		return nil
	}
	tracks, err := s.model.GetMediaTracksByBlob(ctx, cid)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	if len(tracks) == 0 {
		return nil
	}
	var meta *vod.Metafile
	if m, merr := s.cachedMetafile(ctx, []string{cid}); merr == nil {
		meta = m
	} else {
		var he *echo.HTTPError
		if !errors.As(merr, &he) || he.Code != http.StatusNotFound {
			return merr
		}
	}
	verifiedSourceDID, err := s.verifiedMetaSourceDID(ctx, meta)
	if err != nil {
		return err
	}
	didHasTrack := false
	trackSet := make(map[string]bool, len(tracks))
	repoSet := map[string]bool{did: true}
	repos := []string{did}
	for _, tr := range tracks {
		trackSet[tr.URI] = true
		didHasTrack = didHasTrack || tr.RepoDID == did
		if !repoSet[tr.RepoDID] {
			repoSet[tr.RepoDID] = true
			repos = append(repos, tr.RepoDID)
		}
	}
	if verifiedSourceDID != "" && !repoSet[verifiedSourceDID] {
		repos = append(repos, verifiedSourceDID)
	}
	// Most streamers never hide a clip, and this runs for every segment.
	if gates, err := s.model.HasClipGates(ctx, repos); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	} else if !gates {
		return nil
	}
	videos, err := s.model.GetVideosForRepos(ctx, repos)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	rootUngated := map[string]bool{}
	rootSourceDID := map[string]string{}
	anyRootClip := false
	hasFullVOD := false
	for _, v := range videos {
		rec, rerr := v.ToRecord()
		if rerr != nil || rec.Source.MediaDefs_SourceTracks == nil {
			continue
		}
		matchesBlob := false
		for _, ref := range rec.Source.MediaDefs_SourceTracks.Tracks {
			if trackSet[ref.Uri] {
				matchesBlob = true
				break
			}
		}
		if !matchesBlob {
			continue
		}
		clipStreamer := ""
		if verifiedSourceDID != "" && ((rec.IsClip != nil && *rec.IsClip) || verifiedSourceDID != v.RepoDID) {
			clipStreamer = verifiedSourceDID
		} else {
			clipStreamer = v.SourceStreamerDID
		}
		if clipStreamer == "" && rec.IsClip != nil && *rec.IsClip {
			clipStreamer = v.RepoDID
		}
		if clipStreamer == "" {
			hasFullVOD = true
			rootUngated[v.URI] = true
			rootSourceDID[v.URI] = v.RepoDID
			if v.RepoDID == did {
				return nil
			}
			continue
		}
		anyRootClip = true
		rootSourceDID[v.URI] = clipStreamer
		gated, gerr := s.model.IsClipGated(ctx, v.URI, clipStreamer)
		if gerr != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, gerr.Error())
		}
		rootUngated[v.URI] = !gated
	}
	didHasMatching := false
	didHasUngated := false
	for _, v := range videos {
		if v.RepoDID != did {
			continue
		}
		if ungated, ok := rootUngated[v.URI]; ok {
			didHasMatching = true
			if ungated {
				didHasUngated = true
			}
			continue
		}
		rec, rerr := v.ToRecord()
		if rerr != nil || rec.Source.MediaDefs_SourceClip == nil {
			continue
		}
		parentURI := rec.Source.MediaDefs_SourceClip.Video
		if pNorm, nerr := s.normalizeURI(ctx, parentURI); nerr == nil {
			parentURI = pNorm.String()
		}
		parentAllowed, ok := rootUngated[parentURI]
		if !ok {
			continue
		}
		didHasMatching = true
		if !parentAllowed {
			continue
		}
		govDID := rootSourceDID[parentURI]
		if govDID == "" {
			govDID = v.SourceStreamerDID
		}
		if govDID == "" {
			didHasUngated = true
			continue
		}
		gated, gerr := s.model.IsClipGated(ctx, v.URI, govDID)
		if gerr != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, gerr.Error())
		}
		if !gated {
			didHasUngated = true
		}
	}
	// The tracks of a clip are the streamer's, and the video is the clipper's: a
	// request for the tracks' owner is as good as any clip of them is.
	if !didHasMatching && didHasTrack {
		for _, ungated := range rootUngated {
			didHasUngated = didHasUngated || ungated
		}
	}
	if didHasUngated {
		return nil
	}
	if didHasMatching || (anyRootClip && !hasFullVOD) {
		return echo.NewHTTPError(http.StatusForbidden, "ClipGated")
	}
	return nil
}

// parseRangeForLog is the lenient counterpart of parseSingleRange used
// only for the view-log. When the request carries no Range header it
// served the whole blob — return [0, size-1] so the aggregator can
// credit every track's bytes. When the header is malformed (the
// serving path 416's) we still log [0, 0] which the aggregator treats
// as zero-bytes; logging shouldn't propagate parse failures.
// End is inclusive in both cases, matching RFC 7233.
func parseRangeForLog(header string, size int64) (int64, int64) {
	if header == "" {
		if size <= 0 {
			return 0, 0
		}
		return 0, size - 1
	}
	start, end, err := parseSingleRange(header, size)
	if err != nil {
		return 0, 0
	}
	return start, end
}

// serveBlobRange writes a blob.Reader to the echo response, honoring
// HTTP Range. We only support single ranges (`bytes=N-M`, `bytes=N-`,
// `bytes=-N`); multi-range requests are rejected with 416. Cache
// headers are set immutable since the URL is content-addressed.
func serveBlobRange(c echo.Context, r blob.Reader, contentType string) error {
	size := r.Size()
	rangeHeader := c.Request().Header.Get("Range")

	h := c.Response().Header()
	h.Set("Content-Type", contentType)
	h.Set("Accept-Ranges", "bytes")
	h.Set("Cache-Control", "public, max-age=31536000, immutable")

	if rangeHeader == "" {
		h.Set("Content-Length", strconv.FormatInt(size, 10))
		c.Response().WriteHeader(http.StatusOK)
		_, err := io.Copy(c.Response().Writer, io.NewSectionReader(r, 0, size))
		return err
	}

	start, end, err := parseSingleRange(rangeHeader, size)
	if err != nil {
		h.Set("Content-Range", fmt.Sprintf("bytes */%d", size))
		return echo.NewHTTPError(http.StatusRequestedRangeNotSatisfiable, err.Error())
	}
	length := end - start + 1
	h.Set("Content-Length", strconv.FormatInt(length, 10))
	h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
	c.Response().WriteHeader(http.StatusPartialContent)
	_, err = io.Copy(c.Response().Writer, io.NewSectionReader(r, start, length))
	return err
}

// parseSingleRange handles the three valid single-range forms for a
// known content size and returns absolute [start, end] inclusive
// bounds. Multi-range ("bytes=0-100,200-300") is rejected.
func parseSingleRange(header string, size int64) (int64, int64, error) {
	if !strings.HasPrefix(header, "bytes=") {
		return 0, 0, fmt.Errorf("unsupported range unit (only bytes)")
	}
	spec := strings.TrimPrefix(header, "bytes=")
	if strings.Contains(spec, ",") {
		return 0, 0, fmt.Errorf("multi-range not supported")
	}
	dash := strings.IndexByte(spec, '-')
	if dash < 0 {
		return 0, 0, fmt.Errorf("missing '-' in range spec")
	}
	startStr, endStr := spec[:dash], spec[dash+1:]
	switch {
	case startStr == "" && endStr != "":
		n, err := strconv.ParseInt(endStr, 10, 64)
		if err != nil || n <= 0 {
			return 0, 0, fmt.Errorf("bad suffix range")
		}
		if n > size {
			n = size
		}
		return size - n, size - 1, nil
	case startStr != "" && endStr == "":
		start, err := strconv.ParseInt(startStr, 10, 64)
		if err != nil || start < 0 || start >= size {
			return 0, 0, fmt.Errorf("start out of bounds")
		}
		return start, size - 1, nil
	default:
		start, err := strconv.ParseInt(startStr, 10, 64)
		if err != nil || start < 0 || start >= size {
			return 0, 0, fmt.Errorf("start out of bounds")
		}
		end, err := strconv.ParseInt(endStr, 10, 64)
		if err != nil || end < start {
			return 0, 0, fmt.Errorf("end before start")
		}
		if end >= size {
			end = size - 1
		}
		return start, end, nil
	}
}

// --- getVideoPlaylist ---------------------------------------------------

// HandleGetVideoPlaylist resolves the place.stream.video record via
// the local index, dereferences its tracks + the metafile sidecar,
// and emits an HLS master or media playlist.
//
// Both playlist variants reference per-segment + init bytes via
// getVideoBlob?cid=... so playback is purely a function of the blob
// store plus the metafile — no extra round trips back to atproto
// after this single resolve.
func (s *Server) HandleGetVideoPlaylist(c echo.Context) error {
	aturi, err := s.playbackURI(c, videoCollection, constants.MUXL_TRACK, constants.PLACE_STREAM_MEDIA_TRACK)
	if err != nil {
		return err
	}
	return s.servePlaylist(c, aturi)
}

// servePlaylist emits the master, media (?track=), or subtitle (?captions=)
// playlist for the place.stream.video, ing.dasl.muxl.track, or
// place.stream.media.track record at aturi.
func (s *Server) servePlaylist(c echo.Context, aturi syntax.ATURI) error {
	track := c.QueryParam("track")
	captionTrack := c.QueryParam("captions")
	playback, err := s.resolvePlayback(c, aturi, track != "" || captionTrack != "")
	if err != nil {
		return err
	}
	if playback.session.Redirect {
		return redirectWithSession(c, playback.session.SID)
	}
	ctx := c.Request().Context()
	uri, sid := playback.uri, playback.session.SID
	meta := playback.meta
	startMS, endMS := playback.queryStart, playback.queryEnd
	effectiveStartMS, effectiveEndMS := playback.start, playback.end

	var body string
	kind := "master"
	switch {
	case captionTrack != "":
		// The subtitle playlist is clip-local like the media playlists:
		// segment times and cue offsets count from the clip's start.
		body, err = s.vodSubtitlePlaylist(ctx, meta, uri, captionTrack, playedMS(meta, playback.resolved.clipStartMS), effectiveStartMS, effectiveEndMS)
		if err != nil {
			return err
		}
	case track == "":
		// Master playlist's sub-playlist URLs carry the *unmodified*
		// query-param start/end (clip-local). Each per-track follow-up
		// request re-resolves the clip and composes bounds again on the
		// server side, so the propagation stays in clip-local time.
		body = masterPlaylist(meta, uri, sid, startMS, endMS, s.vodSubtitleRenditions(ctx, uri, sid, startMS, endMS))
	default:
		body, err = mediaPlaylist(meta, track, playback.did, sid, s.cdnFor(meta), effectiveStartMS, effectiveEndMS)
		if err != nil {
			return err
		}
		kind = "media"
		// Every player fetches one of these to start playing, whoever serves
		// the segments, and page unfurlers don't.
		s.ViewCounter.Count(uri, playback.session.ID)
	}
	// A subtitle playlist is not a view: the video's own playlists are.
	if captionTrack == "" {
		s.logManifestRequest(c, uri, playback.session.ID, track, kind)
	}

	c.Response().Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	c.Response().Header().Set("Cache-Control", "public, max-age=60")
	c.Response().WriteHeader(http.StatusOK)
	_, err = c.Response().Writer.Write([]byte(body))
	return err
}

// optionalInt64Param parses a query param as int64. Returns (nil, nil)
// when the param is absent, (nil, err) when it's present but malformed.
func optionalInt64Param(c echo.Context, name string) (*int64, error) {
	raw := c.QueryParam(name)
	if raw == "" {
		return nil, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("%s must be an integer", name)
	}
	return &n, nil
}

// resolvedVideo carries everything HandleGetVideoPlaylist needs to
// emit a playlist for a given video URI: the CIDs of the blobs its tracks
// are in, and (for sourceClip records) the parent-timeline bounds the
// playback should be restricted to.
//
// For direct sourceTracks records both clip fields are zero values
// (clipEndMS == nil meaning "no upper bound"); for sourceClip records
// they carry the bounds the record names, in milliseconds against the
// parent video's timeline.
// maxTracksClipMS is the longest a clip of someone's tracks can be: a clip ends
// with the segment that its last moment falls in.
const maxTracksClipMS = int64((vod.MaxClipDuration + 15*time.Second) / time.Millisecond)

type resolvedVideo struct {
	blobs           []string
	sourceTrackURIs []string
	repoBlob        string
	clipStartMS     int64
	clipEndMS       *int64
}

// resolveVideoBlobs loads the place.stream.video record at uri and walks
// it to the content blobs the player can read segments out of.
//
// Two source shapes are supported, mirroring the union in the video
// lexicon:
//
//   - place.stream.media.defs#sourceTracks: the canonical case. We
//     collect the blobs of its tracks: one each for ing.dasl.muxl.track
//     records, one shared by all of them for older videos. The metafile
//     keyed at each CID catalogs the tracks in that blob.
//
//   - place.stream.media.defs#sourceClip: the record is a "clip" of
//     another video. We re-resolve the parent (which itself must be a
//     plain sourceTracks record — we don't chain clips) and surface
//     the clip's start/end millisecond bounds so the handler can
//     restrict the emitted segments.
func (s *Server) resolveVideoBlobs(ctx context.Context, uri string) (*resolvedVideo, error) {
	if col := syntax.ATURI(uri).Collection().String(); col == constants.MUXL_TRACK || col == constants.PLACE_STREAM_MEDIA_TRACK {
		blobs, uris, repoBlob, err := s.resolveTrackBlobs(ctx, uri)
		if err != nil {
			return nil, err
		}
		return &resolvedVideo{blobs: blobs, sourceTrackURIs: uris, repoBlob: repoBlob}, nil
	}
	videoRec, err := s.loadVideoRecord(ctx, uri)
	if err != nil {
		return nil, err
	}

	switch {
	case videoRec.Source.MediaDefs_SourceTracks != nil:
		tracks := videoRec.Source.MediaDefs_SourceTracks.Tracks
		blobs, err := s.trackBlobs(ctx, tracks)
		if err != nil {
			return nil, err
		}
		return &resolvedVideo{blobs: blobs, sourceTrackURIs: strongRefURIs(tracks)}, nil

	case videoRec.Source.MediaDefs_SourceTracksClip != nil:
		clip := videoRec.Source.MediaDefs_SourceTracksClip
		if clip.Start < 0 || clip.End <= clip.Start {
			return nil, echo.NewHTTPError(http.StatusUnprocessableEntity, "sourceTracksClip bounds must be 0 <= start < end")
		}
		blobs, err := s.trackBlobs(ctx, clip.Tracks)
		if err != nil {
			return nil, err
		}
		return &resolvedVideo{blobs: blobs, sourceTrackURIs: strongRefURIs(clip.Tracks), clipStartMS: clip.Start, clipEndMS: &clip.End}, nil

	case videoRec.Source.MediaDefs_SourceClip != nil:
		clip := videoRec.Source.MediaDefs_SourceClip
		if clip.Video == "" {
			return nil, echo.NewHTTPError(http.StatusUnprocessableEntity, "sourceClip missing parent video URI")
		}
		if clip.Start < 0 || clip.End <= clip.Start {
			return nil, echo.NewHTTPError(http.StatusUnprocessableEntity, "sourceClip bounds must be 0 <= start < end")
		}
		if parentATURI, err := syntax.ParseATURI(clip.Video); err == nil {
			if err := s.gateVideo(ctx, parentATURI.String(), parentATURI.Authority().String()); err != nil {
				return nil, err
			}
		}
		parentRec, err := s.loadVideoRecord(ctx, clip.Video)
		if err != nil {
			return nil, err
		}
		// One level only — clip-of-clip is rejected to keep playback
		// resolution bounded and predictable.
		if parentRec.Source.MediaDefs_SourceTracks == nil {
			return nil, echo.NewHTTPError(http.StatusUnprocessableEntity,
				"sourceClip's parent video must use sourceTracks (clip-of-clip is not supported)")
		}
		tracks := parentRec.Source.MediaDefs_SourceTracks.Tracks
		blobs, err := s.trackBlobs(ctx, tracks)
		if err != nil {
			return nil, err
		}
		end := clip.End
		return &resolvedVideo{
			blobs:           blobs,
			sourceTrackURIs: strongRefURIs(tracks),
			clipStartMS:     clip.Start,
			clipEndMS:       &end,
		}, nil

	default:
		return nil, echo.NewHTTPError(http.StatusUnprocessableEntity, "video record has no playable source")
	}
}

// loadVideoRecord pulls the place.stream.video record at uri out of
// the local index. Returns a typed error suitable for surfacing back
// to the client (404, 500).
func (s *Server) loadVideoRecord(ctx context.Context, uri string) (*placestream.Video, error) {
	videoRec, err := s.model.GetVideoByURI(ctx, uri)
	if err != nil {
		log.Error(ctx, "playback: GetVideoByURI failed", "uri", uri, "error", err)
		return nil, echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	if videoRec == nil {
		return nil, echo.NewHTTPError(http.StatusNotFound, "VideoNotFound")
	}
	return videoRec, nil
}

// trackBlobs returns the CIDs of the blobs holding a sourceTracks bundle.
func (s *Server) trackBlobs(ctx context.Context, tracks []comatproto.RepoStrongRef) ([]string, error) {
	if len(tracks) == 0 {
		return nil, echo.NewHTTPError(http.StatusUnprocessableEntity, "video record has no tracks")
	}
	blobs, err := s.model.TrackBlobs(ctx, tracks)
	if err != nil {
		log.Error(ctx, "playback: TrackBlobs failed", "error", err)
		return nil, echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	if len(blobs) == 0 {
		return nil, echo.NewHTTPError(http.StatusNotFound, "TrackNotFound")
	}
	return blobs, nil
}

func strongRefURIs(refs []comatproto.RepoStrongRef) []string {
	out := make([]string, 0, len(refs))
	for _, ref := range refs {
		if ref.Uri != "" {
			out = append(out, ref.Uri)
		}
	}
	return out
}

// resolveTrackBlobs returns the content blob CID(s), source track URIs, and
// repoBlob CID (if any) of a bare track record. When the track carries a
// repoBlob (e.g. app.bsky.video), all sibling tracks sharing that repoBlob are
// included so video and audio play together.
func (s *Server) resolveTrackBlobs(ctx context.Context, uri string) ([]string, []string, string, error) {
	track, err := s.model.GetMediaTrackByURI(ctx, uri)
	if err != nil {
		log.Error(ctx, "playback: GetMediaTrackByURI failed", "uri", uri, "error", err)
		return nil, nil, "", echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	if track == nil || track.Blob == "" {
		return nil, nil, "", echo.NewHTTPError(http.StatusNotFound, "TrackNotFound")
	}
	if track.RepoBlob == "" {
		return []string{track.Blob}, []string{track.URI}, "", nil
	}
	siblings, err := s.model.GetMediaTracksByRepoBlob(ctx, track.RepoDID, track.RepoBlob)
	if err != nil {
		log.Error(ctx, "playback: GetMediaTracksByRepoBlob failed", "did", track.RepoDID, "repoBlob", track.RepoBlob, "error", err)
		return nil, nil, "", echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	blobs := make([]string, 0, len(siblings))
	uris := make([]string, 0, len(siblings))
	for _, sib := range siblings {
		if sib.URI != uri {
			if err := s.gateVideo(ctx, sib.URI, sib.RepoDID); err != nil {
				return nil, nil, "", err
			}
		}
		if sib.URI != "" {
			uris = append(uris, sib.URI)
		}
		if sib.Blob != "" && !slices.Contains(blobs, sib.Blob) {
			blobs = append(blobs, sib.Blob)
		}
	}
	if len(blobs) == 0 {
		return nil, nil, "", echo.NewHTTPError(http.StatusNotFound, "TrackNotFound")
	}
	return blobs, uris, track.RepoBlob, nil
}

// fetchMetafile reads blobs/<cid>.json from the playback store and
// JSON-decodes it. Cached by the underlying store (S3/disk-page-cache).
func (s *Server) fetchMetafile(ctx context.Context, cid string) (*vod.Metafile, error) {
	key := vod.BlobsPrefix + cid + ".json"
	r, err := s.playbackStore.Open(ctx, key)
	if err != nil {
		if errors.Is(err, blob.ErrNotFound) {
			return nil, echo.NewHTTPError(http.StatusNotFound, "BlobNotFound")
		}
		log.Error(ctx, "playback: open metafile failed", "cid", cid, "error", err)
		return nil, echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	defer r.Close()
	body := make([]byte, r.Size())
	if _, err := r.ReadAt(body, 0); err != nil && !errors.Is(err, io.EOF) {
		return nil, echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	var meta vod.Metafile
	if err := json.Unmarshal(body, &meta); err != nil {
		return nil, echo.NewHTTPError(http.StatusInternalServerError,
			fmt.Sprintf("malformed metafile for cid %s: %v", cid, err))
	}
	if meta.ClippingPolicy == "" || !meta.HasSegmentClippingPolicies() {
		if br, berr := s.playbackStore.Open(ctx, vod.BlobsPrefix+cid+".mp4"); berr == nil {
			vod.PopulateMetafileFromReader(ctx, br, br.Size(), &meta)
			_ = br.Close()
		}
	}
	return &meta, nil
}

// --- playlist generation -----------------------------------------------

// vodCDN describes the CDN (if any) fronting the VOD blob store, as
// configured by --vod-cdn-url / --vod-cdn-provider.
type vodCDN struct {
	// URL is the CDN base URL. Empty means self-hosted: playlists
	// link back to our own getVideoBlob endpoint.
	URL string
	// Signer turns a blob URL into what the player fetches. nil or
	// cdn.Static{} emits the URL unsigned.
	Signer cdn.Signer
	// now overrides the clock used for token expiry. nil = time.Now.
	now func() time.Time
}

// cdnTokenSlack is the minimum lifetime of a signed blob URL beyond
// the VOD's own duration. A VOD media playlist is fetched once and
// never refreshed, so the tokens it carries have to outlive any
// realistic viewing session — including pausing and seeking around —
// or the player hits 403s mid-watch. 24h is the longest VOD we
// promise to serve, so it doubles as the floor here. Being generous
// costs nothing: the token is bound to a single blob path, so the
// only thing it can ever unlock is the VOD it was minted for.
const cdnTokenSlack = 24 * time.Hour

// cdnFor is the CDN to fetch a video's blobs from: none while its recording is
// still being made, since the CDN reads finished blobs from storage.
func (s *Server) cdnFor(meta *vod.Metafile) vodCDN {
	if meta.Recording {
		return vodCDN{}
	}
	return s.vodCDN()
}

// tokenExpiry picks the expiry for blob URLs in a playlist covering a
// VOD of the given duration.
func (c vodCDN) tokenExpiry(vodDuration time.Duration) time.Time {
	now := time.Now
	if c.now != nil {
		now = c.now
	}
	return now().Add(cdnTokenSlack + 2*vodDuration)
}

// ticksToDuration converts a tick count at the given timescale
// without overflowing: multiplying ticks by time.Second first would
// wrap past ~9.2e9 ticks (a day and change at 90 kHz), so split into
// whole seconds and a sub-second remainder.
func ticksToDuration(ticks uint64, timescale uint32) time.Duration {
	if timescale == 0 {
		return 0
	}
	ts := uint64(timescale)
	secs := ticks / ts
	rem := ticks % ts
	return time.Duration(secs)*time.Second + time.Duration(rem*uint64(time.Second)/ts)
}

// blobURL is where the .m3u8 references segments + init blobs.
// Behaviour depends on whether a CDN sits in front of the bucket:
//
//   - cdn.URL == "": self-hosted mode. The playlist links back to our
//     own getVideoBlob endpoint, content-addressed by query param.
//     The trailing `.m4s` is cosmetic but load-bearing: ffmpeg's HLS
//     demuxer refuses to fetch segment URLs whose extension isn't in
//     its `allowed_segment_extensions` list, and it checks the *end*
//     of the URL string. So `cid` (which carries the suffix) must be
//     the last query param — we can't let url.Values sort other keys
//     after it. The handler strips the suffix back off before lookup.
//
//   - cdn.URL != "": CDN-fronted mode. The playlist links straight at
//     the configured CDN, which in turn serves blobs/<cid>.mp4 out of
//     the bucket. The `blobs/` prefix is baked in — operators point
//     --vod-cdn-url at the bucket root, and we know the layout from
//     vod.BlobsPrefix. We don't need the `.m4s` trick here because the
//     path itself carries `.mp4`; query params come after (browser HLS
//     players don't care). The provider's Signer then gets the last
//     word, e.g. bunny appends token + expires.
//
// `did` is the owning account, carried in either mode so the request
// is attributable for egress accounting. `sid` is the playback session
// id used for view-count correlation; the CDN passes both through to
// access logs, which is how CDN-served segments get counted.
func blobURL(c vodCDN, did, cid, sid string, expires time.Time) string {
	q := url.Values{"did": {did}}
	if sid != "" {
		q.Set("sid", sid)
	}
	if c.URL == "" {
		return "/xrpc/place.stream.playback.getVideoBlob?" + q.Encode() +
			"&cid=" + url.QueryEscape(cid) + ".m4s"
	}
	u, err := url.Parse(c.URL)
	if err != nil || u.Host == "" {
		// Not a parseable absolute URL; fall back to naive string
		// concatenation (unsigned — there's no path to sign).
		return strings.TrimRight(c.URL, "/") + "/" + vod.BlobsPrefix +
			url.PathEscape(cid) + ".mp4?" + q.Encode()
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/" + vod.BlobsPrefix + cid + ".mp4"
	u.RawPath = ""
	u.RawQuery = q.Encode()
	if c.Signer == nil {
		return u.String()
	}
	return c.Signer.SignURL(u, expires)
}

// trackPlaylistURL is the URL to a single-track media playlist served
// by this same handler. `sid` is propagated from the master playlist
// so the player's media-playlist + segment requests all share an
// identifier.
func trackPlaylistURL(uri, track, sid string, startMS, endMS *int64) string {
	q := url.Values{"uri": {uri}, "track": {track}}
	if sid != "" {
		q.Set("sid", sid)
	}
	if startMS != nil {
		q.Set("start", strconv.FormatInt(*startMS, 10))
	}
	if endMS != nil {
		q.Set("end", strconv.FormatInt(*endMS, 10))
	}
	return "/xrpc/place.stream.playback.getVideoPlaylist?" + q.Encode()
}

// masterPlaylist emits an HLS multi-variant master, one EXT-X-STREAM-INF
// per video track and one EXT-X-MEDIA per audio track. Time-range
// params (if present) are propagated to the per-track media playlist
// URLs so the player keeps the clip bounds. `sid` is threaded into
// every sub-playlist URL so the per-track requests + downstream
// segment fetches share one playback-session identifier.
func masterPlaylist(meta *vod.Metafile, uri, sid string, startMS, endMS *int64, subs []livehls.SubtitleRendition) string {
	lines := []string{"#EXTM3U", "#EXT-X-VERSION:6", ""}

	// Collect the full mix's audio tracks (stems are WebRTC-only, as in
	// live HLS) in deterministic order, pick a default (prefer AAC since
	// Safari is fussy about it).
	audioIDs := mainAudioIDs(meta, tracksOfType(meta, "audio"))
	defaultAudio := pickDefaultAudio(meta, audioIDs)
	for _, tid := range audioIDs {
		t := meta.Tracks[tid]
		isDefault := tid == defaultAudio
		lines = append(lines, fmt.Sprintf(
			`#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio",NAME=%q,DEFAULT=%s,AUTOSELECT=%s,CHANNELS=%q,URI=%q`,
			fmt.Sprintf("Track %s (%s)", tid, t.Codec),
			yesNo(isDefault),
			yesNo(isDefault),
			fmt.Sprintf("%d", channelsOrDefault(t.Channels)),
			trackPlaylistURL(uri, tid, sid, startMS, endMS),
		))
	}
	for _, sub := range subs {
		lines = append(lines, sub.MediaLine())
	}
	if len(audioIDs) > 0 || len(subs) > 0 {
		lines = append(lines, "")
	}

	// Compute an audio CODECS string to advertise alongside each video.
	// Prefer the default audio's codec; fall back to whatever's first.
	audioCodec := ""
	if defaultAudio != "" {
		audioCodec = meta.Tracks[defaultAudio].Codec
	} else if len(audioIDs) > 0 {
		audioCodec = meta.Tracks[audioIDs[0]].Codec
	}

	videoIDs := videoTrackIDs(meta)
	for _, tid := range videoIDs {
		t := meta.Tracks[tid]
		bandwidth, frameRate := computeBandwidth(t)
		codecs := t.Codec
		if audioCodec != "" {
			codecs = t.Codec + "," + audioCodec
		}
		streamInf := fmt.Sprintf(
			`#EXT-X-STREAM-INF:BANDWIDTH=%d,CODECS=%q,RESOLUTION=%dx%d,FRAME-RATE=%.3f`,
			bandwidth, codecs, t.Width, t.Height, frameRate,
		)
		if audioCodec != "" {
			streamInf += `,AUDIO="audio"`
		}
		if len(subs) > 0 {
			streamInf += fmt.Sprintf(`,SUBTITLES=%q`, livehls.SubtitlesGroup)
		}
		lines = append(lines, streamInf)
		lines = append(lines, trackPlaylistURL(uri, tid, sid, startMS, endMS))
	}

	return strings.Join(lines, "\n") + "\n"
}

// mediaPlaylist emits a single-track HLS playlist with one
// EXT-X-BYTERANGE per segment pointing at the blob host (CDN or local),
// plus an EXT-X-MAP for the per-track init segment. `ownerDID` is
// threaded into every blob URL for egress accounting and `sid` for
// view-count correlation against the request that built this playlist.
// `cdnURL` is the configured CDN root, or "" for self-hosted serving.
func mediaPlaylist(meta *vod.Metafile, trackID, ownerDID, sid string, c vodCDN, startMS, endMS *int64) (string, error) {
	t, ok := meta.Tracks[trackID]
	if !ok {
		return "", echo.NewHTTPError(http.StatusNotFound, "TrackNotFound")
	}
	segments, discontinuitySeq := vod.FilterSegments(t.Segments, t.Timescale, startMS, endMS)

	// Signed CDN URLs expire relative to the whole track's duration
	// (not the clipped window) so every playlist over one VOD gets a
	// comparably long-lived token.
	var totalTicks uint64
	for _, s := range t.Segments {
		totalTicks += s.DurationTicks
	}
	expires := c.tokenExpiry(ticksToDuration(totalTicks, t.Timescale))

	var maxDurSec float64
	for _, s := range segments {
		d := float64(s.DurationTicks) / float64(t.Timescale)
		if d > maxDurSec {
			maxDurSec = d
		}
	}
	targetDuration := int(maxDurSec)
	if maxDurSec > float64(targetDuration) {
		targetDuration++
	}
	if targetDuration < 1 {
		targetDuration = 1
	}

	lines := []string{
		"#EXTM3U",
		"#EXT-X-VERSION:6",
		"#EXT-X-PLAYLIST-TYPE:VOD",
		"#EXT-X-INDEPENDENT-SEGMENTS",
		fmt.Sprintf("#EXT-X-TARGETDURATION:%d", targetDuration),
		"#EXT-X-MEDIA-SEQUENCE:0",
	}
	// EXT-X-DISCONTINUITY-SEQUENCE accounts for discontinuities trimmed off the
	// front of a clipped playlist (the first served segment being a boundary, or
	// boundaries before it). Omitted when zero, which is the common case.
	if discontinuitySeq > 0 {
		lines = append(lines, fmt.Sprintf("#EXT-X-DISCONTINUITY-SEQUENCE:%d", discontinuitySeq))
	}
	initMap := func(init string) string {
		return fmt.Sprintf(`#EXT-X-MAP:URI=%q`, blobURL(c, ownerDID, init, sid, expires))
	}
	first := t.InitCID
	if len(segments) > 0 {
		first = t.Init(segments[0])
	}
	lines = append(lines, initMap(first), "")
	bURL := blobURL(c, ownerDID, t.BlobCID, sid, expires)
	for i, seg := range segments {
		// A segment whose decode time reset (a concatenated reconnect/restart)
		// begins a new timeline; signal it so players re-anchor instead of
		// choking on the backward jump. The first served segment's own boundary
		// is folded into EXT-X-DISCONTINUITY-SEQUENCE above, not an inline tag.
		if seg.Discontinuity && i > 0 {
			lines = append(lines, "#EXT-X-DISCONTINUITY")
		}
		if i > 0 && t.Init(seg) != t.Init(segments[i-1]) {
			lines = append(lines, initMap(t.Init(seg)))
		}
		durSec := float64(seg.DurationTicks) / float64(t.Timescale)
		lines = append(lines,
			fmt.Sprintf("#EXTINF:%.6f,", durSec),
			// Segment offsets are fragment-relative; the canonical fragments sit
			// behind the synthesized flat-MP4 header in the blob, so shift by it.
			fmt.Sprintf("#EXT-X-BYTERANGE:%d@%d", seg.Size, seg.Offset+meta.FlatHeaderSize),
			bURL,
		)
	}
	lines = append(lines, "#EXT-X-ENDLIST")
	return strings.Join(lines, "\n") + "\n", nil
}

// composeClipBounds maps clip-local (queryStart, queryEnd) bounds and
// record-level (clipStartMS, clipEndMS) bounds into the parent
// video's timeline that filterSegments operates on. Either side can
// be nil/zero to mean "no bound on this end":
//
//   - clipStartMS == 0 + clipEndMS == nil: not a clip; the record is
//     a plain sourceTracks video. The returned bounds are just the
//     query params.
//
//   - For a clip, query bounds are translated by adding clipStartMS;
//     the end is clamped to clipEndMS so a player asking for more
//     than the clip can't escape it.
func composeClipBounds(clipStartMS int64, clipEndMS, queryStartMS, queryEndMS *int64) (*int64, *int64) {
	effStart := clipStartMS
	if queryStartMS != nil {
		effStart += *queryStartMS
	}

	var effEnd *int64
	if queryEndMS != nil {
		e := clipStartMS + *queryEndMS
		if clipEndMS != nil && e > *clipEndMS {
			e = *clipEndMS
		}
		effEnd = &e
	} else if clipEndMS != nil {
		e := *clipEndMS
		effEnd = &e
	}

	var startPtr *int64
	if effStart > 0 {
		startPtr = &effStart
	}
	return startPtr, effEnd
}

// computeBandwidth derives an approximate average bitrate (bits/s)
// and frame rate over all segments. Used as cosmetic HLS metadata —
// players use it to pick variants, but with only one variant it's
// purely informational. Returns (0, 0) for empty track.
func computeBandwidth(t vod.MetafileTrack) (bandwidth uint64, frameRate float64) {
	var totalBytes int64
	var totalTicks uint64
	var totalSamples uint32
	for _, s := range t.Segments {
		totalBytes += s.Size
		totalTicks += s.DurationTicks
		totalSamples += s.SampleCount
	}
	if totalTicks == 0 {
		return 0, 0
	}
	totalDur := float64(totalTicks) / float64(t.Timescale)
	if totalDur > 0 {
		bandwidth = uint64(float64(totalBytes*8) / totalDur)
		frameRate = float64(totalSamples) / totalDur
	}
	return bandwidth, frameRate
}

// tracksOfType returns the sorted track IDs of the given type.
func tracksOfType(meta *vod.Metafile, t string) []string {
	out := []string{}
	for id, tr := range meta.Tracks {
		if tr.Type == t {
			out = append(out, id)
		}
	}
	// IDs are unpadded decimal uint32s; track 2 precedes track 10.
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) < len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

func videoTrackIDs(meta *vod.Metafile) []string {
	ids := tracksOfType(meta, "video")
	bandwidths := make(map[string]uint64, len(ids))
	for _, id := range ids {
		bandwidths[id], _ = computeBandwidth(meta.Tracks[id])
	}
	sort.SliceStable(ids, func(i, j int) bool {
		return bandwidths[ids[i]] < bandwidths[ids[j]]
	})
	return ids
}

// mainAudioIDs keeps the full mix's tracks among audioIDs: those in the
// lowest audio group.
func mainAudioIDs(meta *vod.Metafile, audioIDs []string) []string {
	var main []string
	for _, id := range audioIDs {
		g := meta.Tracks[id].Group
		switch {
		case len(main) == 0 || g < meta.Tracks[main[0]].Group:
			main = []string{id}
		case g == meta.Tracks[main[0]].Group:
			main = append(main, id)
		}
	}
	return main
}

// pickDefaultAudio prefers an AAC track (Safari requires it) and
// falls back to the first audio track. Returns "" if no audio.
func pickDefaultAudio(meta *vod.Metafile, audioIDs []string) string {
	for _, id := range audioIDs {
		if strings.HasPrefix(meta.Tracks[id].Codec, "mp4a") {
			return id
		}
	}
	if len(audioIDs) > 0 {
		return audioIDs[0]
	}
	return ""
}

func channelsOrDefault(c uint32) int {
	if c == 0 {
		return 2
	}
	return int(c)
}

func yesNo(b bool) string {
	if b {
		return "YES"
	}
	return "NO"
}
