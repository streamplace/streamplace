package cmd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	comatproto "github.com/bluesky-social/indigo/api/atproto"
	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/util"
	"github.com/bluesky-social/indigo/xrpc"
	"github.com/google/uuid"
	glex "github.com/streamplace/glex/runtime"
	urfavecli "github.com/urfave/cli/v3"
	"golang.org/x/sync/errgroup"
	"stream.place/streamplace/pkg/appbsky"
	"stream.place/streamplace/pkg/aqhttp"
	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/blob"
	spcomatproto "stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/crypto/spkey"
	"stream.place/streamplace/pkg/gstinit"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/spaces"
	"stream.place/streamplace/pkg/vod"
	"stream.place/streamplace/test/remote"
)

// createRecord writes a glex record into the given repo via the public
// com.atproto.repo.createRecord XRPC. The repo's own generated comatproto
// types are used (rather than indigo's) so the record's $type survives
// marshalling: indigo's LexiconTypeDecoder only accepts structs with a const
// $type field, which glex-generated records do not have.
func createRecord(ctx context.Context, client *xrpc.Client, collection, repo string, record glex.Record) (string, error) {
	inp := spcomatproto.RepoCreateRecord_Input{
		Collection: collection,
		Repo:       repo,
		Record:     &glex.LexiconTypeDecoder{Val: record},
	}
	out := spcomatproto.RepoCreateRecord_Output{}
	if err := client.Do(ctx, xrpc.Procedure, "application/json", "com.atproto.repo.createRecord", map[string]any{}, inp, &out); err != nil {
		return "", err
	}
	return out.Uri, nil
}

// putRecord writes (creates or replaces) a repo record at an explicit rkey. The
// node keys a user's settings for it by rkey — not by any field in the record —
// so place.stream.server.settings has to live at the node's host, exactly as the
// app writes it.
func putRecord(ctx context.Context, client *xrpc.Client, collection, repo, rkey string, record glex.Record) error {
	inp := spcomatproto.RepoPutRecord_Input{
		Collection: collection,
		Repo:       repo,
		Rkey:       rkey,
		Record:     &glex.LexiconTypeDecoder{Val: record},
	}
	out := spcomatproto.RepoPutRecord_Output{}
	return client.Do(ctx, xrpc.Procedure, "application/json", "com.atproto.repo.putRecord", map[string]any{}, inp, &out)
}

