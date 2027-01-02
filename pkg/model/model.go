package model

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/plugin/prometheus"
	"stream.place/streamplace/pkg/appbsky"
	"stream.place/streamplace/pkg/comatproto"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/ingdasl"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/placestream"
)

type ClipPlayableFunc func(ctx context.Context, uri string, rec *placestream.Video) bool

type DBModel struct {
	DB                  *gorm.DB
	clipPlayableChecker atomic.Pointer[ClipPlayableFunc]
}

func (m *DBModel) SetClipPlayableChecker(fn ClipPlayableFunc) {
	if fn == nil {
		m.clipPlayableChecker.Store(nil)
		return
	}
	m.clipPlayableChecker.Store(&fn)
}

type Model interface {
	CreatePlayerEvent(event PlayerEventAPI) error
	ListPlayerEvents(playerID string) ([]PlayerEvent, error)
	PlayerReport(playerID string) (map[string]any, error)
	ClearPlayerEvents() error

	GetIdentity(id string) (*Identity, error)
	UpdateIdentity(ident *Identity) error

	GetRepo(did string) (*Repo, error)
	GetRepoByHandle(handle string) (*Repo, error)
	GetRepoByHandleOrDID(arg string) (*Repo, error)
	GetRepoBySigningKey(signingKey string) (*Repo, error)
	GetAllRepos() ([]Repo, error)
	CountRepos() (int64, error)
	SearchReposByHandle(query string, limit int) ([]Repo, error)
	UpdateRepo(repo *Repo) error
	UpdateRepoIdentity(did, handle, pds string) ([]string, error)
	AdvanceRepoBackfill(ctx context.Context, did, version, rootCID, floor string, done bool) (bool, error)
	AdvanceRepoVersion(ctx context.Context, did, from, to string) (bool, error)
	MarkRepoForRepair(ctx context.Context, did, from string) (bool, error)
	SetRepoStatus(ctx context.Context, did string, status string) error
	TerminalRepoDIDs(ctx context.Context) ([]string, error)

	UpdateSigningKey(key *SigningKey) error
	GetSigningKey(ctx context.Context, did, repoDID string) (*SigningKey, error)
	RevokeSigningKey(ctx context.Context, uri, repoRev string, revokedAt time.Time) (*SigningKey, error)
	HasRepoSigningKey(did, repoDID string) (bool, error)
	GetSigningKeysForRepo(repoDID string) ([]SigningKey, error)

	CreateFollow(ctx context.Context, userDID, rev string, follow appbsky.GraphFollow) error
	GetUserFollowing(ctx context.Context, userDID string) ([]Follow, error)
	GetUserFollowers(ctx context.Context, userDID string) ([]Follow, error)
	GetUserFollowingUser(ctx context.Context, userDID, subjectDID string) (*Follow, error)
	CountFollowersBatch(ctx context.Context, dids []string) (map[string]int, error)
	DeleteFollow(ctx context.Context, userDID, rev string) error

	CreateFeedPost(ctx context.Context, post *FeedPost) error
	ListFeedPosts() ([]FeedPost, error)
	GetFeedPost(uri string) (*FeedPost, error)
	GetReplies(repoDID string) ([]appbsky.FeedDefs_PostView, error)

	CreateLivestream(ctx context.Context, ls *Livestream) error
	GetLivestream(uri string) (*Livestream, error)
	GetLatestLivestreamForRepo(repoDID string) (*Livestream, error)
	GetLivestreamsForRepoInRange(repoDID string, from, to time.Time) ([]Livestream, error)
	GetLivestreamByPostURI(postURI string) (*Livestream, error)
	GetLatestLivestreams(limit int, before *time.Time, dids []string) ([]Livestream, error)
	ListAnnouncedLivestreams(ctx context.Context, q AnnouncedLivestreamsQuery) ([]Livestream, error)

	CreateTeleport(ctx context.Context, tp *Teleport) error
	GetLatestTeleportForRepo(repoDID string) (*Teleport, error)
	GetTeleportForViewer(repoDID, resumeURI, resumeCID string) (*Teleport, error)
	GetActiveTeleportsForRepo(repoDID string) ([]Teleport, error)
	GetActiveTeleportsToRepo(targetDID string) ([]Teleport, error)
	GetTeleportByURI(uri string) (*Teleport, error)
	DeleteTeleport(ctx context.Context, uri string) error
	DenyTeleport(ctx context.Context, uri string) error

	CreateBlock(ctx context.Context, block *Block) error
	CreateVerification(ctx context.Context, v *Verification) error
	DeleteVerification(ctx context.Context, uri string) error
	DeleteMirroredLabels(ctx context.Context, labeler string) error
	CreateChatAccessRule(ctx context.Context, row *ChatAccessRule) error
	DeleteChatAccessRule(ctx context.Context, uri string) error
	ListChatAccessRules(ctx context.Context, repoDID string) ([]ChatAccessRule, error)
	ChatAccessSubjects(ctx context.Context) ([]string, map[string][]string, error)
	VerificationsFor(ctx context.Context, subjectDIDs []string, issuerDIDs []string) (map[string][]Verification, error)
	GetBlock(ctx context.Context, uri string) (*Block, error)
	GetUserBlock(ctx context.Context, userDID, subjectDID string) (*Block, error)
	DeleteBlock(ctx context.Context, uri string) error

	CreateChatMessage(ctx context.Context, message *ChatMessage) error
	MostRecentChatMessages(repoDID string, since time.Time) ([]placestream.ChatDefs_MessageView, error)
	GetChatMessage(uri string) (*ChatMessage, error)
	DeleteChatMessage(ctx context.Context, uri, repoRev string, deletedAt time.Time) (*ChatMessage, error)

	CreateGate(ctx context.Context, gate *Gate) error
	DeleteGate(ctx context.Context, uri string) error
	GetGate(ctx context.Context, uri string) (*Gate, error)
	GetUserGates(ctx context.Context, userDID string) ([]*Gate, error)

	CreatePinnedRecord(ctx context.Context, pin *PinnedRecord) error
	DeletePinnedRecord(ctx context.Context, uri string) error
	DeleteAllPinnedRecords(ctx context.Context, streamerDID string) error
	GetPinnedRecord(ctx context.Context, uri string) (*PinnedRecord, error)
	GetActivePinnedRecord(ctx context.Context, streamerDID string) (*PinnedRecord, error)

	CreateChatProfile(ctx context.Context, profile *ChatProfile) error
	GetChatProfile(ctx context.Context, repoDID string) (*ChatProfile, error)

	UpdateServerSettings(ctx context.Context, settings *ServerSettings) error
	GetServerSettings(ctx context.Context, server string, repoDID string) (*ServerSettings, error)
	DeleteServerSettings(ctx context.Context, server string, repoDID string) error

	CreateLabeler(did string) (*Labeler, error)
	GetLabeler(did string) (*Labeler, error)
	UpdateLabelerCursor(did string, cursor int64) error

	GetRelayCursor(host string) (*RelayCursor, error)
	UpsertRelayCursor(host string, cursor int64, lastEventTime int64) error

	CreateLabel(label *Label) error
	VerifiedAccounts(ctx context.Context, dids, labelers []string, now time.Time) ([]string, error)
	GetActiveLabels(uri string) ([]*comatproto.LabelDefs_Label, error)

	UpdateBroadcastOrigin(ctx context.Context, origin placestream.BroadcastOrigin, aturi syntax.ATURI) error
	GetRecentBroadcastOrigins(ctx context.Context) ([]placestream.BroadcastDefs_BroadcastOriginView, error)

	CreateMetadataConfiguration(ctx context.Context, metadata *MetadataConfiguration) error
	GetMetadataConfiguration(ctx context.Context, repoDID string) (*MetadataConfiguration, error)
	DeleteMetadataConfiguration(ctx context.Context, repoDID string) error

	CreateModerationDelegation(ctx context.Context, rec placestream.ModerationPermission, aturi syntax.ATURI) error
	DeleteModerationDelegation(ctx context.Context, repoDID, rkey string) error
	GetModerationDelegation(ctx context.Context, streamerDID, moderatorDID string) (*placestream.ModerationDefs_PermissionView, error)
	GetModerationDelegations(ctx context.Context, streamerDID, moderatorDID string) ([]placestream.ModerationDefs_PermissionView, error)
	GetModeratorDelegations(ctx context.Context, moderatorDID string) ([]placestream.ModerationDefs_PermissionView, error)
	GetStreamerModerators(ctx context.Context, streamerDID string) ([]placestream.ModerationDefs_PermissionView, error)

	GetRecommendation(userDID string) (*Recommendation, error)
	UpsertRecommendation(rec *Recommendation) error

	UpsertBskyProfile(ctx context.Context, aturi syntax.ATURI, profileBs []byte, wasStreamplace bool) error
	GetBskyProfile(ctx context.Context, did string, wasStreamplace bool) (*appbsky.ActorProfile, error)

	UpsertBadgeDef(ctx context.Context, def *BadgeDef) error
	DeleteBadgeDef(ctx context.Context, uri string) error
	GetBadgeDefByURI(ctx context.Context, uri string) (*BadgeDef, error)
	UpsertBadgeIssuance(ctx context.Context, issuance *BadgeIssuance) error
	DeleteBadgeIssuance(ctx context.Context, uri string) error
	GetBadgeIssuanceByURI(ctx context.Context, uri string) (*BadgeIssuance, error)
	GetBadgeIssuancesForRecipient(ctx context.Context, recipientDID string) ([]*BadgeIssuance, error)

	UpsertVideo(ctx context.Context, rec placestream.Video, aturi syntax.ATURI) error
	UpsertClipVideo(ctx context.Context, rec placestream.Video, aturi syntax.ATURI, sourceStreamerDID string) error
	DeleteVideo(ctx context.Context, uri string) error
	GetVideoByURI(ctx context.Context, uri string) (*placestream.Video, error)
	GetVideoRowByURI(ctx context.Context, uri string) (*Video, error)
	GetVideosForRepos(ctx context.Context, repoDIDs []string) ([]*Video, error)
	GetLatestVideosForRepo(ctx context.Context, repoDID string, limit int) ([]*Video, error)
	SetClipPlayableChecker(fn ClipPlayableFunc)

	UpsertMediaTrack(ctx context.Context, rec placestream.MediaTrack, aturi syntax.ATURI) error
	DeleteMediaTrack(ctx context.Context, uri string) error
	UpsertMuxlTrack(ctx context.Context, rec ingdasl.MuxlTrack, aturi syntax.ATURI, cid string, data []byte) error
	GetMediaTrackByURI(ctx context.Context, uri string) (*MediaTrack, error)
	TrackBlobs(ctx context.Context, tracks []comatproto.RepoStrongRef) ([]string, error)
	GetMediaTracksByBlob(ctx context.Context, blob string) ([]*MediaTrack, error)
	GetMediaTracksByRepoBlob(ctx context.Context, did, cid string) ([]*MediaTrack, error)
	GetDerivedTracks(ctx context.Context, sourceCIDs, sourceURIs []string, role string) ([]*MediaTrack, error)

	UpsertTamlTranscript(ctx context.Context, rec ingdasl.TamlTranscript, aturi syntax.ATURI) error
	UpsertTamlChunk(ctx context.Context, rec ingdasl.TamlChunk, aturi syntax.ATURI) error
	DeleteTamlRecord(ctx context.Context, uri string) error
	GetTamlTranscriptsByMedia(ctx context.Context, mediaURI string) ([]*TamlTranscript, error)
	GetTamlChunks(ctx context.Context, uris []string) ([]*TamlChunk, error)

	UpsertMediaOrigin(ctx context.Context, rec placestream.MediaOrigin, aturi syntax.ATURI) error
	UpsertOwnMediaOriginAt(ctx context.Context, serverDID, rkey, blobCID string, size int64, mimeType string) error
	OwnMediaOriginURI(ctx context.Context, serverDID, blobCID string) (string, error)
	UpsertOwnMediaOrigin(ctx context.Context, serverDID, blobCID string, size int64, mimeType string) error
	DeleteMediaOrigin(ctx context.Context, uri string) error
	GetMediaOriginByURI(ctx context.Context, uri string) (placestream.MediaOrigin, error)
	GetMediaOriginsByBlob(ctx context.Context, blob string) ([]*MediaOrigin, error)

	UpsertBetaInvite(ctx context.Context, rec placestream.BetaInvite, aturi syntax.ATURI) error
	DeleteBetaInvite(ctx context.Context, uri string) error
	HasBetaInvite(ctx context.Context, fromRepoDID, subjectDID, feature string) (bool, error)
	ListBetaInvites(ctx context.Context, fromRepoDID string) ([]BetaInvite, error)
	UpsertBetaRequest(ctx context.Context, rec placestream.BetaRequest, aturi syntax.ATURI) error
	DeleteBetaRequest(ctx context.Context, uri string) error
	HasBetaRequest(ctx context.Context, subjectDID, feature string) (bool, error)

	UpsertMediaViewCount(ctx context.Context, rec placestream.MediaViewCount, aturi syntax.ATURI) error
	DeleteMediaViewCount(ctx context.Context, uri string) error
	GetMediaViewCountByURI(ctx context.Context, uri string) (*placestream.MediaViewCount, error)
	GetVideoView(ctx context.Context, uri string) (*placestream.MediaGetVideo_VideoView, error)
	GetVideoList(ctx context.Context, repoDID string, limit int, cursor string, hostedByServerDID string) (placestream.MediaGetVideoList_Output, error)
	WalkVideoContentBlobs(ctx context.Context, visit func(string) error) error

	CreateVodComment(ctx context.Context, comment *VodComment) error
	DeleteVodComment(ctx context.Context, uri, repoRev string, deletedAt time.Time) error
	GetVodComment(uri string) (*VodComment, error)
	GetCommentsForVideo(ctx context.Context, videoURI string, limit int, cursor *time.Time) ([]placestream.VodDefs_CommentView, *time.Time, error)

	CreateLike(ctx context.Context, like *Like) error
	DeleteLike(ctx context.Context, uri string) error
	GetLike(uri string) (*Like, error)
	GetLikeBySubjectAndUser(ctx context.Context, subject string, repoDID string) (*Like, error)
	GetLikesForSubject(ctx context.Context, subject string, limit int, cursor *time.Time) ([]placestream.GetLikes_LikeView, int64, *time.Time, error)
	GetLikeCount(ctx context.Context, subject string) (int64, error)

	CreateVodGate(ctx context.Context, gate *VodGate) error
	DeleteVodGate(ctx context.Context, uri string) error
	GetVodGate(ctx context.Context, uri string) (*VodGate, error)
	GetUserVodGates(ctx context.Context, userDID string) ([]*VodGate, error)

	CreateClipGate(ctx context.Context, gate *ClipGate) error
	DeleteClipGate(ctx context.Context, uri string) error
	GetClipGate(ctx context.Context, uri string) (*ClipGate, error)
	GetUserClipGates(ctx context.Context, userDID string) ([]*ClipGate, error)
	HasClipGateForURI(ctx context.Context, clipURI string) (bool, error)
	HasClipGates(ctx context.Context, repoDIDs []string) (bool, error)
	IsClipGated(ctx context.Context, clipURI, sourceStreamerDID string) (bool, error)
}

