package spxrpc

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/lestrrat-go/jwx/v2/jwa"
	"github.com/lestrrat-go/jwx/v2/jwk"
	"github.com/lestrrat-go/jwx/v2/jwt"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/aqhttp"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/psession"
	"stream.place/streamplace/pkg/statedb"
)

// TestPreliveForwardsToOrigin: a node with no window for the streamer sends
// only the streamer's own owner session, from its bound client, to the
// station's latest origin — vouching for that client in a signed service
// token and passing the answer (409, 206) back untouched — and never
// forwards anything else, nor a request a peer already forwarded.
func TestPreliveForwardsToOrigin(t *testing.T) {
	ctx := context.Background()
	sessionKey := []byte("0123456789abcdef0123456789abcdef")
	svcKey, err := jwk.FromRaw([]byte("fedcba9876543210fedcba9876543210"))
	require.NoError(t, err)

	var mu sync.Mutex
	var seen []*http.Request
	reply := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	peer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r)
		h := reply
		mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(peer.Close)
	origClient := aqhttp.Client
	aqhttp.Client = *peer.Client()
	t.Cleanup(func() { aqhttp.Client = origClient })
	peerDID := "did:web:" + peer.Listener.Addr().String()
	requests := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(seen)
	}
	lastRequest := func() *http.Request {
		mu.Lock()
		defer mu.Unlock()
		return seen[len(seen)-1]
	}
	replyWith := func(h http.HandlerFunc) {
		mu.Lock()
		defer mu.Unlock()
		reply = h
	}

	mod, err := model.MakeDB(":memory:")
	require.NoError(t, err)
	sdb, err := statedb.MakeDB(ctx, &config.CLI{DBURL: ":memory:"}, nil, mod)
	require.NoError(t, err)
	s := &Server{
		cli:        &config.CLI{BroadcasterHost: "node.test", ServiceAuthKey: svcKey},
		model:      mod,
		statefulDB: sdb,
		mm:         &media.MediaManager{},
	}
	s.sessionKeyCache.Store(&sessionKey)
	e := echo.New()
	e.IPExtractor = echo.ExtractIPDirect()
	e.Use(s.ServiceAuthMiddleware())
	e.GET("/xrpc/place.stream.playback.getLivePlaylist", s.HandleGetLivePlaylist)
	e.GET("/xrpc/place.stream.playback.getLiveSegment", s.HandleGetLiveSegment)
	e.GET(liveSegmentPathRoute, s.HandleGetLiveSegmentPath)
	e.GET("/client", func(c echo.Context) error { return c.String(http.StatusOK, s.requestClient(c)) })

	const streamer, client = "did:plc:streamer", "192.0.2.1"
	const local, unknown = "did:plc:local", "did:plc:unknown"
	require.NoError(t, sdb.UpsertBroadcastOrigin(streamer, peerDID, "", time.Now()))
	require.NoError(t, sdb.UpsertBroadcastOrigin(local, s.cli.ServerDID(), "", time.Now()))
	mint := func(did, client string, scope psession.Scope) string {
		_, sid := psession.Mint(sessionKey, did, client, scope, time.Hour, time.Now())
		return sid
	}
	get := func(path, remote string, header http.Header) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = remote + ":5000"
		for k, v := range header {
			req.Header[k] = v
		}
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec
	}
	owner := mint(streamer, client, psession.ScopeOwner)

	t.Run("playlist, 409 passes through", func(t *testing.T) {
		replyWith(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"PlaybackStartedElsewhere","message":"pre-live playback started elsewhere"}`))
		})
		rec := get(liveTrackPlaylistURL(streamer, "1", owner, false), client, nil)
		require.Equal(t, http.StatusConflict, rec.Code)
		require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
		require.JSONEq(t, `{"error":"PlaybackStartedElsewhere","message":"pre-live playback started elsewhere"}`, rec.Body.String())
		require.Equal(t, previewCacheControl, rec.Header().Get("Cache-Control"))

		req := lastRequest()
		require.Equal(t, "/xrpc/place.stream.playback.getLivePlaylist", req.URL.Path)
		require.Equal(t, streamer, req.URL.Query().Get("streamer"))
		require.Equal(t, "1", req.URL.Query().Get("track"))
		require.Equal(t, owner, req.URL.Query().Get("sid"))
		token, err := jwt.Parse([]byte(req.Header.Get(serviceAuthHeader)), jwt.WithKey(jwa.HS256, svcKey), jwt.WithValidate(true))
		require.NoError(t, err)
		require.Equal(t, s.cli.ServerDID(), token.Issuer())
		require.Equal(t, client, token.PrivateClaims()[serviceClientClaim])
	})

	t.Run("segment, range passes through", func(t *testing.T) {
		replyWith(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "video/mp4")
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("Content-Range", "bytes 0-9/100")
			w.Header().Set("Content-Length", "10")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("0123456789"))
		})
		for _, path := range []string{liveSegmentURL(streamer, "1", "42", owner), liveSegmentPath(streamer, "1", "42") + "?sid=" + url.QueryEscape(owner)} {
			rec := get(path, client, http.Header{"Range": {"bytes=0-9"}})
			require.Equal(t, http.StatusPartialContent, rec.Code, path)
			require.Equal(t, "bytes 0-9/100", rec.Header().Get("Content-Range"))
			require.Equal(t, "bytes", rec.Header().Get("Accept-Ranges"))
			require.Equal(t, "video/mp4", rec.Header().Get("Content-Type"))
			require.Equal(t, previewCacheControl, rec.Header().Get("Cache-Control"))
			require.Equal(t, "0123456789", rec.Body.String())

			req := lastRequest()
			require.Equal(t, "/xrpc/place.stream.playback.getLiveSegment", req.URL.Path)
			require.Equal(t, "bytes=0-9", req.Header.Get("Range"))
			require.Equal(t, "1", req.URL.Query().Get("track"))
			require.Equal(t, "42.m4s", req.URL.Query().Get("seg"))
			require.Equal(t, owner, req.URL.Query().Get("sid"))
		}
	})

	t.Run("a redirect is not followed", func(t *testing.T) {
		replyWith(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		})
		before := requests()
		rec := get(liveTrackPlaylistURL(streamer, "1", owner, false), client, nil)
		require.Equal(t, http.StatusBadGateway, rec.Code)
		require.Empty(t, rec.Header().Get("Location"))
		require.Equal(t, before+1, requests(), "the service token never reaches the redirect target")
	})

	t.Run("anything but the owner's own session stays here", func(t *testing.T) {
		peerToken, err := CreateServiceToken(svcKey, "did:web:other.test", client)
		require.NoError(t, err)
		for name, tc := range map[string]struct {
			did, sid, remote string
			header           http.Header
		}{
			"anonymous":         {streamer, "", client, nil},
			"public session":    {streamer, mint(streamer, client, psession.ScopePublic), client, nil},
			"another client":    {streamer, owner, "198.51.100.1", nil},
			"another streamer":  {streamer, mint("did:plc:other", client, psession.ScopeOwner), client, nil},
			"foreign page":      {streamer, owner, client, http.Header{"Origin": {"https://soccer.example"}}},
			"already forwarded": {streamer, owner, client, http.Header{serviceAuthHeader: {peerToken}}},
			"origin is here":    {local, mint(local, client, psession.ScopeOwner), client, nil},
			"no origin":         {unknown, mint(unknown, client, psession.ScopeOwner), client, nil},
		} {
			before := requests()
			for _, path := range []string{liveTrackPlaylistURL(tc.did, "1", tc.sid, false), liveSegmentURL(tc.did, "1", "42", tc.sid)} {
				rec := get(path, tc.remote, tc.header)
				require.Equal(t, http.StatusNotFound, rec.Code, "%s: %s", name, path)
			}
			require.Equal(t, before, requests(), name)
		}
	})

	t.Run("a forwarded request is checked against the client its peer vouches for", func(t *testing.T) {
		vouched, err := CreateServiceToken(svcKey, "did:web:other.test", "203.0.113.9")
		require.NoError(t, err)
		bare, err := CreateServiceToken(svcKey, "did:web:other.test", "")
		require.NoError(t, err)
		otherKey, err := jwk.FromRaw([]byte("00000000000000000000000000000000"))
		require.NoError(t, err)
		forged, err := CreateServiceToken(otherKey, "did:web:other.test", "203.0.113.9")
		require.NoError(t, err)
		for token, want := range map[string]string{vouched: "203.0.113.9", bare: "192.0.2.77", forged: "192.0.2.77", "": "192.0.2.77"} {
			header := http.Header{}
			if token != "" {
				header.Set(serviceAuthHeader, token)
			}
			require.Equal(t, want, get("/client", "192.0.2.77", header).Body.String())
		}
	})
}
