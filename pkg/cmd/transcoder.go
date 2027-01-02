package cmd

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/labstack/echo/v4"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/slok/go-http-metrics/middleware"

	"stream.place/streamplace/pkg/acme"
	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/bus"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/model"
	spmoq "stream.place/streamplace/pkg/moq"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/replication/websocketrep"
	"stream.place/streamplace/pkg/sptls"
	"stream.place/streamplace/pkg/spxrpc"
	"stream.place/streamplace/pkg/statedb"
	"stream.place/streamplace/pkg/transcode"
	"stream.place/streamplace/pkg/vod"
)

// TranscoderHTTPDeps optionally supplies repo sync and origin blob serving
// when --role=transcoder runs with --transcode-autonomous enabled.
type TranscoderHTTPDeps struct {
	Model         model.Model
	StatefulDB    *statedb.StatefulDB
	PlaybackStore blob.Store
	MoqURL        func() string
}

// NewTranscoderHTTPHandler returns the minimal HTTP handler for --role=transcoder:
// identity discovery (did.json, atproto-did, getBroadcaster), health checks, and
// (only when --transcode-autonomous is set) repo sync + own-origin raw blob serving.
// Public playback routes (playlists, /watch, /hls, frontend) are never mounted and return 404.
func NewTranscoderHTTPHandler(cli *config.CLI, deps TranscoderHTTPDeps) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/did.json", func(w http.ResponseWriter, r *http.Request) {
		doc := atproto.DIDDoc(cli.ServerHost, atproto.ServerPubMultibase)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(doc)
	})
	mux.HandleFunc("GET /.well-known/atproto-did", func(w http.ResponseWriter, r *http.Request) {
		did := cli.AtprotoDID
		if did == "" {
			did = cli.ServerDID()
		}
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, did)
	})
	mux.HandleFunc("GET /xrpc/place.stream.broadcast.getBroadcaster", func(w http.ResponseWriter, r *http.Request) {
		broadcaster := cli.BroadcasterDID()
		server := cli.ServerDID()
		out := placestream.BroadcastGetBroadcaster_Output{
			Broadcaster: broadcaster,
			Server:      &server,
		}
		if deps.MoqURL != nil {
			if u := deps.MoqURL(); u != "" {
				out.MoqURL = &u
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(out)
	})
	health := func(w http.ResponseWriter, r *http.Request) {
		ver := ""
		if cli.Build != nil {
			ver = cli.Build.Version
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"role":    config.RoleTranscoder,
			"version": ver,
		})
	}
	mux.HandleFunc("GET /healthz", health)
	mux.HandleFunc("GET /xrpc/_health", health)

	if cli.TranscodeAutonomous && deps.Model != nil {
		// Autonomous third-party transcoders expose ONLY server-repo sync (so relays/peers
		// crawl and subscribe to their ing.dasl.muxl.track & media.origin records) and raw
		// blob egress for blobs they themselves originated — never HLS playlists or web UI.
		e := echo.New()
		e.HideBanner = true
		e.HidePort = true
		syncCLI := *cli
		syncCLI.BroadcasterHost = cli.ServerHost
		if srv, err := spxrpc.NewServer(context.Background(), &syncCLI, deps.Model, deps.StatefulDB, nil, middleware.Middleware{}, nil, nil, nil, nil, nil, deps.PlaybackStore, nil, nil); err == nil {
			e.Use(srv.ContextPreservingMiddleware())
			for _, route := range []struct {
				path string
				fn   echo.HandlerFunc
			}{
				{"/xrpc/com.atproto.sync.getBlocks", srv.HandleComAtprotoSyncGetBlocks},
				{"/xrpc/com.atproto.sync.getLatestCommit", srv.HandleComAtprotoSyncGetLatestCommit},
				{"/xrpc/com.atproto.sync.getRecord", srv.HandleComAtprotoSyncGetRecord},
				{"/xrpc/com.atproto.sync.getRepo", srv.HandleComAtprotoSyncGetRepo},
				{"/xrpc/com.atproto.sync.listRepos", srv.HandleComAtprotoSyncListRepos},
				{"/xrpc/com.atproto.sync.subscribeRepos", srv.HandleComAtprotoSyncSubscribeRepos},
			} {
				e.GET(route.path, route.fn)
				mux.Handle("GET "+route.path, e)
			}
		}

		if deps.PlaybackStore != nil {
			mux.HandleFunc("GET /xrpc/place.stream.playback.getVideoBlob", func(w http.ResponseWriter, r *http.Request) {
				cid := r.URL.Query().Get("cid")
				if cid == "" || strings.ContainsAny(cid, "/\\") {
					http.Error(w, "invalid cid", http.StatusBadRequest)
					return
				}
				origins, err := deps.Model.GetMediaOriginsByBlob(r.Context(), cid)
				if err != nil {
					http.Error(w, "internal error", http.StatusInternalServerError)
					return
				}
				own := false
				for _, o := range origins {
					if o.ServerDID == cli.ServerDID() {
						own = true
						break
					}
				}
				if !own {
					http.NotFound(w, r)
					return
				}
				br, err := deps.PlaybackStore.Open(r.Context(), vod.BlobsPrefix+cid+".mp4")
				if err != nil {
					http.NotFound(w, r)
					return
				}
				defer br.Close()
				w.Header().Set("Content-Type", "video/mp4")
				http.ServeContent(w, r, cid+".mp4", time.Time{}, io.NewSectionReader(br, 0, br.Size()))
			})
		}
	}
	return mux
}

