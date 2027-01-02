package config

import (
	"context"
	"crypto/rsa"
	"crypto/subtle"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"math/rand/v2"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/lestrrat-go/jwx/v2/jwk"
	"github.com/livepeer/go-livepeer/cmd/livepeer/starter"
	"github.com/lmittmann/tint"
	slogGorm "github.com/orandin/slog-gorm"
	urfavecli "github.com/urfave/cli/v3"
	"stream.place/streamplace/pkg/access"
	"stream.place/streamplace/pkg/aqtime"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/crypto/aqpub"
	"stream.place/streamplace/pkg/integrations/discord/discordtypes"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/moderation"
	placestream "stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/renditions"
	"stream.place/streamplace/pkg/s3"
)

const SPDataDir = "$SP_DATA_DIR"
const SegmentsDir = "segments"
const ThumbnailsDir = "thumbnails"

type BuildFlags struct {
	Version   string
	BuildTime int64
	UUID      string
}

func (b BuildFlags) BuildTimeStr() string {
	ts := time.Unix(b.BuildTime, 0)
	return ts.UTC().Format(time.RFC3339)
}

func (b BuildFlags) BuildTimeStrExpo() string {
	ts := time.Unix(b.BuildTime, 0)
	return ts.UTC().Format("2006-01-02T15:04:05.000Z")
}

const (
	RoleFull       = "full"
	RoleTranscoder = "transcoder"
)

type CLI struct {
	AdminAccount               string
	Build                      *BuildFlags
	DataDir                    string
	DBURL                      string
	DBMaxOpenConns             int
	LocalDBURL                 string
	EthAccountAddr             string
	EthKeystorePath            string
	EthPassword                string
	FirebaseServiceAccount     string
	FirebaseServiceAccountFile string
	GitLabURL                  string
	HTTPAddr                   string
	HTTPInternalAddr           string
	HTTPSAddr                  string
	RTMPAddr                   string
	RTMPSAddr                  string
	RTMPSAddonAddr             string
	Secure                     bool
	NoMist                     bool
	DuplicateMistTest          bool
	IsolatedIngest             bool
	MistAdminPort              int
	MistHTTPPort               int
	MistRTMPPort               int
	SigningKeyPath             string
	TAURL                      string
	TLSCertPath                string
	TLSKeyPath                 string
	// ACME enables automatic TLS certificates from an ACME CA (Let\'s Encrypt)
	// stored in statedb; see pkg/acme.
	ACME                        bool
	ACMEEmail                   string
	ACMECA                      string
	ACMEDomains                 []string
	ACMEKeyType                 string
	PKCS11ModulePath            string
	PKCS11Pin                   string
	PKCS11TokenSlot             string
	PKCS11TokenLabel            string
	PKCS11TokenSerial           string
	PKCS11KeypairLabel          string
	PKCS11KeypairID             string
	StreamerName                string
	RelayHost                   string
	UpstreamStation             string
	Debug                       map[string]map[string]int
	AllowedStreams              []string
	WideOpen                    bool
	Peers                       []string
	Redirects                   map[string]string
	TestStream                  bool
	FrontendProxy               string
	Frontend                    string
	PublicOAuth                 bool
	AppBundleID                 string
	NoFirehose                  bool
	PrintChat                   bool
	Color                       string
	LivepeerGatewayURL          string
	TranscodeRenditions         string
	TranscodeBackend            string
	TranscodeLive               bool
	TranscodeVOD                bool
	TranscodeConcurrency        int
	Role                        string
	TranscoderURLs              []string
	TranscodeAllowedCallers     []string
	TranscodeAutonomous         bool
	LivepeerGateway             bool
	WHIPTest                    string
	Thumbnail                   bool
	ExternalSigning             bool
	RTMPServerAddon             string
	DeprecatedIngestHosts       []string
	TracingEndpoint             string
	BroadcasterHost             string
	XXDeprecatedPublicHost      string
	ServerHost                  string
	RateLimitPerSecond          int
	RateLimitBurst              int
	RateLimitWebsocket          int
	JWK                         jwk.Key
	AccessJWK                   jwk.Key
	ServiceAuthKey              jwk.Key
	dataDirFlags                []*string
	DiscordWebhooks             []*discordtypes.Webhook
	AppleTeamID                 string
	AndroidCertFingerprint      string
	Labelers                    []string
	FrontPageMinAge             time.Duration
	AtprotoDID                  string
	LivepeerHelp                bool
	PLCURL                      string
	ContentFilters              *ContentFilters
	ModerationDir               string
	DefaultRecommendedStreamers []string
	SQLLogging                  bool
	SentryDSN                   string
	LivepeerDebug               bool
	Tickets                     []string
	IrohTopic                   string
	DID                         string
	DisableIrohRelay            bool
	DevAccountCreds             map[string]string
	StreamSessionTimeout        time.Duration
	LegacySegmentCleaner        bool
	SegmentArchiveRetention     time.Duration
	ChatMessageRetention        time.Duration
	Captions                    bool
	CaptionsCPUBudget           float64
	CaptionsModelDir            string
	CaptionsMasterDelay         time.Duration
	Replicators                 []string
	WebsocketURL                string
	MoqAddr                     string
	MoqURL                      string
	MoqMaxTracks                int
	MoqMaxGroupMB               int
	MoqCacheMB                  int
	BehindHTTPSProxy            bool
	ProxySecret                 string
	SegmentDebugDir             string
	AdminDIDs                   []string
	// Access is the node's role-based access controller, installed at boot.
	Access access.Manager
	// AccessPolicy seeds initial modes per role (--access-policy).
	AccessPolicy               map[string]string
	Syndicate                  []string
	TrustedTranscoders         []string
	PullDerivedTracks          bool
	PlayerTelemetry            bool
	Ingests                    *placestream.IngestGetIngestUrls_Output
	S3Endpoint                 string
	S3Bucket                   string
	S3AccessKeyID              string
	S3SecretAccessKey          string
	S3Region                   string
	VODMoQ                     bool
	VODCDNURL                  string
	VODCDNProvider             string
	BunnyTokenAuthKey          string
	BunnyPullZone              string
	BunnyLogStorageZone        string
	BunnyLogStorageEndpoint    string
	BunnyLogStorageKey         string
	CDNLogIngestInterval       time.Duration
	LiveCDNURL                 string
	LiveCDNProvider            string
	LiveBunnyTokenAuthKey      string
	LiveCDNTokenTTL            time.Duration
	DisableSyndication         bool
	MuxlInitialMemoryMB        int
	MuxlMaxMemoryMB            int
	GamesAPIURL                string
	GamesAPIClientKey          string
	GamesAPIClientSecret       string
	TypeaheadURL               string
	BetaInviteDID              string
	ViewLogFlushInterval       time.Duration
	ViewCountAggregateInterval time.Duration
	ViewCountReportInterval    time.Duration
	ViewCountAggregateLag      time.Duration
	VODConcurrency             int
	MaximumLiveBitrate         int
	SweepConcurrency           int
	SweepInterval              time.Duration
	SweepBootDelay             time.Duration
	DeepenRate                 int
	IndexDepth                 int
	FirehoseReplayWindow       time.Duration
	IndexDBConnections         int
}

// DefaultSweepInterval is how often the atproto sweep re-runs when
// --sweep-interval is unset.
//
// The sweep refreshes the directory identity and asks the host for a single
// getLatestCommit on an up-to-date repo. Six hours means each indexed account
// is checked about four times a day; shorter intervals increase directory,
// DNS and PDS traffic proportionally.
//
// The same pass re-resolves each repo's identity from the directory, so a
// handle or PDS that changed unseen -- or a handle recorded as broken
// ("handle.invalid") that its owner has since fixed -- is picked up when the
// next sweep reaches that account.
const DefaultSweepInterval = 6 * time.Hour

// DefaultChatMessageRetention is how much chat history a node serves when
// --chat-message-retention is unset.
//
// Chat is a live conversation, not an archive: viewers who arrive the next day
// should land on an empty chat rather than a wall of stale messages. A day is
// long enough that a viewer rejoining the same day still sees what was said,
// and short enough that the backlog stays a conversation. The rows themselves
// stay in the index; this only bounds what the websocket backlog hands out.
const DefaultChatMessageRetention = 24 * time.Hour

// DefaultSweepConcurrency is how many PDS hosts the atproto backfill sweep
// works on at once when --sweep-concurrency is unset or zero.
//
// The sweep shards its work by host and gives each host one worker, so this
// bounds remote servers rather than repos: 32 of them is a few hundred requests
// per second spread across the whole network, and no more than one walk (5-7
// requests per second) against any single PDS.
const DefaultSweepConcurrency = 32

// DefaultDeepenRate is how many history windows a node walks per minute when
// --deepen-rate is unset.
//
// History acquisition is the one part of the sync engine nothing waits for: a
// repo's recent records are indexed by its shallow sync in seconds, and
// everything older is a background trickle. Running it flat out is what a node
// does exactly once -- at boot, where it replays years of every account's chat
// as fast as the network allows and buries the reconciliation the node actually
// serves from. So it is paced instead: 60 windows a minute is one window a
// second across the whole node, which a fresh 20k-repo index's full history
// (four to five windows a repo, 100k of them) trickles in over roughly a day.
// Deliberately: nothing is waiting for it. 0 removes the cap entirely, which is
// what an operator uses to rush an initial build in place; negative means this
// default.
const DefaultDeepenRate = 60

// DefaultFirehoseReplayWindow is how stale a stored relay cursor may be before
// this node stops trying to replay from it and tails the live edge instead.
//
// The firehose is a latency optimization, not the sync engine: the sweep's head
// check asks every repo's host one question and repairs the ones that have
// drifted, so a gap of hours costs a few thousand cheap requests spread across
// hundreds of hosts. Replaying that same gap costs the relay a full-rate flood
// of every commit on the network -- including the overwhelming majority from
// repos this node has never heard of -- which is how a two-hour-old cursor once
// buried a node under millions of queued events. Fifteen minutes is long enough
// to cover an ordinary restart or deploy, where replay genuinely is the cheaper
// answer, and short enough that anything worse is handed to the mechanism built
// for it. 0 disables the cap and always replays from the stored cursor.
const DefaultFirehoseReplayWindow = 15 * time.Minute

// DefaultIndexDBConnections is how many sqlite connections the index database
// pool holds. See --index-db-connections; 1 is the fallback to the historical
// single-connection arrangement.
const DefaultIndexDBConnections = 8

// DefaultSweepBootDelay is how long a warm-index boot holds its first sweep
// (and the deepener's first scan). An ordinary upgrade-restart's gap is healed
// by the firehose replaying from the stored cursor, so the boot sweep is
// insurance, not repair -- it only needs to wait out the restart churn itself:
// streams reconnecting, the replay catching up, caches warming. Two minutes
// does that. Deliberately NOT longer: with deepening rate-capped and sweep
// passes reduced to checks and repairs, the pass is either harmless -- in
// which case it may as well run while the operator who just deployed is still
// watching the graphs -- or it is a problem, and a longer delay only schedules
// the problem for the moment they have stopped looking. A fresh index sweeps
// immediately regardless, and a cursor too stale to replay kicks its own
// sweep, so the cases that genuinely need boot-time sweeping keep it.
const DefaultSweepBootDelay = 2 * time.Minute

// ContentFilters represents the content filtering configuration
type ContentFilters struct {
	ContentWarnings struct {
		Enabled         bool     `json:"enabled"`
		BlockedWarnings []string `json:"blocked_warnings"`
	} `json:"content_warnings"`
	DistributionPolicy struct {
		Enabled bool `json:"enabled"`
	} `json:"distribution_policy"`
}

const (
	ReplicatorWebsocket string = "websocket"
	ReplicatorIroh      string = "iroh"
)

// DefaultTrustedTranscoder is where nodes take transcodes from unless overridden.
const DefaultTrustedTranscoder = "did:web:stream.place"

var LivepeerFlagSet *flag.FlagSet
var LivepeerConfig starter.LivepeerConfig

