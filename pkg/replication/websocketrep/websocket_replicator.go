package websocketrep

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	glex "github.com/streamplace/glex/runtime"
	"golang.org/x/sync/errgroup"
	official "moq.dev/moq"
	"stream.place/streamplace/pkg/appbsky"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/bus"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/moq"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/spmetrics"
	"stream.place/streamplace/pkg/statedb"
	"stream.place/streamplace/pkg/viewlog"
	"stream.place/streamplace/pkg/vod"
)

type WebsocketReplicator struct {
	bus        *bus.Bus
	cli        *config.CLI
	mod        model.Model
	conns      map[string]bool
	connsMutex sync.RWMutex
	// state is the station's shared statedb, whose broadcast_origins table
	// is the second (and, with a shared database, the dependable) way to
	// learn about origins; nil in tests.
	state *statedb.StatefulDB
	// latest is the newest origin heard per streamer (see latestOrigin).
	latest      map[string]latestOrigin
	latestMutex sync.RWMutex
	group       *errgroup.Group
	mm          *media.MediaManager
	// moqCert is the self-signed certificate this node's MoQ listener
	// serves, whose hash goes into the advertised URL for peers to pin;
	// nil when the listener has a trusted certificate (or is off).
	moqCert *moq.SelfSignedCert
	// MoqTLS is the certificate the MoQ listener serves, as files: set
	// before Start when --moq-addr is on (see serveMoQ).
	MoqTLS *moq.TLSFiles
	// What the MoQ listener serves videos from (see serveVOD): set before
	// Start, and VOD is refused without the first two. ViewLog may be nil.
	VODResolver vod.VideoResolver
	VODStore    blob.Store
	ViewLog     *viewlog.Writer
	// pushOrigin is what this node's sessions to --peers publish: the
	// streams it is ingesting, each announced while in live.
	pushOrigin *official.OriginProducer
	liveMu     sync.Mutex
	live       map[string]*liveStream
	pushMu     sync.Mutex
	pushPeers  map[string]PushPeerStatus
	// pushed counts the sessions currently pushing each streamer here.
	pushedMu sync.Mutex
	pushed   map[string]int
}

func NewWebsocketReplicator(cli *config.CLI, bus *bus.Bus, mod model.Model, mm *media.MediaManager, state *statedb.StatefulDB, moqCert *moq.SelfSignedCert) *WebsocketReplicator {
	return &WebsocketReplicator{
		bus:        bus,
		cli:        cli,
		mod:        mod,
		state:      state,
		conns:      make(map[string]bool),
		connsMutex: sync.RWMutex{},
		latest:     make(map[string]latestOrigin),
		mm:         mm,
		moqCert:    moqCert,
		pushOrigin: official.NewOriginProducer(),
		live:       map[string]*liveStream{},
		pushPeers:  map[string]PushPeerStatus{},
		pushed:     map[string]int{},
	}
}

// latestOrigin is the newest broadcast origin heard for a streamer and when
// it was heard. The ingest node re-publishes its origin every 30s or so
// while segments flow, so an origin nobody has refreshed for originStaleAfter
// belongs to a stream that ended (or an ingest node that died) and is not
// worth dialling any more.
type latestOrigin struct {
	view *placestream.BroadcastDefs_BroadcastOriginView
	seen time.Time
}

var (
	pullBackoffMin = time.Second
	pullBackoffMax = 30 * time.Second
	// A pull whose origin nobody has refreshed for originQuietAfter is
	// probably a stream that ended; it is still retried (an ingest node
	// that comes back is picked up without anyone doing anything), just
	// at pullBackoffQuiet rather than pullBackoffMax.
	originQuietAfter = 10 * time.Minute
	pullBackoffQuiet = 5 * time.Minute
	// A pull that lasted this long counts as having worked: the next failure
	// starts the backoff over rather than continuing where it left off.
	pullHealthyAfter = 30 * time.Second
	// How often the shared broadcast_origins table is read, and how far
	// back a row still counts as an origin worth pulling from.
	originPollInterval = 10 * time.Second
	originPollWindow   = 5 * time.Minute
)

func (r *WebsocketReplicator) rememberOrigin(view *placestream.BroadcastDefs_BroadcastOriginView, streamer string) {
	r.latestMutex.Lock()
	defer r.latestMutex.Unlock()
	r.latest[streamer] = latestOrigin{view: view, seen: time.Now()}
}

