package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/statedb"
	"stream.place/streamplace/pkg/vod"
)

func TestTranscoderHTTPHandlerIsolation(t *testing.T) {
	ctx := context.Background()
	cli := &config.CLI{
		Role:            config.RoleTranscoder,
		ServerHost:      "worker.example",
		BroadcasterHost: "worker.example",
		DBURL:           ":memory:",
		DataDir:         t.TempDir(),
		Build:           &config.BuildFlags{Version: "test-v1"},
	}
	mod, err := model.MakeDB(":memory:")
	require.NoError(t, err)
	state, err := statedb.MakeDB(ctx, cli, nil, mod)
	require.NoError(t, err)
	repo, err := atproto.MakeServerRepo(ctx, cli, state)
	require.NoError(t, err)
	t.Cleanup(func() { _ = repo.Close() })

	// 1. Standard (non-autonomous) transcoder exposes discovery + health ONLY.
	h := NewTranscoderHTTPHandler(cli, TranscoderHTTPDeps{
		MoqURL: func() string { return "moqt://worker.example:38443?certhash=abc" },
	})

	for _, tc := range []struct {
		path       string
		wantStatus int
	}{
		{"/.well-known/did.json", http.StatusOK},
		{"/.well-known/atproto-did", http.StatusOK},
		{"/xrpc/place.stream.broadcast.getBroadcaster", http.StatusOK},
		{"/healthz", http.StatusOK},
		{"/xrpc/_health", http.StatusOK},
		// Playback & frontend routes must NOT be served by a transcoder node.
		{"/", http.StatusNotFound},
		{"/xrpc/place.stream.playback.getVideoPlaylist?uri=at://did:plc:x/place.stream.video/1", http.StatusNotFound},
		{"/xrpc/place.stream.playback.getLivePlaylist?user=did:plc:x", http.StatusNotFound},
		{"/xrpc/place.stream.playback.getVideoBlob?cid=bafy123&did=did:plc:x", http.StatusNotFound},
		{"/watch/did:plc:x/bafy123/playlist.m3u8", http.StatusNotFound},
		{"/hls/did:plc:x/index.m3u8", http.StatusNotFound},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		require.Equal(t, tc.wantStatus, rec.Code, "path=%s", tc.path)
	}

	// Verify getBroadcaster advertises the MoQ URL and server DID.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.broadcast.getBroadcaster", nil))
	var gb placestream.BroadcastGetBroadcaster_Output
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &gb))
	require.Equal(t, "did:web:worker.example", gb.Broadcaster)
	require.NotNil(t, gb.MoqURL)
	require.Equal(t, "moqt://worker.example:38443?certhash=abc", *gb.MoqURL)

	// 2. Autonomous transcoder exposes repo sync + own-origin raw blobs ONLY (still 404 on playlists/UI).
	store, err := blob.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ownCID := "bafkrownblob"
	w, err := store.NewWriter(ctx, vod.BlobsPrefix+ownCID+".mp4", "video/mp4")
	require.NoError(t, err)
	_, err = w.Write([]byte("transcoded-bytes"))
	require.NoError(t, err)
	require.NoError(t, w.Complete())
	originURI, err := syntax.ParseATURI("at://" + cli.ServerDID() + "/" + constants.PLACE_STREAM_MEDIA_ORIGIN + "/" + ownCID)
	require.NoError(t, err)
	require.NoError(t, mod.UpsertMediaOrigin(ctx, placestream.MediaOrigin{
		LexiconTypeID: constants.PLACE_STREAM_MEDIA_ORIGIN,
		Blob:          ownCID,
		Size:          16,
		MimeType:      "video/mp4",
	}, originURI))

	cli.TranscodeAutonomous = true
	// Split ServerHost vs BroadcasterHost: sync must still serve ServerRepo, not uninitialized LexiconRepo.
	cli.BroadcasterHost = "broadcaster.example"
	ah := NewTranscoderHTTPHandler(cli, TranscoderHTTPDeps{
		Model:         mod,
		StatefulDB:    state,
		PlaybackStore: store,
		MoqURL:        func() string { return "moqt://worker.example:38443" },
	})

	// Own-origin blob is downloadable; unknown blob returns 404; playlists still return 404.
	rOwn := httptest.NewRecorder()
	ah.ServeHTTP(rOwn, httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoBlob?cid="+ownCID, nil))
	require.Equal(t, http.StatusOK, rOwn.Code)
	require.True(t, bytes.Equal([]byte("transcoded-bytes"), rOwn.Body.Bytes()))

	rOther := httptest.NewRecorder()
	ah.ServeHTTP(rOther, httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoBlob?cid=bafkrnotours", nil))
	require.Equal(t, http.StatusNotFound, rOther.Code)

	rPlaylist := httptest.NewRecorder()
	ah.ServeHTTP(rPlaylist, httptest.NewRequest(http.MethodGet, "/xrpc/place.stream.playback.getVideoPlaylist?uri=at://did:plc:x/place.stream.video/1", nil))
	require.Equal(t, http.StatusNotFound, rPlaylist.Code)

	rSync := httptest.NewRecorder()
	reqSync := httptest.NewRequest(http.MethodGet, "https://worker.example/xrpc/com.atproto.sync.getLatestCommit?did="+cli.ServerDID(), nil)
	ah.ServeHTTP(rSync, reqSync)
	require.Equal(t, http.StatusOK, rSync.Code)

	// subscribeRepos is mounted (returns 400 WebSocket upgrade required on plain GET, not 404).
	rSub := httptest.NewRecorder()
	ah.ServeHTTP(rSub, httptest.NewRequest(http.MethodGet, "https://worker.example/xrpc/com.atproto.sync.subscribeRepos", nil))
	require.NotEqual(t, http.StatusNotFound, rSub.Code)
}