func (cli *CLI) NewCommand(name string) *urfavecli.Command {
	cmd := &urfavecli.Command{
		Name:  name,
		Usage: "streamplace server",
		Flags: []urfavecli.Flag{
			&urfavecli.StringFlag{
				Name:        "data-dir",
				Usage:       "directory for keeping all streamplace data",
				Value:       DefaultDataDir(),
				Destination: &cli.DataDir,
				Sources:     urfavecli.EnvVars("SP_DATA_DIR"),
			},
			&urfavecli.StringFlag{
				Name:        "http-addr",
				Usage:       "Public HTTP address",
				Value:       ":38080",
				Destination: &cli.HTTPAddr,
				Sources:     urfavecli.EnvVars("SP_HTTP_ADDR"),
			},
			&urfavecli.StringFlag{
				Name:        "http-internal-addr",
				Usage:       "Private, admin-only HTTP address",
				Value:       "127.0.0.1:39090",
				Destination: &cli.HTTPInternalAddr,
				Sources:     urfavecli.EnvVars("SP_HTTP_INTERNAL_ADDR"),
			},
			&urfavecli.StringFlag{
				Name:        "https-addr",
				Usage:       "Public HTTPS address",
				Value:       ":38443",
				Destination: &cli.HTTPSAddr,
				Sources:     urfavecli.EnvVars("SP_HTTPS_ADDR"),
			},
			&urfavecli.BoolFlag{
				Name:        "secure",
				Usage:       "Run with HTTPS. Required for WebRTC output",
				Value:       false,
				Destination: &cli.Secure,
				Sources:     urfavecli.EnvVars("SP_SECURE"),
			},
			&urfavecli.BoolFlag{
				Name:        "isolated-ingest",
				Usage:       "Run each MKV/RTMP-push ingest in an isolated worker subprocess (fault isolation)",
				Value:       true,
				Destination: &cli.IsolatedIngest,
				Sources:     urfavecli.EnvVars("SP_ISOLATED_INGEST"),
			},
			&urfavecli.BoolFlag{
				Name:        "duplicate-mist-test",
				Usage:       "Shadow-test the native RTMP ingest in an isolated process while forwarding RTMPS to Mist (never publishes shadow output)",
				Destination: &cli.DuplicateMistTest,
				Sources:     urfavecli.EnvVars("SP_DUPLICATE_MIST_TEST"),
			},
			&urfavecli.StringFlag{
				Name:        "tls-cert",
				Usage:       fmt.Sprintf(`Path to TLS certificate (default: "%s")`, filepath.Join(SPDataDir, "tls", "tls.crt")),
				Destination: &cli.TLSCertPath,
				Value:       filepath.Join(SPDataDir, "tls", "tls.crt"),
				Sources:     urfavecli.EnvVars("SP_TLS_CERT"),
			},
			&urfavecli.StringFlag{
				Name:        "tls-key",
				Usage:       fmt.Sprintf(`Path to TLS key (default: "%s")`, filepath.Join(SPDataDir, "tls", "tls.key")),
				Destination: &cli.TLSKeyPath,
				Value:       filepath.Join(SPDataDir, "tls", "tls.key"),
				Sources:     urfavecli.EnvVars("SP_TLS_KEY"),
			},
			&urfavecli.BoolFlag{
				Name:        "acme",
				Usage:       "With --secure, obtain and renew the node's TLS certificates automatically from an ACME CA (Let's Encrypt by default) instead of reading --tls-cert/--tls-key. Certificates are kept in the state database so every node in a station shares them. The CA must be able to reach this node on port 80 (HTTP-01) or 443 (TLS-ALPN-01) at --broadcaster-host and --server-host. Using this means you agree to the CA's terms of service.",
				Value:       false,
				Destination: &cli.ACME,
				Sources:     urfavecli.EnvVars("SP_ACME"),
			},
			&urfavecli.StringFlag{
				Name:        "acme-email",
				Usage:       "Contact email registered with the ACME CA (expiry warnings, account recovery)",
				Destination: &cli.ACMEEmail,
				Sources:     urfavecli.EnvVars("SP_ACME_EMAIL"),
			},
			&urfavecli.StringFlag{
				Name:        "acme-ca",
				Usage:       `ACME directory URL, or "letsencrypt" / "letsencrypt-staging" (default: letsencrypt)`,
				Destination: &cli.ACMECA,
				Sources:     urfavecli.EnvVars("SP_ACME_CA"),
			},
			&urfavecli.StringFlag{
				Name:  "acme-domains",
				Usage: `comma-separated extra hostnames to hold certificates for, on top of --broadcaster-host and --server-host (default: "")`,
				Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
					if s == "" {
						return nil
					}
					cli.ACMEDomains = strings.Split(s, ",")
					return nil
				},
				Sources: urfavecli.EnvVars("SP_ACME_DOMAINS"),
			},
			&urfavecli.StringFlag{
				Name:        "acme-key-type",
				Usage:       `Private key type for ACME certificates: "p384" or "rsa4096" (default: p384)`,
				Value:       "p384",
				Destination: &cli.ACMEKeyType,
				Sources:     urfavecli.EnvVars("SP_ACME_KEY_TYPE"),
			},
			&urfavecli.StringFlag{
				Name:        "signing-key",
				Usage:       "Path to signing key for pushing OTA updates to the app",
				Destination: &cli.SigningKeyPath,
				Sources:     urfavecli.EnvVars("SP_SIGNING_KEY"),
			},
			&urfavecli.StringFlag{
				Name:        "db-url",
				Usage:       "URL of the database to use for storing private streamplace state",
				Value:       "sqlite://$SP_DATA_DIR/state.sqlite",
				Destination: &cli.DBURL,
				Sources:     urfavecli.EnvVars("SP_DB_URL"),
			},
			&urfavecli.IntFlag{
				Name:        "db-max-open-conns",
				Usage:       "most connections this node holds to a Postgres state database (one of them is the advisory-lock connection); requests wait for a free one rather than opening more. Size it so nodes × this stays under the server's max_connections. Ignored for sqlite",
				Value:       30,
				Destination: &cli.DBMaxOpenConns,
				Sources:     urfavecli.EnvVars("SP_DB_MAX_OPEN_CONNS"),
			},
			&urfavecli.StringFlag{
				Name:        "admin-account",
				Usage:       "ethereum account that administrates this streamplace node",
				Destination: &cli.AdminAccount,
				Sources:     urfavecli.EnvVars("SP_ADMIN_ACCOUNT"),
			},
			&urfavecli.StringFlag{
				Name:        "firebase-service-account",
				Usage:       "Base64-encoded JSON string of a firebase service account key",
				Destination: &cli.FirebaseServiceAccount,
				Sources:     urfavecli.EnvVars("SP_FIREBASE_SERVICE_ACCOUNT"),
			},
			&urfavecli.StringFlag{
				Name:        "firebase-service-account-file",
				Usage:       "Path to a JSON file containing a firebase service account key",
				Destination: &cli.FirebaseServiceAccountFile,
				Sources:     urfavecli.EnvVars("SP_FIREBASE_SERVICE_ACCOUNT_FILE"),
			},
			&urfavecli.StringFlag{
				Name:        "gitlab-url",
				Usage:       "gitlab url for generating download links",
				Value:       "https://git.stream.place/api/v4/projects/1",
				Destination: &cli.GitLabURL,
				Sources:     urfavecli.EnvVars("SP_GITLAB_URL"),
			},
			&urfavecli.StringFlag{
				Name:        "eth-keystore-path",
				Usage:       fmt.Sprintf(`path to ethereum keystore (default: "%s")`, filepath.Join(SPDataDir, "keystore")),
				Destination: &cli.EthKeystorePath,
				Value:       filepath.Join(SPDataDir, "keystore"),
				Sources:     urfavecli.EnvVars("SP_ETH_KEYSTORE_PATH"),
			},
			&urfavecli.StringFlag{
				Name:        "eth-account-addr",
				Usage:       "ethereum account address to use (if keystore contains more than one)",
				Destination: &cli.EthAccountAddr,
				Sources:     urfavecli.EnvVars("SP_ETH_ACCOUNT_ADDR"),
			},
			&urfavecli.StringFlag{
				Name:        "eth-password",
				Usage:       "password for encrypting keystore",
				Destination: &cli.EthPassword,
				Sources:     urfavecli.EnvVars("SP_ETH_PASSWORD"),
			},
			&urfavecli.StringFlag{
				Name:        "ta-url",
				Usage:       "timestamp authority server for signing",
				Value:       "http://timestamp.digicert.com",
				Destination: &cli.TAURL,
				Sources:     urfavecli.EnvVars("SP_TA_URL"),
			},
			&urfavecli.StringFlag{
				Name:        "pkcs11-module-path",
				Usage:       "path to a PKCS11 module for HSM signing, for example /usr/lib/x86_64-linux-gnu/opensc-pkcs11.so",
				Destination: &cli.PKCS11ModulePath,
				Sources:     urfavecli.EnvVars("SP_PKCS11_MODULE_PATH"),
			},
			&urfavecli.StringFlag{
				Name:        "pkcs11-pin",
				Usage:       "PIN for logging into PKCS11 token. if not provided, will be prompted interactively",
				Destination: &cli.PKCS11Pin,
				Sources:     urfavecli.EnvVars("SP_PKCS11_PIN"),
			},
			&urfavecli.StringFlag{
				Name:        "pkcs11-token-slot",
				Usage:       "slot number of PKCS11 token (only use one of slot, label, or serial)",
				Destination: &cli.PKCS11TokenSlot,
				Sources:     urfavecli.EnvVars("SP_PKCS11_TOKEN_SLOT"),
			},
			&urfavecli.StringFlag{
				Name:        "pkcs11-token-label",
				Usage:       "label of PKCS11 token (only use one of slot, label, or serial)",
				Destination: &cli.PKCS11TokenLabel,
				Sources:     urfavecli.EnvVars("SP_PKCS11_TOKEN_LABEL"),
			},
			&urfavecli.StringFlag{
				Name:        "pkcs11-token-serial",
				Usage:       "serial number of PKCS11 token (only use one of slot, label, or serial)",
				Destination: &cli.PKCS11TokenSerial,
				Sources:     urfavecli.EnvVars("SP_PKCS11_TOKEN_SERIAL"),
			},
			&urfavecli.StringFlag{
				Name:        "pkcs11-keypair-label",
				Usage:       "label of signing keypair on PKCS11 token",
				Destination: &cli.PKCS11KeypairLabel,
				Sources:     urfavecli.EnvVars("SP_PKCS11_KEYPAIR_LABEL"),
			},
			&urfavecli.StringFlag{
				Name:        "pkcs11-keypair-id",
				Usage:       "id of signing keypair on PKCS11 token",
				Destination: &cli.PKCS11KeypairID,
				Sources:     urfavecli.EnvVars("SP_PKCS11_KEYPAIR_ID"),
			},
			&urfavecli.StringFlag{
				Name:        "app-bundle-id",
				Usage:       "bundle id of an app that we facilitate oauth login for",
				Destination: &cli.AppBundleID,
				Sources:     urfavecli.EnvVars("SP_APP_BUNDLE_ID"),
			},
			&urfavecli.StringFlag{
				Name:        "streamer-name",
				Usage:       "name of the person streaming from this streamplace node",
				Destination: &cli.StreamerName,
				Sources:     urfavecli.EnvVars("SP_STREAMER_NAME"),
			},
			&urfavecli.StringFlag{
				Name:        "dev-frontend-proxy",
				Usage:       "(FOR DEVELOPMENT ONLY) proxy frontend requests to this address instead of using the bundled frontend",
				Destination: &cli.FrontendProxy,
				Sources:     urfavecli.EnvVars("SP_DEV_FRONTEND_PROXY"),
				Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
					if s == "false" {
						cli.FrontendProxy = ""
						return nil
					}
					cli.FrontendProxy = s
					return nil
				},
			},
			&urfavecli.StringFlag{
				Name:        "frontend",
				Usage:       "which bundled frontend to serve: 'app' (legacy Expo) or 'web' (Vite)",
				Value:       "app",
				Destination: &cli.Frontend,
				Sources:     urfavecli.EnvVars("SP_FRONTEND"),
			},
			&urfavecli.BoolFlag{
				Name:        "dev-public-oauth",
				Usage:       "(FOR DEVELOPMENT ONLY) enable public oauth login for http://127.0.0.1 development",
				Value:       false,
				Destination: &cli.PublicOAuth,
				Sources:     urfavecli.EnvVars("SP_DEV_PUBLIC_OAUTH"),
			},
			&urfavecli.StringFlag{
				Name:        "livepeer-gateway-url",
				Usage:       "URL of the Livepeer Gateway to use for transcoding",
				Destination: &cli.LivepeerGatewayURL,
				Sources:     urfavecli.EnvVars("SP_LIVEPEER_GATEWAY_URL"),
			},
			&urfavecli.StringFlag{
				Name:        "transcode-renditions",
				Usage:       "the renditions to transcode, comma-separated names from the ladder (1080p,720p,360p,240p,160p); only those smaller than the source are made. Default: runtime transcodeLadder branding key or high-quality AV1 ladder",
				Destination: &cli.TranscodeRenditions,
				Sources:     urfavecli.EnvVars("SP_TRANSCODE_RENDITIONS"),
			},
			&urfavecli.StringFlag{
				Name:        "transcode-backend",
				Usage:       "transcoding backend: auto (empty), gstreamer, or livepeer",
				Value:       "",
				Destination: &cli.TranscodeBackend,
				Sources:     urfavecli.EnvVars("SP_TRANSCODE_BACKEND"),
			},
			&urfavecli.BoolFlag{
				Name:        "transcode-live",
				Usage:       "enable live stream transcoding via the unified transcode engine",
				Value:       false,
				Destination: &cli.TranscodeLive,
				Sources:     urfavecli.EnvVars("SP_TRANSCODE_LIVE"),
			},
			&urfavecli.BoolFlag{
				Name:        "transcode-vod",
				Usage:       "enqueue asynchronous VOD transcoding into station-owned ing.dasl.muxl.track renditions",
				Value:       false,
				Destination: &cli.TranscodeVOD,
				Sources:     urfavecli.EnvVars("SP_TRANSCODE_VOD"),
			},
			&urfavecli.IntFlag{
				Name:        "transcode-concurrency",
				Usage:       "maximum concurrent GoP workers per VOD transcode job",
				Value:       2,
				Destination: &cli.TranscodeConcurrency,
				Sources:     urfavecli.EnvVars("SP_TRANSCODE_CONCURRENCY"),
			},
			&urfavecli.StringFlag{
				Name:        "role",
				Usage:       "node role: full (default) or transcoder (dedicated MoQ transcode worker; does not serve playback)",
				Value:       RoleFull,
				Destination: &cli.Role,
				Sources:     urfavecli.EnvVars("SP_ROLE"),
			},
			&urfavecli.StringSliceFlag{
				Name:        "transcoder-urls",
				Usage:       "moqt:// or http(s):// URLs of transcoder-role nodes to delegate live and VOD transcoding to",
				Destination: &cli.TranscoderURLs,
				Sources:     urfavecli.EnvVars("SP_TRANSCODER_URLS"),
			},
			&urfavecli.StringSliceFlag{
				Name:        "transcode-allowed-callers",
				Usage:       "DIDs authorized to submit MoQ transcode jobs via service-auth JWT",
				Destination: &cli.TranscodeAllowedCallers,
				Sources:     urfavecli.EnvVars("SP_TRANSCODE_ALLOWED_CALLERS"),
			},
			&urfavecli.BoolFlag{
				Name:        "transcode-autonomous",
				Usage:       "on a transcoder node, watch the firehose and autonomously transcode accessible tracks into this node's own repo",
				Value:       false,
				Destination: &cli.TranscodeAutonomous,
				Sources:     urfavecli.EnvVars("SP_TRANSCODE_AUTONOMOUS"),
			},
			&urfavecli.BoolFlag{
				Name:        "livepeer-gateway",
				Usage:       "enable embedded Livepeer Gateway",
				Value:       false,
				Destination: &cli.LivepeerGateway,
				Sources:     urfavecli.EnvVars("SP_LIVEPEER_GATEWAY"),
			},
			&urfavecli.BoolFlag{
				Name:        "wide-open",
				Usage:       "allow ALL streams to be uploaded to this node (not recommended for production)",
				Value:       false,
				Destination: &cli.WideOpen,
				Sources:     urfavecli.EnvVars("SP_WIDE_OPEN"),
			},
			&urfavecli.StringFlag{
				Name:  "allowed-streams",
				Usage: `if set, only allow these addresses or atproto DIDs to upload to this node (default: "")`,
				Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
					if s == "" {
						return nil
					}
					cli.AllowedStreams = strings.Split(s, ",")
					return nil
				},
				Sources: urfavecli.EnvVars("SP_ALLOWED_STREAMS"),
			},
			&urfavecli.StringFlag{
				Name:  "peers",
				Usage: `comma-separated nodes to push this node's live streams to over Media over QUIC, each a node's https:// origin (its MoQ URL is looked up) or a moqt:// URL (default: "")`,
				Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
					if s == "" {
						return nil
					}
					cli.Peers = strings.Split(s, ",")
					return nil
				},
				Sources: urfavecli.EnvVars("SP_PEERS"),
			},
			&urfavecli.StringFlag{
				Name:  "redirects",
				Usage: `http 302s /path/one:/path/two,/path/three:/path/four (default: "")`,
				Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
					if s == "" {
						return nil
					}
					return json.Unmarshal([]byte(s), &cli.Redirects)
				},
				Sources: urfavecli.EnvVars("SP_REDIRECTS"),
			},
			&urfavecli.StringFlag{
				Name:  "debug",
				Usage: "modified log verbosity for specific functions or files in form func=ToHLS:3,file=gstreamer.go:4",
				Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
					if s == "" {
						return nil
					}
					cli.Debug = map[string]map[string]int{}
					pairs := strings.SplitSeq(s, ",")
					for pair := range pairs {
						scoreSplit := strings.Split(pair, ":")
						if len(scoreSplit) != 2 {
							return fmt.Errorf("invalid debug flag: %s", pair)
						}
						score, err := strconv.Atoi(scoreSplit[1])
						if err != nil {
							return fmt.Errorf("invalid debug flag: %s", pair)
						}
						selectorSplit := strings.Split(scoreSplit[0], "=")
						if len(selectorSplit) != 2 {
							return fmt.Errorf("invalid debug flag: %s", pair)
						}
						_, ok := cli.Debug[selectorSplit[0]]
						if !ok {
							cli.Debug[selectorSplit[0]] = map[string]int{}
						}
						cli.Debug[selectorSplit[0]][selectorSplit[1]] = score
					}
					return nil
				},
				Sources: urfavecli.EnvVars("SP_DEBUG"),
			},
			&urfavecli.BoolFlag{
				Name:        "test-stream",
				Usage:       "run a built-in test stream on boot",
				Value:       false,
				Destination: &cli.TestStream,
				Sources:     urfavecli.EnvVars("SP_TEST_STREAM"),
			},
			&urfavecli.BoolFlag{
				Name:        "no-firehose",
				Usage:       "disable the bluesky firehose",
				Value:       false,
				Destination: &cli.NoFirehose,
				Sources:     urfavecli.EnvVars("SP_NO_FIREHOSE"),
			},
			&urfavecli.BoolFlag{
				Name:        "print-chat",
				Usage:       "print chat messages to stdout",
				Value:       false,
				Destination: &cli.PrintChat,
				Sources:     urfavecli.EnvVars("SP_PRINT_CHAT"),
			},
			&urfavecli.StringFlag{
				Name:        "whip-test",
				Usage:       "run a WHIP self-test with the given parameters",
				Destination: &cli.WHIPTest,
				Sources:     urfavecli.EnvVars("SP_WHIP_TEST"),
			},
			&urfavecli.StringFlag{
				Name:        "relay-host",
				Usage:       "comma-separated url(s) for relay firehose(s); ws://, wss://, or moqt:// (MoQ-over-QUIC) relays may be mixed. Subscribing to several relays survives any one going down (duplicate events are deduped). Our own PDS firehose is always included so locally-published records are indexed immediately",
				Value:       "wss://bsky.network",
				Destination: &cli.RelayHost,
				Sources:     urfavecli.EnvVars("SP_RELAY_HOST"),
			},
			&urfavecli.StringFlag{
				Name:        "upstream-station",
				Usage:       "DID of an upstream Streamplace station, for a node that indexes only its own logged-in users: OAuth goes through the station, streams are pushed to it (unless --peers is set), and those users' firehose events come from per-DID tracks on the MoQ --relay-host",
				Destination: &cli.UpstreamStation,
				Sources:     urfavecli.EnvVars("SP_UPSTREAM_STATION"),
			},
			&urfavecli.StringFlag{
				Name:        "color",
				Usage:       "'true' to enable colorized logging, 'false' to disable",
				Destination: &cli.Color,
				Sources:     urfavecli.EnvVars("SP_COLOR"),
			},
			&urfavecli.StringFlag{
				Name:        "broadcaster-host",
				Usage:       "public host for the broadcaster group that this node is a part of (excluding https:// e.g. stream.place)",
				Destination: &cli.BroadcasterHost,
				Sources:     urfavecli.EnvVars("SP_BROADCASTER_HOST"),
			},
			&urfavecli.StringFlag{
				Name:        "public-host",
				Usage:       "deprecated, use broadcaster-host or server-host instead as appropriate",
				Destination: &cli.XXDeprecatedPublicHost,
				Sources:     urfavecli.EnvVars("SP_PUBLIC_HOST"),
			},
			&urfavecli.StringFlag{
				Name:        "server-host",
				Usage:       "public host for this particular physical streamplace node. defaults to broadcaster-host and only must be set for multi-node broadcasters",
				Destination: &cli.ServerHost,
				Sources:     urfavecli.EnvVars("SP_SERVER_HOST"),
			},
			&urfavecli.BoolFlag{
				Name:        "thumbnail",
				Usage:       "enable thumbnail generation",
				Value:       true,
				Destination: &cli.Thumbnail,
				Sources:     urfavecli.EnvVars("SP_THUMBNAIL"),
			},
			&urfavecli.StringFlag{
				Name:        "tracing-endpoint",
				Usage:       "gRPC endpoint to send traces to",
				Destination: &cli.TracingEndpoint,
				Sources:     urfavecli.EnvVars("SP_TRACING_ENDPOINT"),
			},
			&urfavecli.IntFlag{
				Name:        "rate-limit-per-second",
				Usage:       "rate limit for requests per second per ip",
				Value:       0,
				Destination: &cli.RateLimitPerSecond,
				Sources:     urfavecli.EnvVars("SP_RATE_LIMIT_PER_SECOND"),
			},
			&urfavecli.IntFlag{
				Name:        "rate-limit-burst",
				Usage:       "rate limit burst for requests per ip",
				Value:       0,
				Destination: &cli.RateLimitBurst,
				Sources:     urfavecli.EnvVars("SP_RATE_LIMIT_BURST"),
			},
			&urfavecli.IntFlag{
				Name:        "rate-limit-websocket",
				Usage:       "number of concurrent websocket connections allowed per ip",
				Value:       10,
				Destination: &cli.RateLimitWebsocket,
				Sources:     urfavecli.EnvVars("SP_RATE_LIMIT_WEBSOCKET"),
			},
			&urfavecli.StringFlag{
				Name:        "proxy-secret",
				Usage:       "shared secret an edge proxy sends in X-Proxy-Secret; when set and matched, per-ip limits use the first X-Forwarded-For address",
				Destination: &cli.ProxySecret,
				Sources:     urfavecli.EnvVars("SP_PROXY_SECRET"),
			},
			&urfavecli.IntFlag{
				Name:        "muxl-initial-memory-mb",
				Usage:       "initial wasm linear memory pre-allocation per muxl instance, in MiB. every muxl call allocates and zeroes this much; larger calls grow geometrically",
				Value:       4,
				Destination: &cli.MuxlInitialMemoryMB,
				Sources:     urfavecli.EnvVars("SP_MUXL_INITIAL_MEMORY_MB"),
			},
			&urfavecli.IntFlag{
				Name:        "muxl-max-memory-mb",
				Usage:       "hard ceiling on wasm linear memory per muxl instance, in MiB. signing fails if a segment requires more than this",
				Value:       1024,
				Destination: &cli.MuxlMaxMemoryMB,
				Sources:     urfavecli.EnvVars("SP_MUXL_MAX_MEMORY_MB"),
			},
			&urfavecli.StringFlag{
				Name:        "rtmp-server-addon",
				Usage:       "address of external RTMP server to forward streams to",
				Destination: &cli.RTMPServerAddon,
				Sources:     urfavecli.EnvVars("SP_RTMP_SERVER_ADDON"),
			},
			&urfavecli.StringFlag{
				Name:    "deprecated-ingest-hosts",
				Usage:   "comma-separated deprecated hostnames for Mist RTMPS ingest. Authorized publishes whose PUSH_REWRITE URL hostname matches are counted in streamplace_rtmp_ingest_connections and flagged on the streamer's dashboard until their pull ingest ends",
				Sources: urfavecli.EnvVars("SP_DEPRECATED_INGEST_HOSTS"),
				Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
					if s != "" {
						cli.DeprecatedIngestHosts = strings.Split(s, ",")
					}
					return nil
				},
			},
			&urfavecli.StringFlag{
				Name:        "rtmps-addon-addr",
				Usage:       "address to listen for RTMPS on the addon server",
				Value:       ":1936",
				Destination: &cli.RTMPSAddonAddr,
				Sources:     urfavecli.EnvVars("SP_RTMPS_ADDON_ADDR"),
			},
			&urfavecli.StringFlag{
				Name:        "rtmps-addr",
				Usage:       "address to listen for RTMPS connections (when --secure=true)",
				Value:       ":1935",
				Destination: &cli.RTMPSAddr,
				Sources:     urfavecli.EnvVars("SP_RTMPS_ADDR"),
			},
			&urfavecli.StringFlag{
				Name:        "rtmp-addr",
				Usage:       "address to listen for RTMP connections (when --secure=false)",
				Value:       ":1935",
				Destination: &cli.RTMPAddr,
				Sources:     urfavecli.EnvVars("SP_RTMP_ADDR"),
			},
			&urfavecli.StringFlag{
				Name:  "discord-webhooks",
				Usage: `JSON array of Discord webhooks to send notifications to (default: "[]")`,
				Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
					if s == "" {
						return nil
					}
					return json.Unmarshal([]byte(s), &cli.DiscordWebhooks)
				},
				Sources: urfavecli.EnvVars("SP_DISCORD_WEBHOOKS"),
			},
			&urfavecli.StringFlag{
				Name:        "apple-team-id",
				Usage:       "apple team id for deep linking",
				Destination: &cli.AppleTeamID,
				Sources:     urfavecli.EnvVars("SP_APPLE_TEAM_ID"),
			},
			&urfavecli.StringFlag{
				Name:        "android-cert-fingerprint",
				Usage:       "android cert fingerprint for deep linking",
				Destination: &cli.AndroidCertFingerprint,
				Sources:     urfavecli.EnvVars("SP_ANDROID_CERT_FINGERPRINT"),
			},
			&urfavecli.DurationFlag{
				Name:        "front-page-min-age",
				Usage:       "minimum account age for ranked live streams without a verified account label from --labelers (0 disables)",
				Sources:     urfavecli.EnvVars("SP_FRONT_PAGE_MIN_AGE"),
				Value:       24 * time.Hour,
				Destination: &cli.FrontPageMinAge,
			},
			&urfavecli.StringFlag{
				Name:  "labelers",
				Usage: `did of labelers that this instance should subscribe to (default: "")`,
				Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
					if s == "" {
						return nil
					}
					cli.Labelers = strings.Split(s, ",")
					return nil
				},
				Sources: urfavecli.EnvVars("SP_LABELERS"),
			},
			&urfavecli.StringFlag{
				Name:        "atproto-did",
				Usage:       "override DID served by /.well-known/atproto-did on all hosts (default: host-specific did:web)",
				Destination: &cli.AtprotoDID,
				Sources:     urfavecli.EnvVars("SP_ATPROTO_DID"),
			},
			&urfavecli.StringFlag{
				Name:  "content-filters",
				Usage: `JSON content filtering rules (default: "{}")`,
				Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
					if s == "" {
						return nil
					}
					return json.Unmarshal([]byte(s), &cli.ContentFilters)
				},
				Sources: urfavecli.EnvVars("SP_CONTENT_FILTERS"),
			},
			&urfavecli.StringFlag{
				Name:        "moderation-dir",
				Usage:       "directory containing additional .txt profanity wordlists to load at startup",
				Destination: &cli.ModerationDir,
				Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
					moderation.ModerationDir = s
					return nil
				},
				Sources: urfavecli.EnvVars("SP_MODERATION_DIR"),
			},
			&urfavecli.StringFlag{
				Name:  "default-recommended-streamers",
				Usage: `comma-separated list of streamer DIDs to recommend by default when no other recommendations are available (default: "")`,
				Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
					if s == "" {
						return nil
					}
					cli.DefaultRecommendedStreamers = strings.Split(s, ",")
					return nil
				},
				Sources: urfavecli.EnvVars("SP_DEFAULT_RECOMMENDED_STREAMERS"),
			},
			&urfavecli.BoolFlag{
				Name:        "livepeer-help",
				Usage:       "print help for livepeer flags and exit",
				Value:       false,
				Destination: &cli.LivepeerHelp,
				Sources:     urfavecli.EnvVars("SP_LIVEPEER_HELP"),
			},
			&urfavecli.StringFlag{
				Name:        "plc-url",
				Usage:       "url of the plc directory",
				Value:       "https://plc.directory",
				Destination: &cli.PLCURL,
				Sources:     urfavecli.EnvVars("SP_PLC_URL"),
			},
			&urfavecli.BoolFlag{
				Name:        "sql-logging",
				Usage:       "enable sql logging",
				Value:       false,
				Destination: &cli.SQLLogging,
				Sources:     urfavecli.EnvVars("SP_SQL_LOGGING"),
			},
			&urfavecli.StringFlag{
				Name:        "sentry-dsn",
				Usage:       "sentry dsn for error reporting",
				Destination: &cli.SentryDSN,
				Sources:     urfavecli.EnvVars("SP_SENTRY_DSN"),
			},
			&urfavecli.StringFlag{
				Name:        "games-api-url",
				Usage:       "URL of the games.gamesgamesgamesgames API (e.g. http://localhost:3001)",
				Destination: &cli.GamesAPIURL,
				Sources:     urfavecli.EnvVars("SP_GAMES_API_URL"),
				Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
					cli.GamesAPIURL = strings.TrimRight(s, "/")
					return nil
				},
			},
			&urfavecli.StringFlag{
				Name:        "games-api-client-key",
				Usage:       "Client key for authenticating with the games.gamesgamesgamesgames API",
				Destination: &cli.GamesAPIClientKey,
				Sources:     urfavecli.EnvVars("SP_GAMES_API_CLIENT_KEY"),
			},
			&urfavecli.StringFlag{
				Name:        "games-api-client-secret",
				Usage:       "Client secret for authenticating with the games.gamesgamesgamesgames API",
				Destination: &cli.GamesAPIClientSecret,
				Sources:     urfavecli.EnvVars("SP_GAMES_API_CLIENT_SECRET"),
			},
			&urfavecli.StringFlag{
				Name:        "typeahead-url",
				Usage:       "URL of the app.bsky.actor.searchActorsTypeahead service behind the login form's handle suggestions",
				Value:       "https://typeahead.waow.tech",
				Destination: &cli.TypeaheadURL,
				Sources:     urfavecli.EnvVars("SP_TYPEAHEAD_URL"),
				Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
					cli.TypeaheadURL = strings.TrimRight(s, "/")
					return nil
				},
			},
			&urfavecli.BoolFlag{
				Name:        "livepeer-debug",
				Usage:       "log livepeer segments to $SP_DATA_DIR/livepeer-debug",
				Value:       false,
				Destination: &cli.LivepeerDebug,
				Sources:     urfavecli.EnvVars("SP_LIVEPEER_DEBUG"),
			},
			&urfavecli.StringFlag{
				Name:        "segment-debug-dir",
				Usage:       "directory to log segment validation to",
				Destination: &cli.SegmentDebugDir,
				Sources:     urfavecli.EnvVars("SP_SEGMENT_DEBUG_DIR"),
			},
			&urfavecli.StringFlag{
				Name:  "tickets",
				Usage: `tickets to join the swarm with (default: "")`,
				Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
					if s == "" {
						return nil
					}
					cli.Tickets = strings.Split(s, ",")
					return nil
				},
				Sources: urfavecli.EnvVars("SP_TICKETS"),
			},
			&urfavecli.StringFlag{
				Name:        "iroh-topic",
				Usage:       "topic to use for the iroh swarm (must be 32 bytes in hex)",
				Destination: &cli.IrohTopic,
				Sources:     urfavecli.EnvVars("SP_IROH_TOPIC"),
			},
			&urfavecli.BoolFlag{
				Name:        "disable-iroh-relay",
				Usage:       "disable the iroh relay",
				Value:       false,
				Destination: &cli.DisableIrohRelay,
				Sources:     urfavecli.EnvVars("SP_DISABLE_IROH_RELAY"),
			},
			&urfavecli.StringFlag{
				Name:  "dev-account-creds",
				Usage: `(FOR DEVELOPMENT ONLY) did=password pairs for logging into test accounts without oauth (default: "")`,
				Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
					if s == "" {
						return nil
					}
					cli.DevAccountCreds = map[string]string{}
					pairs := strings.Split(s, ",")
					for _, pair := range pairs {
						parts := strings.Split(pair, "=")
						if len(parts) != 2 {
							return fmt.Errorf("invalid kv flag: %s", pair)
						}
						cli.DevAccountCreds[parts[0]] = parts[1]
					}
					return nil
				},
				Sources: urfavecli.EnvVars("SP_DEV_ACCOUNT_CREDS"),
			},
			&urfavecli.DurationFlag{
				Name:        "stream-session-timeout",
				Usage:       "how long to wait before considering a stream inactive on this node?",
				Value:       60 * time.Second,
				Destination: &cli.StreamSessionTimeout,
				Sources:     urfavecli.EnvVars("SP_STREAM_SESSION_TIMEOUT"),
			},
			&urfavecli.IntFlag{
				Name:        "vod-concurrency",
				Usage:       "number of VOD processing tasks to run in parallel on this node",
				Value:       2,
				Destination: &cli.VODConcurrency,
				Sources:     urfavecli.EnvVars("SP_VOD_CONCURRENCY"),
			},
			&urfavecli.IntFlag{
				Name:        "sweep-concurrency",
				Usage:       "how many PDS hosts the atproto backfill sweep talks to at once. Work is sharded by host and each host is walked by one worker, so this is a count of remote servers, not of repos; 0 for the default",
				Value:       DefaultSweepConcurrency,
				Destination: &cli.SweepConcurrency,
				Sources:     urfavecli.EnvVars("SP_SWEEP_CONCURRENCY"),
			},
			&urfavecli.IntFlag{
				Name:        "deepen-rate",
				Usage:       "how many history windows per minute this node walks in the background. History deepening is decoupled from the sweep -- the sweep checks and repairs, this fetches the past -- and nothing on the node waits for it, so it is paced rather than run flat out; 0 removes the cap (an initial build in a hurry), negative for the default",
				Value:       DefaultDeepenRate,
				Destination: &cli.DeepenRate,
				Sources:     urfavecli.EnvVars("SP_DEEPEN_RATE"),
			},
			&urfavecli.IntFlag{
				Name:        "index-depth",
				Usage:       "how many hops out from this node's logged-in, syndicated and own accounts to backfill. Accounts further out are still indexed from the live firehose but never backfilled, swept or deepened; 0 backfills everyone the node meets",
				Value:       0,
				Destination: &cli.IndexDepth,
				Sources:     urfavecli.EnvVars("SP_INDEX_DEPTH"),
			},
			&urfavecli.IntFlag{
				Name:        "index-db-connections",
				Usage:       "how many sqlite connections the index database pool holds. More than one lets reads run beside a reindex under WAL; 1 restores the old slower-but-safer single-connection arrangement; 0 for the default",
				Value:       DefaultIndexDBConnections,
				Destination: &cli.IndexDBConnections,
				Sources:     urfavecli.EnvVars("SP_INDEX_DB_CONNECTIONS"),
			},
			&urfavecli.DurationFlag{
				Name:        "sweep-boot-delay",
				Usage:       "how long a node with a warm index waits after boot before its first sweep, so the sweep's reindexing does not compound the busiest minutes of a restart. A fresh (empty) index always sweeps immediately, as does a --no-firehose node (no replay heals its gap), and 0 sweeps immediately in every case",
				Value:       DefaultSweepBootDelay,
				Destination: &cli.SweepBootDelay,
				Sources:     urfavecli.EnvVars("SP_SWEEP_BOOT_DELAY"),
			},
			&urfavecli.DurationFlag{
				Name:        "sweep-interval",
				Usage:       "how often to re-run the atproto sweep, which refreshes indexed account identities, checks their repo heads, and repairs drift. 0 disables re-running; the sweep at startup always happens",
				Value:       DefaultSweepInterval,
				Destination: &cli.SweepInterval,
				Sources:     urfavecli.EnvVars("SP_SWEEP_INTERVAL"),
			},
			&urfavecli.DurationFlag{
				Name:        "firehose-replay-window",
				Usage:       "how old a stored relay cursor may be and still be replayed from on connect. A cursor whose newest event is older than this is discarded and we tail the relay's live edge instead, leaving the gap for the sweep's head check to repair -- which is far cheaper than making the relay re-send every commit on the network. 0 always replays from the stored cursor",
				Value:       DefaultFirehoseReplayWindow,
				Destination: &cli.FirehoseReplayWindow,
				Sources:     urfavecli.EnvVars("SP_FIREHOSE_REPLAY_WINDOW"),
			},
			&urfavecli.StringFlag{
				Name:    "maximum-live-bitrate",
				Usage:   "maximum allowed live ingest bitrate, measured per emitted segment. Accepts a bits-per-second number or a decimal SI suffix — e.g. 30M, 30000k, or 30000000 (all 30 Mbps). A stream whose bitrate exceeds this (plus a 10% margin) is disconnected and the streamer is shown a problem. 0 = unlimited",
				Value:   "0",
				Sources: urfavecli.EnvVars("SP_MAXIMUM_LIVE_BITRATE"),
				Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
					v, err := ParseSI(s)
					if err != nil {
						return fmt.Errorf("invalid --maximum-live-bitrate: %w", err)
					}
					cli.MaximumLiveBitrate = int(v)
					return nil
				},
			},
			&urfavecli.BoolFlag{
				Name:        "legacy-segment-cleaner",
				Usage:       "re-enable the legacy segment cleaner. shouldn't be needed but can be useful in cases where localdb is too big.",
				Value:       false,
				Destination: &cli.LegacySegmentCleaner,
				Sources:     urfavecli.EnvVars("SP_LEGACY_SEGMENT_CLEANER"),
			},
			&urfavecli.DurationFlag{
				Name:        "segment-archive-retention",
				Usage:       "how long to keep on-disk segment files before cleaning them up (durable copies live in S3/VOD). 0 disables cleanup.",
				Value:       1 * time.Hour,
				Destination: &cli.SegmentArchiveRetention,
				Sources:     urfavecli.EnvVars("SP_SEGMENT_ARCHIVE_RETENTION"),
			},
			&urfavecli.DurationFlag{
				Name:        "chat-message-retention",
				Usage:       "how much chat history a node serves to newly connected viewers. Messages older than this are withheld from the chat backlog, so a viewer arriving later lands on an empty chat. 0 serves the full backlog.",
				Value:       DefaultChatMessageRetention,
				Destination: &cli.ChatMessageRetention,
				Sources:     urfavecli.EnvVars("SP_CHAT_MESSAGE_RETENTION"),
			},
			&urfavecli.BoolFlag{
				Name:        "captions",
				Usage:       "generate captions on this node for streams whose caption policy allows it. Streamers who enable canonical captions get them regardless of this node default when this node is their origin.",
				Value:       true,
				Destination: &cli.Captions,
				Sources:     urfavecli.EnvVars("SP_CAPTIONS"),
			},
			&urfavecli.Float64Flag{
				Name:        "captions-cpu-budget",
				Usage:       "fraction of this machine's logical CPUs that speech recognition may use, across all streams. The node picks the largest bundled model that fits the budget for each stream.",
				Value:       0.5,
				Destination: &cli.CaptionsCPUBudget,
				Sources:     urfavecli.EnvVars("SP_CAPTIONS_CPU_BUDGET"),
			},
			&urfavecli.StringFlag{
				Name:        "captions-model-dir",
				Usage:       "directory of extra ggml whisper models (ggml-*.bin) to offer alongside the bundled tiny/base/small models",
				Destination: &cli.CaptionsModelDir,
				Sources:     urfavecli.EnvVars("SP_CAPTIONS_MODEL_DIR"),
			},
			&urfavecli.DurationFlag{
				Name:        "captions-master-delay",
				Usage:       "how long the recorded (S3) copy of a segment waits for speech recognition to cover it before its captions are laid out. Live segments are never held: words recognized late are shown in the next live segment.",
				Value:       10 * time.Second,
				Destination: &cli.CaptionsMasterDelay,
				Sources:     urfavecli.EnvVars("SP_CAPTIONS_MASTER_DELAY"),
			},
			&urfavecli.StringFlag{
				Name:    "replicators",
				Usage:   "comma-separated list of replication protocols to use (websocket, iroh)",
				Value:   ReplicatorWebsocket,
				Sources: urfavecli.EnvVars("SP_REPLICATORS"),
				Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
					if s != "" {
						cli.Replicators = strings.Split(s, ",")
					}
					return nil
				},
			},
			&urfavecli.StringFlag{
				Name:        "websocket-url",
				Usage:       "override the websocket (ws:// or wss://) url to use for replication (normally not necessary, used for testing)",
				Destination: &cli.WebsocketURL,
				Sources:     urfavecli.EnvVars("SP_WEBSOCKET_URL"),
			},
			&urfavecli.StringFlag{
				Name:        "moq-addr",
				Usage:       "UDP address of the Media over QUIC listener that serves this node's MUXL segments to peers (raw QUIC and WebTransport); empty disables it",
				Value:       ":38443",
				Destination: &cli.MoqAddr,
				Sources:     urfavecli.EnvVars("SP_MOQ_ADDR"),
			},
			&urfavecli.StringFlag{
				Name:        "moq-url",
				Usage:       "override the moqt:// url peers use to reach this node's Media over QUIC listener (default: server-host on moq-addr's port)",
				Destination: &cli.MoqURL,
				Sources:     urfavecli.EnvVars("SP_MOQ_URL"),
			},
			&urfavecli.IntFlag{
				Name:        "moq-max-tracks",
				Usage:       "most tracks a peer's Media over QUIC broadcast may list before this node drops it, bounding how many readers one stream can open; 0 disables the limit",
				Value:       32,
				Destination: &cli.MoqMaxTracks,
				Sources:     urfavecli.EnvVars("SP_MOQ_MAX_TRACKS"),
			},
			&urfavecli.IntFlag{
				Name:        "moq-max-group-mb",
				Usage:       "largest Media over QUIC group (one track's segment for one GoP) this node buffers from a peer before verifying it, in MiB; 0 disables the limit",
				Value:       16,
				Destination: &cli.MoqMaxGroupMB,
				Sources:     urfavecli.EnvVars("SP_MOQ_MAX_GROUP_MB"),
			},
			&urfavecli.IntFlag{
				Name:        "moq-cache-mb",
				Usage:       "most Media over QUIC media cached per origin (the broadcasts this node serves or pushes, and each peer session's), in MiB; past it the oldest groups are dropped. 0 disables the cap, so a long stream's groups are kept until it ends",
				Value:       256,
				Destination: &cli.MoqCacheMB,
				Sources:     urfavecli.EnvVars("SP_MOQ_CACHE_MB"),
			},
			&urfavecli.BoolFlag{
				Name:        "behind-https-proxy",
				Usage:       "set to true if this node is behind an https proxy and we should report https URLs even though the node isn't serving HTTPS",
				Value:       false,
				Destination: &cli.BehindHTTPSProxy,
				Sources:     urfavecli.EnvVars("SP_BEHIND_HTTPS_PROXY"),
			},
			&urfavecli.StringFlag{
				Name:  "admin-dids",
				Usage: `comma-separated list of DIDs seeded with the admin role: they manage branding and access control (default: "")`,
				Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
					if s == "" {
						return nil
					}
					cli.AdminDIDs = strings.Split(s, ",")
					return nil
				},
				Sources: urfavecli.EnvVars("SP_ADMIN_DIDS"),
			},
			&urfavecli.StringFlag{
				Name:  "access-policy",
				Usage: `seed the access policy as comma-separated role=mode pairs (roles: streamer, syndicate, vod; modes: open, allowlist, off) (default: "")`,
				Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
					if s == "" {
						return nil
					}
					policy, err := access.ParsePolicy(s)
					if err != nil {
						return fmt.Errorf("--access-policy: %w", err)
					}
					cli.AccessPolicy = policy
					return nil
				},
				Sources: urfavecli.EnvVars("SP_ACCESS_POLICY"),
			},
			&urfavecli.StringFlag{
				Name:  "syndicate",
				Usage: `list of DIDs that we should rebroadcast ('*' for everybody) (default: "")`,
				Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
					if s == "" {
						return nil
					}
					cli.Syndicate = strings.Split(s, ",")
					return nil
				},
				Sources: urfavecli.EnvVars("SP_SYNDICATE"),
			},
			&urfavecli.StringFlag{
				Name: "trusted-transcoders",
				Usage: `transcoders whose renditions and completed tracks of other nodes' streams we take, besides the streamer's and our own station's: ` +
					`station did:webs (by the key their DID document publishes) or did:keys, comma-separated; empty for none (default: "` + DefaultTrustedTranscoder + `")`,
				Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
					// Set but empty means none, not the default.
					cli.TrustedTranscoders = []string{}
					if s != "" {
						cli.TrustedTranscoders = strings.Split(s, ",")
					}
					return nil
				},
				Sources: urfavecli.EnvVars("SP_TRUSTED_TRANSCODERS"),
			},
			&urfavecli.BoolFlag{
				Name:        "pull-derived-tracks",
				Usage:       "lazily pull and verify trusted third-party derived tracks into this node's playback store",
				Value:       true,
				Destination: &cli.PullDerivedTracks,
				Sources:     urfavecli.EnvVars("SP_PULL_DERIVED_TRACKS"),
			},
			&urfavecli.BoolFlag{
				Name:        "disable-syndication",
				Usage:       `entirely disable syndication in both directions. useful for local development.`,
				Value:       false,
				Destination: &cli.DisableSyndication,
				Sources:     urfavecli.EnvVars("SP_DISABLE_SYNDICATION"),
			},
			&urfavecli.BoolFlag{
				Name:        "player-telemetry",
				Usage:       "enable player telemetry",
				Value:       true,
				Destination: &cli.PlayerTelemetry,
				Sources:     urfavecli.EnvVars("SP_PLAYER_TELEMETRY"),
			},
			&urfavecli.StringFlag{
				Name:        "local-db-url",
				Usage:       "URL of the local database to use for storing local data",
				Value:       "sqlite://$SP_DATA_DIR/localdb.sqlite",
				Destination: &cli.LocalDBURL,
				Sources:     urfavecli.EnvVars("SP_LOCAL_DB_URL"),
			},
			&urfavecli.StringFlag{
				Name:  "ingests",
				Usage: `JSON array of ingests to return from place.stream.ingest.getIngestUrls. Default is auto-generated ingests for RTMP and WHIP`,
				Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
					if s == "" {
						return nil
					}
					return json.Unmarshal([]byte(s), &cli.Ingests)
				},
				Sources: urfavecli.EnvVars("SP_INGESTS"),
			},
			&urfavecli.StringFlag{
				Name:        "s3-endpoint",
				Usage:       "S3-compatible endpoint URL for segment archival uploads",
				Destination: &cli.S3Endpoint,
				Sources:     urfavecli.EnvVars("SP_S3_ENDPOINT"),
			},
			&urfavecli.StringFlag{
				Name:        "s3-bucket",
				Usage:       "S3 bucket name for segment archival uploads",
				Destination: &cli.S3Bucket,
				Sources:     urfavecli.EnvVars("SP_S3_BUCKET"),
			},
			&urfavecli.StringFlag{
				Name:        "s3-access-key-id",
				Usage:       "S3 access key ID for segment archival uploads",
				Destination: &cli.S3AccessKeyID,
				Sources:     urfavecli.EnvVars("SP_S3_ACCESS_KEY_ID"),
			},
			&urfavecli.StringFlag{
				Name:        "s3-secret-access-key",
				Usage:       "S3 secret access key for segment archival uploads",
				Destination: &cli.S3SecretAccessKey,
				Sources:     urfavecli.EnvVars("SP_S3_SECRET_ACCESS_KEY"),
			},
			&urfavecli.StringFlag{
				Name:        "s3-region",
				Usage:       "S3 region (default: us-east-1)",
				Value:       "us-east-1",
				Destination: &cli.S3Region,
				Sources:     urfavecli.EnvVars("SP_S3_REGION"),
			},
			&urfavecli.BoolFlag{
				Name:        "vod-moq",
				Usage:       "Offer VOD playback over the node's MoQ listener.",
				Value:       true,
				Destination: &cli.VODMoQ,
				Sources:     urfavecli.EnvVars("SP_VOD_MOQ"),
			},
			&urfavecli.StringFlag{
				Name:        "vod-cdn-url",
				Usage:       "Static CDN URL fronting the VOD blob store. When set, HLS playlists emit segment + init-segment URLs of the form <vod-cdn-url>/<cid>.mp4?did=...&sid=... instead of the self-hosted getVideoBlob endpoint. Omit for self-contained deployments.",
				Destination: &cli.VODCDNURL,
				Sources:     urfavecli.EnvVars("SP_VOD_CDN_URL"),
			},
			&urfavecli.StringFlag{
				Name:        "vod-cdn-provider",
				Usage:       "Which CDN product sits at --vod-cdn-url, selecting URL signing + access-log ingestion. Empty means a plain static CDN over a public bucket: unsigned URLs, and no way to count segment views. Supported: bunny (configure with the --bunny-* flags).",
				Destination: &cli.VODCDNProvider,
				Sources:     urfavecli.EnvVars("SP_VOD_CDN_PROVIDER"),
			},
			&urfavecli.StringFlag{
				Name:        "bunny-token-auth-key",
				Usage:       "bunny.net: the pull zone's Token Authentication key. When set, every blob URL in an HLS playlist is signed (token + expires query params) so the CDN only serves blobs this node handed out; the token is bound to the blob path and expires well after the VOD's duration. Requires --vod-cdn-provider=bunny.",
				Destination: &cli.BunnyTokenAuthKey,
				Sources:     urfavecli.EnvVars("SP_BUNNY_TOKEN_AUTH_KEY"),
			},
			&urfavecli.StringFlag{
				Name:        "bunny-pull-zone",
				Usage:       "bunny.net: the pull zone's name, as it appears in the Permanent Log Storage path (pullzone-logs/<name>/...). Required with --bunny-log-storage-zone.",
				Destination: &cli.BunnyPullZone,
				Sources:     urfavecli.EnvVars("SP_BUNNY_PULL_ZONE"),
			},
			&urfavecli.StringFlag{
				Name:        "bunny-log-storage-zone",
				Usage:       "bunny.net: the Edge Storage zone the pull zone's Permanent Log Storage writes into. When set, the node periodically ingests archived access logs so segment requests served by the CDN count toward views. Requires --vod-cdn-provider=bunny, --bunny-pull-zone and --bunny-log-storage-key.",
				Destination: &cli.BunnyLogStorageZone,
				Sources:     urfavecli.EnvVars("SP_BUNNY_LOG_STORAGE_ZONE"),
			},
			&urfavecli.StringFlag{
				Name:        "bunny-log-storage-endpoint",
				Usage:       "bunny.net: Edge Storage API endpoint for the log storage zone's region (e.g. https://ny.storage.bunnycdn.com).",
				Value:       "https://storage.bunnycdn.com",
				Destination: &cli.BunnyLogStorageEndpoint,
				Sources:     urfavecli.EnvVars("SP_BUNNY_LOG_STORAGE_ENDPOINT"),
			},
			&urfavecli.StringFlag{
				Name:        "bunny-log-storage-key",
				Usage:       "bunny.net: access key (password) for the log storage zone. A read-only key is sufficient.",
				Destination: &cli.BunnyLogStorageKey,
				Sources:     urfavecli.EnvVars("SP_BUNNY_LOG_STORAGE_KEY"),
			},
			&urfavecli.DurationFlag{
				Name:        "cdn-log-ingest-interval",
				Usage:       "How often to pull newly archived CDN access logs into the view-log store and re-aggregate the view-count windows they touch. Only meaningful when the --vod-cdn-provider has a log source configured. Set to 0 to disable.",
				Value:       15 * time.Minute,
				Destination: &cli.CDNLogIngestInterval,
				Sources:     urfavecli.EnvVars("SP_CDN_LOG_INGEST_INTERVAL"),
			},
			&urfavecli.StringFlag{
				Name:        "live-cdn-url",
				Usage:       "CDN URL fronting this node's live HLS segments (a pull zone whose origin is this node's public URL). When set, live media playlists emit segment URLs of the form <live-cdn-url>/live/<did>/<track>/<seq>.m4s instead of the self-hosted getLiveSegment endpoint; playlists and init segments stay on the node. Typically a different domain from --vod-cdn-url, since the origin is the node rather than the blob store. Omit for self-contained deployments.",
				Destination: &cli.LiveCDNURL,
				Sources:     urfavecli.EnvVars("SP_LIVE_CDN_URL"),
			},
			&urfavecli.StringFlag{
				Name:        "live-cdn-provider",
				Usage:       "Which CDN product sits at --live-cdn-url, selecting URL signing. Empty means a plain CDN: unsigned URLs. Supported: bunny (configure with --live-bunny-token-auth-key). Live view counting rides on the playlist requests the node keeps serving, so no access-log ingestion is needed here.",
				Destination: &cli.LiveCDNProvider,
				Sources:     urfavecli.EnvVars("SP_LIVE_CDN_PROVIDER"),
			},
			&urfavecli.StringFlag{
				Name:        "live-bunny-token-auth-key",
				Usage:       "bunny.net: the live pull zone's Token Authentication key (a separate zone from VOD means a separate key). When set, every live segment URL in a media playlist is signed so the CDN only serves segments this node handed out. Requires --live-cdn-provider=bunny.",
				Destination: &cli.LiveBunnyTokenAuthKey,
				Sources:     urfavecli.EnvVars("SP_LIVE_BUNNY_TOKEN_AUTH_KEY"),
			},
			&urfavecli.DurationFlag{
				Name:        "live-cdn-token-ttl",
				Usage:       "How long a signed live segment URL stays valid. Expiry is rounded to this interval so every playlist rendered within it carries identical URLs and the CDN can cache them; a URL is therefore valid for between one and two intervals. A live player refetches its playlist every few seconds, so this only needs to outlive the segment window.",
				Value:       5 * time.Minute,
				Destination: &cli.LiveCDNTokenTTL,
				Sources:     urfavecli.EnvVars("SP_LIVE_CDN_TOKEN_TTL"),
			},
			&urfavecli.StringFlag{
				Name:        "beta-invite-did",
				Usage:       "DID of the atproto account whose place.stream.beta.invite records this node trusts. When set, uploading VODs requires an invite from that account; when empty, falls back to the --allowed-streams allowlist used by livestreaming.",
				Destination: &cli.BetaInviteDID,
				Sources:     urfavecli.EnvVars("SP_BETA_INVITE_DID"),
			},
			&urfavecli.DurationFlag{
				Name:        "view-log-flush-interval",
				Usage:       "How often the view-log writer rotates its buffer to the VOD blob store. Set to 0 to disable view-event logging entirely (no view counts will be available downstream). Files land at view-logs/<server-did>/<window>.jsonl.gz alongside the VOD content blobs.",
				Value:       5 * time.Minute,
				Destination: &cli.ViewLogFlushInterval,
				Sources:     urfavecli.EnvVars("SP_VIEW_LOG_FLUSH_INTERVAL"),
			},
			&urfavecli.DurationFlag{
				Name:        "view-count-report-interval",
				Usage:       "How often this node publishes the views it has counted since the last report, by updating the day's place.stream.media.viewCount record of each video that gained some. Set to 0 to count views only from the view logs, as they are aggregated.",
				Value:       30 * time.Second,
				Destination: &cli.ViewCountReportInterval,
				Sources:     urfavecli.EnvVars("SP_VIEW_COUNT_REPORT_INTERVAL"),
			},
			&urfavecli.DurationFlag{
				Name:        "view-count-aggregate-interval",
				Usage:       "How often a node tries to enqueue a view-count aggregation task. Buckets align on UTC multiples of this interval; deduplication via statedb's unique task-key constraint ensures only one node per bucket actually runs the aggregation. Set to 0 to disable aggregation (capture continues but no place.stream.media.viewCount records are published).",
				Value:       5 * time.Minute,
				Destination: &cli.ViewCountAggregateInterval,
				Sources:     urfavecli.EnvVars("SP_VIEW_COUNT_AGGREGATE_INTERVAL"),
			},
			&urfavecli.DurationFlag{
				Name:        "view-count-aggregate-lag",
				Usage:       "How long the aggregator waits after a bucket closes before processing it, so all writers have time to flush their buffers. Should be at least one --view-log-flush-interval; default 2× that.",
				Value:       10 * time.Minute,
				Destination: &cli.ViewCountAggregateLag,
				Sources:     urfavecli.EnvVars("SP_VIEW_COUNT_AGGREGATE_LAG"),
			},
			&urfavecli.BoolFlag{
				Name:  "external-signing",
				Usage: "DEPRECATED, does nothing.",
				Value: true,
			},
			&urfavecli.BoolFlag{
				Name:  "insecure",
				Usage: "DEPRECATED, does nothing.",
				Value: false,
			},
		},
		Before: func(ctx context.Context, cmd *urfavecli.Command) (context.Context, error) {
			return ctx, cli.Validate(cmd)
		},
	}

	// Add data dir flags
	cli.dataDirFlags = append(cli.dataDirFlags, &cli.DBURL)
	cli.dataDirFlags = append(cli.dataDirFlags, &cli.LocalDBURL)
	cli.dataDirFlags = append(cli.dataDirFlags, &cli.TLSCertPath)
	cli.dataDirFlags = append(cli.dataDirFlags, &cli.TLSKeyPath)
	cli.dataDirFlags = append(cli.dataDirFlags, &cli.EthKeystorePath)

	if runtime.GOOS == "linux" {
		cmd.Flags = append(cmd.Flags, &urfavecli.BoolFlag{
			Name:        "no-mist",
			Usage:       "Disable MistServer",
			Value:       true,
			Destination: &cli.NoMist,
			Sources:     urfavecli.EnvVars("SP_NO_MIST"),
		})
		cmd.Flags = append(cmd.Flags, &urfavecli.IntFlag{
			Name:        "mist-admin-port",
			Usage:       "MistServer admin port (internal use only)",
			Value:       14242,
			Destination: &cli.MistAdminPort,
			Sources:     urfavecli.EnvVars("SP_MIST_ADMIN_PORT"),
		})
		cmd.Flags = append(cmd.Flags, &urfavecli.IntFlag{
			Name:        "mist-rtmp-port",
			Usage:       "MistServer RTMP port (internal use only)",
			Value:       11935,
			Destination: &cli.MistRTMPPort,
			Sources:     urfavecli.EnvVars("SP_MIST_RTMP_PORT"),
		})
		cmd.Flags = append(cmd.Flags, &urfavecli.IntFlag{
			Name:        "mist-http-port",
			Usage:       "MistServer HTTP port (internal use only) — ingest pulls Mist's live fMP4 output from this port, so it must match the running Mist config (docker/mistserver.json uses 28080, the default here)",
			Value:       28080,
			Destination: &cli.MistHTTPPort,
			Sources:     urfavecli.EnvVars("SP_MIST_HTTP_PORT"),
		})

	}

	LivepeerFlagSet = flag.NewFlagSet("livepeer", flag.ContinueOnError)
	LivepeerConfig = starter.NewLivepeerConfig(LivepeerFlagSet)
	LivepeerFlagSet.VisitAll(func(f *flag.Flag) {
		adapted := LivepeerFlags.CamelToSnake[f.Name]
		cmd.Flags = append(cmd.Flags, &urfavecli.StringFlag{
			Name:    fmt.Sprintf("livepeer.%s", adapted),
			Usage:   f.Usage,
			Sources: urfavecli.EnvVars(fmt.Sprintf("SP_LIVEPEER_%s", adapted)),
			Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
				return LivepeerFlagSet.Set(f.Name, s)
			},
		})
	})

	return cmd
}

