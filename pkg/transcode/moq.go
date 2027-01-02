package transcode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"golang.org/x/sync/errgroup"
	official "moq.dev/moq"

	"stream.place/streamplace/pkg/aqhttp"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/media"
	spmoq "stream.place/streamplace/pkg/moq"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/spid"
)

const (
	moqInPrefix         = "transcode/in/"
	moqOutPrefix        = "transcode/out/"
	moqSpecTrack        = "spec"
	moqInputTrack       = "in"
	moqStatusTrack      = "status"
	moqMaxJobsPerSess   = 16
	moqDialTimeout      = 15 * time.Second
	moqTLSRetryInterval = 5 * time.Second
)

type moqJobEnvelope struct {
	Spec    JobSpec `json:"spec"`
	AuthJWT string  `json:"authJwt,omitempty"`
}

type moqJobStatus struct {
	State string `json:"state"` // "running" | "done" | "error"
	Error string `json:"error,omitempty"`
}

func moqOutputTrackName(trackID uint32) string {
	return fmt.Sprintf("track-%d", trackID)
}

// MoQServer exposes a transcode.Engine over the bidirectional MoQ transcode
// protocol. Public playback broadcasts are never served by this listener.
type MoQServer struct {
	CLI       *config.CLI
	Engine    Engine
	VODEngine Engine // optional override for ModeVOD jobs (falls back to Engine)
	Directory identity.Directory
	// Audiences overrides the default server/broadcaster DIDs accepted in JWT aud.
	Audiences []string
}

func NewMoQServer(cli *config.CLI, engine Engine, dir identity.Directory) *MoQServer {
	return &MoQServer{CLI: cli, Engine: engine, Directory: dir}
}

func (s *MoQServer) audiences() []string {
	if len(s.Audiences) > 0 {
		return s.Audiences
	}
	if s.CLI == nil {
		return nil
	}
	var out []string
	if s.CLI.ServerHost != "" {
		out = append(out, s.CLI.ServerDID())
	}
	if s.CLI.BroadcasterHost != "" && s.CLI.BroadcasterHost != s.CLI.ServerHost {
		out = append(out, s.CLI.BroadcasterDID())
	}
	return out
}

// ListenAndServe runs the transcoder's dedicated MoQ listener on addr.
// Every session gets isolated private consume/publish origins so job media
// never leaks across callers or to public routes.
func (s *MoQServer) ListenAndServe(ctx context.Context, addr string, tlsFiles *spmoq.TLSFiles) error {
	if tlsFiles == nil {
		return errors.New("moq transcoder listener has no TLS files")
	}
	for {
		if err := tlsFiles.Sync(); err == nil {
			break
		} else {
			log.Warn(ctx, "moq transcoder waiting for TLS certificate", "error", err)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(moqTLSRetryInterval):
			}
		}
	}

	bind := addr
	if host, port, err := net.SplitHostPort(bind); err == nil && host == "" {
		bind = net.JoinHostPort("::", port)
	}
	// Empty default publish origin refuses any unassociated public broadcast request.
	publicOrigin := official.NewOriginProducer()
	srv, err := official.Listen(ctx, bind,
		official.WithTLSCert(tlsFiles.CertPath),
		official.WithTLSKey(tlsFiles.KeyPath),
		official.WithServerPublishOrigin(publicOrigin),
	)
	if err != nil {
		return fmt.Errorf("listen moq transcoder on %s: %w", bind, err)
	}
	defer srv.Close()
	log.Log(ctx, "moq transcoder listening", "addr", srv.LocalAddr())

	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		tlsFiles.Refresh(gctx, func(err error) { log.Error(gctx, "refresh moq transcoder TLS", "error", err) })
		return nil
	})
	g.Go(func() error {
		var wg sync.WaitGroup
		defer wg.Wait()
		for req, err := range srv.Requests(gctx) {
			if err != nil {
				return err
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				s.HandleSession(gctx, req)
			}()
		}
		return nil
	})
	return g.Wait()
}

