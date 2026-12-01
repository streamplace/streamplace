package bskyvideo

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"

	apierrors "stream.place/streamplace/pkg/errors"
	"stream.place/streamplace/pkg/log"
)

// CDNPurger invalidates all cached variants below a DID or DID/CID prefix.
// An empty cid means the entire DID. Repeated purges must be harmless.
type CDNPurger interface {
	Purge(ctx context.Context, did, cid string) error
}

type bunnyPurger struct {
	client              *http.Client
	origin, prefix, key string
}

// The cacheable URL spellings must be identical at serve and purge time.
// Other percent-encodings still play, but are always served no-store.
func purgePaths(prefix string, k videoKey) [2]string {
	base := (&url.URL{Path: prefix}).EscapedPath() + "/"
	suffix := "/"
	if k.cid != "" {
		suffix += k.cid + "/"
	}
	return [2]string{base + url.PathEscape(k.did) + suffix, base + url.QueryEscape(k.did) + suffix}
}

func (b *bunnyPurger) Purge(ctx context.Context, did, cid string) error {
	for _, p := range purgePaths(b.prefix, videoKey{did, cid}) {
		q := url.Values{"url": {b.origin + p + "*"}}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.bunny.net/purge?"+q.Encode(), nil)
		if err != nil {
			return err
		}
		req.Header.Set("AccessKey", b.key)
		resp, err := b.client.Do(req)
		if err != nil {
			return err
		}
		resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("CDN purge returned HTTP %d", resp.StatusCode)
		}
	}
	return nil
}

const tombstonePrefix = "bskyvideo-takedowns/"

type moderationPolicy struct {
	mu       sync.Mutex
	file     string
	fileInfo os.FileInfo
	entries  map[videoKey]struct{}
	taken    map[videoKey]struct{}
}

func (s *Service) initModeration() error {
	p := &s.playback
	if s.cfg.CDNURL != "" || s.cfg.BunnyAPIKey != "" {
		u, err := url.Parse(s.cfg.CDNURL)
		if s.cfg.BunnyAPIKey == "" || err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" || strings.TrimSuffix(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("Bunny purge requires an HTTPS CDN origin URL and API key")
		}
		p.purger = &bunnyPurger{client: s.client, origin: "https://" + u.Host, prefix: s.cfg.Prefix, key: s.cfg.BunnyAPIKey}
	}
	keys, err := s.store.List(s.ctx, tombstonePrefix)
	if err != nil {
		return fmt.Errorf("loading video takedowns: %w", err)
	}
	p.policy.taken = make(map[videoKey]struct{}, len(keys))
	for _, name := range keys {
		did, cid, ok := strings.Cut(strings.TrimPrefix(name, tombstonePrefix), "/")
		if cid == "all" {
			cid = ""
		}
		key := videoKey{did, cid}
		if !ok || !validVideoKey(key, true) {
			return fmt.Errorf("invalid video takedown key %q", name)
		}
		p.policy.taken[key] = struct{}{}
	}
	p.policy.file = s.cfg.DenylistFile
	return p.policy.refresh()
}

// Operators update the list by atomic rename. No public request can observe a
// partially parsed list or fail open on an unreadable/invalid replacement.
func (p *moderationPolicy) refresh() error {
	if p.file == "" {
		return nil
	}
	info, err := os.Stat(p.file)
	if err != nil {
		return err
	}
	if p.fileInfo != nil && os.SameFile(info, p.fileInfo) && info.Size() == p.fileInfo.Size() && info.ModTime().Equal(p.fileInfo.ModTime()) {
		return nil
	}
	f, err := os.Open(p.file)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil {
		return err
	}
	entries := make(map[videoKey]struct{})
	scan := bufio.NewScanner(f)
	for line := 1; scan.Scan(); line++ {
		entry, _, _ := strings.Cut(scan.Text(), "#")
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		did, cid, hasCID := strings.Cut(entry, "/")
		key := videoKey{did, cid}
		if !validVideoKey(key, !hasCID) {
			return fmt.Errorf("invalid video denylist entry on line %d", line)
		}
		entries[key] = struct{}{}
	}
	if err := scan.Err(); err != nil {
		return err
	}
	p.fileInfo, p.entries = info, entries
	return nil
}

func (p *moderationPolicy) check(key videoKey) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	all := videoKey{did: key.did}
	if _, ok := p.taken[key]; ok {
		return errVideoDenied
	}
	if _, ok := p.taken[all]; ok {
		return errVideoDenied
	}
	if err := p.refresh(); err != nil {
		return fmt.Errorf("reading video denylist: %w", err)
	}
	if _, ok := p.entries[key]; ok {
		return errVideoDenied
	}
	if _, ok := p.entries[all]; ok {
		return errVideoDenied
	}
	return nil
}

func (s *Service) persistTakedown(ctx context.Context, key videoKey) error {
	name := key.cid
	if name == "" {
		name = "all"
	}
	w, err := s.store.NewWriter(ctx, tombstonePrefix+key.did+"/"+name, "text/plain")
	if err != nil {
		return err
	}
	defer w.Close()
	if _, err := io.WriteString(w, "purged\n"); err != nil {
		return err
	}
	return w.Complete()
}

func (s *Service) takeDown(ctx context.Context, key videoKey) error {
	p := &s.playback
	p.policy.mu.Lock()
	p.policy.taken[key] = struct{}{}
	p.policy.mu.Unlock()

	// The permanent marker is outside the deleted prefix. Even if deletion or
	// CDN invalidation fails, future requests/jobs must not repopulate it.
	persistErr := s.persistTakedown(ctx, key)
	gate := p.gate(key.did)
	gate.Lock()

	keys, deleteErr := s.store.List(ctx, key.prefix())
	gate.Unlock()
	if deleteErr == nil {
		for _, k := range keys {
			if err := s.store.Delete(ctx, k); err != nil && deleteErr == nil {
				deleteErr = err
			}
		}
	}
	var cdnErr error
	if p.purger != nil {
		cdnErr = p.purger.Purge(ctx, key.did, key.cid)
	}
	return errors.Join(persistErr, deleteErr, cdnErr)
}

func (s *Service) purge(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q, err := url.ParseQuery(r.URL.RawQuery)
	key := videoKey{q.Get("did"), q.Get("cid")}
	if err != nil || len(q["did"]) != 1 || len(q["cid"]) > 1 || !validVideoKey(key, !q.Has("cid")) {
		apierrors.WriteHTTPBadRequest(w, "expected a DID and optional blob CID", nil)
		return
	}
	if err := s.takeDown(r.Context(), key); err != nil {
		log.Error(r.Context(), "video purge failed", "did", key.did, "cid", key.cid, "error", err)
		apierrors.WriteHTTPInternalServerError(w, "video purge incomplete; retry the purge", nil)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
