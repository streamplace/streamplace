package spxrpc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/gorilla/websocket"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"

	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/bus"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/statedb"
	"stream.place/streamplace/pkg/viewlog"
	"stream.place/streamplace/pkg/vod"
)

// oneSocket is a limiter that allows a single connection.
type oneSocket struct{ open bool }

func (l *oneSocket) AddConnection(string) bool {
	if l.open {
		return false
	}
	l.open = true
	return true
}

func (l *oneSocket) RemoveConnection(string) { l.open = false }

func TestSubscribeViewCounts(t *testing.T) {
	m := newTestModel(t)
	s := &Server{e: echo.New(), model: m, bus: bus.NewBus(), cli: &config.CLI{}, WebsocketLimiter: &oneSocket{}}
	s.e.GET("/sub", s.handlePlaceStreamMediaSubscribeViewCounts)
	srv := httptest.NewServer(s.e)
	defer srv.Close()
	dial := func(uri string) (*websocket.Conn, *http.Response, error) {
		return websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/sub?uri="+url.QueryEscape(uri), nil)
	}
	report := func(rkey string, count int64) {
		aturi, err := syntax.ParseATURI("at://did:web:node1/place.stream.media.viewCount/" + rkey)
		require.NoError(t, err)
		require.NoError(t, m.UpsertMediaViewCount(t.Context(), placestream.MediaViewCount{Video: fixtureURI, Count: count}, aturi))
		s.PublishViewCounts(t.Context(), fixtureURI)
	}

	_, res, err := dial(fixtureURI)
	require.Error(t, err)
	require.Equal(t, http.StatusNotFound, res.StatusCode)

	videoURI, err := syntax.ParseATURI(fixtureURI)
	require.NoError(t, err)
	require.NoError(t, m.UpsertVideo(t.Context(), placestream.Video{Title: "test", Source: placestream.Video_Source{MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{Tracks: []comatproto.RepoStrongRef{}}}}, videoURI))
	report("w1", 3)

	ws, _, err := dial(fixtureURI)
	require.NoError(t, err)
	defer ws.Close()
	next := func() map[string]any {
		require.NoError(t, ws.SetReadDeadline(time.Now().Add(5*time.Second)))
		_, data, err := ws.ReadMessage()
		require.NoError(t, err)
		var msg map[string]any
		require.NoError(t, json.Unmarshal(data, &msg))
		return msg
	}
	want := func(count int) map[string]any {
		return map[string]any{
			"$type":      "place.stream.media.subscribeViewCounts#viewCounts",
			"uri":        fixtureURI,
			"viewCounts": map[string]any{"count": float64(count), "bytes": 0.0, "durationMs": 0.0, "reporters": 1.0},
		}
	}
	require.Equal(t, want(3), next(), "the current counts on connect")
	report("w2", 2)
	require.Equal(t, want(5), next(), "the new total")

	_, res, err = dial(fixtureURI)
	require.Error(t, err)
	require.Equal(t, http.StatusTooManyRequests, res.StatusCode)

	ws.Close()
	require.Eventually(t, func() bool { return s.bus.GetPresenceCount(fixtureURI) == 0 }, 5*time.Second, 10*time.Millisecond)
}

// Behind a CDN the playlists are all the node sees of a playback, so they are
// what counts: the media playlists, once per session, and not the master,
// which a link checker fetches as readily as a player.
func TestMediaPlaylistCountsAView(t *testing.T) {
	m := newTestModel(t)
	store, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)
	cli := &config.CLI{DBURL: ":memory:", BroadcasterHost: "n1.example.com", ServerHost: "n1.example.com", DataDir: t.TempDir()}
	state, err := statedb.MakeDB(t.Context(), cli, nil, m)
	require.NoError(t, err)
	repo, err := atproto.MakeServerRepo(t.Context(), cli, state)
	require.NoError(t, err)
	defer repo.Close()
	s := &Server{e: echo.New(), model: m, playbackStore: store, cli: cli, statefulDB: state,
		cdn: vodCDN{URL: "https://cdn.example.com"}, ViewCounter: viewlog.NewLiveCounter(cli, state)}

	const trackURI = "at://did:plc:abc/place.stream.media.track/track"
	trackATURI, err := syntax.ParseATURI(trackURI)
	require.NoError(t, err)
	videoATURI, err := syntax.ParseATURI(fixtureURI)
	require.NoError(t, err)
	require.NoError(t, m.UpsertMediaTrack(t.Context(), placestream.MediaTrack{Track: placestream.MediaTrack_Track{MediaDefs_MuxlTrack: &placestream.MediaDefs_MuxlTrack{Blob: "bafyblob", TrackId: "1", MediaType: "video"}}}, trackATURI))
	require.NoError(t, m.UpsertVideo(t.Context(), placestream.Video{Source: placestream.Video_Source{MediaDefs_SourceTracks: &placestream.MediaDefs_SourceTracks{Tracks: []comatproto.RepoStrongRef{{Uri: trackURI, Cid: "bafyref"}}}}}, videoATURI))
	data, err := json.Marshal(fixtureMetafile())
	require.NoError(t, err)
	w, err := store.NewWriter(t.Context(), vod.BlobsPrefix+"bafyblob.json", "application/json")
	require.NoError(t, err)
	_, err = w.Write(data)
	require.NoError(t, err)
	require.NoError(t, w.Complete())

	get := func(target string) string {
		rec := httptest.NewRecorder()
		require.NoError(t, s.HandleGetVideoPlaylist(s.e.NewContext(httptest.NewRequest(http.MethodGet, target, nil), rec)))
		require.Equal(t, http.StatusOK, rec.Code)
		return rec.Body.String()
	}
	views := func() int64 {
		// A cancelled Run reports what is pending and returns.
		done, cancel := context.WithCancel(t.Context())
		cancel()
		s.ViewCounter.Run(done, time.Hour)
		n, err := state.CountViews(t.Context(), cli.ServerDID(), fixtureURI, time.Now().UTC().Truncate(24*time.Hour))
		require.NoError(t, err)
		return n
	}

	master := get("/xrpc/place.stream.playback.getVideoPlaylist?uri=" + url.QueryEscape(fixtureURI))
	require.Zero(t, views())
	playlists := regexp.MustCompile(`/xrpc/[^"\s]+track=[^"\s]+`).FindAllString(master, -1)
	require.Len(t, playlists, 2, "video and audio")
	for _, p := range playlists {
		require.Contains(t, get(p), "https://cdn.example.com/")
	}
	require.EqualValues(t, 1, views())
}
