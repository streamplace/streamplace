package bskyvideo

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"
	"github.com/multiformats/go-multihash"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"golang.org/x/sync/singleflight"
	"stream.place/streamplace/pkg/blob"
	apierrors "stream.place/streamplace/pkg/errors"
	"stream.place/streamplace/pkg/log"
)

var (
	errVideoMissing = errors.New("video not found")
	errVideoTooBig  = errors.New("video exceeds size limit")
	errVideoDenied  = errors.New("video taken down")
	errLazyBusy     = errors.New("lazy transcode queue full")

	variantAsset = regexp.MustCompile(`^(360|720|1080)p/(video\.m3u8|segment-[0-9]{5,9}\.ts)$`)
	originReads  = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "streamplace_bsky_video_origin_requests_total",
		Help: "Playback requests by initial rendition cache lookup result.",
	}, []string{"result"})
	lazyDepth = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "streamplace_bsky_video_lazy_queue_depth",
		Help: "Lazy playback jobs waiting for a worker (excludes running jobs).",
	})
)

type videoKey struct{ did, cid string }

func (k videoKey) prefix() string {
	p := "bskyvideo/" + k.did + "/"
	if k.cid != "" {
		p += k.cid + "/"
	}
	return p
}

func validVideoKey(k videoKey, allowWholeDID bool) bool {
	if _, err := syntax.ParseDID(k.did); err != nil {
		return false
	}
	if k.cid == "" {
		return allowWholeDID
	}
	// A raw CIDv1 with a 32-byte digest is 36 bytes, or 59 base32
	// characters including the multibase prefix. Bound work before decoding.
	if len(k.cid) != 59 || k.cid[0] != 'b' {
		return false
	}
	c, err := cid.Decode(k.cid)
	if err != nil || c.String() != k.cid {
		return false
	}
	p := c.Prefix()
	return p.Version == 1 && p.Codec == cid.Raw && p.MhType == multihash.SHA2_256 && p.MhLength == sha256.Size
}

type lazyJob struct {
	key  videoKey
	done chan struct{}
	err  error // published by closing done
}

type negativeResult struct {
	err   error
	until time.Time
}

type playbackState struct {
	mu       sync.Mutex
	running  int
	queue    chan *lazyJob
	inFlight map[videoKey]*lazyJob
	negative map[videoKey]negativeResult

	policy    moderationPolicy
	purger    CDNPurger
	blobFetch *http.Client
	// Uploads and lazy jobs publish the same immutable rendition set. A purge
	// drains publishers and asset opens, but never waits on a client socket.
	publish singleflight.Group
	gates   [256]sync.RWMutex
	seed    maphash.Seed
}

func (s *Service) initPlayback() error {
	p := &s.playback
	p.queue = make(chan *lazyJob, s.cfg.Queue)
	p.inFlight = make(map[videoKey]*lazyJob)
	p.negative = make(map[videoKey]negativeResult)
	p.seed = maphash.MakeSeed()
	// Public getBlob requests carry no delegated token and may redirect to
	// a CDN. The default ten-hop limit and the safe transport apply to every
	// hop. Keep authenticated PDS POSTs and CDN management calls no-redirect.
	p.blobFetch = &http.Client{Transport: s.client.Transport, Timeout: s.client.Timeout}
	return s.initModeration()
}

func (p *playbackState) gate(did string) *sync.RWMutex {
	return &p.gates[maphash.String(p.seed, did)%uint64(len(p.gates))]
}

func (s *Service) renderAllowed(ctx context.Context, did, cid, input string) error {
	key := videoKey{did, cid}
	_, err, _ := s.playback.publish.Do(key.prefix(), func() (any, error) {
		gate := s.playback.gate(did)
		gate.RLock()
		defer gate.RUnlock()
		if err := s.playback.policy.check(key); err != nil {
			return nil, err
		}
		return nil, render(ctx, s.store, did, cid, input, s.cfg.MaxDuration)
	})
	return err
}

func (s *Service) lazy(key videoKey) (*lazyJob, error) {
	p := &s.playback
	p.mu.Lock()
	defer p.mu.Unlock()
	if n, ok := p.negative[key]; ok {
		if time.Now().Before(n.until) {
			return nil, n.err
		}
		delete(p.negative, key)
	}
	if job := p.inFlight[key]; job != nil {
		return job, nil
	}
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	if p.running == s.cfg.Workers && len(p.queue) == cap(p.queue) {
		return nil, errLazyBusy
	}
	job := &lazyJob{key: key, done: make(chan struct{})}
	p.inFlight[key] = job
	if p.running < s.cfg.Workers {
		p.running++
		go s.runLazy(job)
	} else {
		p.queue <- job
		lazyDepth.Inc()
	}
	return job, nil
}

