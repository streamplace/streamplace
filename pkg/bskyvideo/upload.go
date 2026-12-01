package bskyvideo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"gorm.io/gorm"
	"stream.place/streamplace/pkg/statedb"
)

const (
	queued       = "JOB_STATE_QUEUED"
	processing   = "JOB_STATE_PROCESSING"
	completed    = "JOB_STATE_COMPLETED"
	failed       = "JOB_STATE_FAILED"
	videoLimit   = "User has exceeded daily upload videos limit"
	byteLimit    = "User has exceeded daily upload bytes limit"
	policyDenied = "Uploads are not enabled for this account"
)

var (
	uploadTransitions = promauto.NewCounterVec(prometheus.CounterOpts{Name: "streamplace_bsky_video_upload_transitions_total", Help: "Upload job transitions by resulting state."}, []string{"state"})
	uploadWaiting     = promauto.NewGauge(prometheus.GaugeOpts{Name: "streamplace_bsky_video_upload_queue_depth", Help: "Upload jobs awaiting a processing slot."})
)

type uploadState struct {
	mu             sync.Mutex // serialize dedup, quota checks and insert on the active origin
	slots, workers chan struct{}
	active         map[string]int
	root           string
}

func (s *Service) initUploads(ctx context.Context) error {
	u := &s.uploads
	u.root = filepath.Join(s.db.CLI.DataDir, "bsky-video-upload-staging")
	// Staged input/output is private to this origin. The delegated token is
	// intentionally never persisted, so interrupted jobs cannot resume.
	if err := os.RemoveAll(u.root); err != nil {
		return err
	}
	if err := os.MkdirAll(u.root, 0700); err != nil {
		return err
	}
	u.slots = make(chan struct{}, s.cfg.Workers+s.cfg.Queue)
	u.active = make(map[string]int)
	u.workers = make(chan struct{}, s.cfg.Workers)
	result := s.db.DB.WithContext(ctx).Model(&statedb.BskyVideoJob{}).Where("state IN ?", []string{queued, processing}).Updates(map[string]any{"state": failed, "digest": nil, "error": "Video service restarted; upload interrupted"})
	if result.Error == nil {
		uploadTransitions.WithLabelValues(failed).Add(float64(result.RowsAffected))
	}
	return result.Error
}

type jobStatus struct {
	ID       string          `json:"jobId"`
	DID      string          `json:"did"`
	State    string          `json:"state"`
	Progress *int            `json:"progress,omitempty"`
	Blob     json.RawMessage `json:"blob,omitempty"`
	Error    string          `json:"error,omitempty"`
}

func publicJob(j statedb.BskyVideoJob) jobStatus {
	return jobStatus{ID: j.ID, DID: j.DID, State: j.State, Progress: &j.Progress, Blob: json.RawMessage(j.Blob), Error: j.Error}
}
func uploadJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
func jobError(w http.ResponseWriter, code int, message string) {
	uploadJSON(w, code, jobStatus{Error: message})
}

type uploadLimits struct {
	CanUpload bool   `json:"canUpload"`
	Videos    int64  `json:"remainingDailyVideos"`
	Bytes     int64  `json:"remainingDailyBytes"`
	Message   string `json:"message,omitempty"`
}

func (s *Service) budget(db *gorm.DB, did string) (uploadLimits, error) {
	var used struct{ Videos, Bytes int64 }
	err := db.Model(&statedb.BskyVideoJob{}).Select("COALESCE(SUM(attempts),0) AS videos, COALESCE(SUM(input_bytes * attempts),0) AS bytes").Where("did = ? AND charged_at >= ?", did, time.Now().UTC().Truncate(24*time.Hour)).Scan(&used).Error
	l := uploadLimits{Videos: max(0, s.cfg.DailyVideos-used.Videos), Bytes: max(0, s.cfg.DailyBytes-used.Bytes)}
	switch {
	case l.Videos == 0:
		l.Message = videoLimit
	case l.Bytes == 0:
		l.Message = byteLimit
	default:
		l.CanUpload = true
	}
	return l, err
}
func (s *Service) limits(w http.ResponseWriter, r *http.Request) {
	a, err := s.authenticate(r, limitsMethod)
	if err != nil {
		uploadJSON(w, 401, map[string]string{"error": err.Error()})
		return
	}
	if !s.permits(a) {
		uploadJSON(w, 200, uploadLimits{Message: policyDenied})
		return
	}
	l, err := s.budget(s.db.DB.WithContext(r.Context()), a.did)
	if err != nil {
		uploadJSON(w, 500, map[string]string{"error": "cannot read quota"})
		return
	}
	uploadJSON(w, 200, l)
}
func (s *Service) status(w http.ResponseWriter, r *http.Request) {
	var j statedb.BskyVideoJob
	err := s.db.DB.WithContext(r.Context()).Where("id = ?", r.URL.Query().Get("jobId")).Take(&j).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		jobError(w, 400, "invalid jobId")
		return
	}
	if err != nil {
		jobError(w, 500, "cannot read job")
		return
	}
	uploadJSON(w, 200, map[string]jobStatus{"jobStatus": publicJob(j)})
}

