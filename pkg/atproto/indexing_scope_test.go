package atproto

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	indigoatproto "github.com/bluesky-social/indigo/api/atproto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/streamplace/oatproxy/pkg/oatproxy"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/constants"
	"stream.place/streamplace/pkg/crypto/spkey"
	"stream.place/streamplace/pkg/devenv"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/statedb"
)

func indexingSession(did, handle string) *oatproxy.OAuthSession {
	expires := time.Now().UTC().Add(time.Hour)
	return &oatproxy.OAuthSession{
		DID: did, Handle: handle, DownstreamDPoPJKT: "jkt-" + did,
		DownstreamAccessToken: "local", UpstreamAccessToken: "station",
		UpstreamAccessTokenExp: &expires, UpstreamRefreshToken: "refresh",
	}
}

func TestUpstreamIndexingRejectsUnrelatedNetworkWork(t *testing.T) {
	ctx := t.Context()
	atsync, mod, _ := offlineSynchronizer(t)
	atsync.CLI.UpstreamStation = "did:web:station.test"
	var requests atomic.Int64
	pds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer pds.Close()
	oldClient := SyncHTTPClient
	SyncHTTPClient = pds.Client()
	t.Cleanup(func() { SyncHTTPClient = oldClient })
	const did = "did:plc:aaaaaaaaaaaaaaaaaaaaaaaa"
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{
		DID: syntax.DID(did), Handle: syntax.Handle("unrelated.test"),
		Services: map[string]identity.ServiceEndpoint{
			"atproto_pds":     {Type: "AtprotoPersonalDataServer", URL: pds.URL},
			"atproto_labeler": {Type: "AtprotoLabeler", URL: pds.URL},
		},
	})
	atsync.PLCDirectory, atsync.CachedPLCDirectory = dir, dir
	// This repo was indexed before switching from station/server mode. A
	// cached row, even a complete one, does not make its owner a local user.
	require.NoError(t, mod.UpdateRepo(&model.Repo{
		DID: did, Handle: "unrelated.test", PDS: pds.URL,
		Version: "3lprev0000000", BackfillFloor: "3lprev0000000",
	}))
	require.NoError(t, atsync.StatefulDB.AddRepo(did, nil))
	operations := []struct {
		name string
		run  func() error
	}{
		{"explicit DID", func() error { _, err := atsync.SyncBlueskyRepo(ctx, did, mod); return err }},
		{"explicit handle", func() error { _, err := atsync.SyncBlueskyRepo(ctx, "unrelated.test", mod); return err }},
		{"cached DID", func() error { _, err := atsync.SyncBlueskyRepoCached(ctx, did); return err }},
		{"cached handle", func() error { _, err := atsync.SyncBlueskyRepoCached(ctx, "unrelated.test"); return err }},
		{"history", func() error { _, _, err := atsync.DeepenRepo(ctx, did); return err }},
		{"head", func() error {
			ident, err := dir.LookupDID(ctx, syntax.DID(did))
			require.NoError(t, err)
			_, err = atsync.headRev(ctx, ident)
			return err
		}},
		{"identity", func() error { _, err := atsync.RefreshIdentity(ctx, did); return err }},
		{"verifier seed", func() error { return atsync.seedVerifier(ctx, did) }},
		{"label seed", func() error { return atsync.seedLabels(ctx, did, []string{"verified"}) }},
		{"label firehose", func() error { return atsync.StartLabelerFirehoseRetry(ctx, did) }},
		{"record event", func() error {
			return atsync.handleCreateUpdate(ctx, did, syntax.RecordKey("key"), nil, "", syntax.NSID("place.stream.chat.message"), false, false, "")
		}},
	}
	for _, op := range operations {
		t.Run(op.name, func(t *testing.T) {
			require.ErrorIs(t, op.run(), ErrRepoNotLocal)
			require.Zero(t, requests.Load(), "unauthorized work must never reach the PDS")
		})
	}
	// A filtered firehose commit would ordinarily advance the old repo's rev;
	// unrelated events must not mutate its index or schedule repair work.
	atsync.handleCommitEventOps(ctx, commitEvent(did, "3lprev0000000", "3lprev0000001"))
	atsync.handleIdentityEventOps(ctx, &indigoatproto.SyncSubscribeRepos_Identity{Did: did})
	stored, err := mod.GetRepo(did)
	require.NoError(t, err)
	require.Equal(t, "3lprev0000000", stored.Version)
	candidates, err := atsync.sweepCandidates(ctx)
	require.NoError(t, err)
	require.Empty(t, candidates)
	items, _, err := atsync.deepenCandidates(ctx)
	require.NoError(t, err)
	require.Empty(t, items)
	atsync.feedUnresolved(ctx, []sweepItem{{DID: did}}, func(sweepItem) { t.Error("unauthorized candidate was scheduled") })
	require.NoError(t, atsync.Sweep(ctx))
	require.Zero(t, requests.Load())

	// Persisting the completed login immediately changes the same gates,
	// without updating an in-memory allowlist or an indexed repo set.
	session := indexingSession(did, "unrelated.test")
	require.NoError(t, atsync.StatefulDB.CreateOAuthSession(session.DownstreamDPoPJKT, session))
	_, err = atsync.SyncBlueskyRepoCached(ctx, "unrelated.test")
	require.NoError(t, err)
	_, err = mod.UpdateRepoIdentity(did, "renamed.test", pds.URL)
	require.NoError(t, err)
	_, err = atsync.SyncBlueskyRepoCached(ctx, "renamed.test")
	require.NoError(t, err, "an indexed local user's handle may change before their OAuth session's handle")
	// The local user moves to a new handle and another account takes the old
	// one, which the OAuth session still names: a refresh by that handle is
	// the local user's, never the account that never logged in.
	dir.Insert(identity.Identity{
		DID: syntax.DID(did), Handle: syntax.Handle("renamed.test"),
		Services: map[string]identity.ServiceEndpoint{
			"atproto_pds":     {Type: "AtprotoPersonalDataServer", URL: pds.URL},
			"atproto_labeler": {Type: "AtprotoLabeler", URL: pds.URL},
		},
	})
	dir.Insert(identity.Identity{DID: syntax.DID("did:plc:cccccccccccccccccccccccc"), Handle: syntax.Handle("unrelated.test")})
	refreshed, err := atsync.RefreshIdentity(ctx, "unrelated.test")
	require.NoError(t, err)
	require.Equal(t, did, refreshed.DID.String())
	ident, err := dir.LookupDID(ctx, syntax.DID(did))
	require.NoError(t, err)
	_, err = atsync.headRev(ctx, ident)
	require.Error(t, err, "the test PDS intentionally rejects the request")
	require.NotErrorIs(t, err, ErrRepoNotLocal)
	require.EqualValues(t, 1, requests.Load(), "an authorized head check reaches the real HTTP server")
	candidates, err = atsync.sweepCandidates(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{did}, candidates)
	now := time.Now().UTC()
	require.NoError(t, atsync.StatefulDB.DB.Model(&oatproxy.OAuthSession{}).
		Where("repo_did = ?", did).Update("downstream_revoked_at", now).Error)
	_, err = atsync.SyncBlueskyRepoCached(ctx, did)
	require.ErrorIs(t, err, ErrRepoNotLocal)
	candidates, err = atsync.sweepCandidates(ctx)
	require.NoError(t, err)
	require.Empty(t, candidates)
	require.EqualValues(t, 1, requests.Load())
}