// HandleSession serves one bidirectional MoQ transcode session on private origins.
func (s *MoQServer) HandleSession(ctx context.Context, req *official.Request) {
	inOrigin := newOriginProducer(s.CLI)
	outOrigin := newOriginProducer(s.CLI)
	if err := req.SetConsume(inOrigin); err != nil {
		_ = req.Reject(ctx, 500)
		return
	}
	if err := req.SetPublish(outOrigin); err != nil {
		_ = req.Reject(ctx, 500)
		return
	}
	acceptCtx, cancelAccept := context.WithTimeout(ctx, moqDialTimeout)
	sess, err := req.Accept(acceptCtx)
	cancelAccept()
	if err != nil {
		log.Debug(ctx, "moq transcoder accept failed", "error", err)
		return
	}
	defer sess.Shutdown()

	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		_ = sess.Closed(sctx)
		cancel()
	}()

	consumed := inOrigin.Consume()
	ann, err := consumed.Announced(official.AnnounceOptions{})
	if err != nil {
		log.Warn(sctx, "moq transcoder watch announcements failed", "error", err)
		return
	}
	defer ann.Cancel()

	var wg sync.WaitGroup
	defer wg.Wait()
	var activeMu sync.Mutex
	active := map[string]context.CancelFunc{}
	for {
		a, err := ann.Next(sctx)
		if err != nil || a == nil {
			break
		}
		path := a.Prefix()
		jobID, ok := strings.CutPrefix(path, moqInPrefix)
		if !ok || jobID == "" || strings.Contains(jobID, "/") {
			continue
		}
		activeMu.Lock()
		stop, running := active[jobID]
		if !a.Active() {
			if running {
				stop()
				delete(active, jobID)
			}
			activeMu.Unlock()
			continue
		}
		if running || len(active) >= moqMaxJobsPerSess {
			activeMu.Unlock()
			continue
		}
		jctx, jcancel := context.WithCancel(sctx)
		active[jobID] = jcancel
		activeMu.Unlock()
		wg.Add(1)
		go func(jobID, inPath string) {
			defer wg.Done()
			defer func() {
				jcancel()
				activeMu.Lock()
				delete(active, jobID)
				activeMu.Unlock()
			}()
			if err := s.runJob(jctx, consumed, outOrigin, jobID, inPath); err != nil && jctx.Err() == nil {
				log.Warn(jctx, "moq transcode job failed", "jobId", jobID, "error", err)
			}
		}(jobID, path)
	}
}

