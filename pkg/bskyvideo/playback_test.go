package bskyvideo

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"
	"github.com/multiformats/go-multihash"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/blob"
)

const playbackDID = "did:plc:aaaaaaaaaaaaaaaaaaaaaaaa"

func testVideoKey(t *testing.T, data string) videoKey {
	t.Helper()
	c, err := cid.NewPrefixV1(cid.Raw, multihash.SHA2_256).Sum([]byte(data))
	require.NoError(t, err)
	return videoKey{playbackDID, c.String()}
}

func playbackService(t *testing.T, handler http.HandlerFunc) *Service {
	t.Helper()
	pds := httptest.NewServer(handler)
	t.Cleanup(pds.Close)
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{DID: syntax.DID(playbackDID), Services: map[string]identity.ServiceEndpoint{
		"atproto_pds": {Type: "AtprotoPersonalDataServer", URL: pds.URL},
	}})
	store, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)
	s := &Service{
		ctx: t.Context(), store: store, dir: dir, client: pds.Client(),
		cfg: Config{Prefix: "/video", MaxBytes: 4096, Workers: 1, Queue: 1, Wait: 3 * time.Second, MaxDuration: time.Minute},
	}
	require.NoError(t, s.initPlayback())
	return s
}

func seedAsset(t *testing.T, store blob.Store, key videoKey, asset, content string) {
	t.Helper()
	w, err := store.NewWriter(t.Context(), key.prefix()+asset, playbackContentType(asset))
	require.NoError(t, err)
	defer w.Close()
	_, err = fmt.Fprint(w, content)
	require.NoError(t, err)
	require.NoError(t, w.Complete())
}

func watchAsset(s *Service, key videoKey, asset, method, byteRange string) *httptest.ResponseRecorder {
	path := s.cfg.Prefix + "/" + url.QueryEscape(key.did) + "/" + key.cid + "/" + asset + "?session_id=old"
	req := httptest.NewRequest(method, path, nil)
	if byteRange != "" {
		req.Header.Set("Range", byteRange)
	}
	res := httptest.NewRecorder()
	s.Handler(http.NotFoundHandler()).ServeHTTP(res, req)
	return res
}

func TestWatchRequiresCompleteMasterAndServesRange(t *testing.T) {
	var calls atomic.Int64
	s := playbackService(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNotFound)
	})
	key := testVideoKey(t, "original")
	const segment = "360p/segment-00000.ts"
	seedAsset(t, s.store, key, segment, "segment bytes")
	miss := watchAsset(s, key, segment, "GET", "")
	require.Equal(t, http.StatusNotFound, miss.Code)
	require.Equal(t, "no-store", miss.Header().Get("Cache-Control"))
	require.NotContains(t, miss.Body.String(), "segment bytes")

	seedAsset(t, s.store, key, "playlist.m3u8", "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=500000\n360p/video.m3u8\n")
	got := watchAsset(s, key, segment, "GET", "bytes=8-12")
	require.Equal(t, http.StatusPartialContent, got.Code)
	require.Equal(t, "bytes", got.Body.String())
	require.Equal(t, "bytes 8-12/13", got.Header().Get("Content-Range"))
	require.Equal(t, "video/mp2t", got.Header().Get("Content-Type"))
	require.Equal(t, "*", got.Header().Get("Access-Control-Allow-Origin"))
	require.Contains(t, got.Header().Get("Cache-Control"), "immutable")
	head := watchAsset(s, key, segment, "HEAD", "")
	require.Equal(t, http.StatusOK, head.Code)
	require.Equal(t, "13", head.Header().Get("Content-Length"))
	require.Empty(t, head.Body.Bytes())
	bad := watchAsset(s, key, segment, "GET", "bytes=20-30")
	require.Equal(t, http.StatusRequestedRangeNotSatisfiable, bad.Code)
	require.Equal(t, "no-store", bad.Header().Get("Cache-Control"))
	absent := watchAsset(s, key, "1080p/video.m3u8", "GET", "")
	require.Equal(t, http.StatusNotFound, absent.Code)
	require.EqualValues(t, 1, calls.Load(), "an absent rendition of a complete set must not start another job")
}