var StreamplaceSchemePrefix = "streamplace://"

// OwnPublicURL is the URL this process's own public listener answers on.
//
// With --secure we terminate TLS ourselves: the real handler is on HTTPSAddr
// and the HTTPAddr listener only serves 307 redirects to it (ServeHTTPRedirect),
// so http://<HTTPAddr> is not an address anything can actually be fetched from
// — a websocket dial there gets the redirect instead of a 101 upgrade.
// --behind-https-proxy is the opposite case: the proxy terminates TLS and we
// really do serve the handler as plain HTTP on HTTPAddr, so only cli.Secure
// flips this.
func (cli *CLI) OwnPublicURL() string {
	//  No errors because we know it's valid from AddrFlag
	addr, scheme := cli.HTTPAddr, "http"
	if cli.Secure {
		addr, scheme = cli.HTTPSAddr, "https"
	}
	host, port, _ := net.SplitHostPort(addr)

	ip := net.ParseIP(host)
	if host == "" || host == "localhost" || ip.IsUnspecified() {
		host = "127.0.0.1"
	}
	return fmt.Sprintf("%s://%s", scheme, net.JoinHostPort(host, port))
}

func (cli *CLI) OwnInternalURL() string {
	//  No errors because we know it's valid from AddrFlag
	host, port, _ := net.SplitHostPort(cli.HTTPInternalAddr)

	ip := net.ParseIP(host)
	if ip.IsUnspecified() {
		host = "127.0.0.1"
	}
	addr := net.JoinHostPort(host, port)
	return fmt.Sprintf("http://%s", addr)
}

