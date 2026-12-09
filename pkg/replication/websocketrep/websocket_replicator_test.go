package websocketrep

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	glex "github.com/streamplace/glex/runtime"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/access"
	"stream.place/streamplace/pkg/accessctl"
	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/bus"
	"stream.place/streamplace/pkg/config"
	ct "stream.place/streamplace/pkg/config/configtesting"
	"stream.place/streamplace/pkg/localdb"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/moq"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/statedb"
)

func originView(streamer, wsURL string) *placestream.BroadcastDefs_BroadcastOriginView {
	return &placestream.BroadcastDefs_BroadcastOriginView{
		Record: &glex.LexiconTypeDecoder{Val: &placestream.BroadcastOrigin{
			Streamer:     streamer,
			WebsocketURL: &wsURL,
		}},
	}
}

// A pull whose origin refuses the first dials keeps trying and gets through
// once the origin is up; cancelling the pull ends it.
func TestPullRetriesUntilOriginAnswers(t *testing.T) {
	pullBackoffMin, pullBackoffMax = 5*time.Millisecond, 20*time.Millisecond
	var attempts atomic.Int32
	connected := make(chan struct{}, 1)
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if attempts.Add(1) <= 3 {
			http.Error(w, "not yet", http.StatusServiceUnavailable)
			return
		}
		conn, err := upgrader.Upgrade(w, req, nil)
		if err != nil {
			return
		}
		connected <- struct{}{}
		defer conn.Close()
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	r := &WebsocketReplicator{cli: &config.CLI{StreamSessionTimeout: time.Minute}, conns: map[string]bool{}, latest: map[string]latestOrigin{}}
	const streamer = "did:plc:streamer"
	r.rememberOrigin(originView(streamer, "ws"+strings.TrimPrefix(srv.URL, "http")+"/xrpc/place.stream.live.subscribeSegments"), streamer)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		r.pull(ctx, streamer)
		close(done)
	}()
	select {
	case <-connected:
	case <-time.After(5 * time.Second):
		t.Fatal("pull never got through to the origin")
	}
	require.GreaterOrEqual(t, attempts.Load(), int32(4), "three refusals, then the connection")
	require.True(t, r.hasConnection(streamer))
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("pull did not stop on cancel")
	}
	require.False(t, r.hasConnection(streamer))
}

// A pull never gives up: an origin nobody has refreshed for a long time is
// still dialled, just slowly.
func TestPullKeepsRetryingQuietOrigin(t *testing.T) {
	pullBackoffMin, pullBackoffMax, pullBackoffQuiet = 5*time.Millisecond, 20*time.Millisecond, 40*time.Millisecond
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		attempts.Add(1)
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	r := &WebsocketReplicator{cli: &config.CLI{StreamSessionTimeout: time.Minute}, conns: map[string]bool{}, latest: map[string]latestOrigin{}}
	const streamer = "did:plc:streamer"
	r.rememberOrigin(originView(streamer, "ws"+strings.TrimPrefix(srv.URL, "http")+"/x"), streamer)
	r.latestMutex.Lock()
	r.latest[streamer] = latestOrigin{view: r.latest[streamer].view, seen: time.Now().Add(-originQuietAfter - time.Hour)}
	r.latestMutex.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		r.pull(ctx, streamer)
		close(done)
	}()
	require.Eventually(t, func() bool { return attempts.Load() >= 5 }, 5*time.Second, 5*time.Millisecond, "keeps dialling a quiet origin")
	cancel()
	<-done
}