func (s *MoQServer) runJob(ctx context.Context, consumed *official.OriginConsumer, outOrigin *official.OriginProducer, jobID, inPath string) error {
	inBC, err := consumed.RequestBroadcast(ctx, inPath)
	if err != nil {
		return fmt.Errorf("request input broadcast %s: %w", inPath, err)
	}

	forever := uint64(1<<62 - 1)
	// 1. Read job spec + service-auth JWT from group 0 of track "spec".
	specTC, err := inBC.SubscribeTrack(ctx, moqSpecTrack, &official.Subscription{Priority: 250, MaxAgeUs: forever})
	if err != nil {
		return fmt.Errorf("subscribe spec track: %w", err)
	}
	specFrame, err := readFirstTrackFrame(ctx, specTC)
	specTC.Cancel()
	if err != nil {
		return fmt.Errorf("read spec track: %w", err)
	}
	var env moqJobEnvelope
	if err := json.Unmarshal(specFrame, &env); err != nil {
		return fmt.Errorf("decode job envelope: %w", err)
	}

	// 2. Verify caller JWT against transcoder DID & allowed callers.
	var allowed []string
	var wideOpen bool
	if s.CLI != nil {
		allowed = s.CLI.TranscodeAllowedCallers
		wideOpen = s.CLI.WideOpen
	}
	caller, authErr := VerifyServiceAuth(ctx, env.AuthJWT, s.audiences(), allowed, wideOpen, s.Directory)

	// 3. Create private output broadcast transcode/out/<jobId> so caller gets status/errors cleanly.
	outBC, err := outOrigin.CreateBroadcast(moqOutPrefix + jobID)
	if err != nil {
		return fmt.Errorf("create output broadcast: %w", err)
	}
	defer outBC.Close()

	statusTrack, err := outBC.PublishTrack(moqStatusTrack, &official.TrackInfo{Priority: 250, MaxAgeUs: &forever})
	if err != nil {
		return fmt.Errorf("publish status track: %w", err)
	}
	publishStatus := func(st moqJobStatus) {
		payload, merr := json.Marshal(st)
		if merr != nil {
			return
		}
		if g, gerr := statusTrack.AppendGroup(); gerr == nil {
			_ = g.WriteFrame(official.Frame{Payload: payload})
			_ = g.Finish()
		}
	}

	if authErr != nil {
		if err := outBC.Announce(official.Route{}); err != nil {
			return authErr
		}
		publishStatus(moqJobStatus{State: "error", Error: authErr.Error()})
		_ = statusTrack.Finish()
		waitSessionDrain(ctx)
		return authErr
	}

	if len(env.Spec.Targets) == 0 {
		if err := outBC.Announce(official.Route{}); err != nil {
			return err
		}
		publishStatus(moqJobStatus{State: "error", Error: "no transcode targets specified"})
		_ = statusTrack.Finish()
		waitSessionDrain(ctx)
		return errors.New("no transcode targets specified")
	}

	// Publish one output track per target before announcing the output broadcast.
	maxAge := forever
	if env.Spec.Mode == ModeLive {
		maxAge = uint64(10 * time.Second / time.Microsecond)
	}
	outTracks := make(map[uint32]*official.TrackProducer, len(env.Spec.Targets))
	for _, t := range env.Spec.Targets {
		tp, err := outBC.PublishTrack(moqOutputTrackName(t.ID), &official.TrackInfo{Priority: 180, MaxAgeUs: &maxAge})
		if err != nil {
			return fmt.Errorf("publish output track %d: %w", t.ID, err)
		}
		outTracks[t.ID] = tp
	}
	if err := outBC.Announce(official.Route{}); err != nil {
		return fmt.Errorf("announce output broadcast: %w", err)
	}
	publishStatus(moqJobStatus{State: "running"})
	log.Log(ctx, "moq transcode job started", "jobId", jobID, "caller", caller, "mode", env.Spec.Mode, "targets", len(env.Spec.Targets))

	// 4. Pipe input track groups -> Engine -> output tracks.
	inTC, err := inBC.SubscribeTrack(ctx, moqInputTrack, &official.Subscription{Priority: 200, MaxAgeUs: maxAge})
	if err != nil {
		publishStatus(moqJobStatus{State: "error", Error: err.Error()})
		_ = statusTrack.Finish()
		return fmt.Errorf("subscribe input track: %w", err)
	}
	defer inTC.Cancel()

	jobCtx, cancelJob := context.WithCancel(ctx)
	defer cancelJob()

	inCh := make(chan Segment, 4)
	outCh := make(chan Segment, 8)
	feedErr := make(chan error, 1)
	go func() {
		defer close(inCh)
		for group, gerr := range inTC.Groups(jobCtx) {
			if gerr != nil {
				feedErr <- gerr
				return
			}
			frame, ferr := group.ReadFrame(jobCtx)
			if ferr != nil {
				if jobCtx.Err() != nil {
					feedErr <- jobCtx.Err()
					return
				}
				continue
			}
			if frame == nil || len(frame.Payload) == 0 {
				continue
			}
			select {
			case inCh <- Segment{TrackID: 1, Seq: group.Sequence(), Data: frame.Payload}:
			case <-jobCtx.Done():
				feedErr <- jobCtx.Err()
				return
			}
		}
		feedErr <- nil
	}()

	eng := s.Engine
	if env.Spec.Mode == ModeVOD && s.VODEngine != nil {
		eng = s.VODEngine
	}
	engErr := make(chan error, 1)
	go func() {
		defer close(outCh)
		err := eng.Transcode(jobCtx, env.Spec, inCh, outCh)
		if err != nil {
			cancelJob()
		}
		engErr <- err
	}()

	var writeErr error
	for seg := range outCh {
		if writeErr != nil {
			continue
		}
		tp := outTracks[seg.TrackID]
		if tp == nil {
			continue
		}
		g, err := tp.CreateGroup(seg.Seq)
		if err != nil {
			g, err = tp.AppendGroup()
		}
		if err != nil {
			writeErr = err
			cancelJob()
			continue
		}
		if err := g.WriteFrame(official.Frame{Payload: seg.Data}); err != nil {
			_ = g.Abort(500)
			writeErr = err
			cancelJob()
			continue
		}
		if err := g.Finish(); err != nil {
			writeErr = err
			cancelJob()
			continue
		}
	}

	eerr := <-engErr
	ferr := <-feedErr
	finalErr := primaryError(writeErr, eerr, ferr)
	if finalErr != nil {
		for _, tp := range outTracks {
			_ = tp.Abort(500)
		}
		publishStatus(moqJobStatus{State: "error", Error: finalErr.Error()})
		_ = statusTrack.Finish()
		waitSessionDrain(ctx)
		return finalErr
	}
	for _, tp := range outTracks {
		_ = tp.Finish()
	}
	publishStatus(moqJobStatus{State: "done"})
	_ = statusTrack.Finish()
	waitSessionDrain(ctx)
	return nil
}