func (cli *CLI) ParseSigningKey() (*rsa.PrivateKey, error) {
	bs, err := os.ReadFile(cli.SigningKeyPath)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(bs)
	if block == nil {
		return nil, fmt.Errorf("no RSA key found in signing key")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("expected RSA signing key, got %T", parsed)
	}
	return key, nil
}

func RandomTrailer(length int) string {
	const charset = "abcdefghijklmnopqrstuvwxyz0123456789"

	res := make([]byte, length)
	for i := 0; i < length; i++ {
		res[i] = charset[rand.IntN(len(charset))]
	}
	return string(res)
}

func DefaultDataDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		// not fatal unless the user doesn't set one later
		return ""
	}
	return filepath.Join(home, ".streamplace")
}

var GormLogger = slogGorm.New(
	slogGorm.WithHandler(tint.NewTextHandler(os.Stderr, &tint.Options{
		TimeFormat: time.RFC3339,
	})),
	slogGorm.WithTraceAll(),
)

func DisableSQLLogging() {
	GormLogger = slogGorm.New(
		slogGorm.WithHandler(tint.NewTextHandler(os.Stderr, &tint.Options{
			TimeFormat: time.RFC3339,
		})),
	)
}

func EnableSQLLogging() {
	GormLogger = slogGorm.New(
		slogGorm.WithHandler(tint.NewTextHandler(os.Stderr, &tint.Options{
			TimeFormat: time.RFC3339,
		})),
		slogGorm.WithTraceAll(),
	)
}