func (r *WebsocketReplicator) latestFor(streamer string) (latestOrigin, bool) {
	r.latestMutex.RLock()
	defer r.latestMutex.RUnlock()
	l, ok := r.latest[streamer]
	return l, ok
}

func (r *WebsocketReplicator) Start(ctx context.Context, cli *config.CLI) error {
	_ = r.getMyWebsocketURL() // panic check
	_ = r.getMyMoqURL()       // panic check
	r.group, ctx = errgroup.WithContext(ctx)
	if r.state != nil {
		r.group.Go(func() error {
			r.pollOrigins(ctx)
			return nil
		})
	}
	if cli.MoqAddr != "" {
		r.group.Go(func() error {
			return r.serveMoQ(ctx)
		})
	}
	if len(cli.Peers) > 0 {
		// What this node is ingesting, for the peers it pushes to: every
		// validated segment, like the director sees them.
		r.group.Go(func() error {
			segments := r.mm.NewSegment()
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return nil
				case not := <-segments:
					_ = r.SendSegment(ctx, not)
				case <-ticker.C:
					r.expireLive()
				}
			}
		})
		for _, peer := range cli.Peers {
			r.group.Go(func() error {
				r.push(ctx, peer)
				return nil
			})
		}
	}
	// Wait on the group rather than returning startBusSubscribe's error: a
	// failed listener cancels ctx, and its error, not that cancellation,
	// is why the replicator stopped.
	r.group.Go(func() error {
		return r.startBusSubscribe(ctx)
	})
	return r.group.Wait()
}