// runTranscoderNode starts Streamplace in dedicated --role=transcoder mode:
// MoQ transcode listener + minimal discovery HTTP + metrics, with no playback,
// web UI, OAuth, RTMP/WHIP/Mist ingest, captions, or multistreaming.
func runTranscoderNode(ctx context.Context, build *config.BuildFlags, cli *config.CLI) error {
	log.Log(ctx, "starting streamplace in transcoder role", "autonomous", cli.TranscodeAutonomous, "moqAddr", cli.MoqAddr)
	if err := os.MkdirAll(cli.DataDir, os.ModePerm); err != nil {
		return fmt.Errorf("create data dir %s: %w", cli.DataDir, err)
	}

	var mod model.Model
	var err error
	if cli.TranscodeAutonomous {
		mod, err = model.MakeDBConns(cli.DataFilePath([]string{"index"}), cli.IndexDBConnections)
		if err != nil {
			return err
		}
	}
	state, err := statedb.MakeDB(ctx, cli, nil, mod)
	if err != nil {
		return err
	}
	serverHandle, err := atproto.MakeServerRepo(ctx, cli, state)
	if err != nil {
		return err
	}
	defer serverHandle.Close()

	signer, err := transcode.StationSigner(cli)
	if err != nil {
		return fmt.Errorf("transcoder station signer: %w", err)
	}
	gstEngine := transcode.NewGStreamerEngine(signer, cli.TranscodeConcurrency)
	var liveEngine, vodEngine transcode.Engine = gstEngine, gstEngine
	if cli.TranscodeBackend == "livepeer" {
		lp := transcode.NewLivepeerEngine(cli, signer)
		liveEngine, vodEngine = lp, lp
	} else if cli.TranscodeBackend == "" && cli.LivepeerGatewayURL != "" {
		// Livepeer handles live muxed H.264+audio; VOD auto-selects GStreamer.
		liveEngine = transcode.NewLivepeerEngine(cli, signer)
	}

	var vodStore blob.Store
	if cli.TranscodeAutonomous {
		vodStore, err = makeVODStore(ctx, cli)
		if err != nil {
			return fmt.Errorf("transcoder vod store: %w", err)
		}
	}

	dir := identity.DefaultDirectory()
	if plcDir, ok := dir.(*identity.BaseDirectory); ok && cli.PLCURL != "" {
		plcDir.PLCURL = cli.PLCURL
	}

	var moqSelfSigned *spmoq.SelfSignedCert
	if cli.MoqAddr != "" && !cli.Secure {
		moqSelfSigned, err = spmoq.NewSelfSignedCert()
		if err != nil {
			return err
		}
	}
	var moqURLFn func() string
	if cli.MoqAddr != "" {
		moqURLFn = func() string { return websocketrep.AdvertisedMoqURL(cli, moqSelfSigned) }
	}

	group, ctx := TimeoutGroupWithContext(ctx)
	group.Go(func() error { return handleSignals(ctx) })

	if cli.TracingEndpoint != "" {
		group.Go(func() error { return startTelemetry(ctx, cli.TracingEndpoint) })
	}

	var acmeMgr *acme.Manager
	if cli.Secure && cli.ACME {
		acmeMgr, err = acme.New(ctx, cli, state)
		if err != nil {
			return err
		}
		group.Go(func() error { return acmeMgr.Manage(ctx) })
	}

	// Minimal discovery + health HTTP server (zero playback routes).
	handler := NewTranscoderHTTPHandler(cli, TranscoderHTTPDeps{
		Model:         mod,
		StatefulDB:    state,
		PlaybackStore: vodStore,
		MoqURL:        moqURLFn,
	})
	group.Go(func() error {
		return serveTranscoderHTTP(ctx, cli, handler, acmeMgr)
	})

	// Internal metrics + health listener.
	if cli.HTTPInternalAddr != "" {
		internalMux := http.NewServeMux()
		internalMux.Handle("GET /metrics", promhttp.Handler())
		internalMux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "ok")
		})
		group.Go(func() error {
			return serveHTTPWithShutdown(ctx, cli.HTTPInternalAddr, internalMux, nil)
		})
	}

	if cli.LivepeerGateway {
		fd, err := cli.DataFileCreate([]string{"livepeer", "gateway", "empty"}, true)
		if err != nil {
			return err
		}
		_ = fd.Close()
		group.Go(func() error {
			if err := GoLivepeer(ctx, config.LivepeerFlagSet); err != nil {
				return err
			}
			if ctx.Err() == nil {
				return fmt.Errorf("livepeer exited")
			}
			return nil
		})
	}

	// Bidirectional MoQ transcode listener.
	if cli.MoqAddr != "" {
		var tlsFiles *spmoq.TLSFiles
		switch {
		case acmeMgr != nil:
			host := (&url.URL{Host: cli.ServerHost}).Hostname()
			tlsFiles, err = spmoq.ManagedTLSFiles(cli.DataFilePath([]string{"moq-tls"}), func() (*tls.Certificate, error) {
				return acmeMgr.Certificate(host)
			})
		case cli.Secure:
			tlsFiles = spmoq.StaticTLSFiles(cli.TLSCertPath, cli.TLSKeyPath)
		default:
			tlsFiles, err = spmoq.ManagedTLSFiles(cli.DataFilePath([]string{"moq-tls"}), moqSelfSigned.Certificate)
		}
		if err != nil {
			return fmt.Errorf("prepare transcoder moq TLS: %w", err)
		}
		moqSrv := transcode.NewMoQServer(cli, liveEngine, dir)
		moqSrv.VODEngine = vodEngine
		group.Go(func() error {
			return moqSrv.ListenAndServe(ctx, cli.MoqAddr, tlsFiles)
		})
	}

	// Autonomous third-party transcoding mode: watch firehose for new source video
	// tracks and origins, pull source blobs, transcode into own station server repo.
	if cli.TranscodeAutonomous && mod != nil && vodStore != nil {
		state.SetVODTranscoder(func(ctx context.Context, t statedb.VODTranscodeTask) error {
			_, err := transcode.AutonomousTranscodeBlob(ctx, cli, mod, state, vodStore, vodEngine, nil, nil, transcode.VODTranscodeInput{
				SourceCID: t.SourceCID,
				SourceURI: t.SourceURI,
				SourceDID: t.SourceDID,
			})
			return err
		})
		group.Go(func() error {
			return state.ProcessQueue(ctx, cli.VODConcurrency)
		})
		atsync := &atproto.ATProtoSynchronizer{
			CLI:        cli,
			Model:      mod,
			StatefulDB: state,
			Bus:        bus.NewBus(),
		}
		tryEnqueue := func(ctx context.Context, blobCID string) {
			if blobCID == "" {
				return
			}
			tracks, err := mod.GetMediaTracksByBlob(ctx, blobCID)
			if err != nil {
				return
			}
			origins, err := mod.GetMediaOriginsByBlob(ctx, blobCID)
			if err != nil || len(origins) == 0 {
				return
			}
			hasRemoteOrigin := false
			for _, o := range origins {
				if o.ServerDID != cli.ServerDID() {
					hasRemoteOrigin = true
					break
				}
			}
			if !hasRemoteOrigin {
				return
			}
			for _, tr := range tracks {
				if tr.RepoDID == cli.ServerDID() {
					continue
				}
				rec, err := tr.ToRecord()
				if err != nil {
					continue
				}
				mt, ok := rec.(*ingdasl.MuxlTrack)
				if !ok || len(mt.DerivedFrom) > 0 || mt.Media.MuxlTrack_Video == nil {
					continue
				}
				if err := state.EnqueueVODTranscode(ctx, blobCID, tr.URI, tr.RepoDID); err != nil {
					log.Warn(ctx, "autonomous transcode enqueue failed", "cid", blobCID, "error", err)
				}
				return
			}
		}
		atsync.MuxlTrackIndexed = func(ctx context.Context, uri, repoDID, blobCID string, rec *ingdasl.MuxlTrack) {
			if repoDID == cli.ServerDID() || rec == nil || len(rec.DerivedFrom) > 0 || rec.Media.MuxlTrack_Video == nil {
				return
			}
			tryEnqueue(ctx, blobCID)
		}
		atsync.MediaOriginIndexed = func(ctx context.Context, blobCID, serverDID string) {
			if serverDID == cli.ServerDID() {
				return
			}
			tryEnqueue(ctx, blobCID)
		}
		if !cli.NoFirehose {
			group.Go(func() error { return atsync.StartFirehose(ctx) })
		}
	}

	return group.Wait()
}

