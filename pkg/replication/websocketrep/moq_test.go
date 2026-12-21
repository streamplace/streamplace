package websocketrep

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
	official "moq.dev/moq"
	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/bus"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/moq"
	"stream.place/streamplace/pkg/muxl"
	"stream.place/streamplace/pkg/placestream"
)

// signedSegments signs a fragmented fixture the way live ingest does and
// returns each GoP's bare canonical segment (video1 + audio2). The streamer
// is identified by its key, so a node validates them with no repo sync.
func signedSegments(t *testing.T, ctx context.Context, fixture string) [][]byte {
	t.Helper()
	ms, err := media.NewEphemeralMediaSigner("test-streamer")
	require.NoError(t, err)
	key, err := atproto.ParsePubKey(ms.Signer.Public())
	require.NoError(t, err)
	ms.PrebuiltManifest = bytes.ReplaceAll(ms.PrebuiltManifest, []byte("did:example:rtmp-shadow"), []byte(key.DIDKey()))
	frag, err := os.ReadFile("../../../test/fixtures/" + fixture)
	require.NoError(t, err)
	events := make(chan *muxl.MuxlEvent, 16)
	signed := make(chan error, 1)
	go func() {
		signed <- ms.SignSegmentStream(ctx, bytes.NewReader(frag), events, false)
		close(events)
	}()
	var segments [][]byte
	for ev := range events {
		if ev.Type != "signed-segment" {
			continue
		}
		ids := make([]int, 0, len(ev.Tracks))
		for id := range ev.Tracks {
			n, err := strconv.Atoi(id)
			require.NoError(t, err)
			ids = append(ids, n)
		}
		slices.Sort(ids)
		var segment []byte
		for _, id := range ids {
			segment = append(segment, ev.Tracks[strconv.Itoa(id)]...)
		}
		segments = append(segments, segment)
	}
	require.NoError(t, <-signed)
	require.GreaterOrEqual(t, len(segments), 2)
	return segments
}

// renditionOf relabels segment's video as rendition track 0, the shape of
// an addendum MintVideoRenditions publishes (unsigned: nothing here
// verifies it).
func renditionOf(t *testing.T, ctx context.Context, segment []byte) []byte {
	t.Helper()
	var fmp4 bytes.Buffer
	require.NoError(t, muxl.RunMuxlWrap(ctx, bytes.NewReader(segment), "fmp4", &fmp4))
	canon, err := muxl.RunMuxlCanonicalize(ctx, fmp4.Bytes(), map[uint32]uint32{1: media.RenditionTrackID(0)})
	require.NoError(t, err)
	tracks, err := media.MuxlTracks(ctx, canon)
	require.NoError(t, err)
	rendition := tracks[fmt.Sprintf("video%d", media.RenditionTrackID(0))]
	require.NotEmpty(t, rendition)
	return rendition
}

// listenMoq serves r's MoQ listener on a loopback port and dials it the
// way a pull dials: the advertised URL, certificate pinned. It returns the
// session and that URL.
func listenMoq(t *testing.T, ctx context.Context, r *WebsocketReplicator) (*official.Client, string) {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := pc.LocalAddr().String()
	require.NoError(t, pc.Close())
	cert, err := moq.NewSelfSignedCert()
	require.NoError(t, err)
	r.MoqTLS, err = moq.ManagedTLSFiles(t.TempDir(), cert.Certificate)
	require.NoError(t, err)
	// Listening the way --moq-addr defaults, with no host.
	_, port, err := net.SplitHostPort(addr)
	require.NoError(t, err)
	r.cli.MoqAddr = ":" + port
	ctx, cancel := context.WithCancel(ctx)
	served := make(chan error, 1)
	go func() { served <- r.serveMoQ(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-served //nolint:errcheck // cancelled on purpose
	})
	moqURL := fmt.Sprintf("moqt://%s?%s=%s", addr, moq.CertHashParam, cert.Hash())
	var client *official.Client
	require.Eventually(t, func() bool {
		client, err = r.dialMoq(ctx, moqURL, nil)
		return err == nil
	}, 10*time.Second, 100*time.Millisecond, "the listener comes up")
	t.Cleanup(func() { client.Close() })
	return client, moqURL
}