// Only a key the account's own PDS lists for that repo authorizes it: an
// unlisted key, or one filed under another repo, opens nothing.
func TestAuthorizeStreamKeyNeedsPDSRecord(t *testing.T) {
	ctx := t.Context()
	atsync, mod, _ := offlineSynchronizer(t)
	atsync.CLI.UpstreamStation = "did:web:station.test"
	const did = "did:plc:aaaaaaaaaaaaaaaaaaaaaaaa"
	const published, misfiled = "did:key:zPublished", "did:key:zMisfiled"
	record := func(repo, rkey, key string) string {
		return fmt.Sprintf(`{"uri":"at://%s/place.stream.key/%s","cid":"c","value":{"$type":"place.stream.key","signingKey":%q,"createdAt":"2026-01-02T03:04:05Z"}}`, repo, rkey, key)
	}
	pds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/xrpc/com.atproto.repo.listRecords" || q.Get("repo") != did || q.Get("collection") != constants.PLACE_STREAM_KEY {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		// The published key is on the second page, beside one filed under another repo.
		if q.Get("cursor") == "" {
			fmt.Fprintf(w, `{"cursor":"next","records":[%s]}`, record(did, "other", "did:key:zOther"))
			return
		}
		fmt.Fprintf(w, `{"records":[%s,%s]}`, record("did:plc:bbbbbbbbbbbbbbbbbbbbbbbb", "misfiled", misfiled), record(did, "published", published))
	}))
	defer pds.Close()
	oldClient := SyncHTTPClient
	SyncHTTPClient = pds.Client()
	t.Cleanup(func() { SyncHTTPClient = oldClient })
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{
		DID:      syntax.DID(did),
		Services: map[string]identity.ServiceEndpoint{"atproto_pds": {Type: "AtprotoPersonalDataServer", URL: pds.URL}},
	})
	atsync.PLCDirectory, atsync.CachedPLCDirectory = dir, dir

	require.ErrorContains(t, atsync.AuthorizeStreamKey(ctx, did, "did:key:zUnlisted"), "publishes no stream key")
	require.ErrorContains(t, atsync.AuthorizeStreamKey(ctx, did, misfiled), "publishes no stream key")
	keys, err := mod.GetSigningKeysForRepo(did)
	require.NoError(t, err)
	require.Empty(t, keys)
	_, err = atsync.indexingDID(ctx, did)
	require.ErrorIs(t, err, ErrRepoNotLocal)

	require.NoError(t, atsync.AuthorizeStreamKey(ctx, did, published))
	key, err := mod.GetSigningKey(ctx, published, did)
	require.NoError(t, err)
	require.NotNil(t, key)
	require.Equal(t, "at://"+did+"/place.stream.key/published", key.URI)
	require.Equal(t, []string{did}, atsync.streamKeyDIDs(), "the firehose subscribes to it")

	// A logged-in account is indexable already: no proof is asked of its PDS.
	const loggedIn = "did:plc:cccccccccccccccccccccccc"
	session := indexingSession(loggedIn, "local.test")
	require.NoError(t, atsync.StatefulDB.CreateOAuthSession(session.DownstreamDPoPJKT, session))
	require.NoError(t, atsync.AuthorizeStreamKey(ctx, loggedIn, "did:key:zUnlisted"))
	require.Equal(t, []string{did}, atsync.streamKeyDIDs())
}