func (s *Service) runLazy(job *lazyJob) {
	p := &s.playback
	for {
		job.err = s.fetchAndRender(s.ctx, job.key)
		if err := job.err; err != nil && !errors.Is(err, errVideoMissing) && !errors.Is(err, errVideoDenied) && !errors.Is(err, errVideoTooBig) && !errors.Is(err, errInvalidVideo) {
			log.Warn(s.ctx, "lazy video unavailable", "did", job.key.did, "cid", job.key.cid, "error", err)
		}
		p.mu.Lock()
		for _, permanent := range []error{errVideoMissing, errInvalidVideo, errVideoTooBig} {
			if errors.Is(job.err, permanent) {
				// Bound state even when every unauthenticated request names a
				// different missing blob. Eviction merely permits another lookup.
				if len(p.negative) >= 4096 {
					for key := range p.negative {
						delete(p.negative, key)
						break
					}
				}
				p.negative[job.key] = negativeResult{permanent, time.Now().Add(time.Minute)}
				break
			}
		}
		delete(p.inFlight, job.key)
		close(job.done)
		select {
		case job = <-p.queue:
			lazyDepth.Dec()
			p.mu.Unlock()
		default:
			p.running--
			p.mu.Unlock()
			return
		}
	}
}

func (s *Service) fetchAndRender(ctx context.Context, key videoKey) error {
	if err := s.playback.policy.check(key); err != nil {
		return err
	}
	// Another path (e.g. a local upload) may have completed while queued.
	master, err := s.store.Open(ctx, key.prefix()+"playlist.m3u8")
	if err == nil {
		return master.Close()
	}
	if !errors.Is(err, blob.ErrNotFound) {
		return err
	}
	ident, err := s.dir.LookupDID(ctx, syntax.DID(key.did))
	if errors.Is(err, identity.ErrDIDNotFound) {
		return errVideoMissing
	}
	if err != nil {
		return fmt.Errorf("resolving video PDS: %w", err)
	}
	endpoint, err := url.Parse(ident.PDSEndpoint())
	if err != nil || endpoint.Host == "" || endpoint.User != nil || (endpoint.Scheme != "https" && endpoint.Scheme != "http") {
		return errors.New("invalid PDS endpoint")
	}
	endpoint = endpoint.JoinPath("xrpc/com.atproto.sync.getBlob")
	endpoint.RawQuery = url.Values{"did": {key.did}, "cid": {key.cid}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return err
	}
	resp, err := s.playback.blobFetch.Do(req)
	if err != nil {
		return fmt.Errorf("fetching video blob: %w", err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusGone:
		return errVideoMissing
	case http.StatusBadRequest:
		var reply struct{ Error, Message string }
		if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&reply); err == nil {
			switch reply.Error {
			case "BlobNotFound", "RepoNotFound":
				return errVideoMissing
			case "InvalidRequest":
				if reply.Message == "Blob not found" {
					return errVideoMissing
				}
			}
		}
		fallthrough
	default:
		return fmt.Errorf("PDS getBlob status %d", resp.StatusCode)
	}
	if resp.ContentLength > s.cfg.MaxBytes {
		return errVideoTooBig
	}
	f, err := os.CreateTemp("", "streamplace-video-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	h := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(f, h), http.MaxBytesReader(nil, resp.Body, s.cfg.MaxBytes))
	closeErr := f.Close()
	if copyErr != nil {
		var tooBig *http.MaxBytesError
		if errors.As(copyErr, &tooBig) {
			return errVideoTooBig
		}
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	// The handler already required CIDv1/raw and a full sha2-256 digest.
	c, err := cid.Decode(key.cid)
	if err != nil {
		return err
	}
	mh, err := multihash.Decode(c.Hash())
	if err != nil || !bytes.Equal(mh.Digest, h.Sum(nil)) {
		return errors.New("PDS bytes do not match requested blob CID")
	}
	return s.renderAllowed(ctx, key.did, key.cid, f.Name())
}

func playbackContentType(asset string) string {
	switch {
	case asset == "thumbnail.jpg":
		return "image/jpeg"
	case asset == "playlist.m3u8":
		return "application/vnd.apple.mpegurl"
	case !variantAsset.MatchString(asset):
		return ""
	case strings.HasSuffix(asset, ".ts"):
		return "video/mp2t"
	default:
		return "application/vnd.apple.mpegurl"
	}
}

// ServeContent handles ranges and preconditions, but strips Cache-Control on
// range errors by default. Never let an edge cache an error for this asset.
type playbackWriter struct{ http.ResponseWriter }

func (w playbackWriter) WriteHeader(status int) {
	if status >= 400 {
		w.Header().Set("Cache-Control", "no-store")
	}
	w.ResponseWriter.WriteHeader(status)
}

// A nil reader with no error means the master has not yet been committed.
func (s *Service) openAsset(ctx context.Context, key videoKey, asset string) (blob.Reader, error) {
	gate := s.playback.gate(key.did)
	if !gate.TryRLock() {
		return nil, errLazyBusy
	}
	defer gate.RUnlock()
	if err := s.playback.policy.check(key); err != nil {
		return nil, err
	}
	prefix := key.prefix()
	reader, err := s.store.Open(ctx, prefix+"playlist.m3u8")
	if errors.Is(err, blob.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if asset != "playlist.m3u8" {
		if err = reader.Close(); err != nil {
			return nil, err
		}
		reader, err = s.store.Open(ctx, prefix+asset)
		if errors.Is(err, blob.ErrNotFound) {
			return nil, errVideoMissing
		}
		if err != nil {
			return nil, err
		}
	}
	return reader, nil
}

func (s *Service) tryServe(w http.ResponseWriter, r *http.Request, key videoKey, asset, contentType string) (bool, error) {
	reader, err := s.openAsset(r.Context(), key, asset)
	if reader == nil {
		return errors.Is(err, errVideoMissing), err
	}
	defer reader.Close()
	w.Header().Set("Content-Type", contentType)
	// Only make spellings covered by CDN prefix purges cacheable. Clients
	// commonly use both raw DIDs and encodeURIComponent(DID) in the path.
	path := r.URL.EscapedPath()
	for _, p := range purgePaths(s.cfg.Prefix, key) {
		if path == p+asset {
			w.Header().Set("Cache-Control", "public, max-age=2592000, immutable")
			break
		}
	}
	http.ServeContent(playbackWriter{w}, r, asset, time.Time{}, io.NewSectionReader(reader, 0, reader.Size()))
	return true, nil
}

func writePlaybackError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errVideoDenied), errors.Is(err, errVideoMissing):
		apierrors.WriteHTTPNotFound(w, "video not found", nil)
	case errors.Is(err, errInvalidVideo):
		apierrors.WriteHTTPUnsupportedMediaType(w, "not a playable video", nil)
	case errors.Is(err, errVideoTooBig):
		http.Error(w, "video exceeds size limit", http.StatusRequestEntityTooLarge)
	default:
		w.Header().Set("Retry-After", "2")
		http.Error(w, "video temporarily unavailable", http.StatusServiceUnavailable)
	}
}