// A peer pulling a stream through the listener finds each MUXL track in
// the broadcast's catalog as a CMAF track a hang player can decode, and
// gets the bus's source segments back byte for byte, primed with the recent
// ones, in order, plus the renditions on their own, until the stream's
// session ends; a stream that is not live here is refused rather than
// waited on.
func TestMoqServesTheBus(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	interval := moqLivenessInterval
	moqLivenessInterval = 10 * time.Millisecond
	t.Cleanup(func() { moqLivenessInterval = interval })
	segments := signedSegments(t, ctx, "h264-opus-frag.mp4")
	rendition := renditionOf(t, ctx, segments[0])

	b := bus.NewBus()
	r := &WebsocketReplicator{bus: b, cli: &config.CLI{UpstreamStation: "did:web:station.test"}}
	client, _ := listenMoq(t, ctx, r)

	// The refusal reaches a puller by the time it subscribes.
	unexpected := func([]byte) error { return errors.New("a segment of a stream that is not live") }
	offline, err := requestMoqBroadcast(ctx, client, "did:plc:offline")
	if err == nil {
		err = r.consumeBroadcast(ctx, offline, unexpected, func(_ context.Context, b []byte) error { return unexpected(b) })
	}
	require.Error(t, err, "a stream that is not live is refused")
	require.NotContains(t, err.Error(), "a segment of", "a stream that is not live is refused")
	require.NoError(t, ctx.Err(), "refused, not waited on")

	const streamer = "did:plc:live"
	b.PublishSegment(ctx, streamer, moqSourceChannel, &bus.Seg{Muxl: segments[0], Published: false})
	b.PublishSegment(ctx, streamer, moqSourceChannel, &bus.Seg{Muxl: segments[1], Published: true})
	broadcast, err := requestMoqBroadcast(ctx, client, streamer)
	require.NoError(t, err)

	got := make(chan []byte, 8)
	renditions := make(chan []byte, 8)
	done := make(chan error, 1)
	go func() {
		done <- r.consumeBroadcast(ctx, broadcast,
			func(segment []byte) error { got <- segment; return nil },
			func(_ context.Context, addendum []byte) error { renditions <- addendum; return nil })
	}()
	next := func(ch chan []byte) []byte {
		select {
		case payload := <-ch:
			return payload
		case err := <-done:
			t.Fatalf("the broadcast ended early: %v", err)
		case <-ctx.Done():
			t.Fatal("no segment arrived")
		}
		return nil
	}
	require.Equal(t, segments[1], next(got), "primed with the bus's recent published segment, reassembled from its tracks")

	// A peer listing more tracks than this node takes is dropped, rather
	// than given a reader, and its unverified bytes a buffer, per track.
	strict := &WebsocketReplicator{cli: &config.CLI{MoqMaxTracks: 1}}
	again, err := requestMoqBroadcast(ctx, client, streamer)
	require.NoError(t, err)
	err = strict.consumeBroadcast(ctx, again, func([]byte) error { return nil }, nil)
	require.ErrorContains(t, err, "catalog lists 2 tracks, over the limit of 1")

	catalog, err := broadcast.Catalog(ctx)
	require.NoError(t, err)
	video, audio := catalog.Video["video1"], catalog.Audio["audio2"]
	for name, container := range map[string]official.Container{"video1": video.Container, "audio2": audio.Container} {
		cmaf, ok := container.(official.ContainerCmaf)
		require.True(t, ok, "%s is a CMAF track", name)
		require.NotEmpty(t, cmaf.Init, "%s carries its init", name)
	}
	require.NotNil(t, video.Description, "H.264 carries its avcC, which hang decoders need")

	b.PublishSegment(ctx, streamer, media.RenditionsChannel, &bus.Seg{Muxl: rendition, Published: true})
	require.Equal(t, rendition, next(renditions), "a rendition travels on its own track")

	b.EndSession(ctx, streamer, moqSourceChannel)
	select {
	case err := <-done:
		require.Error(t, err)
		require.False(t, errors.Is(err, context.DeadlineExceeded), "the broadcast ends with the stream")
	case <-ctx.Done():
		t.Fatal("the broadcast outlived its stream")
	}
}

// An AV1 track is served as a CMAF track whose init carries its av1C: the
// hang catalog names AV1 by its codec string alone (no description, unlike
// H.264's avcC), so the init is where a player gets the sequence header.
func TestMoqServesAV1(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	segments := signedSegments(t, ctx, "av1-opus-frag.mp4")
	broadcast, err := official.NewBroadcastProducer()
	require.NoError(t, err)
	defer broadcast.Close()
	tracks := moqTracks{}
	defer tracks.finish()
	require.NoError(t, tracks.publish(ctx, broadcast, segments[0], (*official.CMAFProducer).AppendGroup))
	consumer, err := broadcast.Consume()
	require.NoError(t, err)
	catalog, err := consumer.Catalog(ctx)
	require.NoError(t, err)
	video := catalog.Video["video1"]
	require.Contains(t, video.Codec, "av01.")
	cmaf, ok := video.Container.(official.ContainerCmaf)
	require.True(t, ok, "AV1 is a CMAF track")
	require.Contains(t, string(cmaf.Init), "av1C")
}