// Validate checks the configuration and applies the in-memory defaults a
// starting node needs. The flag-combination checks live in CheckConfig so
// they can also run on their own; streamplace validate-config uses that to
// tell an operator what is wrong before a restart. Anything this method does
// beyond checking is in-memory only: no files written, no listeners opened.
//
// Call this exactly once per parsed configuration. The checks must run
// against pristine flag values, because PrepareConfig fills in values (the
// gateway URL, the firebase account) that a second pass would mistake for
// operator-set conflicts. Every command gets this: NewCommand's Before hook
// for subcommands, runMain for the node — which is why callers further down
// the action path must not call Validate again.
func (cli *CLI) Validate(cmd *urfavecli.Command) error {
	if err := cli.CheckConfig(); err != nil {
		return err
	}
	return cli.PrepareConfig()
}

// CheckConfig reports every configuration problem it can find, all at once,
// without changing anything: no defaults are applied, nothing is read from
// disk except to prove a configured path is usable, no loggers are swapped.
// It is the single home for "this flag combination will take the node down"
// checks. If a startup crash can be caused by flags or the environment alone,
// it belongs here, so `streamplace validate-config` can catch it before a
// restart does.
func (cli *CLI) CheckConfig() error {
	var errs []error
	if cli.FrontPageMinAge < 0 {
		errs = append(errs, fmt.Errorf("front-page-min-age cannot be negative"))
	}
	if cli.DataDir == "" {
		errs = append(errs, fmt.Errorf("could not determine default data dir (no $HOME) and none provided, please set --data-dir"))
	}
	if cli.DuplicateMistTest && (!cli.Secure || cli.RTMPServerAddon == "") {
		errs = append(errs, fmt.Errorf("--duplicate-mist-test requires --secure and --rtmp-server-addon pointing to Mist"))
	}
	if cli.LivepeerGateway && cli.LivepeerGatewayURL != "" {
		errs = append(errs, fmt.Errorf("defining both livepeer-gateway and livepeer-gateway-url doesn't make sense. do you want an embedded gateway or an external one?"))
	}
	if _, err := renditions.Ladder(cli.TranscodeRenditions); err != nil {
		errs = append(errs, fmt.Errorf("--transcode-renditions: %w", err))
	}
	switch cli.TranscodeBackend {
	case "", "gstreamer", "livepeer":
	default:
		errs = append(errs, fmt.Errorf("--transcode-backend must be empty (auto), gstreamer, or livepeer, got %q", cli.TranscodeBackend))
	}
	switch cli.Role {
	case "", RoleFull, RoleTranscoder:
	default:
		errs = append(errs, fmt.Errorf("--role must be %q or %q, got %q", RoleFull, RoleTranscoder, cli.Role))
	}
	if cli.FirebaseServiceAccount != "" && cli.FirebaseServiceAccountFile != "" {
		errs = append(errs, fmt.Errorf("defining both firebase-service-account and firebase-service-account-file doesn't make sense. do you want a base64-encoded string or a file?"))
	}
	if cli.FirebaseServiceAccountFile != "" {
		// Read-only proof that the configured path is usable. PrepareConfig
		// reads the file again to actually load the account.
		if _, err := os.ReadFile(cli.FirebaseServiceAccountFile); err != nil {
			errs = append(errs, fmt.Errorf("--firebase-service-account-file: %w", err))
		}
	}
	if cli.SigningKeyPath != "" {
		if _, err := cli.ParseSigningKey(); err != nil {
			errs = append(errs, fmt.Errorf("--signing-key: %w", err))
		}
	}
	if cli.DisableSyndication && len(cli.Peers) > 0 {
		// A node pushing to peers announces its streams, then refuses every
		// subscription to them with syndication off: the peers retry forever.
		errs = append(errs, fmt.Errorf("--peers pushes this node's streams, which --disable-syndication refuses to serve; drop one of them"))
	}
	if len(cli.Peers) > 0 && len(cli.Replicators) > 0 && !slices.Contains(cli.Replicators, ReplicatorWebsocket) {
		// The websocket replicator runs the MoQ listener and the pushes;
		// without it --peers would be ignored.
		errs = append(errs, fmt.Errorf("--peers needs the %s replicator (--replicators)", ReplicatorWebsocket))
	}
	if err := cli.validateVODCDN(); err != nil {
		errs = append(errs, err)
	}
	if err := cli.validateLiveCDN(); err != nil {
		errs = append(errs, err)
	}
	if cli.UpstreamStation != "" {
		if _, err := syntax.ParseDID(cli.UpstreamStation); err != nil {
			errs = append(errs, fmt.Errorf("--upstream-station: %w", err))
		}
		// Only a MoQ relay can serve one account's events (a per-DID track);
		// a WebSocket relay would hand this node every account's.
		for _, relay := range strings.Split(cli.RelayHost, ",") {
			if err := ValidateMoQOrigin(strings.TrimSpace(relay)); err != nil {
				errs = append(errs, fmt.Errorf("--upstream-station needs MoQ --relay-host entries: %w", err))
			}
		}
	}
	if cli.UpstreamStation != "" && !cli.Secure {
		// The advertised URL maps a wildcard bind (":38080") to 127.0.0.1,
		// so check the address the server actually listens on: plain-HTTP
		// OAuth must not be reachable from other machines.
		host, _, err := net.SplitHostPort(cli.HTTPAddr)
		if err != nil || (host != "localhost" && !net.ParseIP(host).IsLoopback()) {
			errs = append(errs, fmt.Errorf("local OAuth requires a loopback --http-addr (e.g. 127.0.0.1:38080) or --secure"))
		}
	} else if cli.PublicOAuth && !cli.Secure {
		origin, err := url.Parse(cli.OwnPublicURL())
		if err != nil || !net.ParseIP(origin.Hostname()).IsLoopback() {
			errs = append(errs, fmt.Errorf("local OAuth requires a loopback --http-addr or --secure"))
		}
	}
	return errors.Join(errs...)
}