// Against a real PDS: a proven stream key gets its account backfilled like a
// login's, livestream record included, until the request that proved it ends.
func TestAuthorizeStreamKeyIndexesForTheRequest(t *testing.T) {
	dev := devenv.WithDevEnv(t)
	atsync, mod := backfillTestSynchronizer(t, dev)
	atsync.CLI.UpstreamStation = "did:web:station.test"
	acct := dev.CreateAccount(t)
	_, pub, err := spkey.GenerateStreamKey()
	require.NoError(t, err)
	now := time.Now().UTC().Format(time.RFC3339)
	createBackfillRecord(t, acct, constants.PLACE_STREAM_KEY, "", &placestream.Key{LexiconTypeID: constants.PLACE_STREAM_KEY, SigningKey: pub.DIDKey(), CreatedAt: now})
	createBackfillRecord(t, acct, "place.stream.livestream", "", &placestream.Livestream{LexiconTypeID: "place.stream.livestream", Title: "live", CreatedAt: now})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	require.NoError(t, atsync.AuthorizeStreamKey(ctx, acct.DID, pub.DIDKey()))
	repo, err := atsync.SyncBlueskyRepoCached(ctx, acct.DID)
	require.NoError(t, err)
	require.NotEmpty(t, repo.Version)
	livestream, err := mod.GetLatestLivestreamForRepo(acct.DID)
	require.NoError(t, err)
	require.NotNil(t, livestream, "the signer publishes from this record")

	cancel()
	require.Eventually(t, func() bool {
		_, err := atsync.SyncBlueskyRepoCached(t.Context(), acct.DID)
		return errors.Is(err, ErrRepoNotLocal)
	}, 5*time.Second, 10*time.Millisecond, "the account stops being indexable with the request")
	require.Empty(t, atsync.streamKeyDIDs())
}