// An origin that accepts the pull and then sends nothing is dropped after the
// stream session timeout, so the pull redials instead of waiting forever.
func TestOpenDropsSilentOrigin(t *testing.T) {
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		conn, err := upgrader.Upgrade(w, req, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	r := &WebsocketReplicator{cli: &config.CLI{StreamSessionTimeout: 50 * time.Millisecond}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := r.open(ctx, originView("did:plc:streamer", "ws"+strings.TrimPrefix(srv.URL, "http")+"/x"))
	require.ErrorIs(t, err, errPullStalled)
	require.NoError(t, ctx.Err(), "dropped by the stall timeout, not the test's deadline")
}

// validatingMediaManager validates replicated segments the way a node does,
// on in-memory state.
func validatingMediaManager(t *testing.T) *media.MediaManager {
	t.Helper()
	mod, err := model.MakeDB(":memory:")
	require.NoError(t, err)
	ldb, err := localdb.MakeDB(":memory:")
	require.NoError(t, err)
	cli := ct.CLI(t, &config.CLI{DBURL: ":memory:", WideOpen: true})
	sdb, err := statedb.MakeDB(context.Background(), cli, nil, mod)
	require.NoError(t, err)
	atsync := &atproto.ATProtoSynchronizer{CLI: cli, Model: mod, StatefulDB: sdb, Bus: bus.NewBus()}
	mm, err := media.MakeMediaManager(context.Background(), cli, nil, mod, bus.NewBus(), atsync, ldb)
	require.NoError(t, err)
	return mm
}

// A pull outlives several stream session timeouts while source segments keep
// arriving, over either transport, and is dropped once they stop.
func TestOpenHoldsWhileSegmentsFlow(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	segments := signedSegments(t, ctx, "h264-opus-frag.mp4")
	valid, err := media.ValidateMP4MediaC2PA(ctx, segments[0])
	require.NoError(t, err)
	streamer := valid.Meta.Creator
	// The stall clock starts before the dial, so leave room for a slow first segment under CI load.
	const timeout, interval, sends = 2 * time.Second, 300 * time.Millisecond, 20
	send := func(publish func([]byte)) {
		for i := range sends {
			publish(segments[i%len(segments)])
			time.Sleep(interval)
		}
	}
	pull := func(t *testing.T, view *placestream.BroadcastDefs_BroadcastOriginView) {
		r := &WebsocketReplicator{cli: &config.CLI{StreamSessionTimeout: timeout}, mm: validatingMediaManager(t)}
		started := time.Now()
		require.ErrorIs(t, r.open(ctx, view), errPullStalled)
		require.Greater(t, time.Since(started), sends*interval, "held while segments flowed")
	}

	t.Run("websocket", func(t *testing.T) {
		upgrader := websocket.Upgrader{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			conn, err := upgrader.Upgrade(w, req, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			send(func(segment []byte) { _ = conn.WriteMessage(websocket.BinaryMessage, segment) })
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}))
		defer srv.Close()
		pull(t, originView(streamer, "ws"+strings.TrimPrefix(srv.URL, "http")+"/x"))
	})

	t.Run("moq", func(t *testing.T) {
		b := bus.NewBus()
		b.PublishSegment(ctx, streamer, moqSourceChannel, &bus.Seg{Muxl: segments[0], Published: true})
		_, moqURL := listenMoq(t, ctx, &WebsocketReplicator{bus: b, cli: &config.CLI{}})
		go send(func(segment []byte) {
			b.PublishSegment(ctx, streamer, moqSourceChannel, &bus.Seg{Muxl: segment, Published: true})
		})
		view := originView(streamer, "")
		view.Record.Val.(*placestream.BroadcastOrigin).MoqURL = &moqURL
		pull(t, view)
	})
}

// Rows from the shared statedb become origins to pull from, shaped like the
// firehose's, with the URL a node at that server DID advertises and the MoQ
// URL the row carries, if any.
func TestOriginViewForRow(t *testing.T) {
	r := &WebsocketReplicator{cli: &config.CLI{ServerHost: "me.example", BehindHTTPSProxy: true}}
	view := r.originViewForRow(statedb.BroadcastOrigin{StreamerRepoDID: "did:plc:s", ServerDID: "did:web:origin.example", UpdatedAt: time.Now()})
	origin := view.Record.Val.(*placestream.BroadcastOrigin)
	require.Equal(t, "wss://origin.example/xrpc/place.stream.live.subscribeSegments?streamer=did%3Aplc%3As", *origin.WebsocketURL)
	require.Equal(t, "did:plc:s", origin.Streamer)
	require.Equal(t, "did:plc:s", view.Author.Did)
	require.Nil(t, origin.MoqURL)

	view = r.originViewForRow(statedb.BroadcastOrigin{StreamerRepoDID: "did:plc:s", ServerDID: "did:web:origin.example", MoqURL: "moqt://origin.example:443?certhash=ab", UpdatedAt: time.Now()})
	require.Equal(t, "moqt://origin.example:443?certhash=ab", *view.Record.Val.(*placestream.BroadcastOrigin).MoqURL)
}

// The advertised MoQ URL is this host on the listener's port, carrying the
// self-signed certificate's hash for peers to pin, and nothing without a
// listener.
func TestMyMoqURL(t *testing.T) {
	cert, err := moq.NewSelfSignedCert()
	require.NoError(t, err)
	r := &WebsocketReplicator{cli: &config.CLI{ServerHost: "me.example:38090", MoqAddr: ":38443"}, moqCert: cert}
	require.Equal(t, "moqt://me.example:38443?certhash="+cert.Hash(), r.getMyMoqURL())

	r = &WebsocketReplicator{cli: &config.CLI{ServerHost: "me.example", MoqAddr: ":443", MoqURL: "moqt://edge.example"}}
	require.Equal(t, "moqt://edge.example", r.getMyMoqURL())

	r = &WebsocketReplicator{cli: &config.CLI{ServerHost: "me.example"}, moqCert: cert}
	require.Equal(t, "", r.getMyMoqURL())
}

// Setting syndicate=off blocks pulling media even if Repo.Syndicated was
// previously set by place.stream.broadcast.syndicate.
func TestHandleOriginRespectsSyndicateOffOverRepoFlag(t *testing.T) {
	ctx := context.Background()
	cli := &config.CLI{
		DBURL:           ":memory:",
		DataDir:         t.TempDir(),
		BroadcasterHost: "node.example",
		ServerHost:      "node.example",
		AccessPolicy:    map[string]string{access.RoleSyndicate: access.ModeOff},
	}
	sdb, err := statedb.MakeDB(ctx, cli, nil, nil)
	require.NoError(t, err)
	ac, err := accessctl.New(ctx, cli, sdb, nil)
	require.NoError(t, err)
	cli.Access = ac

	streamer := "did:plc:ewvi7nxzyoun6zhxrhs64oiz"
	require.NoError(t, sdb.SyndicateRepo(streamer))

	r := NewWebsocketReplicator(cli, nil, nil, nil, sdb, nil)
	view := r.originViewForRow(statedb.BroadcastOrigin{
		StreamerRepoDID: streamer,
		ServerDID:       "did:web:remote.example",
		UpdatedAt:       time.Now(),
	})

	require.NoError(t, r.handleOriginMessage(ctx, view))
	require.Empty(t, r.latest, "syndicate=off must not record or pull an origin even when repo.Syndicated is true")
	require.Empty(t, r.conns)
}