func (s *Service) upload(w http.ResponseWriter, r *http.Request) {
	a, err := s.authenticate(r, blobMethod)
	if err != nil {
		jobError(w, 401, err.Error())
		return
	}
	if !s.permits(a) {
		jobError(w, 403, policyDenied)
		return
	}
	typ, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	switch typ {
	case "video/mp4", "video/webm", "video/mpeg", "video/quicktime", "image/gif":
	default:
		jobError(w, 415, "unsupported video type")
		return
	}
	if r.ContentLength > s.cfg.MaxBytes {
		jobError(w, 413, "video is too large")
		return
	}
	u := &s.uploads
	l, err := s.budget(s.db.DB.WithContext(r.Context()), a.did)
	if err != nil {
		jobError(w, 500, "cannot read quota")
		return
	}
	if !l.CanUpload {
		jobError(w, 429, l.Message)
		return
	}
	if r.ContentLength > l.Bytes {
		jobError(w, 429, byteLimit)
		return
	}
	u.mu.Lock()
	if u.active[a.did] >= max(1, cap(u.slots)/2) {
		u.mu.Unlock()
		jobError(w, 429, "too many unfinished uploads for account")
		return
	}
	select {
	case u.slots <- struct{}{}:
		u.active[a.did]++
		u.mu.Unlock()
	default:
		u.mu.Unlock()
		jobError(w, 503, "video upload queue is full")
		return
	}
	started := false
	defer func() {
		if !started {
			u.release(a.did)
		}
	}()
	dir, err := os.MkdirTemp(u.root, "job-")
	if err != nil {
		jobError(w, 500, "cannot stage video")
		return
	}
	defer func() {
		if !started {
			_ = os.RemoveAll(dir)
		}
	}()
	f, err := os.Create(filepath.Join(dir, "input"))
	if err != nil {
		jobError(w, 500, "cannot stage video")
		return
	}
	hash := sha256.New()
	// A sender that stalls mid-body must not occupy a staging slot forever.
	// Cap even a token with an unusually distant expiry.
	deadline := time.Now().Add(30 * time.Minute)
	if a.expires.Before(deadline) {
		deadline = a.expires
	}
	controller := http.NewResponseController(w)
	if controller.SetReadDeadline(deadline) == nil {
		defer func() { _ = controller.SetReadDeadline(time.Time{}) }()
	} else {
		// ResponseWriter adapters need not implement or expose read deadlines.
		timer := time.AfterFunc(time.Until(deadline), func() { _ = r.Body.Close() })
		defer timer.Stop()
	}
	n, err := io.Copy(io.MultiWriter(f, hash), http.MaxBytesReader(w, r.Body, min(s.cfg.MaxBytes, l.Bytes)))
	closeErr := f.Close()
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		if l.Bytes < s.cfg.MaxBytes {
			jobError(w, 429, byteLimit)
			return
		}
		jobError(w, 413, "video is too large")
		return
	}
	if err != nil || closeErr != nil {
		jobError(w, 400, "could not receive video")
		return
	}
	if n == 0 {
		jobError(w, 400, "empty video")
		return
	}
	j, fresh, code, message := s.admit(r.Context(), a.did, hex.EncodeToString(hash.Sum(nil)), n)
	if message != "" {
		jobError(w, code, message)
		return
	}
	if fresh {
		started = true
		uploadTransitions.WithLabelValues(queued).Inc()
		uploadWaiting.Inc()
		go s.runUpload(j, a, dir)
	}
	uploadJSON(w, 200, publicJob(j))
}

func (u *uploadState) release(did string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.active[did]--; u.active[did] == 0 {
		delete(u.active, did)
	}
	<-u.slots
}

// Keep network I/O outside the admission lock: a slow response must not
// prevent unrelated accounts from checking quota or obtaining a job.
func (s *Service) admit(ctx context.Context, did, digest string, n int64) (statedb.BskyVideoJob, bool, int, string) {
	s.uploads.mu.Lock()
	defer s.uploads.mu.Unlock()
	db := s.db.DB.WithContext(ctx)
	var j statedb.BskyVideoJob
	err := db.Where("did = ? AND digest = ?", did, digest).Take(&j).Error
	reopen := err == nil
	if reopen && j.State != completed {
		return j, false, 200, ""
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return j, false, 500, "cannot read job"
	}
	l, err := s.budget(db, did)
	if err != nil {
		return j, false, 500, "cannot read quota"
	}
	if !l.CanUpload {
		return j, false, 429, l.Message
	}
	if n > l.Bytes {
		return j, false, 429, byteLimit
	}
	now := time.Now().UTC()
	if reopen {
		// Only today's attempts count. Reuse the job ID, not yesterday's
		// quota charge or an untethered PDS blob that may have expired.
		attempts := int64(1)
		if !j.ChargedAt.Before(now.Truncate(24 * time.Hour)) {
			attempts += j.Attempts
		}
		if err := db.Model(&j).Updates(map[string]any{"state": queued, "progress": 0, "blob": "", "charged_at": now, "attempts": attempts}).Error; err != nil {
			return j, false, 500, "cannot reopen job"
		}
		j.State, j.Progress, j.Blob = queued, 0, ""
		return j, true, 200, ""
	}
	j = statedb.BskyVideoJob{ID: uuid.NewString(), DID: did, Digest: &digest, InputBytes: n, State: queued, ChargedAt: now, Attempts: 1}
	if err := db.Create(&j).Error; err != nil {
		return j, false, 500, "cannot create job"
	}
	return j, true, 200, ""
}
