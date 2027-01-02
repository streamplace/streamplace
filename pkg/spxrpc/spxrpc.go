package spxrpc

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/labstack/echo/v4"
	"github.com/patrickmn/go-cache"
	"github.com/slok/go-http-metrics/middleware"
	echomiddleware "github.com/slok/go-http-metrics/middleware/echo"
	"github.com/streamplace/oatproxy/pkg/oatproxy"
	"golang.org/x/sync/semaphore"
	"golang.org/x/sync/singleflight"
	"stream.place/streamplace/pkg/aqhttp"
	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/blob"
	"stream.place/streamplace/pkg/bus"
	"stream.place/streamplace/pkg/captions"
	"stream.place/streamplace/pkg/cdn/providers"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/localdb"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/media"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/statedb"
	"stream.place/streamplace/pkg/upload"
	"stream.place/streamplace/pkg/viewlog"
	"stream.place/streamplace/pkg/vod"
)

type Server struct {
	e               *echo.Echo
	cli             *config.CLI
	model           model.Model
	OGImageCache    *cache.Cache
	LiveUsersCache  *cache.Cache
	GameSearchCache *cache.Cache
	TypeaheadCache  *cache.Cache
	ScoreCache      *cache.Cache
	accountDates    *cache.Cache
	accountLookups  singleflight.Group
	accountSlots    *semaphore.Weighted
	ATSync          *atproto.ATProtoSynchronizer
	statefulDB      *statedb.StatefulDB
	sessionKeyCache atomic.Pointer[[]byte]
	favicon         encodedFavicon
	bus             *bus.Bus
	op              *oatproxy.OATProxy
	localDB         localdb.LocalDB
	mm              *media.MediaManager
	uploadManager   *upload.Manager
	// playbackStore is where VOD blobs + metafiles + per-track init
	// segments live. Matches the blob.Store the VOD processor writes
	// into (vod.BlobsPrefix + <cid>.{mp4,json}).
	playbackStore blob.Store
	// viewLog records playback request events (manifest + segment
	// fetches) for later view-count aggregation. Optional; nil when
	// --view-log-flush-interval is 0 or no playback store is wired.
	viewLog *viewlog.Writer
	// cdn is the VOD CDN configuration playlists are generated
	// against (URL + URL signer). Zero-valued for self-hosted.
	cdn vodCDN
	// live is the live-segment CDN configuration media playlists are
	// generated against. Zero-valued for self-hosted.
	live              liveCDN
	aliases           map[string]string
	identityDirectory func() identity.Directory
	identityRefreshes *cache.Cache
	// VideoCaptions supplies the caption tracks of videos for playlists,
	// listTracks, and getCaptions. nil means videos have no caption tracks.
	VideoCaptions captions.VideoCaptions
	// MoqURL reports the node's Media over QUIC URL for getBroadcaster;
	// nil when the node has no listener.
	MoqURL func() string
	// Recordings keeps the track records of livestreams and their clips.
	Recordings *vod.Recordings
	// ViewCounter counts VOD views as playback starts; nil when live
	// counting is off.
	ViewCounter *viewlog.LiveCounter
	// WebsocketLimiter caps a client's open websockets; nil for no cap.
	WebsocketLimiter interface {
		AddConnection(ip string) bool
		RemoveConnection(ip string)
	}
	vodCache vodPartsCache
	// TranscodeTrust overrides the default transcoder trust policy (tests / custom setups).
	TranscodeTrust   media.TranscodeTrust
	derivedPulls     singleflight.Group
	derivedPullSlots *semaphore.Weighted
	derivedPullHTTP  *http.Client
	derivedOriginURL func(ctx context.Context, serverDID string) (string, error)
}

// vodCDN returns the playlist-generation CDN settings.
func (s *Server) vodCDN() vodCDN { return s.cdn }