// waitSessionDrain keeps the finished output broadcast alive until the caller
// closes the session after reading final groups/status (bounded at 30s).
func waitSessionDrain(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-time.After(30 * time.Second):
	}
}

// MoQEngine implements Engine by delegating live and VOD jobs over MoQ to one
// or more remote --role=transcoder nodes with service-auth JWT authentication.
type MoQEngine struct {
	CLI        *config.CLI
	URLs       []string
	PrivateKey *atcrypto.PrivateKeyK256
	HTTPClient *http.Client
	// TranscoderDID overrides DID discovery when dialing raw moqt:// URLs directly.
	TranscoderDID string
	// SkipOutputVerify disables S2PA verification on returned segments (only if explicitly needed in tests).
	SkipOutputVerify bool

	rr atomic.Uint64
}

func NewMoQEngine(cli *config.CLI, urls []string, priv *atcrypto.PrivateKeyK256) *MoQEngine {
	return &MoQEngine{
		CLI:        cli,
		URLs:       urls,
		PrivateKey: priv,
	}
}

func (e *MoQEngine) Transcode(ctx context.Context, spec JobSpec, in <-chan Segment, out chan<- Segment) error {
	if len(e.URLs) == 0 {
		return errors.New("moq transcode engine has no transcoder URLs configured")
	}
	if spec.JobID == "" {
		spec.JobID = spid.TIDClock.Next().String()
	}
	start := int(e.rr.Add(1)-1) % len(e.URLs)
	targetURL := e.URLs[start]

	moqURL, audDID, err := e.resolveTranscoder(ctx, targetURL)
	if err != nil {
		return fmt.Errorf("resolve transcoder %s: %w", targetURL, err)
	}

	var authJWT string
	if e.PrivateKey != nil && e.CLI != nil && e.CLI.ServerHost != "" && audDID != "" {
		authJWT, err = SignServiceAuth(e.PrivateKey, e.CLI.ServerDID(), audDID, time.Minute)
		if err != nil {
			return fmt.Errorf("sign transcoder service auth: %w", err)
		}
	}

	inOrigin := newOriginProducer(e.CLI)
	outOrigin := newOriginProducer(e.CLI)

	inBC, err := inOrigin.CreateBroadcast(moqInPrefix + spec.JobID)
	if err != nil {
		return fmt.Errorf("create input broadcast: %w", err)
	}
	defer inBC.Close()

	forever := uint64(1<<62 - 1)
	specTrack, err := inBC.PublishTrack(moqSpecTrack, &official.TrackInfo{Priority: 250, MaxAgeUs: &forever})
	if err != nil {
		return fmt.Errorf("publish spec track: %w", err)
	}
	envBytes, err := json.Marshal(moqJobEnvelope{Spec: spec, AuthJWT: authJWT})
	if err != nil {
		return err
	}
	sg, err := specTrack.CreateGroup(0)
	if err != nil {
		return err
	}
	if err := sg.WriteFrame(official.Frame{Payload: envBytes}); err != nil {
		return err
	}
	if err := sg.Finish(); err != nil {
		return err
	}
	if err := specTrack.FinishAt(1); err != nil {
		return err
	}

	inMaxAge := forever
	if spec.Mode == ModeLive {
		inMaxAge = uint64(10 * time.Second / time.Microsecond)
	}
	inTrack, err := inBC.PublishTrack(moqInputTrack, &official.TrackInfo{Priority: 200, MaxAgeUs: &inMaxAge})
	if err != nil {
		return fmt.Errorf("publish input track: %w", err)
	}
	if err := inBC.Announce(official.Route{}); err != nil {
		return fmt.Errorf("announce input broadcast: %w", err)
	}

	client, err := dialMoQ(ctx, moqURL, inOrigin, outOrigin)
	if err != nil {
		return fmt.Errorf("dial moq transcoder %s: %w", targetURL, err)
	}
	defer client.Close()

	jobCtx, cancelJob := context.WithCancel(ctx)

	// Pump input segments onto the MoQ input track concurrently while reading outputs.
	pumpErr := make(chan error, 1)
	go func() {
		var count uint64
		for {
			select {
			case <-jobCtx.Done():
				pumpErr <- jobCtx.Err()
				return
			case seg, ok := <-in:
				if !ok {
					if spec.Mode == ModeVOD {
						_ = inTrack.FinishAt(count)
					} else {
						_ = inTrack.Finish()
					}
					pumpErr <- nil
					return
				}
				g, gerr := inTrack.CreateGroup(seg.Seq)
				if gerr != nil {
					g, gerr = inTrack.AppendGroup()
				}
				if gerr != nil {
					pumpErr <- gerr
					return
				}
				if werr := g.WriteFrame(official.Frame{Payload: seg.Data}); werr != nil {
					_ = g.Abort(500)
					pumpErr <- werr
					return
				}
				if ferr := g.Finish(); ferr != nil {
					pumpErr <- ferr
					return
				}
				count++
			}
		}
	}()
	defer func() {
		cancelJob()
		if pumpErr != nil {
			if perr := <-pumpErr; perr != nil && !errors.Is(perr, context.Canceled) {
				log.Debug(ctx, "moq transcode pump stopped on early exit", "error", perr)
			}
		}
	}()

	// Wait for transcoder's private output broadcast transcode/out/<jobId>.
	outPath := moqOutPrefix + spec.JobID
	outConsumer := outOrigin.Consume()
	outBC, err := waitForBroadcast(jobCtx, outConsumer, outPath)
	if err != nil {
		return fmt.Errorf("wait for transcoder output %s: %w", outPath, err)
	}

	// Monitor status track: wait for the initial "running" vs "error" handshake
	// before subscribing to output tracks so auth/validation errors surface cleanly.
	statusTC, err := outBC.SubscribeTrack(jobCtx, moqStatusTrack, &official.Subscription{Priority: 250, MaxAgeUs: forever})
	if err != nil {
		return fmt.Errorf("subscribe status track: %w", err)
	}
	defer statusTC.Cancel()

	readyCh := make(chan error, 1)
	statusErr := make(chan error, 1)
	go func() {
		signaled := false
		signalReady := func(err error) {
			if !signaled {
				signaled = true
				readyCh <- err
			}
		}
		for g, gerr := range statusTC.Groups(jobCtx) {
			if gerr != nil {
				signalReady(gerr)
				statusErr <- nil
				return
			}
			frame, ferr := g.ReadFrame(jobCtx)
			if ferr != nil || frame == nil {
				continue
			}
			var st moqJobStatus
			if json.Unmarshal(frame.Payload, &st) == nil {
				if st.State == "error" {
					err := fmt.Errorf("remote transcoder rejected/failed job: %s", st.Error)
					signalReady(err)
					cancelJob()
					statusErr <- err
					return
				}
				if st.State == "running" {
					signalReady(nil)
				}
				if st.State == "done" {
					signalReady(nil)
					statusErr <- nil
					return
				}
			}
		}
		signalReady(nil)
		statusErr <- nil
	}()
	defer func() {
		cancelJob()
		statusTC.Cancel()
		if statusErr != nil {
			if serr := <-statusErr; serr != nil && !errors.Is(serr, context.Canceled) {
				log.Debug(ctx, "moq transcode status watcher stopped on early exit", "error", serr)
			}
		}
	}()

	if err := <-readyCh; err != nil {
		return err
	}

	var wg sync.WaitGroup
	var outErrMu sync.Mutex
	var firstOutErr error
	setOutErr := func(err error) {
		if err == nil {
			return
		}
		outErrMu.Lock()
		if firstOutErr == nil {
			firstOutErr = err
			cancelJob()
		}
		outErrMu.Unlock()
	}

	for _, t := range spec.Targets {
		trackName := moqOutputTrackName(t.ID)
		tc, err := outBC.SubscribeTrack(jobCtx, trackName, &official.Subscription{Priority: 180, MaxAgeUs: inMaxAge})
		if err != nil {
			setOutErr(fmt.Errorf("subscribe output track %s: %w", trackName, err))
			break
		}
		wg.Add(1)
		go func(tid uint32, tc *official.TrackConsumer) {
			defer wg.Done()
			defer tc.Cancel()
			for g, gerr := range tc.Groups(jobCtx) {
				if gerr != nil {
					if jobCtx.Err() == nil {
						setOutErr(gerr)
					}
					return
				}
				frame, ferr := g.ReadFrame(jobCtx)
				if ferr != nil || frame == nil || len(frame.Payload) == 0 {
					continue
				}
				if !e.SkipOutputVerify {
					verified, verr := media.VerifySegmentC2PA(jobCtx, frame.Payload)
					if verr != nil {
						setOutErr(fmt.Errorf("remote transcoded segment failed S2PA verification: %w", verr))
						return
					}
					if len(verified) == 0 || !media.HasC2PAAction(verified[0].Manifest, "c2pa.transcoded") {
						setOutErr(errors.New("remote transcoded segment missing c2pa.transcoded assertion"))
						return
					}
					if verified[0].TrackID != tid {
						setOutErr(fmt.Errorf("remote transcoded segment track ID mismatch: got %d want %d", verified[0].TrackID, tid))
						return
					}
					if spec.SourceDID != "" && verified[0].Creator != spec.SourceDID {
						setOutErr(fmt.Errorf("remote transcoded segment creator mismatch: got %q want %q", verified[0].Creator, spec.SourceDID))
						return
					}
				}
				select {
				case out <- Segment{TrackID: tid, Seq: g.Sequence(), Data: frame.Payload}:
				case <-jobCtx.Done():
					return
				}
			}
		}(t.ID, tc)
	}

	wg.Wait()
	// Drain status/pump explicitly on the happy path so errors surface cleanly;
	// deferred cleanup still handles early returns above.
	serr := <-statusErr
	statusErr = nil
	cancelJob()
	perr := <-pumpErr
	pumpErr = nil
	if serr != nil {
		return serr
	}
	if firstOutErr != nil {
		return firstOutErr
	}
	if perr != nil && !errors.Is(perr, context.Canceled) {
		return perr
	}
	return ctx.Err()
}