func TestUpstreamIndexingEligibilitySurvivesRestart(t *testing.T) {
	ctx := context.Background()
	cli := &config.CLI{
		DBURL:           "sqlite://" + filepath.Join(t.TempDir(), "state.sqlite"),
		UpstreamStation: "did:web:station.test",
	}
	mod, err := model.MakeDB(":memory:")
	require.NoError(t, err)
	state, err := statedb.MakeDB(ctx, cli, nil, mod)
	require.NoError(t, err)
	const local = "did:plc:aaaaaaaaaaaaaaaaaaaaaaaa"
	const unrelated = "did:plc:bbbbbbbbbbbbbbbbbbbbbbbb"
	session := indexingSession(local, "local.test")
	// Pending PAR/authorization alone cannot let a public caller scrape a DID.
	session.DownstreamAccessToken = ""
	session.DownstreamAuthorizationCode = "pending-code"
	require.NoError(t, state.CreateOAuthSession(session.DownstreamDPoPJKT, session))
	atsync := &ATProtoSynchronizer{CLI: cli, StatefulDB: state, Model: mod}
	_, err = atsync.indexingDID(ctx, local)
	require.ErrorIs(t, err, ErrRepoNotLocal)
	// The successful local token exchange persists before its initial sync.
	session.DownstreamAccessToken = "local-token"
	require.NoError(t, state.UpdateOAuthSession(session.DownstreamDPoPJKT, session))
	require.NoError(t, state.AddRepo(unrelated, nil))
	require.NoError(t, mod.UpdateRepo(syncedRepo(unrelated, "3lprev0000000")))
	sqlDB, err := state.DB.DB()
	require.NoError(t, err)
	require.NoError(t, sqlDB.Close())
	state, err = statedb.MakeDB(ctx, cli, nil, mod)
	require.NoError(t, err)
	sqlDB, err = state.DB.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	atsync = &ATProtoSynchronizer{CLI: cli, StatefulDB: state, Model: mod}
	did, err := atsync.indexingDID(ctx, "local.test")
	require.NoError(t, err)
	require.Equal(t, local, did)
	candidates, err := atsync.sweepCandidates(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{local}, candidates, "a persisted completed login is boot-eligible even if its initial sync never ran")
	_, err = atsync.indexingDID(ctx, unrelated)
	require.ErrorIs(t, err, ErrRepoNotLocal, "old server-mode index rows must not survive as indexing permissions")
}

type indexingRequestCounter struct {
	base     http.RoundTripper
	requests atomic.Int64
}

func (c *indexingRequestCounter) RoundTrip(req *http.Request) (*http.Response, error) {
	c.requests.Add(1)
	return c.base.RoundTrip(req)
}

// A real PDS CAR carrying a chat record from an unrelated account must never
// cause discovery. A completed local session, in contrast, enables a real
// verified backfill without replacing the indexed repo's actual PDS endpoint.
func TestUpstreamIndexingRealPDSAndUnrelatedFirehose(t *testing.T) {
	dev := devenv.WithDevEnv(t)
	ctx := t.Context()
	atsync, mod := backfillTestSynchronizer(t, dev)
	atsync.CLI.UpstreamStation = "did:web:station.test"
	local, outsider := dev.CreateAccount(t), dev.CreateAccount(t)
	createBackfillRecord(t, local, "place.stream.chat.message", "", chatMessageRecord(local.DID, "local history"))
	path := createBackfillRecord(t, outsider, "place.stream.chat.message", "", chatMessageRecord(local.DID, "unrelated sender"))
	evt := liveCommit(t, ctx, outsider, path)

	counter := &indexingRequestCounter{base: SyncHTTPClient.Transport}
	SyncHTTPClient.Transport = counter
	t.Cleanup(func() { SyncHTTPClient.Transport = counter.base })
	atsync.handleCommitEventOps(ctx, evt)
	outsiderRepo, err := mod.GetRepo(outsider.DID)
	require.NoError(t, err)
	require.Nil(t, outsiderRepo)
	require.Zero(t, counter.requests.Load())
	_, err = atsync.SyncBlueskyRepoCached(ctx, local.DID)
	require.ErrorIs(t, err, ErrRepoNotLocal)
	require.Zero(t, counter.requests.Load())

	session := indexingSession(local.DID, local.Handle)
	session.PDSUrl = "https://station.test"
	require.NoError(t, atsync.StatefulDB.CreateOAuthSession(session.DownstreamDPoPJKT, session))
	indexed, err := atsync.SyncBlueskyRepoCached(ctx, local.DID)
	require.NoError(t, err)
	require.NotEmpty(t, indexed.Version)
	require.Equal(t, dev.PDSURL, indexed.PDS)
	require.Positive(t, counter.requests.Load(), "completed local login permits actual PDS sync requests")
	before := counter.requests.Load()
	atsync.handleCommitEventOps(ctx, evt)
	outsiderRepo, err = mod.GetRepo(outsider.DID)
	require.NoError(t, err)
	require.Nil(t, outsiderRepo)
	require.Equal(t, before, counter.requests.Load())
	messages, err := mod.MostRecentChatMessages(local.DID, time.Time{})
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.Equal(t, "local history", messages[0].Record.Val.(*placestream.ChatMessage).Text)
}