func NewServer(ctx context.Context, cli *config.CLI, model model.Model, statefulDB *statedb.StatefulDB, op *oatproxy.OATProxy, mdlw middleware.Middleware, atsync *atproto.ATProtoSynchronizer, bus *bus.Bus, ldb localdb.LocalDB, mm *media.MediaManager, um *upload.Manager, playbackStore blob.Store, viewLog *viewlog.Writer, aliases map[string]string) (*Server, error) {
	e := echo.New()
	// Nodes terminate TLS themselves: X-Forwarded-For is client-controlled.
	e.IPExtractor = echo.ExtractIPDirect()
	provider, err := providers.FromConfig(cli)
	if err != nil {
		return nil, err
	}
	var vcdn vodCDN
	if provider != nil {
		vcdn = vodCDN{URL: cli.VODCDNURL, Signer: provider.Signer}
	}
	liveProvider, err := providers.LiveFromConfig(cli)
	if err != nil {
		return nil, err
	}
	var lcdn liveCDN
	if liveProvider != nil {
		lcdn = liveCDN{URL: cli.LiveCDNURL, Signer: liveProvider.Signer, TTL: cli.LiveCDNTokenTTL}
	}
	s := &Server{
		e:                e,
		cli:              cli,
		cdn:              vcdn,
		live:             lcdn,
		model:            model,
		OGImageCache:     cache.New(5*time.Minute, 10*time.Minute),
		LiveUsersCache:   cache.New(30*time.Second, 60*time.Second),
		GameSearchCache:  cache.New(60*time.Second, 2*time.Minute),
		TypeaheadCache:   cache.New(60*time.Second, 2*time.Minute),
		ScoreCache:       cache.New(30*time.Second, 60*time.Second),
		accountDates:     cache.New(24*time.Hour, time.Hour),
		accountSlots:     semaphore.NewWeighted(maxAccountLookups),
		derivedPullSlots: semaphore.NewWeighted(maxDerivedPulls),
		ATSync:           atsync,
		statefulDB:       statefulDB,
		bus:              bus,
		op:               op,
		localDB:          ldb,
		mm:               mm,
		uploadManager:    um,
		playbackStore:    playbackStore,
		viewLog:          viewLog,
		aliases:          aliases,
	}
	s.identityRefreshes = newIdentityRefreshCache()
	if atsync != nil {
		s.identityDirectory = atsync.IdentityDirectory
	}
	s.registerModelHooks()
	e.Use(s.ErrorHandlingMiddleware())
	e.Use(s.ContextPreservingMiddleware())
	e.Use(captionPushBodyLimitMiddleware())
	e.Use(echomiddleware.Handler("", mdlw))
	s.useAuthMiddleware(e)
	err = s.RegisterHandlersPlacestream(e)
	if err != nil {
		return nil, err
	}
	err = s.RegisterHandlersAppbsky(e)
	if err != nil {
		return nil, err
	}
	err = s.RegisterHandlersGamesgamesgamesgamesgames(e)
	if err != nil {
		return nil, err
	}
	err = s.RegisterHandlersComatproto(e)
	if err != nil {
		return nil, err
	}
	e.GET("/xrpc/_health", func(c echo.Context) error {
		return c.JSON(http.StatusOK, map[string]string{"version": fmt.Sprintf("streamplace %s", cli.Build.Version)})
	})
	e.GET("/xrpc/com.atproto.sync.subscribeRepos", s.HandleComAtprotoSyncSubscribeRepos)
	e.GET("/xrpc/place.stream.live.subscribeSegments", s.handlePlaceStreamLiveSubscribeSegments)
	e.GET("/xrpc/place.stream.media.subscribeViewCounts", s.handlePlaceStreamMediaSubscribeViewCounts)
	e.POST("/xrpc/com.atproto.space.confirmRegistration", s.handleComAtprotoSpaceConfirmRegistration)
	e.POST("/xrpc/com.atproto.space.notifySpaceUpdate", s.handleComAtprotoSpaceNotifySpaceUpdate)
	// Reports select a labeler and attach evidence before forwarding to the PDS.
	e.POST("/xrpc/com.atproto.moderation.createReport", s.HandleComAtprotoModerationCreateReport)
	// Override the auto-generated playback stubs: the wrapper in
	// stubs.go hard-codes status 200 + content-type, but we need
	// 206 Partial Content for HTTP Range on getVideoBlob and the
	// `application/vnd.apple.mpegurl` MIME for getVideoPlaylist.
	// Registering AFTER RegisterHandlersPlacestream wins because
	// echo's last-write-wins for exact-match routes.
	e.GET("/xrpc/place.stream.playback.getVideoBlob", s.HandleGetVideoBlob)
	e.GET("/xrpc/place.stream.playback.getVideoPlaylist", s.HandleGetVideoPlaylist)
	e.GET("/xrpc/place.stream.playback.getVideoManifest", s.HandleGetVideoManifest)
	e.GET("/xrpc/place.stream.playback.getVideoStoryboard", s.HandleGetVideoStoryboard)
	e.GET("/xrpc/place.stream.playback.getVideoStoryboardSheet", s.HandleGetVideoStoryboardSheet)
	// Live HLS, same override rationale (Range + mpegurl), served from the
	// in-memory live window instead of a stored metafile.
	e.GET("/xrpc/place.stream.playback.getLivePlaylist", s.HandleGetLivePlaylist)
	e.GET("/xrpc/place.stream.playback.getLiveSegment", s.HandleGetLiveSegment)
	// The same segments under a path-shaped URL, for a CDN pulling from
	// this node (see liveCDN): one cacheable, signable path per segment.
	e.GET(liveSegmentPathRoute, s.HandleGetLiveSegmentPath)
	// getCaptions sets its own Content-Type and Content-Disposition, which the
	// generated stub's fixed octet-stream response cannot.
	e.GET("/xrpc/place.stream.caption.getCaptions", s.HandleGetCaptions)
	// Clips stream with a Content-Length the generated stub can't set.
	e.GET("/xrpc/place.stream.live.getClip", s.HandleGetClip)
	e.GET("/xrpc/place.stream.playback.getVideoClip", s.HandleGetVideoClip)
	// Bluesky's video service API; uploadVideo and getJobStatus answer with
	// bare jobStatus objects, which the generated stubs can't produce.
	e.GET("/xrpc/app.bsky.video.getUploadLimits", s.HandleBskyGetUploadLimits)
	e.POST("/xrpc/app.bsky.video.uploadVideo", s.HandleBskyUploadVideo)
	e.GET("/xrpc/app.bsky.video.getJobStatus", s.HandleBskyGetJobStatus)
	e.GET("/watch/:did/:cid/:file", s.HandleBskyWatch)
	// glex code-generated these but we want them just passed upstream
	e.POST("/xrpc/com.atproto.repo.createRecord", s.HandleWildcard)
	e.POST("/xrpc/com.atproto.repo.putRecord", s.HandleWildcard)
	e.POST("/xrpc/com.atproto.repo.deleteRecord", s.HandleWildcard)
	e.GET("/xrpc/*", s.HandleWildcard)
	e.POST("/xrpc/*", s.HandleWildcard)
	return s, nil
}