func TestLazySingleFlightAndQueueBound(t *testing.T) {
	asked := make(chan struct{}, 1)
	resume := make(chan struct{})
	var calls atomic.Int64
	s := playbackService(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		select {
		case asked <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
			return
		case <-resume:
		}
		w.WriteHeader(http.StatusNotFound)
	})
	release := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(release)
	s.cfg.Wait = 0
	first := testVideoKey(t, "first")
	second := testVideoKey(t, "second")
	cold := watchAsset(s, first, "playlist.m3u8", "GET", "")
	require.Equal(t, http.StatusServiceUnavailable, cold.Code)
	require.Equal(t, "no-store", cold.Header().Get("Cache-Control"))
	require.NotEmpty(t, cold.Header().Get("Retry-After"))
	select {
	case <-asked:
	case <-time.After(3 * time.Second):
		t.Fatal("first request did not reach PDS")
	}
	var waiters []*lazyJob
	for range 8 {
		j, err := s.lazy(first)
		require.NoError(t, err)
		waiters = append(waiters, j)
	}
	j, err := s.lazy(second)
	require.NoError(t, err)
	waiters = append(waiters, j)
	_, err = s.lazy(testVideoKey(t, "third"))
	require.ErrorIs(t, err, errLazyBusy)
	require.EqualValues(t, 1, calls.Load())
	release()
	for _, j := range waiters {
		select {
		case <-j.done:
			require.ErrorIs(t, j.err, errVideoMissing)
		case <-time.After(3 * time.Second):
			t.Fatal("shared request did not complete")
		}
	}
	require.EqualValues(t, 2, calls.Load(), "one fetch per distinct accepted video")
}

func TestLazyFailureCache(t *testing.T) {
	for _, tc := range []struct {
		name     string
		response func(http.ResponseWriter)
		status   int
		fetches  int64
	}{
		{"reference-PDS-missing", func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"InvalidRequest","message":"Blob not found"}`)
		}, http.StatusNotFound, 1},
		{"oversize-chunked", func(w http.ResponseWriter) {
			w.(http.Flusher).Flush()
			fmt.Fprint(w, strings.Repeat("x", 4097))
		}, http.StatusRequestEntityTooLarge, 1},
		{"not-video", func(w http.ResponseWriter) { fmt.Fprint(w, "expected bytes") }, http.StatusUnsupportedMediaType, 1},
		{"bad-hash", func(w http.ResponseWriter) { fmt.Fprint(w, "not the expected bytes") }, http.StatusServiceUnavailable, 2},
		{"unavailable", func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) }, http.StatusServiceUnavailable, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "not-video" {
				requireMediaCLI(t)
			}
			var calls atomic.Int64
			key := testVideoKey(t, "expected bytes")
			s := playbackService(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Path != "/xrpc/com.atproto.sync.getBlob" || r.URL.Query().Get("did") != key.did || r.URL.Query().Get("cid") != key.cid {
					t.Errorf("unexpected blob request %s", r.URL)
				}
				tc.response(w)
			})
			for range 2 {
				got := watchAsset(s, key, "playlist.m3u8", "GET", "")
				require.Equal(t, tc.status, got.Code)
				require.Equal(t, "no-store", got.Header().Get("Cache-Control"))
			}
			require.Equal(t, tc.fetches, calls.Load())
		})
	}
}

type purgeRecorder struct {
	keys []videoKey
	err  error
}

func (p *purgeRecorder) Purge(_ context.Context, did, cid string) error {
	p.keys = append(p.keys, videoKey{did, cid})
	return p.err
}

func TestLazyRedirectVerifiesCDNBytes(t *testing.T) {
	requireMediaCLI(t)
	const payload = "not video"
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, payload)
	}))
	defer cdn.Close()
	s := playbackService(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, cdn.URL+"/public/blob", http.StatusFound)
	})
	s.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	// Matching bytes reach the media probe; substituted bytes never do.
	for _, tc := range []struct {
		data string
		want int
	}{{payload, http.StatusUnsupportedMediaType}, {"different", http.StatusServiceUnavailable}} {
		got := watchAsset(s, testVideoKey(t, tc.data), "playlist.m3u8", "GET", "")
		require.Equal(t, tc.want, got.Code)
		require.Equal(t, "no-store", got.Header().Get("Cache-Control"))
	}
}
