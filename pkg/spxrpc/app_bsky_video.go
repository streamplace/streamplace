package spxrpc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/labstack/echo/v4"
	glex "github.com/streamplace/glex/runtime"
	"gorm.io/gorm"

	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/statedb"
	"stream.place/streamplace/pkg/vod"
)

// app.bsky.video.* lets a Bluesky-compatible client use this node as its
// video service: uploads become Streamplace VODs whose MP4 lands in the
// user's repo, and /watch serves their HLS by (did, repo blob CID).

const (
	bskyMaxVideoBytes = 100_000_000
	bskyUploadBlobLXM = "com.atproto.repo.uploadBlob"
	// The client shows this string as "You are not allowed to upload videos."
	bskyUploadNotAllowed = "User is not allowed to upload videos"
)

// bskyJobStatus is app.bsky.video.defs#jobStatus.
type bskyJobStatus struct {
	JobID    string     `json:"jobId"`
	DID      string     `json:"did"`
	State    string     `json:"state"`
	Progress *int       `json:"progress,omitempty"`
	Blob     *glex.Blob `json:"blob,omitempty"`
	Error    string     `json:"error,omitempty"`
}

// bskyJobError answers uploadVideo and getJobStatus failures the way Bluesky's
// video service does: a flat jobStatus with only error set. An unread upload
// is drained first, or the browser sees a reset connection instead of the error.
func bskyJobError(c echo.Context, status int, msg string) error {
	_, _ = io.Copy(io.Discard, io.LimitReader(c.Request().Body, bskyMaxVideoBytes))
	return c.JSON(status, bskyJobStatus{Error: msg})
}

// bskyUploadDenied reports why did can't upload, or "" if it can. Processing
// publishes with the user's stored OAuth session, so one is required.
func (s *Server) bskyUploadDenied(ctx context.Context, did string) (string, error) {
	if banned, err := s.accountBanned(did); err != nil {
		return "", err
	} else if banned {
		return bskyUploadNotAllowed, nil
	}
	if err := s.allowVODUpload(ctx, did); err != nil {
		return bskyUploadNotAllowed, nil
	}
	if _, err := s.statefulDB.GetSessionByDID(did); errors.Is(err, gorm.ErrRecordNotFound) {
		return bskyUploadNotAllowed, nil
	} else if err != nil {
		return "", err
	}
	return "", nil
}

func (s *Server) HandleBskyGetUploadLimits(c echo.Context) error {
	ctx := c.Request().Context()
	caller := GetCaller(ctx)
	if caller == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "AuthRequired")
	}
	denied, err := s.bskyUploadDenied(ctx, caller.DID)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	out := map[string]any{"canUpload": denied == ""}
	if denied != "" {
		out["message"] = denied
	}
	return c.JSON(http.StatusOK, out)
}

// HandleBskyUploadVideo takes the whole video as the request body. The bearer
// token is the one the client minted for the user's PDS (lxm uploadBlob): it
// proves who is uploading; the MP4 is later uploaded with the OAuth session.
func (s *Server) HandleBskyUploadVideo(c echo.Context) error {
	ctx := c.Request().Context()
	raw, ok := strings.CutPrefix(c.Request().Header.Get("Authorization"), "Bearer ")
	if !ok {
		return bskyJobError(c, http.StatusUnauthorized, "missing token")
	}
	did, err := syntax.ParseDID(c.QueryParam("did"))
	if err != nil {
		return bskyJobError(c, http.StatusBadRequest, "invalid did")
	}
	auds, err := s.pdsServiceDIDs(ctx, did)
	if err != nil {
		return bskyJobError(c, http.StatusBadRequest, err.Error())
	}
	issuer, err := s.verifyServiceToken(ctx, raw, bskyUploadBlobLXM, auds)
	if err != nil || issuer != did {
		log.Warn(ctx, "rejected uploadVideo token", "did", did, "audiences", auds, "error", err)
		return bskyJobError(c, http.StatusUnauthorized, "invalid token")
	}
	ctx = log.WithLogValues(ctx, "func", "uploadVideo", "did", did.String())
	if denied, err := s.bskyUploadDenied(ctx, did.String()); err != nil {
		return bskyJobError(c, http.StatusInternalServerError, err.Error())
	} else if denied != "" {
		return bskyJobError(c, http.StatusForbidden, denied)
	}
	if s.uploadManager == nil {
		return bskyJobError(c, http.StatusServiceUnavailable, "upload manager not configured")
	}
	mimeType := c.Request().Header.Get("Content-Type")
	if !strings.HasPrefix(mimeType, "video/") {
		return bskyJobError(c, http.StatusBadRequest, "unsupported video type")
	}
	size := c.Request().ContentLength
	if size <= 0 {
		return bskyJobError(c, http.StatusLengthRequired, "Content-Length is required")
	}
	if size > bskyMaxVideoBytes {
		// The client recognizes this exact wording.
		return bskyJobError(c, http.StatusRequestEntityTooLarge, fmt.Sprintf("file size (%d bytes) is larger than the maximum allowed size (%d bytes)", size, bskyMaxVideoBytes))
	}
	id, err := s.uploadManager.CreateBskyVideo(ctx, did.String(), mimeType, c.QueryParam("name"), size, c.Request().Body)
	if err != nil {
		log.Error(ctx, "uploadVideo failed", "error", err)
		return bskyJobError(c, http.StatusInternalServerError, "failed to store video")
	}
	return c.JSON(http.StatusOK, bskyJobStatus{JobID: id, DID: did.String(), State: "JOB_STATE_CREATED"})
}