// resolveTranscoder turns an http(s):// or moqt:// transcoder URL into the
// current MoQ URL (with rotating self-signed certhash) and target transcoder DID.
func (e *MoQEngine) resolveTranscoder(ctx context.Context, raw string) (moqURL, did string, err error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", fmt.Errorf("parse transcoder url %q: %w", raw, err)
	}
	switch u.Scheme {
	case "moqt", "moq", "moql", "moqs":
		if e.TranscoderDID != "" {
			return raw, e.TranscoderDID, nil
		}
		return raw, "did:web:" + u.Hostname(), nil
	case "http", "https":
	default:
		return "", "", fmt.Errorf("unsupported transcoder URL scheme %q (want http, https, or moqt)", u.Scheme)
	}

	u.Path, u.RawQuery = "/xrpc/place.stream.broadcast.getBroadcaster", ""
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", "", err
	}
	var res *http.Response
	if e.HTTPClient != nil {
		res, err = e.HTTPClient.Do(req)
	} else {
		res, err = aqhttp.Do(ctx, req)
	}
	if err != nil {
		return "", "", fmt.Errorf("query transcoder getBroadcaster: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("transcoder getBroadcaster returned %s", res.Status)
	}
	var out placestream.BroadcastGetBroadcaster_Output
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return "", "", fmt.Errorf("decode transcoder getBroadcaster: %w", err)
	}
	if out.MoqURL == nil || *out.MoqURL == "" {
		return "", "", fmt.Errorf("transcoder %s has no MoQ URL advertised", u.Host)
	}
	aud := out.Broadcaster
	if out.Server != nil && *out.Server != "" {
		aud = *out.Server
	}
	if e.TranscoderDID != "" {
		aud = e.TranscoderDID
	}
	return *out.MoqURL, aud, nil
}