func makeE2eCommand(build *config.BuildFlags) *urfavecli.Command {
	return &urfavecli.Command{
		Name:  "e2e",
		Usage: "start a self-contained e2e test environment with a test account and live stream",
		Flags: []urfavecli.Flag{
			&urfavecli.StringFlag{
				Name:    "dev-env",
				Usage:   "path to js/dev-env/run.mjs",
				Value:   "js/dev-env/run.mjs",
				Sources: urfavecli.EnvVars("SP_DEV_ENV_MJS"),
			},
			&urfavecli.BoolFlag{
				Name:    "upstream-station",
				Usage:   "start an HTTPS upstream station, real atmoq bridge and loopback local node (requires HTTPS hostnames and atmoq on PATH)",
				Sources: urfavecli.EnvVars("SP_E2E_UPSTREAM_STATION"),
			},
			&urfavecli.BoolFlag{
				Name:    "single-station",
				Usage:   "omit the MoQ replication peers and pre-live stream",
				Sources: urfavecli.EnvVars("SP_E2E_SINGLE_STATION"),
			},
			&urfavecli.BoolFlag{
				Name:    "no-peers",
				Usage:   "omit the MoQ replication peer/push nodes while keeping the pre-live stream",
				Sources: urfavecli.EnvVars("SP_E2E_NO_PEERS"),
			},
			&urfavecli.StringFlag{
				Name:    "atmoq-bin",
				Usage:   "path to the released atmoq binary used in upstream mode",
				Value:   "atmoq",
				Sources: urfavecli.EnvVars("SP_E2E_ATMOQ_BIN"),
			},
			// Together these turn on locally trusted HTTPS, so atproto OAuth
			// works end to end; see e2e_https.go.
			&urfavecli.StringFlag{
				Name:    "https-pds-hostname",
				Usage:   "serve the PDS at https://<this>, with account handles under it; it and *.<it> must resolve to 127.0.0.1 (binds 127.0.0.1:443)",
				Sources: urfavecli.EnvVars("SP_E2E_HTTPS_PDS_HOSTNAME"),
			},
			&urfavecli.StringFlag{
				Name:    "https-station-hostname",
				Usage:   "the node's broadcaster host, served at https://<this>, which must resolve to 127.0.0.1",
				Sources: urfavecli.EnvVars("SP_E2E_HTTPS_STATION_HOSTNAME"),
			},
			&urfavecli.StringFlag{
				Name:    "https-plc-hostname",
				Usage:   "serve the local PLC at https://<this>; native clients need a hostname that resolves to 127.0.0.1",
				Value:   e2ePLCHost,
				Sources: urfavecli.EnvVars("SP_E2E_HTTPS_PLC_HOSTNAME"),
			},
			&urfavecli.IntFlag{
				Name:    "https-port",
				Usage:   "port the HTTPS front end listens on; the URLs stay portless, so anything but 443 only works where loopback 443 is redirected to it",
				Value:   443,
				Sources: urfavecli.EnvVars("SP_E2E_HTTPS_PORT"),
			},
			&urfavecli.StringFlag{
				Name:    "app-bundle-id",
				Usage:   "bundle id of the mobile app under test, which the node hands OAuth logins back to (its --app-bundle-id)",
				Sources: urfavecli.EnvVars("SP_E2E_APP_BUNDLE_ID"),
			},
			&urfavecli.StringFlag{
				Name:    "ingest",
				Usage:   "how the harness streams for the test account: whip (loop a fixture over WHIP), fmp4 (loop it through the OBS plugin's fragmented-MP4 ingest) or none (stream nothing; push with STREAM_KEY yourself, e.g. from OBS)",
				Value:   "whip",
				Sources: urfavecli.EnvVars("SP_E2E_INGEST"),
			},
			&urfavecli.StringFlag{
				Name:    "video",
				Usage:   "the test stream's video: h264 (an H.264 fixture) or av1 (test/fixtures/av1-h264-opus.mp4, read from the working directory: an AV1 source track with an H.264 fallback track, both sent over fmp4, the AV1 track alone over whip)",
				Value:   "h264",
				Sources: urfavecli.EnvVars("SP_E2E_VIDEO"),
			},
			&urfavecli.BoolFlag{
				Name:    "no-vod",
				Usage:   "skip importing the test VOD fixture at startup",
				Sources: urfavecli.EnvVars("SP_E2E_NO_VOD"),
			},
		},
		Action: func(ctx context.Context, cmd *urfavecli.Command) error {
			// Canonical form, so they compare equal to the SNI names the
			// TLS front end routes on.
			canon := func(h string) string { return strings.ToLower(strings.TrimSuffix(h, ".")) }
			pdsHost, stationHost := canon(cmd.String("https-pds-hostname")), canon(cmd.String("https-station-hostname"))
			plcHost := canon(cmd.String("https-plc-hostname"))
			if (pdsHost == "") != (stationHost == "") {
				return errors.New("--https-pds-hostname and --https-station-hostname go together")
			}
			if pdsHost != "" && plcHost == "" {
				return errors.New("--https-plc-hostname must not be empty in HTTPS mode")
			}
			ingest := cmd.String("ingest")
			if ingest != "whip" && ingest != "fmp4" && ingest != "none" {
				return fmt.Errorf("--ingest must be whip, fmp4 or none, not %q", ingest)
			}
			if cmd.Bool("upstream-station") && pdsHost == "" {
				return errors.New("--upstream-station requires the HTTPS PDS and station hostnames")
			}
			if cmd.Bool("single-station") && cmd.Bool("upstream-station") {
				return errors.New("--single-station and --upstream-station cannot be combined")
			}
			noVOD := cmd.Bool("no-vod")
			var fixture string
			if ingest != "none" || !noVOD {
				switch video := cmd.String("video"); video {
				case "h264":
					fixture = remote.RemoteFixture("3188c071b354f2e548d7f2d332699758e8e3ab1600280e5b07cb67eedc64f274/BigBuckBunny_1sGOP_240p30_NoBframes.mp4")
				case "av1":
					// Checked in rather than in the remote fixture bucket; the
					// harness runs from the repo root.
					abs, err := filepath.Abs("test/fixtures/av1-h264-opus.mp4")
					if err != nil {
						return err
					}
					if _, err := os.Stat(abs); err != nil {
						return fmt.Errorf("--video av1 streams a fixture from the repo, so run from its root: %w", err)
					}
					fixture = abs
				default:
					return fmt.Errorf("--video must be h264 or av1, not %q", video)
				}
			}
			return runE2E(ctx, cmd.String("dev-env"), pdsHost, stationHost, plcHost, int(cmd.Int("https-port")), cmd.String("app-bundle-id"), ingest, fixture, cmd.Bool("single-station"), cmd.Bool("no-peers"), cmd.Bool("upstream-station"), noVOD, cmd.String("atmoq-bin"))
		},
	}
}

// nodeReadyTimeout bounds how long runE2E waits for the forked node to answer
// /api/healthz. A cold dev node has to run a GStreamer self-test and open its
// databases first, so this is generous — but it is a bound, not forever.
const nodeReadyTimeout = 90 * time.Second

type e2eDevEnv struct {
	PDSURL        string `json:"pds-url"`
	PLCURL        string `json:"plc-url"`
	LexiconPDSURL string `json:"lexicon-pds-url"`
	// Only in HTTPS mode: the account the PDS resolves lexicons from.
	LexiconDID      string `json:"lexicon-did"`
	LexiconPassword string `json:"lexicon-password"`
}

// Harness ports come from below the kernel's ephemeral range (Linux
// 32768-60999, macOS 49152-65535). One picked there and released can't go
// to a listener on :0, which every node opens, or to an outgoing
// connection before the node it was picked for binds it.
const harnessPortMin, harnessPortMax = 20000, 32000

var (
	pickedMu sync.Mutex
	picked   = map[int]bool{}
)

func freePort() (int, error) {
	return pickPort(func(addr string) (io.Closer, error) { return net.Listen("tcp", addr) })
}