// ValidateMoQOrigin rejects endpoints the raw-QUIC firehose consumer cannot use.
func ValidateMoQOrigin(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return fmt.Errorf("invalid MoQ firehose origin %q", raw)
	}
	switch u.Scheme {
	case "moqt", "moql", "moq", "moqs":
		return nil
	default:
		return fmt.Errorf("firehose %q must use a MoQ transport", raw)
	}
}

// PrepareConfig applies the defaults and process-level setup that used to be
// interleaved with the checks in Validate: data-dir substitution, SQL logging
// verbosity, host fallbacks, the firebase service account file, and the
// default replicator list. Everything here is in-memory or process-local, so
// callers that only want to know whether the configuration is sound can call
// CheckConfig instead.
func (cli *CLI) PrepareConfig() error {
	if cli.LivepeerGateway {
		log.MonkeypatchStderr()
		// Livepeer gateway configuration will be handled in the caller
		cli.LivepeerGatewayURL = "http://127.0.0.1:8935"
	}
	for _, dest := range cli.dataDirFlags {
		*dest = strings.Replace(*dest, SPDataDir, cli.DataDir, 1)
	}
	if !cli.SQLLogging {
		DisableSQLLogging()
	} else {
		EnableSQLLogging()
	}
	if cli.XXDeprecatedPublicHost != "" && cli.BroadcasterHost == "" {
		log.Warn(context.Background(), "public-host is deprecated, use broadcaster-host or server-host instead as appropriate")
		cli.BroadcasterHost = cli.XXDeprecatedPublicHost
	}
	if cli.ServerHost == "" && cli.BroadcasterHost != "" {
		cli.ServerHost = cli.BroadcasterHost
	}
	if cli.PublicOAuth {
		log.Warn(context.Background(), "--dev-public-oauth is set, this is not recommended for production")
	}
	if cli.FirebaseServiceAccountFile != "" {
		bs, err := os.ReadFile(cli.FirebaseServiceAccountFile)
		if err != nil {
			return err
		}
		cli.FirebaseServiceAccount = string(bs)
	}
	// Set default replicator if none specified
	if len(cli.Replicators) == 0 {
		cli.Replicators = []string{ReplicatorWebsocket}
	}
	if cli.TrustedTranscoders == nil {
		cli.TrustedTranscoders = []string{DefaultTrustedTranscoder}
	}
	return nil
}