// pdsServiceDIDs are the audiences a client may address its uploadBlob token
// to: the did:web of the PDS host in did's DID document. Bluesky's client drops
// a port; did:web spells it %3A.
func (s *Server) pdsServiceDIDs(ctx context.Context, did syntax.DID) ([]string, error) {
	ident, err := s.identityDirectory().LookupDID(ctx, did)
	if err != nil {
		return nil, fmt.Errorf("resolving %s: %w", did, err)
	}
	u, err := url.Parse(ident.PDSEndpoint())
	if err != nil || u.Hostname() == "" {
		return nil, fmt.Errorf("%s has no PDS", did)
	}
	return []string{"did:web:" + u.Hostname(), "did:web:" + strings.ReplaceAll(u.Host, ":", "%3A")}, nil
}

func (s *Server) HandleBskyGetJobStatus(c echo.Context) error {
	ctx := c.Request().Context()
	upload, err := s.statefulDB.GetUpload(ctx, c.QueryParam("jobId"))
	if err != nil {
		return bskyJobError(c, http.StatusInternalServerError, err.Error())
	}
	if upload == nil || !upload.BskyVideo {
		return bskyJobError(c, http.StatusBadRequest, "invalid jobId")
	}
	job, err := s.bskyJobStatus(ctx, upload)
	if err != nil {
		return bskyJobError(c, http.StatusInternalServerError, err.Error())
	}
	return c.JSON(http.StatusOK, map[string]any{"jobStatus": job})
}

// bskyJobStatus maps an upload's processing state to Bluesky's job states. The
// job completes once its track records, which carry the repo blob, exist.
func (s *Server) bskyJobStatus(ctx context.Context, upload *statedb.Upload) (*bskyJobStatus, error) {
	job := &bskyJobStatus{JobID: upload.ID, DID: upload.RepoDID, State: "JOB_STATE_CREATED"}
	switch {
	case upload.ProcessingStatus == "error":
		job.State, job.Error = "JOB_STATE_FAILED", upload.ProcessingError
	case upload.ProcessingStatus == "done" && upload.TrackURIs != "":
		refs, err := vod.SourceTracksFromUpload(upload)
		if err != nil || len(refs) == 0 {
			return nil, fmt.Errorf("upload %s has no track records: %w", upload.ID, err)
		}
		track, err := s.model.GetMediaTrackByURI(ctx, refs[0].Uri)
		if err != nil {
			return nil, err
		}
		if track == nil {
			return nil, fmt.Errorf("track %s not indexed", refs[0].Uri)
		}
		repoBlob, err := track.RepoBlobRef()
		if err != nil {
			return nil, err
		}
		if repoBlob == nil {
			return nil, fmt.Errorf("track %s has no repo blob", refs[0].Uri)
		}
		job.State, job.Blob = "JOB_STATE_COMPLETED", repoBlob
	case upload.ProcessingStatus != "":
		job.State, job.Progress = "JOB_STATE_ENCODING", &upload.ProcessingProgress
	}
	return job, nil
}

// bskyPrimaryTrack returns the first video track among tracks, or tracks[0]
// if none is labeled as video.
func bskyPrimaryTrack(tracks []*model.MediaTrack) *model.MediaTrack {
	for _, t := range tracks {
		if info, err := t.Info(); err == nil && info.MediaType == "video" {
			return t
		}
	}
	return tracks[0]
}

// HandleBskyWatch serves /watch/{did}/{cid}/playlist.m3u8 and thumbnail.jpg,
// the URLs an AppView builds for an app.bsky.embed.video, for videos whose
// track records name that repo blob.
func (s *Server) HandleBskyWatch(c echo.Context) error {
	ctx := c.Request().Context()
	// AppViews put the DID in the path URL-encoded.
	rawDID, err := url.PathUnescape(c.Param("did"))
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid did")
	}
	did, err := syntax.ParseDID(rawDID)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid did")
	}
	tracks, err := s.model.GetMediaTracksByRepoBlob(ctx, did.String(), c.Param("cid"))
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	if len(tracks) == 0 {
		return echo.NewHTTPError(http.StatusNotFound, "VideoNotFound")
	}
	primary := bskyPrimaryTrack(tracks)
	switch c.Param("file") {
	case "playlist.m3u8":
		return s.servePlaylist(c, syntax.ATURI(primary.URI))
	case "thumbnail.jpg":
		if s.playbackStore == nil {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "playback store not configured")
		}
		blobs := make([]string, 0, len(tracks))
		for _, t := range tracks {
			if err := s.gateVideo(ctx, t.URI, did.String()); err != nil {
				return err
			}
			if t.Blob != "" && !slices.Contains(blobs, t.Blob) {
				blobs = append(blobs, t.Blob)
			}
		}
		if err := s.gateVideoBlob(ctx, blobs...); err != nil {
			return err
		}
		thumb, err := vod.Thumbnail(ctx, s.playbackStore, primary.Blob)
		if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
		}
		c.Response().Header().Set("Cache-Control", "public, max-age=3600")
		return c.Blob(http.StatusOK, "image/jpeg", thumb)
	default:
		return echo.NewHTTPError(http.StatusNotFound, "not found")
	}
}