func freeUDPPort() (int, error) {
	return pickPort(func(addr string) (io.Closer, error) { return net.ListenPacket("udp", addr) })
}

// pickPort finds a port in the harness range that listen can bind and no
// earlier pick holds.
func pickPort(listen func(addr string) (io.Closer, error)) (int, error) {
	pickedMu.Lock()
	defer pickedMu.Unlock()
	for range 100 {
		port := harnessPortMin + rand.IntN(harnessPortMax-harnessPortMin)
		if picked[port] {
			continue
		}
		l, err := listen(fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			continue
		}
		l.Close() //nolint:errcheck
		picked[port] = true
		return port, nil
	}
	return 0, errors.New("no free port in the harness range")
}

// startNode forks this binary as a Streamplace node on the dev-env's PDS and
// PLC, with extra on top of the configuration every harness node shares.
func startNode(ctx context.Context, self string, env e2eDevEnv, dataDir string, extra []string) (*exec.Cmd, error) {
	nodeCmd := exec.CommandContext(ctx, self)
	nodeCmd.Env = append(e2eNodeEnv(),
		fmt.Sprintf("SP_RELAY_HOST=%s", strings.ReplaceAll(env.PDSURL, "http://", "ws://")),
		fmt.Sprintf("SP_PLC_URL=%s", env.PLCURL),
		fmt.Sprintf("SP_DATA_DIR=%s", dataDir),
		"SP_STREAM_SESSION_TIMEOUT=30s",
		"SP_TRUST_PRIVATE_NETWORK=true",
	)
	nodeCmd.Env = append(nodeCmd.Env, extra...)
	nodeCmd.Stdout = os.Stderr
	nodeCmd.Stderr = os.Stderr
	// Own process group, so cleanup can take the whole tree down at once.
	setNodeProcessGroup(nodeCmd)
	if err := nodeCmd.Start(); err != nil {
		return nil, fmt.Errorf("start node: %w", err)
	}
	return nodeCmd, nil
}

