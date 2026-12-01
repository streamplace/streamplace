package bskyvideo

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/ipfs/go-cid"
	mh "github.com/multiformats/go-multihash"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/statedb"
)

func canonicalCID(f io.Reader) (string, int64, error) {
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	m, err := mh.Encode(h.Sum(nil), mh.SHA2_256)
	if err != nil {
		return "", 0, err
	}
	return cid.NewCidV1(cid.Raw, m).String(), n, nil
}

func (s *Service) runUpload(j statedb.BskyVideoJob, a uploadAuth, dir string) {
	defer func() { _ = os.RemoveAll(dir); s.uploads.release(a.did) }()
	update := func(state string, progress int, msg, blob string) bool {
		// Record the terminal result even during graceful server shutdown.
		fields := map[string]any{"state": state, "progress": progress, "error": msg, "blob": blob}
		// Keep failed IDs pollable and charged to quota, but let a fresh token retry.
		if state == failed {
			fields["digest"] = nil
		}
		for delay := time.Second; ; delay = min(30*time.Second, delay*2) {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), 5*time.Second)
			err := s.db.DB.WithContext(ctx).Model(&statedb.BskyVideoJob{}).Where("id = ?", j.ID).Updates(fields).Error
			cancel()
			if err == nil {
				break
			}
			log.Error(s.ctx, "cannot update video upload job", "job", j.ID, "error", err)
			select {
			case <-s.ctx.Done():
				return false // initUploads fails interrupted jobs on restart
			case <-time.After(delay):
			}
		}
		if state != j.State {
			uploadTransitions.WithLabelValues(state).Inc()
		}
		j.State = state
		j.Progress = progress
		return true
	}
	ctx, cancel := context.WithDeadline(s.ctx, a.expires)
	defer cancel()
	fail := func(message string, err error) {
		if !time.Now().Before(a.expires) {
			message = "Upload token expired; request a new token and retry"
		}
		log.Warn(ctx, "video upload failed", "job", j.ID, "error", err)
		update(failed, j.Progress, message, "")
	}
	select {
	case s.uploads.workers <- struct{}{}:
		defer func() { <-s.uploads.workers }()
	case <-ctx.Done():
		uploadWaiting.Dec()
		fail("Video processing interrupted", ctx.Err())
		return
	}
	uploadWaiting.Dec()
	if !update(processing, 5, "", "") {
		return
	}
	out := filepath.Join(dir, "canonical.mp4")
	if err := canonicalize(ctx, filepath.Join(dir, "input"), out, s.cfg.MaxDuration); err != nil {
		fail("Could not process video; check its format and duration", err)
		return
	}
	f, err := os.Open(out)
	if err != nil {
		fail("Could not read processed video", err)
		return
	}
	defer f.Close()
	key, size, err := canonicalCID(f)
	if err != nil {
		fail("Could not read processed video", err)
		return
	}
	if !update(processing, 45, "", "") {
		return
	}
	if err := s.renderAllowed(ctx, a.did, key, out); err != nil {
		fail("Could not prepare playback", err)
		return
	}
	if !update(processing, 85, "", "") {
		return
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		fail("Could not read processed video", err)
		return
	}
	blob, err := s.postBlob(ctx, a, key, size, f)
	if err != nil {
		fail("PDS did not accept the processed video", err)
		return
	}
	update(completed, 100, "", blob)
}

func (s *Service) postBlob(ctx context.Context, a uploadAuth, key string, size int64, body io.Reader) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.endpoint+"/xrpc/"+blobMethod, body)
	if err != nil {
		return "", err
	}
	req.ContentLength = size
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Content-Type", "video/mp4")
	res, err := s.client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("PDS returned status %d", res.StatusCode)
	}
	var result struct {
		Blob struct {
			Type string `json:"$type"`
			Ref  struct {
				Link string `json:"$link"`
			} `json:"ref"`
			MimeType string `json:"mimeType"`
			Size     int64  `json:"size"`
		} `json:"blob"`
	}
	const maxResponse = 16 << 10
	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxResponse || json.Unmarshal(data, &result) != nil || result.Blob.Type != "blob" || result.Blob.Ref.Link != key || result.Blob.MimeType != "video/mp4" || result.Blob.Size != size {
		return "", errors.New("PDS returned an invalid blob reference")
	}
	b, err := json.Marshal(result.Blob)
	return string(b), err
}