func serveTranscoderHTTP(ctx context.Context, cli *config.CLI, handler http.Handler, acmeMgr *acme.Manager) error {
	if !cli.Secure {
		return serveHTTPWithShutdown(ctx, cli.HTTPAddr, handler, nil)
	}
	var tlsCfg *tls.Config
	if acmeMgr != nil {
		tlsCfg = acmeMgr.TLSConfig()
		tlsCfg.NextProtos = append([]string{"h2", "http/1.1"}, tlsCfg.NextProtos...)
	} else {
		cert, err := tls.LoadX509KeyPair(cli.TLSCertPath, cli.TLSKeyPath)
		if err != nil {
			return fmt.Errorf("load transcoder TLS cert: %w", err)
		}
		tlsCfg = sptls.ServerConfig(&tls.Config{Certificates: []tls.Certificate{cert}})
	}
	return serveHTTPWithShutdown(ctx, cli.HTTPSAddr, handler, tlsCfg)
}

func serveHTTPWithShutdown(ctx context.Context, addr string, handler http.Handler, tlsCfg *tls.Config) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	if tlsCfg != nil {
		ln = tls.NewListener(ln, tlsCfg)
	}
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		log.Log(ctx, "transcoder http server starting", "addr", ln.Addr(), "tls", tlsCfg != nil)
		errCh <- srv.Serve(ln)
	}()
	select {
	case <-ctx.Done():
		_ = srv.Close()
		err := <-errCh
		if err != nil && !strings.Contains(err.Error(), "closed") {
			return err
		}
		return nil
	case err := <-errCh:
		return err
	}
}