func runE2E(ctx context.Context, devEnvPath, httpsPDSHost, httpsStationHost, httpsPLCHost string, httpsPort int, appBundleID, ingest, fixture string, singleStation, noPeers, upstream, noVOD bool, atmoqBin string) error {
	// Ctrl-C / SIGTERM must unwind through the normal path, or none of the
	// teardown below runs: Go's default handling exits immediately, which left
	// the dev-env node, the forked node and the temp data dir behind.
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Claim the HTTPS listeners first: failing to bind 443 should stop us
	// before anything else has started.
	var tlsEnv *e2eHTTPS
	handleDomain := "test"
	if httpsPDSHost != "" {
		var err error
		tlsEnv, err = newE2EHTTPS(httpsPDSHost, httpsStationHost, httpsPLCHost, httpsPort)
		if err != nil {
			return err
		}
		defer tlsEnv.Close()
		handleDomain = httpsPDSHost
	}

	// Start the Node.js PDS/PLC dev environment.
	devEnvCmd := exec.CommandContext(ctx, "node", devEnvPath)
	if tlsEnv != nil {
		devEnvCmd.Env = append(os.Environ(), tlsEnv.DevEnvEnv()...)
	}
	devEnvCmd.Stderr = os.Stderr
	devEnvStdout, err := devEnvCmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("dev-env stdout pipe: %w", err)
	}
	setNodeProcessGroup(devEnvCmd)
	if err := devEnvCmd.Start(); err != nil {
		return fmt.Errorf("start dev-env: %w", err)
	}
	defer stopE2EProcess(ctx, devEnvCmd, "")

	// The PDS logs JSON to stdout too when LOG_ENABLED is set, so skip lines
	// until the one that carries the URLs.
	var env e2eDevEnv
	scanner := bufio.NewScanner(devEnvStdout)
	for env.PDSURL == "" {
		if !scanner.Scan() {
			return fmt.Errorf("dev-env exited without printing its URLs: %w", scanner.Err())
		}
		log.Log(ctx, "dev-env: "+scanner.Text())
		_ = json.Unmarshal(scanner.Bytes(), &env) //nolint:errcheck // not every line is ours
	}
	go func() {
		for scanner.Scan() {
			log.Log(ctx, "dev-env: "+scanner.Text())
		}
	}()

	// Create a test account on the local PDS.
	uu, err := uuid.NewRandom()
	if err != nil {
		return err
	}
	handle := fmt.Sprintf("sp-%s.%s", uu.String()[:8], handleDomain)
	password := "test"
	out, xrpcc, err := createE2EAccount(ctx, env.PDSURL, handle, password)
	if err != nil {
		return err
	}

	if env.LexiconDID != "" {
		if err := publishLexicons(ctx, env); err != nil {
			return fmt.Errorf("publish lexicons: %w", err)
		}
	}

	// Pick free ports for the node.
	httpPort, err := freePort()
	if err != nil {
		return err
	}
	internalPort, err := freePort()
	if err != nil {
		return err
	}
	rtmpPort, err := freePort()
	if err != nil {
		return err
	}
	moqPort, err := freeUDPPort()
	if err != nil {
		return err
	}
	httpAddr := fmt.Sprintf("127.0.0.1:%d", httpPort)
	broadcasterHost := httpAddr
	if tlsEnv != nil {
		broadcasterHost = httpsStationHost
		pdsURL, err := url.Parse(env.PDSURL)
		if err != nil {
			return fmt.Errorf("parse dev-env pds url: %w", err)
		}
		plcURL, err := url.Parse(env.PLCURL)
		if err != nil {
			return fmt.Errorf("parse dev-env plc url: %w", err)
		}
		tlsEnv.Serve(ctx, pdsURL.Host, plcURL.Host, httpAddr)
	}

	var bridgeURL string
	if upstream {
		bridge, relayURL, err := startE2EBridge(ctx, tlsEnv, env.PDSURL, atmoqBin)
		if err != nil {
			return err
		}
		defer stopE2EProcess(ctx, bridge, "")
		bridgeURL = relayURL
	}

	// Fork ourselves as a Streamplace server node.
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find executable: %w", err)
	}
	dataDir, err := os.MkdirTemp("", "streamplace-e2e-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dataDir) //nolint:errcheck

	// Break the debug-recording sink on purpose: a regular file where the
	// recording tree (debug-recordings/<did>/) belongs makes every
	// DebugRecordingCreate fail — the local-disk shape of a misconfigured or
	// unpaid S3 bucket. The test account has debugRecording enabled below, so
	// every flow runs against a recorder that fails on every attempt: recordings
	// are best-effort and must never stall ingest or block playback. Run the
	// whole suite this way on purpose; that is the regression it covers.
	if err := os.WriteFile(filepath.Join(dataDir, "debug-recordings"), []byte("e2e: recording sink intentionally broken\n"), 0o644); err != nil {
		return fmt.Errorf("break debug-recording sink: %w", err)
	}

	// A third node, fed by push: the first node pushes its streams to it
	// over MoQ (--peers, see docs/moq.md), the way a node beside a
	// streamer's encoder hands off to a server. Its ports are picked now so
	// the first node can be told where it will be; it starts after the
	// first, which retries the push until it is up.
	var pushHTTPPort, pushInternalPort, pushRTMPPort, pushMoqPort int
	var pushAddr string
	wantPeers := !singleStation && !noPeers && !upstream
	if wantPeers {
		pushHTTPPort, err = freePort()
		if err != nil {
			return err
		}
		pushInternalPort, err = freePort()
		if err != nil {
			return err
		}
		pushRTMPPort, err = freePort()
		if err != nil {
			return err
		}
		pushMoqPort, err = freeUDPPort()
		if err != nil {
			return err
		}
		pushAddr = fmt.Sprintf("127.0.0.1:%d", pushHTTPPort)
	}

	nodeEnv := []string{
		fmt.Sprintf("SP_HTTP_ADDR=%s", httpAddr),
		fmt.Sprintf("SP_HTTP_INTERNAL_ADDR=127.0.0.1:%d", internalPort),
		fmt.Sprintf("SP_RTMP_ADDR=127.0.0.1:%d", rtmpPort),
		fmt.Sprintf("SP_MOQ_ADDR=127.0.0.1:%d", moqPort),
		fmt.Sprintf("SP_DEV_ACCOUNT_CREDS=%s=%s", out.Did, password),
		// The account administers the node's branding, which web flows edit
		// through Settings -> Branding.
		fmt.Sprintf("SP_ADMIN_DIDS=%s", out.Did),
		fmt.Sprintf("SP_BROADCASTER_HOST=%s", broadcasterHost),
		fmt.Sprintf("SP_WEBSOCKET_URL=ws://%s", httpAddr),
		fmt.Sprintf("SP_MOQ_URL=moqt://127.0.0.1:%d", moqPort),
		// JIT indexing, like the dev launcher: flows exercise the Syndicate button.
		"SP_INDEX_DEPTH=1",
		"SP_VIEW_COUNT_REPORT_INTERVAL=1s",
	}
	if !upstream {
		// Exercise the account age check on fixture accounts without waiting a day.
		nodeEnv = append(nodeEnv, "SP_FRONT_PAGE_MIN_AGE=1s")
	}
	if pushAddr != "" {
		nodeEnv = append(nodeEnv, "SP_PEERS=http://"+pushAddr)
	}
	if tlsEnv != nil {
		nodeEnv = append(nodeEnv, tlsEnv.NodeEnv()...)
	}
	if appBundleID != "" {
		nodeEnv = append(nodeEnv, "SP_APP_BUNDLE_ID="+appBundleID)
	}
	nodeCmd, err := startNode(ctx, self, env, dataDir, nodeEnv)
	if err != nil {
		return err
	}
	// Kill the node *and* the ingest workers it detaches; the plain
	// Process.Kill that used to be here left those behind.
	defer stopE2EProcess(ctx, nodeCmd, out.Did)
	if err := waitE2EHealth(ctx, fmt.Sprintf("http://%s/api/healthz", httpAddr)); err != nil {
		return fmt.Errorf("station node: %w", err)
	}
	if tlsEnv != nil {
		if err := seedE2ELegacyTarget(ctx, xrpcc, httpAddr, broadcasterHost); err != nil {
			return fmt.Errorf("seed legacy multistream target: %w", err)
		}
	}
	var peerAddr string
	var peerInternalPort int
	if wantPeers {
		stationKey, err := e2eStationKey(ctx, httpAddr)
		if err != nil {
			return fmt.Errorf("station key: %w", err)
		}

		// The second node discovers the stream on the shared firehose and pulls over MoQ.
		peerHTTPPort, err := freePort()
		if err != nil {
			return err
		}
		peerInternalPort, err = freePort()
		if err != nil {
			return err
		}
		peerRTMPPort, err := freePort()
		if err != nil {
			return err
		}
		peerMoqPort, err := freeUDPPort()
		if err != nil {
			return err
		}
		peerAddr = fmt.Sprintf("127.0.0.1:%d", peerHTTPPort)
		peerDataDir, err := os.MkdirTemp("", "streamplace-e2e-peer-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(peerDataDir) //nolint:errcheck
		peerEnv := []string{
			"SP_FRONT_PAGE_MIN_AGE=0",
			fmt.Sprintf("SP_HTTP_ADDR=%s", peerAddr),
			fmt.Sprintf("SP_HTTP_INTERNAL_ADDR=127.0.0.1:%d", peerInternalPort),
			fmt.Sprintf("SP_RTMP_ADDR=127.0.0.1:%d", peerRTMPPort),
			fmt.Sprintf("SP_MOQ_ADDR=127.0.0.1:%d", peerMoqPort),
			fmt.Sprintf("SP_BROADCASTER_HOST=%s", peerAddr),
			// Exercise discovery override without changing the peer's repo DID.
			fmt.Sprintf("SP_ATPROTO_DID=%s", out.Did),
			fmt.Sprintf("SP_WEBSOCKET_URL=ws://%s", peerAddr),
			"SP_SYNDICATE=*",
			"SP_TRUSTED_TRANSCODERS=" + stationKey,
		}
		if tlsEnv != nil {
			peerEnv = append(peerEnv, tlsEnv.TrustEnv()...)
		}
		peerCmd, err := startNode(ctx, self, env, peerDataDir, peerEnv)
		if err != nil {
			return fmt.Errorf("peer: %w", err)
		}
		defer stopE2EProcess(ctx, peerCmd, out.Did)

		// The third node syndicates nothing; only the first node's push feeds it.
		pushDataDir, err := os.MkdirTemp("", "streamplace-e2e-push-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(pushDataDir) //nolint:errcheck
		pushEnv := []string{
			"SP_FRONT_PAGE_MIN_AGE=0",
			fmt.Sprintf("SP_HTTP_ADDR=%s", pushAddr),
			fmt.Sprintf("SP_HTTP_INTERNAL_ADDR=127.0.0.1:%d", pushInternalPort),
			fmt.Sprintf("SP_RTMP_ADDR=127.0.0.1:%d", pushRTMPPort),
			fmt.Sprintf("SP_MOQ_ADDR=127.0.0.1:%d", pushMoqPort),
			fmt.Sprintf("SP_BROADCASTER_HOST=%s", pushAddr),
			fmt.Sprintf("SP_WEBSOCKET_URL=ws://%s", pushAddr),
		}
		if tlsEnv != nil {
			pushEnv = append(pushEnv, tlsEnv.TrustEnv()...)
		}
		pushCmd, err := startNode(ctx, self, env, pushDataDir, pushEnv)
		if err != nil {
			return fmt.Errorf("push node: %w", err)
		}
		defer stopE2EProcess(ctx, pushCmd, out.Did)

		var peersReady errgroup.Group
		peersReady.Go(func() error {
			if err := waitE2EHealth(ctx, "http://"+peerAddr+"/api/healthz"); err != nil {
				return fmt.Errorf("peer: %w", err)
			}
			return nil
		})
		peersReady.Go(func() error {
			if err := waitE2EHealth(ctx, "http://"+pushAddr+"/api/healthz"); err != nil {
				return fmt.Errorf("push node: %w", err)
			}
			return nil
		})
		if err := peersReady.Wait(); err != nil {
			return err
		}
	}

	// Only the local node's own completed OAuth sessions authorize its indexing;
	// do not seed a local session here. Its ingest loop retries until login.
	var local *e2eLocalNode
	var unrelated *e2eUnrelatedAccount
	if upstream {
		local, err = startE2ELocalNode(ctx, self, tlsEnv, env, out.Did, appBundleID, bridgeURL)
		if err != nil {
			return err
		}
		defer local.Close(ctx, out.Did)
		unrelated, err = createE2EUnrelatedAccount(ctx, env.PDSURL, handleDomain)
		if err != nil {
			return err
		}
		if _, err := createRecord(ctx, xrpcc, "app.bsky.graph.follow", out.Did, &appbsky.GraphFollow{
			LexiconTypeID: "app.bsky.graph.follow",
			CreatedAt:     time.Now().UTC().Format(util.ISO8601),
			Subject:       unrelated.did,
		}); err != nil {
			return fmt.Errorf("seed follow to unrelated account: %w", err)
		}
	}

	// Register a stream key for the test account.
	priv, err := registerE2EStreamKey(ctx, xrpcc, out.Did)
	if err != nil {
		return err
	}
	// A second account streams the same fixture but never gets a livestream
	// record, so its stream stays pre-live. The upstream topology only indexes
	// the first account locally, so it has none.
	var preliveOut *comatproto.ServerCreateAccount_Output
	var preliveKey string
	if ingest != "none" && !upstream && !singleStation {
		var preliveClient *xrpc.Client
		preliveOut, preliveClient, err = createE2EAccount(ctx, env.PDSURL, fmt.Sprintf("prelive-%s.%s", uu.String()[:8], handleDomain), password)
		if err != nil {
			return err
		}
		preliveKey, err = registerE2EStreamKey(ctx, preliveClient, preliveOut.Did)
		if err != nil {
			return err
		}
	}
	// Turn debug recording on for the test account, whose sink is broken above:
	// every stream session therefore attempts a recording that fails, which is
	// what makes the whole suite cover "a failed recording must not take the
	// stream down".
	debugRecording := true
	if err := putRecord(ctx, xrpcc, "place.stream.server.settings", out.Did, broadcasterHost, &placestream.ServerSettings{
		LexiconTypeID:  "place.stream.server.settings",
		DebugRecording: &debugRecording,
	}); err != nil {
		return fmt.Errorf("enable debug recording: %w", err)
	}
	// Create a livestream record so the stream shows up in feeds; normally the
	// app does this via place.stream.live.startLivestream when a user goes
	// live. The node keeps lastSeenAt fresh on our behalf via
	// SP_DEV_ACCOUNT_CREDS while segments are ingesting. The upstream topology
	// leaves the main account pre-live: its scenarios publish it themselves.
	now := time.Now().UTC().Format(util.ISO8601)
	if !upstream {
		// startLivestream uploads a frame as the record's thumb; link cards show it.
		var jpg bytes.Buffer
		if err := jpeg.Encode(&jpg, image.NewRGBA(image.Rect(0, 0, 16, 9)), nil); err != nil {
			return fmt.Errorf("encode livestream thumb: %w", err)
		}
		var thumb spcomatproto.RepoUploadBlob_Output
		if err := xrpcc.Do(ctx, xrpc.Procedure, "image/jpeg", "com.atproto.repo.uploadBlob", nil, &jpg, &thumb); err != nil {
			return fmt.Errorf("upload livestream thumb: %w", err)
		}
		livestream := placestream.Livestream{
			LexiconTypeID: "place.stream.livestream",
			CreatedAt:     now,
			LastSeenAt:    &now,
			Title:         "e2e test stream",
			Thumb:         &thumb.Blob,
		}
		if _, err := createRecord(ctx, xrpcc, "place.stream.livestream", out.Did, &livestream); err != nil {
			return fmt.Errorf("create livestream record: %w", err)
		}
	}
	var videoURI string
	if !noVOD {
		// Import the harness fixture into the node's VOD store so video flows have a playable page.
		vodStore, err := blob.NewFileStore(dataDir)
		if err != nil {
			return fmt.Errorf("open vod store: %w", err)
		}
		gstinit.InitGST()
		imported, err := vod.ImportFile(ctx, vodStore, fixture)
		if err != nil {
			return fmt.Errorf("import test video %s: %w", fixture, err)
		}
		source, err := vod.PublishImportTracks(ctx, xrpcc, out.Did, imported)
		if err != nil {
			return fmt.Errorf("publish test video tracks: %w", err)
		}
		video := placestream.Video{
			LexiconTypeID: "place.stream.video",
			CreatedAt:     now,
			Title:         "e2e test video",
			DurationMs:    imported.Probe.DurationMS,
			Source:        placestream.Video_Source{MediaDefs_SourceTracks: source},
		}
		videoURI, err = createRecord(ctx, xrpcc, "place.stream.video", out.Did, &video)
		if err != nil {
			return fmt.Errorf("create video record: %w", err)
		}
	}

	// Give the node a moment to index the key before we start streaming.
	time.Sleep(1 * time.Second)

	// Stream the test fixture in a loop so it outlasts any Maestro test run.
	ingestAddr := httpAddr
	internalAddr := fmt.Sprintf("127.0.0.1:%d", internalPort)
	if local != nil {
		ingestAddr = local.addr
		internalAddr = local.internalAddr
	}
	if ingest == "fmp4" {
		ingestAddr = internalAddr
	}
	g, streamCtx := errgroup.WithContext(ctx)
	g.Go(func() error {
		if ingest == "none" {
			return nil
		}
		return loopE2EIngest(streamCtx, ingest, "http://"+ingestAddr, priv, fixture)
	})
	if preliveKey != "" {
		preliveAddr := httpAddr
		if ingest == "fmp4" {
			preliveAddr = fmt.Sprintf("127.0.0.1:%d", internalPort)
		}
		g.Go(func() error {
			return loopE2EIngest(streamCtx, ingest, "http://"+preliveAddr, preliveKey, fixture)
		})
	}

	// Print the env vars for the workflow to consume, in one write: callers
	// poll for SERVER_URL and then read the whole file. E2E_FIXTURE_MP4 is
	// the local file the ingest loop is streaming, which tests upload through
	// the app to get themselves a playable VOD. PDS_HTTP_URL is the PDS's own
	// plain-HTTP listener, for host-side checks of the records it stores.
	serverAddr := httpAddr
	if local != nil {
		serverAddr = local.addr
	}
	vars := fmt.Sprintf("SERVER_URL=http://%s\nACCOUNT_HANDLE=%s\nACCOUNT_DID=%s\nACCOUNT_PASSWORD=%s\nVIDEO_URI=%s\nE2E_FIXTURE_MP4=%s\nPDS_HTTP_URL=%s\nSTREAM_KEY=%s\n",
		serverAddr, out.Handle, out.Did, password, videoURI, fixture, env.PDSURL, priv)
	if wantPeers {
		vars += fmt.Sprintf("SERVER2_URL=http://%s\nSERVER2_INTERNAL_URL=http://127.0.0.1:%d\nSERVER3_URL=http://%s\n", peerAddr, peerInternalPort, pushAddr)
	}
	pdsKind := os.Getenv("DEV_ENV_PDS")
	if pdsKind == "" {
		pdsKind = "reference"
	}
	vars += fmt.Sprintf("PDS_KIND=%s\nSERVER_INTERNAL_URL=http://%s\n", pdsKind, internalAddr)
	if tlsEnv != nil {
		vars += fmt.Sprintf("PDS_HTTPS_URL=%s\nE2E_PROXY_URL=%s\nE2E_TLS_SPKI=%s\nE2E_TLS_CA=%s\n",
			tlsEnv.PDSURL(), tlsEnv.ProxyURL(), tlsEnv.spki, tlsEnv.caPath)
		if local != nil {
			vars += fmt.Sprintf("E2E_UPSTREAM_STATION=true\nUPSTREAM_STATION_URL=%s\nSTATION_HTTP_URL=http://%s\nATMOQ_RELAY_URL=%s\nE2E_ATMOQ_LOG=%s\nE2E_LOCAL_DATA_DIR=%s\nE2E_STATION_DATA_DIR=%s\nE2E_LOCAL_PDS_AUDIT=%s\nUNRELATED_ACCOUNT_DID=%s\nUNRELATED_ACCOUNT_HANDLE=%s\nUNRELATED_ACCESS_JWT=%s\nE2E_PDS_INTERNAL_URL=%s\nE2E_PLC_URL=%s\n",
				tlsEnv.StationURL(), httpAddr, bridgeURL, filepath.Join(tlsEnv.dir, "atmoq.log"), local.dataDir, dataDir, tlsEnv.auditPath, unrelated.did, unrelated.handle, unrelated.accessJWT, env.PDSURL, env.PLCURL)
		} else {
			vars += fmt.Sprintf("SERVER_HTTPS_URL=%s\nE2E_STATION_DATA_DIR=%s\n", tlsEnv.StationURL(), dataDir)
			if appBundleID != "" {
				requestURI, err := tlsEnv.qrLoginPAR(ctx)
				if err != nil {
					return fmt.Errorf("prepare e2e QR authorization request: %w", err)
				}
				vars += fmt.Sprintf("E2E_QR_REQUEST_URI=%s\n", requestURI)
			}
		}
	}
	if preliveOut != nil {
		vars += fmt.Sprintf("PRELIVE_ACCOUNT_DID=%s\nPRELIVE_ACCOUNT_HANDLE=%s\nPRELIVE_ACCOUNT_PASSWORD=%s\n", preliveOut.Did, preliveOut.Handle, password)
	}
	fmt.Print(vars)
	if local != nil {
		go local.Control(ctx, out.Did)
	}

	<-ctx.Done()
	return g.Wait()
}

// createE2EAccount creates a PDS account and returns a client signed in as it.
func createE2EAccount(ctx context.Context, pdsURL, handle, password string) (*comatproto.ServerCreateAccount_Output, *xrpc.Client, error) {
	email := handle + "@example.com"
	client := &xrpc.Client{Host: pdsURL, Client: &aqhttp.TrustedClient}
	out, err := comatproto.ServerCreateAccount(ctx, client, &comatproto.ServerCreateAccount_Input{
		Handle:   handle,
		Email:    &email,
		Password: &password,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("create account: %w", err)
	}
	session, err := comatproto.ServerCreateSession(ctx, client, &comatproto.ServerCreateSession_Input{
		Identifier: out.Handle,
		Password:   password,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("create session: %w", err)
	}
	client.Auth = &xrpc.AuthInfo{
		Did:        out.Did,
		AccessJwt:  session.AccessJwt,
		RefreshJwt: session.RefreshJwt,
		Handle:     out.Handle,
	}
	return out, client, nil
}

// registerE2EStreamKey publishes a new stream key for did and returns its private half.
func registerE2EStreamKey(ctx context.Context, client *xrpc.Client, did string) (string, error) {
	priv, pub, err := spkey.GenerateStreamKeyForDID(did)
	if err != nil {
		return "", fmt.Errorf("generate stream key: %w", err)
	}
	createdBy := "e2e"
	streamKey := placestream.Key{
		SigningKey: pub.DIDKey(),
		CreatedAt:  time.Now().Format(util.ISO8601),
		CreatedBy:  &createdBy,
	}
	if _, err := createRecord(ctx, client, "place.stream.key", did, &streamKey); err != nil {
		return "", fmt.Errorf("register stream key: %w", err)
	}
	return priv, nil
}

// loopE2EIngest streams the fixture into endpoint until ctx ends, restarting
// it whenever it stops so it outlasts any test run.
func loopE2EIngest(ctx context.Context, ingest, endpoint, streamKey, fixture string) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		default:
		}
		var err error
		if ingest == "fmp4" {
			err = pushFMP4(ctx, endpoint, streamKey, fixture)
		} else {
			whip := &WHIPClient{
				StreamKey: streamKey,
				File:      fixture,
				Endpoint:  endpoint,
				Count:     1,
			}
			err = whip.WHIP(ctx)
		}
		if ctx.Err() == nil {
			log.Log(ctx, "test stream ended, restarting", "ingest", ingest, "err", err)
		}
		// Brief pause between restarts so we don't spin on errors.
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// publishLexicons writes this build's lexicons, OAuth permission sets
// included, into the dev-env lexicon authority account: the local version of
// what the account behind _lexicon.stream.place holds in production. The PDS
// resolves `include:place.stream.authFull` from it when the app logs in.
func publishLexicons(ctx context.Context, env e2eDevEnv) error {
	pdsURL := env.LexiconPDSURL
	if pdsURL == "" {
		pdsURL = env.PDSURL
	}
	xrpcc := &xrpc.Client{Host: pdsURL, Client: &aqhttp.TrustedClient}
	session, err := comatproto.ServerCreateSession(ctx, xrpcc, &comatproto.ServerCreateSession_Input{
		Identifier: env.LexiconDID,
		Password:   env.LexiconPassword,
	})
	if err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	xrpcc.Auth = &xrpc.AuthInfo{Did: session.Did, AccessJwt: session.AccessJwt, RefreshJwt: session.RefreshJwt}
	lexs, err := atproto.PublishedLexicons(ctx)
	if err != nil {
		return err
	}
	documents, err := spaces.LexiconOverlay()
	if err != nil {
		return err
	}
	for _, lex := range lexs {
		if _, replaced := documents[lex.ID]; replaced {
			continue
		}
		raw, err := json.Marshal(lex)
		if err != nil {
			return fmt.Errorf("marshal %s: %w", lex.ID, err)
		}
		documents[lex.ID] = raw
	}
	for nsid, raw := range documents {
		var record map[string]json.RawMessage
		if err := json.Unmarshal(raw, &record); err != nil {
			return fmt.Errorf("decode %s: %w", nsid, err)
		}
		record["$type"] = json.RawMessage(`"com.atproto.lexicon.schema"`)
		inp := map[string]any{
			"collection": "com.atproto.lexicon.schema",
			"repo":       session.Did,
			"rkey":       nsid,
			"record":     record,
		}
		var out spcomatproto.RepoCreateRecord_Output
		if err := xrpcc.Do(ctx, xrpc.Procedure, "application/json", "com.atproto.repo.createRecord", map[string]any{}, inp, &out); err != nil {
			return fmt.Errorf("%s: %w", nsid, err)
		}
	}
	return nil
}

func seedE2ELegacyTarget(ctx context.Context, pds *xrpc.Client, httpAddr, broadcasterHost string) error {
	const method = "place.stream.multistream.createTarget"
	var auth struct {
		Token string `json:"token"`
	}
	if err := pds.Do(ctx, xrpc.Query, "", "com.atproto.server.getServiceAuth", map[string]any{
		"aud": "did:web:" + broadcasterHost,
		"lxm": method,
	}, nil, &auth); err != nil {
		return fmt.Errorf("get service auth: %w", err)
	}
	node := &xrpc.Client{
		Host:   "http://" + httpAddr,
		Client: &aqhttp.TrustedClient,
		Auth:   &xrpc.AuthInfo{AccessJwt: auth.Token},
	}
	name := "e2e legacy target"
	record := placestream.MultistreamTarget{
		LexiconTypeID: "place.stream.multistream.target",
		Url:           "rtmp://127.0.0.1:9/live/e2e-legacy",
		Name:          &name,
		Active:        false,
		CreatedAt:     time.Now().UTC().Format(util.ISO8601),
	}
	inp := &placestream.MultistreamCreateTarget_Input{MultistreamTarget: record}
	var out placestream.MultistreamDefs_TargetView
	if err := node.Do(ctx, xrpc.Procedure, "application/json", method, nil, inp, &out); err != nil {
		return fmt.Errorf("create target with service auth: %w", err)
	}
	return nil
}

// e2eStationKey returns the did:key the node at httpAddr signs transcodes with,
// as a bare did:key because the harness's nodes serve plain HTTP.
func e2eStationKey(ctx context.Context, httpAddr string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://%s/.well-known/did.json", httpAddr), nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close() //nolint:errcheck
	var doc struct {
		VerificationMethod []struct {
			PublicKeyMultibase string `json:"publicKeyMultibase"`
		} `json:"verificationMethod"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return "", fmt.Errorf("decode did.json: %w", err)
	}
	if len(doc.VerificationMethod) == 0 {
		return "", fmt.Errorf("did.json publishes no key")
	}
	pub, err := atcrypto.ParsePublicMultibase(doc.VerificationMethod[0].PublicKeyMultibase)
	if err != nil {
		return "", err
	}
	return pub.DIDKey(), nil
}
