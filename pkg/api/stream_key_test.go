package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/julienschmidt/httprouter"
	"github.com/mr-tron/base58"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/atproto"
	"stream.place/streamplace/pkg/bus"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/crypto/spkey"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/statedb"
)

const (
	streamKeyOwner    = "did:plc:aaaaaaaaaaaaaaaaaaaaaaaa"
	streamKeyStranger = "did:plc:bbbbbbbbbbbbbbbbbbbbbbbb"
)

// streamKeyAPI is a node with no logged-in accounts, a complete index of
// streamKeyOwner's repo, and a PDS that publishes one stream key for it: it
// returns the key, its did:key and the PDS's request count.
func streamKeyAPI(t *testing.T, cli *config.CLI) (*StreamplaceAPI, string, string, *atomic.Int64) {
	t.Helper()
	key, pub, err := spkey.GenerateStreamKeyForDID(streamKeyOwner)
	require.NoError(t, err)
	var requests atomic.Int64
	pds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/xrpc/com.atproto.repo.listRecords" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.URL.Query().Get("repo") != streamKeyOwner {
			fmt.Fprint(w, `{"records":[]}`)
			return
		}
		fmt.Fprintf(w, `{"records":[{"uri":"at://%s/place.stream.key/a","cid":"c","value":{"signingKey":%q,"createdAt":"2026-01-02T03:04:05Z"}}]}`, streamKeyOwner, pub.DIDKey())
	}))
	t.Cleanup(pds.Close)
	oldClient := atproto.SyncHTTPClient
	atproto.SyncHTTPClient = pds.Client()
	t.Cleanup(func() { atproto.SyncHTTPClient = oldClient })
	dir := identity.NewMockDirectory()
	for _, did := range []string{streamKeyOwner, streamKeyStranger} {
		dir.Insert(identity.Identity{
			DID:      syntax.DID(did),
			Services: map[string]identity.ServiceEndpoint{"atproto_pds": {Type: "AtprotoPersonalDataServer", URL: pds.URL}},
		})
	}
	cli.DBURL, cli.DataDir = ":memory:", t.TempDir()
	mod, err := model.MakeDB(":memory:")
	require.NoError(t, err)
	state, err := statedb.MakeDB(t.Context(), cli, nil, mod)
	require.NoError(t, err)
	require.NoError(t, mod.UpdateRepo(&model.Repo{DID: streamKeyOwner, Handle: "owner.test", Version: "3lprev0000000"}))
	atsync := &atproto.ATProtoSynchronizer{CLI: cli, StatefulDB: state, Model: mod, Bus: bus.NewBus(), PLCDirectory: dir, CachedPLCDirectory: dir}
	return &StreamplaceAPI{CLI: cli, Model: mod, StatefulDB: state, ATSync: atsync}, key, pub.DIDKey(), &requests
}

// On an upstream node's internal listener, a real stream key of an account
// with no local login is accepted once that account's PDS publishes it, and
// the account is indexable for as long as that request lasts.
func TestUpstreamStreamKeyProvenByPDS(t *testing.T) {
	ctx := t.Context()
	a, key, _, requests := streamKeyAPI(t, &config.CLI{UpstreamStation: "did:web:station.test"})
	notLocal := func(did string) bool {
		_, err := a.ATSync.SyncBlueskyRepoCached(ctx, did)
		return errors.Is(err, atproto.ErrRepoNotLocal)
	}

	// The public ingest paths stay closed to it, without any lookup.
	_, err := a.MakeMediaSigner(ctx, key)
	require.ErrorIs(t, err, atproto.ErrRepoNotLocal)
	require.Zero(t, requests.Load())

	request, done := context.WithCancel(ctx)
	defer done()
	ms, err := a.makeMediaSigner(request, key, true)
	require.NoError(t, err)
	require.Equal(t, streamKeyOwner, ms.Streamer())
	require.False(t, notLocal(streamKeyOwner), "segments validate while the ingest request is open")
	_, err = a.MakeMediaSigner(ctx, key)
	require.ErrorIs(t, err, atproto.ErrRepoNotLocal, "the hold does not open public ingest")

	// A second request for the account proves the key and holds the account
	// itself, so it outlives the first.
	proofs := requests.Load()
	overlap, doneOverlap := context.WithCancel(ctx)
	defer doneOverlap()
	_, err = a.makeMediaSigner(overlap, key, true)
	require.NoError(t, err)
	require.Greater(t, requests.Load(), proofs)
	released := a.ATSync.Bus.Subscribe(atproto.OAuthSessionTopic)
	done()
	select {
	case <-released:
	case <-time.After(5 * time.Second):
		t.Fatal("the first request's hold was not released")
	}
	require.False(t, notLocal(streamKeyOwner), "the second request's segments still validate")
	doneOverlap()
	require.Eventually(t, func() bool { return notLocal(streamKeyOwner) }, 5*time.Second, 10*time.Millisecond)

	// A key the PDS does not publish, and the published key under another
	// account's DID, are both refused.
	unpublished, _, err := spkey.GenerateStreamKeyForDID(streamKeyOwner)
	require.NoError(t, err)
	raw, err := base58.Decode(key[1:])
	require.NoError(t, err)
	stranger := "z" + base58.Encode(append(raw[:32:32], streamKeyStranger...))
	for name, bad := range map[string]string{"unpublished": unpublished, "wrong DID": stranger} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, "/api/ingest/fmp4/key", nil)
			a.HandleFMP4Ingest(ctx)(w, r, httprouter.Params{{Key: "key", Value: bad}})
			require.Equal(t, http.StatusUnauthorized, w.Code)
		})
	}
	require.True(t, notLocal(streamKeyStranger))

	a.CLI.AllowedStreams = []string{streamKeyStranger}
	_, err = a.makeMediaSigner(ctx, key, true)
	require.ErrorContains(t, err, "not allowed to stream")
}

// A node with no upstream station authenticates a stream key from its own
// index as before, never from the PDS's record list.
func TestStreamKeyWithoutUpstreamUsesIndex(t *testing.T) {
	ctx := t.Context()
	a, key, signingKey, requests := streamKeyAPI(t, &config.CLI{})
	_, err := a.makeMediaSigner(ctx, key, true)
	require.ErrorContains(t, err, "signing key not found")
	require.NoError(t, a.Model.UpdateSigningKey(&model.SigningKey{
		URI: "at://" + streamKeyOwner + "/place.stream.key/a", DID: signingKey, RepoDID: streamKeyOwner, CreatedAt: time.Now(),
	}))
	ms, err := a.makeMediaSigner(ctx, key, true)
	require.NoError(t, err)
	require.Equal(t, streamKeyOwner, ms.Streamer())
	require.Zero(t, requests.Load())
}