// validateLiveCDN is validateVODCDN for the live segment CDN: a key
// without its provider, or a provider without a URL, is refused.
func (cli *CLI) validateLiveCDN() error {
	switch cli.LiveCDNProvider {
	case "":
		if cli.LiveBunnyTokenAuthKey != "" {
			return fmt.Errorf("--live-bunny-token-auth-key is set but --live-cdn-provider is not; set --live-cdn-provider=bunny")
		}
	case "bunny":
		if cli.LiveCDNURL == "" {
			return fmt.Errorf("--live-cdn-provider=bunny requires --live-cdn-url (the pull zone hostname)")
		}
	default:
		return fmt.Errorf("unknown --live-cdn-provider %q (supported: bunny)", cli.LiveCDNProvider)
	}
	if cli.LiveCDNURL != "" && cli.LiveCDNTokenTTL <= 0 {
		return fmt.Errorf("--live-cdn-token-ttl must be positive")
	}
	return nil
}

// validateVODCDN refuses half-configured CDN setups: provider flags
// without their provider, a provider without a CDN URL, or a log
// source missing one of its parts. Anything that passes here is a
// combination cdn.FromConfig can assemble without surprises.
func (cli *CLI) validateVODCDN() error {
	bunnyFlags := cli.BunnyTokenAuthKey != "" || cli.BunnyPullZone != "" ||
		cli.BunnyLogStorageZone != "" || cli.BunnyLogStorageKey != ""
	switch cli.VODCDNProvider {
	case "":
		if bunnyFlags {
			return fmt.Errorf("--bunny-* flags are set but --vod-cdn-provider is not; set --vod-cdn-provider=bunny")
		}
	case "bunny":
		if cli.VODCDNURL == "" {
			return fmt.Errorf("--vod-cdn-provider=bunny requires --vod-cdn-url (the pull zone hostname)")
		}
		logFlags := cli.BunnyPullZone != "" || cli.BunnyLogStorageZone != "" || cli.BunnyLogStorageKey != ""
		if logFlags && (cli.BunnyPullZone == "" || cli.BunnyLogStorageZone == "" || cli.BunnyLogStorageKey == "") {
			return fmt.Errorf("bunny log ingestion needs all of --bunny-pull-zone, --bunny-log-storage-zone and --bunny-log-storage-key")
		}
	default:
		return fmt.Errorf("unknown --vod-cdn-provider %q (supported: bunny)", cli.VODCDNProvider)
	}
	return nil
}

func (cli *CLI) DataFilePath(fpath []string) string {
	if cli.DataDir == "" {
		panic("no data dir configured")
	}
	// windows does not like colons
	safe := []string{}
	for _, p := range fpath {
		safe = append(safe, strings.ReplaceAll(p, ":", "-"))
	}
	fpath = append([]string{cli.DataDir}, safe...)
	fdpath := filepath.Join(fpath...)
	return fdpath
}