// A broadcast the listener serves keeps at most --moq-cache-mb of groups,
// however long the stream runs and whether or not anyone reads it.
func TestMoqServedCacheIsBounded(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads resident memory from /proc")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	segments := signedSegments(t, ctx, "h264-opus-frag.mp4")
	b := bus.NewBus()
	r := &WebsocketReplicator{bus: b, cli: &config.CLI{MoqCacheMB: 8}}
	client, _ := listenMoq(t, ctx, r)
	const streamer = "did:plc:live"
	b.PublishSegment(ctx, streamer, moqSourceChannel, &bus.Seg{Muxl: segments[0], Published: true})
	broadcast, err := requestMoqBroadcast(ctx, client, streamer)
	require.NoError(t, err)
	_, err = broadcast.Catalog(ctx)
	require.NoError(t, err)

	before := residentBytes(t)
	const published = 1500
	for range published {
		b.PublishSegment(ctx, streamer, moqSourceChannel, &bus.Seg{Muxl: segments[1], Published: true})
		time.Sleep(5 * time.Millisecond) // the bus drops what the serve hasn't taken
	}
	grew := residentBytes(t) - before

	// The newest group's sequence counts the segments that actually reached the cache.
	track, err := subscribeMoqTrack(ctx, broadcast, "video1", 0)
	require.NoError(t, err)
	defer track.Cancel()
	served := 0
	for {
		wait, stop := context.WithTimeout(ctx, 2*time.Second)
		group, err := track.NextGroup(wait)
		stop()
		if err != nil || group == nil {
			break
		}
		served = max(served, int(group.Sequence()))
		group.Cancel()
	}
	require.Greater(t, served, published*2/3, "too few segments reached the cache to measure it")
	written := served * len(segments[1])
	require.Less(t, grew, written/2, "served %d MiB, resident grew %d MiB", written>>20, grew>>20)
}

// residentBytes is this process's resident memory once Go has returned what
// it can, so what remains growing is native: the MoQ cache.
func residentBytes(t *testing.T) int {
	t.Helper()
	runtime.GC()
	debug.FreeOSMemory()
	status, err := os.ReadFile("/proc/self/status")
	require.NoError(t, err)
	for line := range strings.Lines(string(status)) {
		if fields := strings.Fields(line); len(fields) == 3 && fields[0] == "VmRSS:" {
			kb, err := strconv.Atoi(fields[1])
			require.NoError(t, err)
			return kb << 10
		}
	}
	t.Fatal("no VmRSS in /proc/self/status")
	return 0
}

// A peer's group is refused once it grows past --moq-max-group-mb, before
// the node holds more of what nothing has verified yet.
func TestMoqGroupIsBounded(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r := &WebsocketReplicator{cli: &config.CLI{MoqMaxGroupMB: 1}}
	broadcast, err := official.NewBroadcastProducer()
	require.NoError(t, err)
	defer broadcast.Close()
	track, err := broadcast.PublishTrack("video1", nil)
	require.NoError(t, err)
	read := func(frames int) error {
		consumer, err := track.Consume(nil)
		require.NoError(t, err)
		defer consumer.Cancel()
		group, err := track.AppendGroup()
		require.NoError(t, err)
		frame := make([]byte, 512<<10)
		copy(frame, []byte{0, 0, 0, 8, 'u', 'u', 'i', 'd'})
		for range frames {
			require.NoError(t, group.WriteFrame(official.Frame{Payload: frame}))
		}
		require.NoError(t, group.Finish())
		g, err := consumer.NextGroup(ctx)
		require.NoError(t, err)
		_, err = r.readMoqGroup(ctx, g)
		return err
	}
	require.NoError(t, read(2), "at the cap")
	require.ErrorContains(t, read(3), "over 1 MiB")
}

