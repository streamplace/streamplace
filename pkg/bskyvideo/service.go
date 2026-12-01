package bskyvideo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"stream.place/streamplace/pkg/aqhttp"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/statedb"
)

type Config struct {
	DID          string        `json:"did"`
	Prefix       string        `json:"prefix"`
	DenylistFile string        `json:"denylistFile"`
	CDNURL       string        `json:"cdnURL"`
	BunnyAPIKey  string        `json:"bunnyAPIKey"`
	DailyVideos  int64         `json:"dailyVideos"`
	DailyBytes   int64         `json:"dailyBytes"`
	MaxBytes     int64         `json:"maxBytes"`
	MaxDuration  time.Duration `json:"maxDuration"`
	Wait         time.Duration `json:"wait"`
	Workers      int           `json:"workers"`
	Queue        int           `json:"queue"`
	PDSHosts     []string      `json:"pdsHosts"`
	DIDPrefixes  []string      `json:"didPrefixes"`
}

type Service struct {
	ctx      context.Context
	cfg      Config
	db       *statedb.StatefulDB
	store    blob.Store
	dir      identity.Directory
	client   *http.Client
	uploads  uploadState
	playback playbackState
}

var validPrefix = regexp.MustCompile(`^(/[A-Za-z0-9_-]+)+$`)

func New(ctx context.Context, filename string, db *statedb.StatefulDB, store blob.Store, dir identity.Directory) (*Service, error) {
	data, err := os.ReadFile(filename)
	if err != nil {
		return nil, err
	}
	cfg := Config{Prefix: "/watch", DailyVideos: 25, DailyBytes: 1_000_000_000, MaxBytes: 300_000_000, MaxDuration: 3 * time.Minute, Wait: 2 * time.Second, Workers: 2, Queue: 16}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return nil, err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, errors.New("expected one video service configuration object")
	}
	if _, err := syntax.ParseDID(cfg.DID); err != nil {
		return nil, fmt.Errorf("service did: %w", err)
	}
	if !validPrefix.MatchString(cfg.Prefix) || cfg.MaxBytes <= 0 || cfg.MaxBytes >= 1<<62 || cfg.MaxDuration <= 0 || cfg.DailyVideos < 0 || cfg.DailyBytes < 0 || cfg.Workers < 1 || cfg.Queue < 0 || cfg.Wait < 0 {
		return nil, errors.New("invalid video service prefix or resource limit")
	}
	if store == nil {
		return nil, errors.New("video service requires a VOD store")
	}
	for _, bin := range []string{"ffprobe", "ffmpeg"} {
		if _, err := exec.LookPath(bin); err != nil {
			return nil, err
		}
	}
	client := &http.Client{Transport: aqhttp.Client.Transport, Timeout: 5 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	s := &Service{ctx: ctx, cfg: cfg, db: db, dir: dir, store: store, client: client}
	if err := s.initPlayback(); err != nil {
		return nil, err
	}
	if err := s.initUploads(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Service) Handler(next http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /xrpc/app.bsky.video.getUploadLimits", s.limits)
	mux.HandleFunc("GET /xrpc/app.bsky.video.getJobStatus", s.status)
	mux.HandleFunc("POST /xrpc/app.bsky.video.uploadVideo", s.upload)
	for _, method := range []string{"GET", "OPTIONS"} {
		mux.HandleFunc(method+" "+s.cfg.Prefix+"/{did}/{cid}/{asset...}", s.watch)
	}
	watch := s.cfg.Prefix + "/"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, watch) || strings.HasPrefix(r.URL.Path, "/xrpc/app.bsky.video.") {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Access-Control-Allow-Origin", "*")
			mux.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Purge is mounted only on the node's internal admin listener.
func (s *Service) Purge(w http.ResponseWriter, r *http.Request) { s.purge(w, r) }
