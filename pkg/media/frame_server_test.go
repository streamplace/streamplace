package media

import (
	"context"
	"fmt"
	"net"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/ingestframe"
)

// unixPair returns a connected (client, server) unix-socket pair. Unlike
// net.Pipe these are kernel-buffered, so small writes don't block on a reader —
// the frameServer can flush its buffer without a concurrent drainer.
func unixPair(t *testing.T) (client net.Conn, server net.Conn) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "p.sock")
	ln, err := net.Listen("unix", sock)
	require.NoError(t, err)
	defer ln.Close()
	type res struct {
		c net.Conn
		e error
	}
	ch := make(chan res, 1)
	go func() {
		c, e := ln.Accept()
		ch <- res{c, e}
	}()
	client, err = net.Dial("unix", sock)
	require.NoError(t, err)
	r := <-ch
	require.NoError(t, r.e)
	t.Cleanup(func() { client.Close(); r.c.Close() })
	return client, r.c
}

func seg(i int) []byte { return []byte(fmt.Sprintf("seg-%04d", i)) }

func readSegs(t *testing.T, r *ingestframe.Reader, n int) [][]byte {
	t.Helper()
	out := make([][]byte, 0, n)
	for i := 0; i < n; i++ {
		typ, payload, err := r.ReadFrame()
		require.NoError(t, err, "read frame %d", i)
		require.Equal(t, ingestframe.Segment, typ)
		out = append(out, payload)
	}
	return out
}

// TestFrameServerBufferFlushReconnect is the zero-downtime guarantee at the
// transport level: segments produced while main is disconnected are buffered and
// replayed, in order, when main reconnects — nothing is lost across the gap. The
// attach/detach are driven explicitly so the assertion is deterministic.
func TestFrameServerBufferFlushReconnect(t *testing.T) {
	srv := newFrameServer(1000) // ample buffer: no drops

	// Detached: the first 3 segments buffer.
	for i := 0; i < 3; i++ {
		require.NoError(t, srv.Segment(seg(i)))
	}

	// Main connects: buffered 0,1,2 replayed, then 3,4 live.
	clientA, serverA := unixPair(t)
	srv.attach(serverA)
	for i := 3; i < 5; i++ {
		require.NoError(t, srv.Segment(seg(i)))
	}
	got := readSegs(t, ingestframe.NewReader(clientA), 5)
	for i := 0; i < 5; i++ {
		require.Equal(t, seg(i), got[i], "frame %d in order before the restart", i)
	}

	// Main restarts: detach + drop the connection. Segments 5,6 produced while
	// it's gone must buffer, not vanish.
	srv.detachConn(serverA)
	clientA.Close()
	serverA.Close()
	for i := 5; i < 7; i++ {
		require.NoError(t, srv.Segment(seg(i)))
	}

	// Main reconnects on a fresh connection: buffered 5,6 replayed, then 7 live.
	clientB, serverB := unixPair(t)
	srv.attach(serverB)
	require.NoError(t, srv.Segment(seg(7)))
	got = readSegs(t, ingestframe.NewReader(clientB), 3)
	for i := 5; i < 8; i++ {
		require.Equal(t, seg(i), got[i-5], "frame %d replayed/live after reconnect", i)
	}

	require.Equal(t, 0, srv.droppedCount(), "ample buffer drops nothing across a brief restart")
}

func TestFrameServerStalledConsumer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := newFrameServer(3)
		stalled, conn := net.Pipe()
		defer stalled.Close()
		srv.attach(conn)
		require.NoError(t, srv.Segment(seg(1)))
		require.NoError(t, srv.Segment(seg(2)))

		// Main reads one frame but stalls before saving it or taking the next.
		stalledReplay, replay := net.Pipe()
		defer stalledReplay.Close()
		done := make(chan struct{})
		go func() {
			srv.attach(replay)
			close(done)
		}()
		require.Equal(t, [][]byte{seg(1)}, readSegs(t, ingestframe.NewReader(stalledReplay), 1))
		<-done
		require.NoError(t, srv.Segment(seg(3)))

		client, server := net.Pipe()
		defer client.Close()
		defer server.Close()
		go srv.attach(server)
		r := ingestframe.NewReader(client)
		require.Equal(t, [][]byte{seg(1)}, readSegs(t, r, 1))
		require.Equal(t, [][]byte{seg(2), seg(3)}, readSegs(t, r, 2))
	})
}

func TestFrameServerSlowReplay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := newFrameServer(3)
		for i := 1; i <= 3; i++ {
			require.NoError(t, srv.Segment(seg(i)))
		}
		client, server := net.Pipe()
		defer client.Close()
		defer server.Close()
		go srv.attach(server)
		r := ingestframe.NewReader(client)
		// Each write progresses, but the replay outlasts a single deadline.
		for i := 1; i <= 2; i++ {
			synctest.Wait()
			time.Sleep(3 * workerWriteTimeout / 4)
			require.Equal(t, [][]byte{seg(i)}, readSegs(t, r, 1))
			require.NoError(t, srv.Segment(seg(i+3)))
		}
		require.Equal(t, [][]byte{seg(3), seg(4), seg(5)}, readSegs(t, r, 3))
	})
}

// TestFrameServerDropsOldestBeyondBound: a main outage longer than the buffer
// window drops the OLDEST frames (bounded memory), loudly via droppedCount —
// never grows without limit.
func TestFrameServerDropsOldestBeyondBound(t *testing.T) {
	srv := newFrameServer(3)
	for i := 0; i < 6; i++ { // 0,1,2 should be dropped; 3,4,5 retained
		require.NoError(t, srv.Segment(seg(i)))
	}
	require.Equal(t, 3, srv.droppedCount(), "oldest 3 dropped")

	client, server := unixPair(t)
	srv.attach(server)
	got := readSegs(t, ingestframe.NewReader(client), 3)
	for i := 3; i < 6; i++ {
		require.Equal(t, seg(i), got[i-3], "newest 3 survive in order")
	}
}

// TestServeFrameSocketAttachAndFlush exercises the real accept loop: frames
// buffered before any client are flushed on connect, then live frames stream.
func TestServeFrameSocketAttachAndFlush(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "frames.sock")
	ln, err := net.Listen("unix", sock)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := newFrameServer(1000)
	for i := 0; i < 3; i++ { // buffered before anyone connects
		require.NoError(t, srv.Segment(seg(i)))
	}
	go serveFrameSocket(ctx, ln, srv, newManifestHolder(nil))

	client, err := net.Dial("unix", sock)
	require.NoError(t, err)
	defer client.Close()
	r := ingestframe.NewReader(client)

	// The 3 buffered frames are replayed once the accept loop attaches us.
	got := readSegs(t, r, 3)
	for i := 0; i < 3; i++ {
		require.Equal(t, seg(i), got[i])
	}
	// Reading them confirms we're attached; subsequent pushes stream live.
	for i := 3; i < 6; i++ {
		require.NoError(t, srv.Segment(seg(i)))
	}
	got = readSegs(t, r, 3)
	for i := 3; i < 6; i++ {
		require.Equal(t, seg(i), got[i-3])
	}

	// End frame then a clean EOF on cancel.
	require.NoError(t, srv.End())
	typ, _, err := r.ReadFrame()
	require.NoError(t, err)
	require.Equal(t, ingestframe.End, typ)

	cancel()
	ln.Close()
}