// DBRevision selects the on-disk index schema. A new revision is rebuilt with streamplace sync.
var DBRevision = 6

// MakeDB opens the index with the default connection pool. Callers with a
// configured pool size (--index-db-connections) use [MakeDBConns].
func MakeDB(dbURL string) (Model, error) {
	return MakeDBConns(dbURL, config.DefaultIndexDBConnections)
}

// MakeDBConns opens the index with a pool of conns sqlite connections.
// conns <= 0 means the default. conns == 1 deliberately restores the
// historical single-connection arrangement -- pragmas applied by Exec, default
// synchronous level -- as the slower-but-safer fallback.
func MakeDBConns(dbURL string, conns int) (Model, error) {
	sqliteSuffix := dbURL
	if dbURL != ":memory:" {
		// Ensure dbURL exists as a directory on the filesystem
		if err := os.MkdirAll(dbURL, os.ModePerm); err != nil {
			return nil, fmt.Errorf("error creating database directory: %w", err)
		}
		dbPath := filepath.Join(dbURL, fmt.Sprintf("index_%d.sqlite", DBRevision))
		sqliteSuffix = dbPath
		// if this isn't ":memory:", ensure that directory exists (eg, if db
		// file is being initialized)
		if err := os.MkdirAll(filepath.Dir(sqliteSuffix), os.ModePerm); err != nil {
			return nil, fmt.Errorf("error creating database path: %w", err)
		}
	}
	log.Log(context.Background(), "starting database", "dbURL", sqliteSuffix)
	// The pragmas ride in the DSN because they are per-connection settings and
	// this pool has more than one: an Exec would configure whichever connection
	// happened to serve it and leave the rest at defaults. (That, historically,
	// is exactly what produced the "database is locked" 500s that forced the
	// single-connection era: one connection had the busy timeout, the rest had
	// zero and failed instantly on any collision.)
	//
	//   - _busy_timeout: wait for a lock another connection (or the second
	//     process: `streamplace sync` warming a new index) holds, instead of
	//     failing the query with SQLITE_BUSY.
	//   - _journal_mode=WAL: readers run against a snapshot while a writer
	//     writes. This is what lets a boot-time reindex proceed without
	//     blocking the requests the node is serving.
	//   - _synchronous=NORMAL: WAL's standard pairing -- fsync at checkpoints
	//     rather than every commit. A power loss can cost the tail since the
	//     last checkpoint, which this index is allowed to lose: everything in
	//     it is re-derivable from the network, and the sweep re-derives it.
	//   - _txlock=immediate: explicit transactions take the write lock up
	//     front instead of upgrading mid-transaction, which is the classic
	//     multi-connection sqlite deadlock.
	pool := conns
	if pool <= 0 {
		pool = config.DefaultIndexDBConnections
	}
	if sqliteSuffix == ":memory:" {
		// A pool of :memory: connections would each open a PRIVATE empty
		// database -- with :memory:, one connection IS the database. Tests use
		// this; they keep the old single-connection arrangement.
		pool = 1
	}
	dsn := sqliteSuffix
	if pool > 1 {
		dsn = fmt.Sprintf("file:%s?_busy_timeout=%d&_journal_mode=WAL&_synchronous=NORMAL&_txlock=immediate",
			sqliteSuffix, SQLiteBusyTimeout.Milliseconds())
	}
	dial := sqlite.Open(dsn)

	db, err := gorm.Open(dial, &gorm.Config{
		SkipDefaultTransaction: true,
		TranslateError:         true,
		Logger:                 config.GormLogger,
	})
	if err != nil {
		return nil, fmt.Errorf("error starting database: %w", err)
	}
	err = db.Exec("PRAGMA journal_mode=WAL;").Error
	if err != nil {
		return nil, fmt.Errorf("error setting journal mode: %w", err)
	}
	if err := SetSQLiteBusyTimeout(db); err != nil {
		return nil, err
	}

	err = db.Use(prometheus.New(prometheus.Config{
		DBName:          "index",
		RefreshInterval: 10,
		StartServer:     false,
	}))
	if err != nil {
		return nil, fmt.Errorf("error using prometheus plugin: %w", err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		return nil, fmt.Errorf("error getting database: %w", err)
	}
	sqlDB.SetMaxOpenConns(pool)
	sqlDB.SetMaxIdleConns(pool)
	for _, model := range []any{
		PlayerEvent{},
		Identity{},
		Repo{},
		SigningKey{},
		Follow{},
		FeedPost{},
		Livestream{},
		Block{},
		ChatMessage{},
		ChatProfile{},
		Gate{},
		PinnedRecord{},
		ServerSettings{},
		Labeler{},
		RelayCursor{},
		Label{},
		BroadcastOrigin{},
		MetadataConfiguration{},
		Teleport{},
		ModerationDelegation{},
		Recommendation{},
		BskyProfile{},
		BadgeDef{},
		BadgeIssuance{},
		Video{},
		MediaTrack{},
		MediaTrackSource{},
		TamlTranscript{},
		TamlChunk{},
		MediaOrigin{},
		MediaViewCount{},
		BetaInvite{},
		BetaRequest{},
		VodComment{},
		Like{},
		VodGate{},
		ClipGate{},
		Verification{},
		ChatAccessRule{},
	} {
		err = db.AutoMigrate(model)
		if err != nil {
			return nil, err
		}
	}
	if err := migrateModerationDelegationKeys(context.Background(), db); err != nil {
		return nil, fmt.Errorf("migrating moderation delegation keys: %w", err)
	}
	dbModel := &DBModel{DB: db}
	if err := backfillVideoSourceStreamers(context.Background(), dbModel); err != nil {
		return nil, fmt.Errorf("backfilling video source streamers: %w", err)
	}
	if err := backfillMediaTrackSources(context.Background(), dbModel); err != nil {
		return nil, fmt.Errorf("backfilling media track sources: %w", err)
	}
	return dbModel, nil
}

// SQLiteBusyTimeout is how long a sqlite connection waits for a lock another
// connection holds before giving up with SQLITE_BUSY. That other connection
// is usually a sibling in this process's own pool (writers serialize on
// sqlite's write lock; readers never wait under WAL), and occasionally a
// second process: `streamplace sync` warming a new index revision while the
// server runs.
const SQLiteBusyTimeout = 5 * time.Second

// A pool larger than one is what makes WAL worth having: reads run against a
// snapshot on their own connections while a writer writes, so a boot-time
// reindex or a busy sweep stops queueing every request behind it. Writes still
// serialize -- on sqlite's write lock, waiting up to [SQLiteBusyTimeout] -- so
// the pool size (--index-db-connections, [config.DefaultIndexDBConnections])
// helps read concurrency only, and modestly: past a handful of connections the
// single write lock is the ceiling.

// SetSQLiteBusyTimeout applies [SQLiteBusyTimeout] to an open sqlite database.
// It is a per-connection setting, which is why it is set on the pool rather
// than being part of the DSN nothing else in here uses.
func SetSQLiteBusyTimeout(db *gorm.DB) error {
	ms := SQLiteBusyTimeout.Milliseconds()
	if err := db.Exec(fmt.Sprintf("PRAGMA busy_timeout = %d;", ms)).Error; err != nil {
		return fmt.Errorf("error setting busy timeout: %w", err)
	}
	return nil
}