func (s *Server) isLocalPDS(ctx context.Context, repo string) (bool, string, error) {
	// Our own repositories are local even when their DID documents cannot be fetched.
	if repo == s.cli.BroadcasterDID() || repo == s.cli.ServerDID() {
		return true, "", nil
	}
	did, svc, _, err := s.resolveRepoService(ctx, repo)
	if err != nil {
		return false, "", fmt.Errorf("resolveRepoService: %w", err)
	}
	if did == s.cli.BroadcasterDID() || did == s.cli.ServerDID() {
		return true, svc, nil
	}
	return false, svc, nil
}

// PublicHost is the host the client used: an edge proxy's X-Forwarded-Host,
// else the request's Host.
func PublicHost(req *http.Request) string {
	if h := req.Header.Get("X-Forwarded-Host"); h != "" {
		return h
	}
	return req.Host
}

// isServerPDS returns true if the request arrived on the ServerHost (server-local PDS).
// When ServerHost == BroadcasterHost (single-node), always returns true — the server
// PDS is the only PDS and the lexicon repo is not directly exposed.
func (s *Server) isServerPDS(ctx context.Context) bool {
	if s.cli.ServerHost == s.cli.BroadcasterHost {
		return true
	}
	ec, ok := ctx.Value(echoContextKey).(echo.Context)
	if !ok {
		return false
	}
	return PublicHost(ec.Request()) == s.cli.ServerHost
}