func dialMoQ(ctx context.Context, rawURL string, publish, subscribe *official.OriginProducer) (*official.Client, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	certHash := q.Get(spmoq.CertHashParam)
	q.Del(spmoq.CertHashParam)
	u.RawQuery = q.Encode()

	opts := []official.ClientOption{
		official.WithPublishOrigin(publish),
		official.WithSubscribeOrigin(subscribe),
		official.WithReconnect(false),
	}
	if certHash != "" {
		opts = append(opts, official.WithTLSFingerprints(certHash))
	}
	dialCtx, cancel := context.WithTimeout(ctx, moqDialTimeout)
	defer cancel()
	return official.Dial(dialCtx, u.String(), opts...)
}

func waitForBroadcast(ctx context.Context, consumed *official.OriginConsumer, path string) (*official.BroadcastConsumer, error) {
	ann, err := consumed.Announced(official.AnnounceOptions{})
	if err != nil {
		return nil, err
	}
	defer ann.Cancel()
	for {
		a, err := ann.Next(ctx)
		if err != nil {
			return nil, err
		}
		if a == nil {
			return nil, errors.New("announcement stream closed")
		}
		if a.Active() && a.Prefix() == path {
			return consumed.RequestBroadcast(ctx, path)
		}
	}
}

func readFirstTrackFrame(ctx context.Context, tc *official.TrackConsumer) ([]byte, error) {
	for g, err := range tc.Groups(ctx) {
		if err != nil {
			return nil, err
		}
		f, err := g.ReadFrame(ctx)
		if err != nil {
			return nil, err
		}
		if f != nil {
			return f.Payload, nil
		}
	}
	return nil, errors.New("track ended before emitting a frame")
}

func newOriginProducer(cli *config.CLI) *official.OriginProducer {
	var cfg official.OriginConfig
	if cli != nil && cli.MoqCacheMB > 0 {
		capBytes := uint64(cli.MoqCacheMB) << 20
		cfg.CacheCapacityBytes = &capBytes
	}
	return official.NewOriginProducerWithConfig(cfg)
}