// A peer rotating rendition names through its catalog, each update within
// the limit, can't keep getting fresh readers: every name the session has
// listed counts.
func TestMoqTrackLimitSpansCatalogUpdates(t *testing.T) {
	seen := map[string]bool{}
	src := []string{"video1", "audio2"}
	added, err := admitMoqTracks(seen, src, []string{"video100"}, 3)
	require.NoError(t, err)
	require.Equal(t, []string{"video100"}, added)
	added, err = admitMoqTracks(seen, src, []string{"video100"}, 3)
	require.NoError(t, err)
	require.Empty(t, added, "a name already read starts no second reader")
	_, err = admitMoqTracks(seen, src, []string{"video101"}, 3)
	require.ErrorContains(t, err, "catalog lists 4 tracks, over the limit of 3")
}

// A stream this node ingests is announced to the peers it pushes to from
// its first segment, once, and retracted when its segments stop.
func TestLiveStreamsAreAnnounced(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	b := bus.NewBus()
	r := NewWebsocketReplicator(&config.CLI{StreamSessionTimeout: 50 * time.Millisecond}, b, nil, nil, nil, nil)
	r.group, ctx = errgroup.WithContext(ctx)
	announced, err := r.pushOrigin.Consume().Announced(official.AnnounceOptions{})
	require.NoError(t, err)
	defer announced.Cancel()

	b.PublishSegment(ctx, "did:plc:a", moqSourceChannel, &bus.Seg{Muxl: signedSegments(t, ctx, "h264-opus-frag.mp4")[0], Published: true})
	r.touchLive(ctx, "did:plc:a")
	a, err := announced.Next(ctx)
	require.NoError(t, err)
	require.Equal(t, "did:plc:a", a.Prefix())
	require.True(t, a.Active())

	// A later segment, just now: waiting on the announcement above can take
	// longer than the session timeout on a loaded runner.
	r.touchLive(ctx, "did:plc:a")
	r.expireLive()
	require.Contains(t, r.live, "did:plc:a", "still live inside the session timeout")
	time.Sleep(80 * time.Millisecond)
	r.expireLive()
	a, err = announced.Next(ctx)
	require.NoError(t, err)
	require.Equal(t, "did:plc:a", a.Prefix())
	require.False(t, a.Active(), "retracted, after one announcement")
}

// A pushed broadcast that ends on its own, as one does when a track's codec
// config changes, is announced afresh from the stream's next segment
// instead of staying retracted while the stream goes on.
func TestEndedPushIsAnnouncedAgain(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	b := bus.NewBus()
	r := NewWebsocketReplicator(&config.CLI{StreamSessionTimeout: time.Minute}, b, nil, nil, nil, nil)
	r.group, ctx = errgroup.WithContext(ctx)
	announced, err := r.pushOrigin.Consume().Announced(official.AnnounceOptions{})
	require.NoError(t, err)
	defer announced.Cancel()
	next := func() bool {
		a, err := announced.Next(ctx)
		require.NoError(t, err)
		return a.Active()
	}
	segments := signedSegments(t, ctx, "h264-opus-frag.mp4")
	publish := func(segment []byte) {
		b.PublishSegment(ctx, "did:plc:a", moqSourceChannel, &bus.Seg{Muxl: segment, Published: true})
	}

	publish(segments[0])
	r.touchLive(ctx, "did:plc:a")
	require.True(t, next())
	publish([]byte("not a segment the broadcast can carry"))
	require.False(t, next(), "the broadcast ended")
	require.Eventually(t, func() bool {
		r.liveMu.Lock()
		defer r.liveMu.Unlock()
		return r.live["did:plc:a"] == nil
	}, 5*time.Second, 10*time.Millisecond, "and was forgotten")
	publish(segments[0])
	publish(segments[1])
	r.touchLive(ctx, "did:plc:a")
	require.True(t, next(), "announced again")
}