const repoProxyHeader = "X-Streamplace-Repo-Proxy"

func makeUnauthenticatedRequest(ctx context.Context, service, method string, params map[string]interface{}, out interface{}) error {
	// Only forward once: a stale PDS endpoint may route back to this node
	// under an alias, or to another Streamplace node that would proxy again.
	if ec, ok := ctx.Value(echoContextKey).(echo.Context); ok && ec.Request().Header.Get(repoProxyHeader) != "" {
		return echo.NewHTTPError(http.StatusLoopDetected, "repository proxy loop detected")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	u, err := url.Parse(fmt.Sprintf("%s/xrpc/%s", service, method))
	if err != nil {
		return fmt.Errorf("failed to parse URL: %w", err)
	}

	// add query parameters
	query := u.Query()
	for k, v := range params {
		query.Set(k, fmt.Sprintf("%v", v))
	}
	u.RawQuery = query.Encode()

	log.Debug(ctx, "making unauthenticated request", "url", u.String())

	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set(repoProxyHeader, "true")

	resp, err := aqhttp.Client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to make request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusLoopDetected {
		return echo.NewHTTPError(http.StatusLoopDetected, "repository proxy loop detected")
	}
	if resp.StatusCode >= 400 && resp.StatusCode < 500 {
		// Pass an XRPC error such as RecordNotFound through, so clients can
		// tell a missing record from a failure.
		var xe struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&xe) == nil && xe.Error != "" {
			return echo.NewHTTPError(resp.StatusCode, map[string]string{"error": xe.Error, "message": xe.Message})
		}
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("upstream request failed with status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response body: %w", err)
	}

	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("failed to unmarshal response: %w", err)
	}

	return nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.e.ServeHTTP(w, r)
}

const AccountDeactivated = "AccountDeactivated"

func (s *Server) ErrorHandlingMiddleware() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			err := next(c)
			if err == nil {
				return nil
			}
			// this can mean we missed a PDS migration and need to refresh identity
			if strings.Contains(err.Error(), AccountDeactivated) {
				session := GetCaller(c.Request().Context())
				if session != nil {
					_, err := s.ATSync.RefreshIdentity(c.Request().Context(), session.DID)
					if err != nil {
						return err
					}
				}
			}
			httpError, ok := err.(*echo.HTTPError)
			if ok {
				log.Error(c.Request().Context(), "http error", "code", httpError.Code, "message", httpError.Message, "internal", httpError.Internal)
				return err
			}
			log.Error(c.Request().Context(), "unhandled error", "error", err)
			return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
		}
	}
}

// unique type to prevent assignment.
type echoContextKeyType struct{}

// singleton value to identify our logging metadata in context
var echoContextKey = echoContextKeyType{}

func (s *Server) ContextPreservingMiddleware() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			ctx := c.Request().Context()
			if ctx == nil {
				ctx = context.Background()
			}
			ctx = context.WithValue(ctx, echoContextKey, c)
			c.SetRequest(c.Request().WithContext(ctx))
			return next(c)
		}
	}
}
