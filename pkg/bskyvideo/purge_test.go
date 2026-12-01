package bskyvideo

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func adminPurge(s *Service, key videoKey) *httptest.ResponseRecorder {
	q := url.Values{"did": {key.did}}
	if key.cid != "" {
		q.Set("cid", key.cid)
	}
	req := httptest.NewRequest(http.MethodPost, "/bsky-video/purge?"+q.Encode(), nil)
	res := httptest.NewRecorder()
	s.Purge(res, req)
	return res
}

func TestPurgePersistsAndRetriesCDN(t *testing.T) {
	s := playbackService(t, func(w http.ResponseWriter, r *http.Request) { t.Error("purged origin reached PDS") })
	key, other := testVideoKey(t, "first"), testVideoKey(t, "second")
	for _, k := range []videoKey{key, other} {
		seedAsset(t, s.store, k, "playlist.m3u8", "#EXTM3U\n")
		seedAsset(t, s.store, k, "720p/segment-00000.ts", "media")
	}
	cdn := &purgeRecorder{err: errors.New("CDN unavailable")}
	s.playback.purger = cdn
	res := adminPurge(s, key)
	require.Equal(t, http.StatusInternalServerError, res.Code, "must not acknowledge a failed edge purge")
	blocked := watchAsset(s, key, "playlist.m3u8", "GET", "")
	require.Equal(t, http.StatusNotFound, blocked.Code)
	require.Equal(t, "no-store", blocked.Header().Get("Cache-Control"))
	require.Equal(t, http.StatusOK, watchAsset(s, other, "playlist.m3u8", "GET", "").Code)
	keys, err := s.store.List(t.Context(), key.prefix())
	require.NoError(t, err)
	require.Empty(t, keys)
	cdn.err = nil
	require.Equal(t, http.StatusNoContent, adminPurge(s, key).Code)
	require.Equal(t, []videoKey{key, key}, cdn.keys)

	// No state from the old process except its durable backing store.
	restarted := &Service{ctx: t.Context(), cfg: s.cfg, dir: s.dir, client: s.client, store: s.store}
	require.NoError(t, restarted.initPlayback())
	require.Equal(t, http.StatusNotFound, watchAsset(restarted, key, "thumbnail.jpg", "GET", "").Code)
	require.ErrorIs(t, restarted.renderAllowed(t.Context(), key.did, key.cid, ""), errVideoDenied)
	whole := videoKey{did: key.did}
	restarted.playback.purger = cdn
	require.Equal(t, http.StatusNoContent, adminPurge(restarted, whole).Code)
	require.Equal(t, http.StatusNotFound, watchAsset(restarted, other, "playlist.m3u8", "GET", "").Code)
	keys, err = s.store.List(t.Context(), whole.prefix())
	require.NoError(t, err)
	require.Empty(t, keys)
	require.Equal(t, whole, cdn.keys[2])
}

func TestDenylistReloadsAndFailsClosed(t *testing.T) {
	s := playbackService(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected PDS fetch") })
	key, other := testVideoKey(t, "a"), testVideoKey(t, "b")
	for _, k := range []videoKey{key, other} {
		seedAsset(t, s.store, k, "playlist.m3u8", "#EXTM3U\n")
	}
	path := filepath.Join(t.TempDir(), "denylist")
	s.playback.policy.file = path
	replace := func(content string) {
		require.NoError(t, os.WriteFile(path+".new", []byte(content), 0600))
		require.NoError(t, os.Rename(path+".new", path))
	}
	get := func(k videoKey) int { return watchAsset(s, k, "playlist.m3u8", "GET", "").Code }
	replace("# restricted video\n" + key.did + "/" + key.cid + "\n")
	require.Equal(t, http.StatusNotFound, get(key))
	require.Equal(t, http.StatusOK, get(other))
	replace("malformed moderation entry\n")
	require.Equal(t, http.StatusServiceUnavailable, get(key))
	require.Equal(t, http.StatusServiceUnavailable, get(other))
	replace(key.did + "\n")
	require.Equal(t, http.StatusNotFound, get(other))
	replace("")
	require.Equal(t, http.StatusOK, get(key))
	require.NoError(t, os.Remove(path))
	require.Equal(t, http.StatusServiceUnavailable, get(key))
}

func TestPurgeDuringColdFetchPreventsPublication(t *testing.T) {
	const input = "video candidate"
	key := testVideoKey(t, input)
	asked, resume := make(chan struct{}), make(chan struct{})
	s := playbackService(t, func(w http.ResponseWriter, r *http.Request) {
		close(asked)
		select {
		case <-r.Context().Done():
		case <-resume:
			fmt.Fprint(w, input)
		}
	})
	release := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(release)
	job, err := s.lazy(key)
	require.NoError(t, err)
	select {
	case <-asked:
	case <-time.After(3 * time.Second):
		t.Fatal("cold job did not start fetching")
	}
	require.Equal(t, http.StatusNoContent, adminPurge(s, key).Code)
	release()
	select {
	case <-job.done:
		require.ErrorIs(t, job.err, errVideoDenied)
	case <-time.After(3 * time.Second):
		t.Fatal("purged job did not finish")
	}
	require.Equal(t, http.StatusNotFound, watchAsset(s, key, "thumbnail.jpg", "GET", "").Code)
}

type purgeTransport func(*http.Request) (*http.Response, error)

func (f purgeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBunnyPurgesBothCacheableDIDSpellings(t *testing.T) {
	key := testVideoKey(t, "media")
	var urls []string
	client := &http.Client{Transport: purgeTransport(func(r *http.Request) (*http.Response, error) {
		require.Equal(t, "https://api.bunny.net/purge", r.URL.Scheme+"://"+r.URL.Host+r.URL.Path)
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "test-key", r.Header.Get("AccessKey"))
		urls = append(urls, r.URL.Query().Get("url"))
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	p := bunnyPurger{client: client, origin: "https://cdn.example", prefix: "/custom/watch", key: "test-key"}
	require.NoError(t, p.Purge(t.Context(), key.did, key.cid))
	require.ElementsMatch(t, []string{
		"https://cdn.example/custom/watch/" + playbackDID + "/" + key.cid + "/*",
		"https://cdn.example/custom/watch/" + strings.ReplaceAll(playbackDID, ":", "%3A") + "/" + key.cid + "/*",
	}, urls)
}