// pollOrigins learns about origins from the station's shared statedb rather
// than the firehose: the ingest node upserts (streamer, its server DID) on
// every local segment, so the table says who is ingesting whom right now
// regardless of which relays this node follows. (The origin record on the
// firehose lives in the streamer's own repo, which a peer's firehose never
// carries — a station whose nodes relay only each other would otherwise
// never hear of any origin.)
func (r *WebsocketReplicator) pollOrigins(ctx context.Context) {
	ticker := time.NewTicker(originPollInterval)
	defer ticker.Stop()
	for {
		rows, err := r.state.ListBroadcastOriginsSince(time.Now().Add(-originPollWindow))
		if err != nil {
			log.Error(ctx, "could not list broadcast origins", "error", err)
		}
		seen := map[string]bool{}
		for _, row := range rows {
			if seen[row.StreamerRepoDID] {
				continue // newest row per streamer wins
			}
			seen[row.StreamerRepoDID] = true
			view := r.originViewForRow(row)
			if err := r.handleOriginMessage(ctx, view); err != nil {
				log.Error(ctx, "could not handle broadcast origin row", "streamer", row.StreamerRepoDID, "server", row.ServerDID, "error", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// originViewForRow shapes a statedb row like the firehose's origin view, with
// the websocket URL a node at that server DID advertises (same scheme rule
// as our own, see getMyWebsocketURL — the station's nodes share a config).
func (r *WebsocketReplicator) originViewForRow(row statedb.BroadcastOrigin) *placestream.BroadcastDefs_BroadcastOriginView {
	u := url.URL{Scheme: "ws", Host: strings.TrimPrefix(row.ServerDID, "did:web:"), Path: "/xrpc/place.stream.live.subscribeSegments"}
	if r.cli.HasHTTPS() {
		u.Scheme = "wss"
	}
	u.RawQuery = url.Values{"streamer": []string{row.StreamerRepoDID}}.Encode()
	wsURL := u.String()
	origin := &placestream.BroadcastOrigin{
		Streamer:     row.StreamerRepoDID,
		Server:       row.ServerDID,
		WebsocketURL: &wsURL,
		UpdatedAt:    row.UpdatedAt.UTC().Format(time.RFC3339),
	}
	if row.MoqURL != "" {
		origin.MoqURL = &row.MoqURL
	}
	return &placestream.BroadcastDefs_BroadcastOriginView{
		Author: appbsky.ActorDefs_ProfileViewBasic{Did: row.StreamerRepoDID},
		Record: &glex.LexiconTypeDecoder{Val: origin},
	}
}

func (r *WebsocketReplicator) startBusSubscribe(ctx context.Context) error {
	// start subscription first so we're buffering new origins
	busCh := r.bus.Subscribe("")
	defer r.bus.Unsubscribe("", busCh)
	originViews, err := r.mod.GetRecentBroadcastOrigins(ctx)
	if err != nil {
		return fmt.Errorf("failed to get recent broadcast origins: %w", err)
	}
	for _, view := range originViews {
		err = r.handleOriginMessage(ctx, &view)
		if err != nil {
			log.Error(ctx, "could not check origin", "error", err)
		}
	}
	log.Log(ctx, "Resumed recent broadcast origins", "count", len(originViews))
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case msg := <-busCh:
			if view, ok := msg.(*placestream.BroadcastDefs_BroadcastOriginView); ok {
				log.Debug(ctx, "got broadcast origin view", "view", view)
				err = r.handleOriginMessage(ctx, view)
				if err != nil {
					log.Error(ctx, "could not handle origin message", "error", err)
				}
			}
		}
	}
}

// shouldSyndicate covers --syndicate and accounts an admin syndicated at runtime.
func (r *WebsocketReplicator) shouldSyndicate(ctx context.Context, streamer string) bool {
	if r.cli.ShouldSyndicate(streamer) {
		return true
	}
	if r.cli.DisableSyndication || r.state == nil {
		return false
	}
	repo, err := r.state.GetRepo(streamer)
	if err != nil {
		log.Error(ctx, "could not check syndication", "streamer", streamer, "error", err)
		return false
	}
	return repo != nil && repo.Syndicated
}

func (r *WebsocketReplicator) handleOriginMessage(ctx context.Context, view *placestream.BroadcastDefs_BroadcastOriginView) error {
	origin, ok := view.Record.Val.(*placestream.BroadcastOrigin)
	if !ok {
		return fmt.Errorf("record is not a BroadcastOrigin")
	}
	ctx = log.WithLogValues(ctx, "streamer", view.Author.Did)
	if origin.WebsocketURL == nil {
		spmetrics.BroadcastOriginsTotal.WithLabelValues("no_url").Inc()
		return fmt.Errorf("origin has no websocket URL author=%s", view.Author.Did)
	}
	if !r.shouldSyndicate(ctx, origin.Streamer) {
		spmetrics.BroadcastOriginsTotal.WithLabelValues("not_syndicated").Inc()
		log.Debug(ctx, "not replicating streamer", "streamer", origin.Streamer)
		return nil
	}
	myURL := r.getMyWebsocketURL()
	u, err := url.Parse(*origin.WebsocketURL)
	if err != nil {
		spmetrics.BroadcastOriginsTotal.WithLabelValues("no_url").Inc()
		return fmt.Errorf("could not parse origin websocket URL: %w", err)
	}
	if u.Host == myURL.Host {
		spmetrics.BroadcastOriginsTotal.WithLabelValues("self").Inc()
		log.Debug(ctx, "origin websocket URL is on this node, skipping")
		return nil
	}
	// Remembered before the connected check: a running pull re-reads the
	// newest origin on every attempt (the stream may have moved nodes) and
	// each refresh keeps it from concluding the stream is over.
	r.rememberOrigin(view, origin.Streamer)
	if r.hasConnection(origin.Streamer) {
		spmetrics.BroadcastOriginsTotal.WithLabelValues("already_connected").Inc()
		log.Debug(ctx, "already has connection")
		return nil
	}
	spmetrics.BroadcastOriginsTotal.WithLabelValues("connect").Inc()
	log.Log(ctx, "syndicating: pulling from origin", "streamer", origin.Streamer, "origin", *origin.WebsocketURL)
	r.group.Go(func() error {
		r.pull(ctx, origin.Streamer)
		return nil
	})
	return nil
}

// pull keeps one streamer's segments flowing from wherever its origin is:
// dial, read until the connection drops, back off, dial again, for as long
// as the node runs. It never gives up: a stream that is merely taking a
// while to come back is indistinguishable from one that ended, and a
// periodic dial for a stream that ought to be live costs nothing. Each
// attempt re-reads the newest origin for the streamer, so a stream that
// moves to another ingest node is followed. Before this a failed dial was
// logged once and forgotten.
func (r *WebsocketReplicator) pull(ctx context.Context, streamer string) {
	if err := r.tryConnection(streamer); err != nil {
		return
	}
	defer r.removeConnection(streamer)
	ctx = log.WithLogValues(ctx, "streamer", streamer)
	backoff := pullBackoffMin
	attempts := 0
	for {
		latest, ok := r.latestFor(streamer)
		if !ok {
			return
		}
		attempts++
		started := time.Now()
		err := r.open(ctx, latest.view)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > pullHealthyAfter {
			backoff = pullBackoffMin
		}
		cap := pullBackoffMax
		if time.Since(latest.seen) > originQuietAfter {
			cap = pullBackoffQuiet
		}
		if backoff > cap {
			backoff = cap
		}
		// Every attempt while it's fresh; once it's a slow ping, a line now
		// and then so the log says the stream is still being watched.
		if backoff < cap || attempts%10 == 0 {
			log.Warn(ctx, "syndication: pull from origin ended, retrying", "error", err, "attempt", attempts, "retry_in", backoff, "origin_age", time.Since(latest.seen).Round(time.Second))
		} else {
			log.Debug(ctx, "syndication: pull from origin ended, retrying", "error", err, "attempt", attempts, "retry_in", backoff)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff *= 2
	}
}

// open pulls from the origin over MoQ when it advertises a MoQ URL, else
// over its websocket, until the connection ends or no source segment has
// arrived for the stream session timeout; it always returns an error saying
// why. An origin whose MoQ listener cannot be reached, its UDP port blocked
// where its HTTP ports are not, is pulled over its websocket as before MoQ.
func (r *WebsocketReplicator) open(ctx context.Context, view *placestream.BroadcastDefs_BroadcastOriginView) error {
	origin, ok := view.Record.Val.(*placestream.BroadcastOrigin)
	if !ok {
		return fmt.Errorf("record is not a BroadcastOrigin")
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stall := time.AfterFunc(r.cli.StreamSessionTimeout, func() { cancel(errPullStalled) })
	defer stall.Stop()
	progress := func() { stall.Reset(r.cli.StreamSessionTimeout) }
	var err error
	if origin.MoqURL != nil {
		err = r.openMoq(ctx, origin, progress)
		if errors.Is(err, errMoqUnreachable) {
			log.Warn(ctx, "syndication: origin's moq listener is unreachable, pulling over websocket", "error", err)
		}
	}
	if origin.MoqURL == nil || errors.Is(err, errMoqUnreachable) {
		err = r.openWebsocket(ctx, origin, progress)
	}
	if errors.Is(context.Cause(ctx), errPullStalled) {
		return fmt.Errorf("%w: %w", errPullStalled, err)
	}
	return err
}

// errPullStalled ends a pull that is connected but delivering nothing, so it redials.
var errPullStalled = errors.New("no source segment for the stream session timeout")

// openMoq requests the streamer's broadcast from the origin over Media over
// QUIC and feeds it through the same validation as openWebsocket, calling
// progress after each source segment.
func (r *WebsocketReplicator) openMoq(ctx context.Context, origin *placestream.BroadcastOrigin, progress func()) error {
	client, err := r.dialMoq(ctx, *origin.MoqURL, nil)
	if err != nil {
		return err
	}
	defer client.Close()
	broadcast, err := requestMoqBroadcast(ctx, client, origin.Streamer)
	if err != nil {
		spmetrics.ReplicationConnectErrorsTotal.Inc()
		return fmt.Errorf("could not request broadcast: %w", err)
	}
	log.Log(ctx, "syndication: connected to origin (moq)", "origin", *origin.MoqURL)
	return r.consume(ctx, broadcast, origin.Streamer, progress)
}

// feedRenditions folds a rendition addendum the origin minted into this
// node's live window and playback bus, once its signatures check out.
func (r *WebsocketReplicator) feedRenditions(ctx context.Context, streamer string, addendum []byte) error {
	// Renditions are taken only when every track is signed by a trusted
	// transcoder; an untrusted one is dropped, an invalid signature ends the pull.
	if err := r.mm.ValidateReplicatedRenditions(ctx, addendum, streamer); err != nil {
		if errors.Is(err, media.ErrUntrustedTranscoder) {
			log.Debug(ctx, "dropping renditions from an untrusted transcoder", "streamer", streamer, "error", err)
			return nil
		}
		return fmt.Errorf("rendition addendum failed verification: %w", err)
	}
	// Only public streams are syndicated, so the ordering check that
	// wants the start time does not apply here.
	r.mm.FeedLiveRenditions(context.WithoutCancel(ctx), streamer, addendum, time.Time{}, true)
	// And onto this node's bus for WebRTC viewers who pick a rendition here.
	return r.mm.PublishRenditionsForPlayback(context.WithoutCancel(ctx), streamer, addendum, true)
}

// openWebsocket dials the origin and feeds its segments through validation,
// calling progress after each source segment, until the connection ends; it
// always returns an error saying why.
func (r *WebsocketReplicator) openWebsocket(ctx context.Context, origin *placestream.BroadcastOrigin, progress func()) error {
	if origin.WebsocketURL == nil {
		return fmt.Errorf("origin has no websocket URL")
	}
	dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	conn, _, err := websocket.DefaultDialer.DialContext(dialCtx, *origin.WebsocketURL, nil)
	cancel()
	if err != nil {
		spmetrics.ReplicationConnectErrorsTotal.Inc()
		return fmt.Errorf("could not dial websocket (%s): %w", *origin.WebsocketURL, err)
	}
	defer conn.Close()
	// Drop the connection when the pull is cancelled, so ReadMessage returns.
	// The closer lives exactly as long as this connection: the pull loop
	// reconnects for as long as the node runs, and a closer waiting on the
	// node's context would pile up one goroutine per reconnect.
	connCtx, connDone := context.WithCancel(ctx)
	defer connDone()
	go func() {
		<-connCtx.Done()
		conn.Close()
	}()
	log.Log(ctx, "syndication: connected to origin", "origin", *origin.WebsocketURL)
	spmetrics.ReplicationOutboundOpen.WithLabelValues(origin.Streamer).Inc()
	defer spmetrics.ReplicationOutboundOpen.WithLabelValues(origin.Streamer).Dec()
	for {
		typ, msg, err := conn.ReadMessage()
		if err != nil {
			spmetrics.ReplicationConnectErrorsTotal.Inc()
			return fmt.Errorf("could not read message: %w", err)
		}
		if typ != websocket.BinaryMessage {
			log.Error(ctx, "expected binary message", "type", typ)
			return fmt.Errorf("expected binary message")
		}
		log.Debug(ctx, "received message", "type", typ, "length", len(msg))
		if addendum, ok := media.UnframeRenditions(msg); ok {
			if err := r.feedRenditions(ctx, origin.Streamer, addendum); err != nil {
				log.Warn(ctx, "syndication: rendition addendum dropped", "error", err)
			}
			continue
		}
		err = r.mm.ValidateMP4(context.Background(), bytes.NewReader(msg), false)
		if err != nil {
			return fmt.Errorf("could not validate segment: %w", err)
		}
		progress()
	}
}

func (r *WebsocketReplicator) hasConnection(origin string) bool {
	r.connsMutex.RLock()
	defer r.connsMutex.RUnlock()
	return r.conns[origin]
}

func (r *WebsocketReplicator) tryConnection(origin string) error {
	r.connsMutex.Lock()
	defer r.connsMutex.Unlock()
	if _, ok := r.conns[origin]; ok {
		return fmt.Errorf("connection already exists")
	}
	r.conns[origin] = true
	return nil
}

func (r *WebsocketReplicator) removeConnection(origin string) {
	r.connsMutex.Lock()
	defer r.connsMutex.Unlock()
	delete(r.conns, origin)
}

// SendSegment notes a stream this node is ingesting, for the peers it
// pushes to; replication itself is pull-based. The stream is announced on
// its first segment: the tracks a peer then asks for are fed from the bus,
// which hands a subscriber that arrives before the director publishes the
// segment everything from then on.
func (r *WebsocketReplicator) SendSegment(ctx context.Context, seg *media.NewSegmentNotification) error {
	if seg.Local {
		r.touchLive(ctx, seg.Segment.RepoDID)
	}
	return nil
}

func (r *WebsocketReplicator) BuildOriginRecord(origin *placestream.BroadcastOrigin) error {
	u := r.getMyWebsocketURL()
	u.Path = "/xrpc/place.stream.live.subscribeSegments"
	u.RawQuery = url.Values{
		"streamer": []string{origin.Streamer},
	}.Encode()

	urlStr := u.String()
	origin.WebsocketURL = &urlStr
	if moqURL := r.getMyMoqURL(); moqURL != "" {
		origin.MoqURL = &moqURL
	}
	return nil
}

// getMyMoqURL is the moqt:// URL peers reach this node's MoQ listener at;
// "" with no listener.
func (r *WebsocketReplicator) getMyMoqURL() string {
	return AdvertisedMoqURL(r.cli, r.moqCert)
}

func (r *WebsocketReplicator) getMyWebsocketURL() *url.URL {
	if r.cli.WebsocketURL != "" {
		u, err := url.Parse(r.cli.WebsocketURL)
		// chill to panic, we're going to check this on boot
		if err != nil {
			panic("invalid websocket override URL: " + r.cli.WebsocketURL)
		}
		return u
	}
	u := url.URL{
		Scheme: "ws",
		Host:   r.cli.ServerHost,
	}
	if r.cli.HasHTTPS() {
		u.Scheme = "wss"
	}
	return &u
}