func (s *Service) watch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Range, If-Range")
	w.Header().Set("Access-Control-Expose-Headers", "Accept-Ranges, Content-Length, Content-Range, Retry-After")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	key := videoKey{r.PathValue("did"), r.PathValue("cid")}
	asset := r.PathValue("asset")
	contentType := playbackContentType(asset)
	if contentType == "" || !validVideoKey(key, false) {
		apierrors.WriteHTTPNotFound(w, "video asset not found", nil)
		return
	}
	hit, err := s.tryServe(w, r, key, asset, contentType)
	if hit {
		originReads.WithLabelValues("hit").Inc()
	}
	if err != nil {
		writePlaybackError(w, err)
		return
	}
	if hit {
		return
	}
	originReads.WithLabelValues("miss").Inc()
	job, err := s.lazy(key)
	if err != nil {
		writePlaybackError(w, err)
		return
	}
	timer := time.NewTimer(s.cfg.Wait)
	defer timer.Stop()
	select {
	case <-r.Context().Done():
		return
	case <-timer.C:
		writePlaybackError(w, errLazyBusy)
	case <-job.done:
		if err := job.err; err != nil {
			writePlaybackError(w, err)
			return
		}
		if hit, err := s.tryServe(w, r, key, asset, contentType); err != nil || !hit {
			writePlaybackError(w, err)
		}
	}
}