// A Desktop push starts with the signed preview and keeps sending on the
// same broadcast after the streamer goes live.
func TestMoqPushesDesktopPreview(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := pc.LocalAddr().String()
	require.NoError(t, pc.Close())
	cert, err := moq.NewSelfSignedCert()
	require.NoError(t, err)
	tlsFiles, err := moq.ManagedTLSFiles(t.TempDir(), cert.Certificate)
	require.NoError(t, err)
	require.NoError(t, tlsFiles.Sync())
	// The peer: what acceptSession and acceptPush do, short of validation.
	srv, err := official.Listen(ctx, addr, official.WithTLSCert(tlsFiles.CertPath), official.WithTLSKey(tlsFiles.KeyPath))
	require.NoError(t, err)
	defer srv.Close()
	got := make(chan []byte, 8)
	peer := &WebsocketReplicator{cli: &config.CLI{}}
	go func() {
		for req, err := range srv.Requests(ctx) {
			if err != nil {
				return
			}
			pushed := official.NewOriginProducer()
			if req.SetConsume(pushed) != nil {
				return
			}
			sess, err := req.Accept(ctx)
			if err != nil {
				return
			}
			defer sess.Shutdown()
			announced, err := pushed.Consume().AnnouncedBroadcast("did:plc:a")
			if err != nil {
				return
			}
			broadcast, err := announced.Available(ctx)
			if err != nil {
				return
			}
			_ = peer.consumeBroadcast(ctx, broadcast, func(segment []byte) error {
				got <- segment
				return nil
			}, nil)
			return
		}
	}()

	b := bus.NewBus()
	r := NewWebsocketReplicator(&config.CLI{StreamSessionTimeout: time.Minute, UpstreamStation: "did:web:station.test"}, b, nil, nil, nil, nil)
	r.group, ctx = errgroup.WithContext(ctx)
	segments := signedSegments(t, ctx, "h264-opus-frag.mp4")
	b.PublishSegment(ctx, "did:plc:a", moqSourceChannel, &bus.Seg{Muxl: segments[0]})
	r.touchLive(ctx, "did:plc:a")
	client, err := r.dialMoq(ctx, fmt.Sprintf("moqt://%s?%s=%s", addr, moq.CertHashParam, cert.Hash()), r.pushOrigin)
	require.NoError(t, err)
	defer client.Close()
	next := func() []byte {
		select {
		case payload := <-got:
			return payload
		case <-ctx.Done():
			t.Fatal("no segment arrived")
		}
		return nil
	}
	preview := next()
	require.Equal(t, segments[0], preview)
	valid, err := media.ValidateMP4MediaC2PA(ctx, preview)
	require.NoError(t, err)
	require.False(t, valid.Meta.Published)
	b.PublishSegment(ctx, "did:plc:a", moqSourceChannel, &bus.Seg{Muxl: segments[1], Published: true})
	require.Equal(t, segments[1], next(), "published segments continue on the same broadcast")
}

func TestMoqPushRejectsUnsignedSource(t *testing.T) {
	ctx := context.Background()
	signed := signedSegments(t, ctx, "h264-opus-frag.mp4")[0]
	unsigned := renditionOf(t, ctx, signed)
	r := &WebsocketReplicator{mm: &media.MediaManager{}}
	validate := r.validateSource("did:plc:a", func() {
		t.Fatal("unsigned media must not make the receiver an origin")
	})
	require.ErrorContains(t, validate(unsigned), "muxl verify failed")
}

// A peer that announces a stream and sends nothing does not make this node
// the stream's origin: only a validated segment does, so naming a streamer
// wins nobody its recording or transcoding.
func TestAnnouncedPushIsNoOrigin(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r := NewWebsocketReplicator(&config.CLI{}, bus.NewBus(), nil, nil, nil, nil)
	pusher := official.NewOriginProducer()
	broadcast, err := pusher.CreateBroadcast("did:plc:a")
	require.NoError(t, err)
	defer broadcast.Close()
	require.NoError(t, broadcast.Announce(official.Route{}))
	go r.acceptPush(ctx, pusher.Consume())
	require.Never(t, func() bool { return r.ReceivesPush("did:plc:a") }, time.Second, 10*time.Millisecond)
}

// A --peers entry naming a node's web origin resolves to the MoQ URL that
// node currently reports; one with no listener is an error to retry, not a
// session to open.
func TestResolvePeer(t *testing.T) {
	var moqURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		require.Equal(t, "/xrpc/place.stream.broadcast.getBroadcaster", req.URL.Path)
		out := placestream.BroadcastGetBroadcaster_Output{Broadcaster: "did:web:peer"}
		if moqURL != "" {
			out.MoqURL = &moqURL
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer srv.Close()
	r := &WebsocketReplicator{}

	_, err := r.resolvePeer(context.Background(), srv.URL)
	require.ErrorContains(t, err, "no moq listener")

	moqURL = "moqt://127.0.0.1:38443?certhash=ab"
	got, err := r.resolvePeer(context.Background(), srv.URL+"/ignored?x=1")
	require.NoError(t, err)
	require.Equal(t, moqURL, got)

	got, err = r.resolvePeer(context.Background(), "moqt://peer.example:38443?certhash=cd")
	require.NoError(t, err)
	require.Equal(t, "moqt://peer.example:38443?certhash=cd", got)

	_, err = r.resolvePeer(context.Background(), "ftp://peer.example")
	require.Error(t, err)
}