// does a file exist in our data dir?
func (cli *CLI) DataFileExists(fpath []string) (bool, error) {
	ddpath := cli.DataFilePath(fpath)
	_, err := os.Stat(ddpath)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

// write a file to our data dir
func (cli *CLI) DataFileWrite(fpath []string, r io.Reader, overwrite bool) error {
	fd, err := cli.DataFileCreate(fpath, overwrite)
	if err != nil {
		return err
	}
	defer fd.Close()
	_, err = io.Copy(fd, r)
	if err != nil {
		return err
	}

	return nil
}

// create a file in our data dir. don't forget to close it!
func (cli *CLI) DataFileCreate(fpath []string, overwrite bool) (*os.File, error) {
	ddpath := cli.DataFilePath(fpath)
	if !overwrite {
		exists, err := cli.DataFileExists(fpath)
		if err != nil {
			return nil, err
		}
		if exists {
			return nil, fmt.Errorf("refusing to overwrite file that exists: %s", ddpath)
		}
	}
	if len(fpath) > 1 {
		dirs, _ := filepath.Split(ddpath)
		err := os.MkdirAll(dirs, os.ModePerm)
		if err != nil {
			return nil, fmt.Errorf("error creating subdirectories for %s: %w", ddpath, err)
		}
	}
	return os.Create(ddpath)
}

// get a path to a segment file in our database
func (cli *CLI) SegmentFilePath(user string, file string) (string, error) {
	ext := filepath.Ext(file)
	base := strings.TrimSuffix(file, ext)
	aqt, err := aqtime.FromString(base)
	if err != nil {
		return "", err
	}
	fname := fmt.Sprintf("%s%s", aqt.FileSafeString(), ext)
	yr, mon, day, hr, min, _, _ := aqt.Parts()
	return cli.DataFilePath([]string{SegmentsDir, user, yr, mon, day, hr, min, fname}), nil
}

// get a path to a segment file in our database
func (cli *CLI) HLSDir(user string) (string, error) {
	return cli.DataFilePath([]string{SegmentsDir, "hls", user}), nil
}

// create a segment file in our database
func (cli *CLI) SegmentFileCreate(user string, aqt aqtime.AQTime, ext string) (*os.File, error) {
	fname := fmt.Sprintf("%s.%s", aqt.FileSafeString(), ext)
	yr, mon, day, hr, min, _, _ := aqt.Parts()
	return cli.DataFileCreate([]string{SegmentsDir, user, yr, mon, day, hr, min, fname}, false)
}

// ThumbnailFilePath returns the path to a user's current thumbnail. There is a
// single, continually-overwritten thumbnail per user, and a separate one for
// pre-live frames, which only the streamer's own go-live may use. The user is a
// DID (e.g. did:plc:...); DataFilePath strips the colons so the filename is
// safe on Windows.
func (cli *CLI) ThumbnailFilePath(user string, published bool) string {
	if !published {
		return cli.DataFilePath([]string{ThumbnailsDir, "prelive", fmt.Sprintf("%s.jpg", user)})
	}
	return cli.DataFilePath([]string{ThumbnailsDir, fmt.Sprintf("%s.jpg", user)})
}

// LatestThumbnailFilePath is the user's newest thumbnail, pre-live or public.
func (cli *CLI) LatestThumbnailFilePath(user string) string {
	pre, okPre := cli.ThumbnailModTime(user, false)
	pub, okPub := cli.ThumbnailModTime(user, true)
	return cli.ThumbnailFilePath(user, okPub && (!okPre || pub.After(pre)))
}

// ThumbnailModTime returns the modification time of a user's thumbnail and
// whether it exists. The mod time doubles as a "last seen live" signal.
func (cli *CLI) ThumbnailModTime(user string, published bool) (time.Time, bool) {
	fi, err := os.Stat(cli.ThumbnailFilePath(user, published))
	if err != nil {
		return time.Time{}, false
	}
	return fi.ModTime(), true
}

// ThumbnailWrite atomically (re)writes a user's thumbnail. The image is written
// to a temp file via the supplied function and renamed into place, so readers
// (and PDS uploads) never observe a half-written thumbnail.
func (cli *CLI) ThumbnailWrite(user string, published bool, write func(io.Writer) error) error {
	final := cli.ThumbnailFilePath(user, published)
	dir := filepath.Dir(final)
	if err := os.MkdirAll(dir, os.ModePerm); err != nil {
		return fmt.Errorf("error creating thumbnail dir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, "thumb-*.jpg")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op once the rename below succeeds
	if err := write(tmp); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), final)
}

// read a file from our data dir
func (cli *CLI) DataFileRead(fpath []string, w io.Writer) error {
	ddpath := cli.DataFilePath(fpath)

	fd, err := os.Open(ddpath)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, fd)
	if err != nil {
		return err
	}

	return nil
}

func (cli *CLI) HasMist() bool {
	return runtime.GOOS == "linux"
}

// type for comma-separated ethereum addresses
func (cli *CLI) AddressSliceFlag(name, defaultValue, usage string, dest *[]aqpub.Pub) urfavecli.Flag {
	*dest = []aqpub.Pub{}
	usage = fmt.Sprintf(`%s (default: "%s")`, usage, defaultValue)

	return &urfavecli.StringFlag{
		Name:  name,
		Usage: usage,
		Action: func(ctx context.Context, cmd *urfavecli.Command, s string) error {
			if s == "" {
				return nil
			}
			strs := strings.Split(s, ",")
			for _, str := range strs {
				pub, err := aqpub.FromHexString(str)
				if err != nil {
					return err
				}
				*dest = append(*dest, pub)
			}
			return nil
		},
		Sources: urfavecli.EnvVars(fmt.Sprintf("SP_%s", strings.ToUpper(strings.ReplaceAll(name, "-", "_")))),
	}
}

// Allowed reports whether did holds role, delegating to cli.Access when installed
// and falling back to environment-flag defaults before boot or in unit tests.
func (cli *CLI) Allowed(ctx context.Context, did, role string) bool {
	if cli.Access != nil {
		return cli.Access.Allowed(ctx, did, role)
	}
	if !access.ValidRole(role) {
		return false
	}
	if role == access.RoleAdmin {
		return did != "" && slices.Contains(cli.AdminDIDs, did)
	}
	if role == access.RoleSyndicate && cli.DisableSyndication {
		return false
	}
	if did != "" && slices.Contains(cli.AdminDIDs, did) {
		return true
	}
	switch role {
	case access.RoleStreamer:
		return cli.envStreamAllowed(did)
	case access.RoleVOD:
		if cli.WideOpen {
			return true
		}
		if cli.BetaInviteDID != "" {
			return false
		}
		return cli.envStreamAllowed(did)
	case access.RoleSyndicate:
		for _, d := range cli.Syndicate {
			if d == "*" || d == did {
				return true
			}
		}
		return false
	}
	return false
}

func (cli *CLI) envStreamAllowed(did string) bool {
	if cli.WideOpen {
		return true
	}
	openServer := len(cli.AllowedStreams) == 0 || (cli.TestStream && len(cli.AllowedStreams) == 1)
	isDIDKey := strings.HasPrefix(did, constants.DID_KEY_PREFIX)
	if openServer && !isDIDKey {
		return true
	}
	return slices.Contains(cli.AllowedStreams, did)
}

func (cli *CLI) StreamIsAllowed(did string) error {
	if cli.Allowed(context.Background(), did, access.RoleStreamer) {
		return nil
	}
	return fmt.Errorf("user %s is not allowed to stream on this node", did)
}

func (cli *CLI) BroadcasterDID() string {
	return fmt.Sprintf("did:web:%s", cli.BroadcasterHost)
}

func (cli *CLI) ServerDID() string {
	if cli.ServerHost == "" {
		return cli.BroadcasterDID()
	}
	return fmt.Sprintf("did:web:%s", cli.ServerHost)
}

func (cli *CLI) HasHTTPS() bool {
	return cli.Secure || cli.BehindHTTPSProxy
}

func (cli *CLI) DumpDebugSegment(ctx context.Context, name string, r io.Reader) {
	if cli.SegmentDebugDir == "" {
		return
	}
	go func() {
		err := os.MkdirAll(cli.SegmentDebugDir, 0755)
		if err != nil {
			log.Error(ctx, "failed to create debug directory", "error", err)
			return
		}
		now := aqtime.FromTime(time.Now())
		outFile := filepath.Join(cli.SegmentDebugDir, fmt.Sprintf("%s-%s", now.FileSafeString(), strings.ReplaceAll(name, ":", "-")))
		fd, err := os.Create(outFile)
		if err != nil {
			log.Error(ctx, "failed to create debug file", "error", err)
			return
		}
		defer fd.Close()
		_, err = io.Copy(fd, r)
		if err != nil {
			log.Error(ctx, "failed to copy debug file", "error", err)
			return
		}
		log.Log(ctx, "wrote debug file", "path", outFile)
	}()
}

func (cli *CLI) S3Configured() bool {
	return cli.S3Endpoint != "" && cli.S3Bucket != "" && cli.S3AccessKeyID != "" && cli.S3SecretAccessKey != ""
}

// S3Config assembles an s3.Config from the CLI's S3 flags.
func (cli *CLI) S3Config() s3.Config {
	return s3.Config{
		Endpoint:        cli.S3Endpoint,
		Bucket:          cli.S3Bucket,
		AccessKeyID:     cli.S3AccessKeyID,
		SecretAccessKey: cli.S3SecretAccessKey,
		Region:          cli.S3Region,
	}
}

// SetS3Config applies an s3.Config to the CLI's S3 fields — the inverse of
// S3Config, for processes (ingest workers) that receive the S3 destination over
// a handshake instead of from flags.
func (cli *CLI) SetS3Config(c s3.Config) {
	cli.S3Endpoint = c.Endpoint
	cli.S3Bucket = c.Bucket
	cli.S3AccessKeyID = c.AccessKeyID
	cli.S3SecretAccessKey = c.SecretAccessKey
	cli.S3Region = c.Region
}

// DebugRecordingFile is the write target returned by DebugRecordingCreate: an
// *os.File on local disk, or an S3 upload that commits on Close. Name() reports
// the destination (path or object key) for logging.
type DebugRecordingFile interface {
	io.WriteCloser
	Name() string
}

// DebugRecordingCreate opens a write target for a debug recording (RTMP/MKV
// dumps, WHIP rtcrec sessions). When S3 is configured the recording streams to
// an S3 object at the key formed by joining fpath with "/" (so the bucket
// mirrors the on-disk debug-recordings/<did>/<file> layout); otherwise it falls
// back to a local file under DataDir — the dev default. The returned value must
// be Closed to finalize (Close commits the S3 upload). overwrite only affects
// the local-disk path (S3 puts always overwrite).
func (cli *CLI) DebugRecordingCreate(ctx context.Context, fpath []string, contentType string, overwrite bool) (DebugRecordingFile, error) {
	if cli.S3Configured() {
		key := strings.Join(fpath, "/")
		// The recording outlives the ingest session's ctx: Close commits the upload
		// during teardown, after that ctx is typically cancelled — a cancelled ctx
		// here would abort the upload and lose the object. Callers bound the commit
		// with their own finalize waits instead.
		return s3.NewUploadWriter(context.WithoutCancel(ctx), s3.NewClient(cli.S3Config()), cli.S3Bucket, key, contentType)
	}
	return cli.DataFileCreate(fpath, overwrite)
}

func (cli *CLI) ShouldSyndicate(did string) bool {
	return cli.Allowed(context.Background(), did, access.RoleSyndicate)
}

// IsAdmin reports whether did holds the admin role.
func (cli *CLI) IsAdmin(did string) bool {
	return cli.Allowed(context.Background(), did, access.RoleAdmin)
}

// ClientIP is the address rate limits and playback sessions key on: the
// forwarded client when the request carries this node's proxy secret, the
// peer otherwise.
func (cli *CLI) ClientIP(header http.Header, remoteAddr string) string {
	if cli != nil && cli.ProxySecret != "" &&
		subtle.ConstantTimeCompare([]byte(header.Get("X-Proxy-Secret")), []byte(cli.ProxySecret)) == 1 {
		if fwd := header.Get("X-Forwarded-For"); fwd != "" {
			first, _, _ := strings.Cut(fwd, ",")
			if ip := strings.TrimSpace(first); ip != "" {
				return ip
			}
		}
	}
	ip, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return ip
}

// RenditionLadder is the rendition ladder this node transcodes
// (--transcode-renditions), validated at startup.
func (cli *CLI) RenditionLadder() []renditions.Rendition {
	ladder, err := renditions.Ladder(cli.TranscodeRenditions)
	if err != nil {
		return renditions.DesiredRenditions
	}
	return ladder
}
