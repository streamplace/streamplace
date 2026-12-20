package api

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/lestrrat-go/jwx/v2/jwk"
	"github.com/streamplace/oatproxy/pkg/oatproxy"
	"github.com/stretchr/testify/require"

	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/statedb"
)

func newOAuthConnectFixture(t *testing.T) (*StreamplaceAPI, *oatproxy.OATProxy) {
	t.Helper()
	dir := t.TempDir()
	cli := &config.CLI{
		HTTPAddr:    "127.0.0.1:38080",
		PublicOAuth: true,
		DataDir:     dir,
		DBURL:       "sqlite://" + filepath.Join(dir, "state.sqlite"),
	}
	mod, err := model.MakeDB(":memory:")
	require.NoError(t, err)
	state, err := statedb.MakeDB(t.Context(), cli, nil, mod)
	require.NoError(t, err)
	// Use real EC keys for the JWT signers.
	downJWK := testECJWK(t)
	upJWK := testECJWK(t)
	op := oatproxy.New(&oatproxy.Config{
		Host:               "127.0.0.1:38080",
		BaseURL:            "http://127.0.0.1:38080",
		Public:             true,
		Scope:              "atproto",
		UpstreamJWK:        upJWK,
		DownstreamJWK:      downJWK,
		CreateOAuthSession: state.CreateOAuthSession,
		UpdateOAuthSession: state.UpdateOAuthSession,
		GetOAuthSession:    state.LoadOAuthSession,
		Lock:               state.GetNamedLock,
		ClientMetadata: &oatproxy.OAuthClientMetadata{
			Scope:        "atproto",
			ClientName:   "Streamplace",
			RedirectURIs: []string{"http://127.0.0.1:38080/app-return/connect"},
		},
	})
	api := &StreamplaceAPI{CLI: cli, StatefulDB: state, op: op}
	return api, op
}

func testECJWK(t *testing.T) jwk.Key {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	out, err := jwk.FromRaw(key)
	require.NoError(t, err)
	return out
}

func TestNormalizeOAuthReturnTo(t *testing.T) {
	for _, raw := range []string{
		"https://colibri.social/app",
		"http://127.0.0.1:5173/app/c/x/voice/y",
		"http://localhost:5173/foo?a=1#frag",
	} {
		got, err := normalizeOAuthReturnTo(raw)
		require.NoError(t, err, raw)
		require.Equal(t, raw, got)
	}
	for _, raw := range []string{
		"",
		"/relative",
		"http://example.com/insecure",
		"javascript:alert(1)",
		"https://user:pass@example.com/",
	} {
		_, err := normalizeOAuthReturnTo(raw)
		require.Error(t, err, raw)
	}
}

func TestOAuthConnectErrorsAndShortCircuit(t *testing.T) {
	api, op := newOAuthConnectFixture(t)
	require.NotNil(t, op)

	oldResolve := resolveOAuthConnectHandle
	t.Cleanup(func() { resolveOAuthConnectHandle = oldResolve })
	resolveOAuthConnectHandle = func(ctx context.Context, handle string) (string, string, *echo.HTTPError) {
		return "did:plc:alice", "https://pds.example", nil
	}

	// Invalid return_to rejected.
	rec := httptest.NewRecorder()
	api.HandleOAuthConnect(context.Background()).ServeHTTP(
		rec,
		httptest.NewRequest(http.MethodGet, "/api/oauth/connect?handle=alice.test&return_to=http://example.com/", nil),
	)
	require.Equal(t, http.StatusBadRequest, rec.Code)

	// Status false before session exists.
	rec = httptest.NewRecorder()
	api.HandleOAuthConnectStatus(context.Background()).ServeHTTP(
		rec,
		httptest.NewRequest(http.MethodGet, "/api/oauth/connect/status?handle=alice.test", nil),
	)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"connected":false`)

	// Once a ready session exists, connect short-circuits back to return_to.
	require.NoError(t, api.StatefulDB.CreateOAuthSession("jkt-ready", &oatproxy.OAuthSession{
		DID:                   "did:plc:alice",
		Handle:                "alice.test",
		PDSUrl:                "https://pds.example",
		DownstreamDPoPJKT:     "jkt-ready",
		DownstreamAccessToken: "downstream-token",
		UpstreamAccessToken:   "upstream-token",
	}))
	rec = httptest.NewRecorder()
	api.HandleOAuthConnect(context.Background()).ServeHTTP(
		rec,
		httptest.NewRequest(http.MethodGet, "/api/oauth/connect?handle=alice.test&return_to=https%3A%2F%2Fcolibri.social%2Fcall%3Fa%3D1", nil),
	)
	require.Equal(t, http.StatusFound, rec.Code)
	require.Equal(t, "https://colibri.social/call?a=1&streamplace_status=connected", rec.Header().Get("Location"))

	rec = httptest.NewRecorder()
	api.HandleOAuthConnectStatus(context.Background()).ServeHTTP(
		rec,
		httptest.NewRequest(http.MethodGet, "/api/oauth/connect/status?handle=alice.test", nil),
	)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"connected":true`)

	// DID queries check statedb directly without invoking handle resolution.
	resolveOAuthConnectHandle = func(ctx context.Context, handle string) (string, string, *echo.HTTPError) {
		t.Fatalf("unexpected handle resolution for DID %q", handle)
		return "", "", nil
	}
	rec = httptest.NewRecorder()
	api.HandleOAuthConnectStatus(context.Background()).ServeHTTP(
		rec,
		httptest.NewRequest(http.MethodGet, "/api/oauth/connect/status?handle=did:plc:alice", nil),
	)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"connected":true`)
}

func TestOAuthConnectCallbackCompletesSession(t *testing.T) {
	api, op := newOAuthConnectFixture(t)

	callbackURL := "http://127.0.0.1:38080/app-return/connect"
	meta, err := op.GetDownstreamMetadata(callbackURL)
	require.NoError(t, err)

	verifier := "test-verifier-1234567890"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	stateNonce := "state-nonce-123"
	jkt := "jkt-callback-test"

	require.NoError(t, api.StatefulDB.CreateOAuthSession(jkt, &oatproxy.OAuthSession{
		DID:                         "did:plc:alice",
		Handle:                      "alice.test",
		PDSUrl:                      "https://pds.example",
		DownstreamDPoPJKT:           jkt,
		DownstreamClientID:          meta.ClientID,
		DownstreamRedirectURI:       callbackURL,
		DownstreamState:             stateNonce,
		DownstreamAuthorizationCode: "down-code-123",
		DownstreamCodeChallenge:     challenge,
		UpstreamAccessToken:         "upstream-access",
		UpstreamRefreshToken:        "upstream-refresh",
	}))

	oauthConnectStore.Lock()
	oauthConnectStore.pending[stateNonce] = oauthConnectPending{
		jkt:      jkt,
		verifier: verifier,
		returnTo: "http://127.0.0.1:5173/call?foo=bar",
		expires:  time.Now().Add(time.Minute),
	}
	oauthConnectStore.Unlock()

	rec := httptest.NewRecorder()
	api.HandleOAuthConnectCallback(context.Background()).ServeHTTP(
		rec,
		httptest.NewRequest(http.MethodGet, "/app-return/connect?code=down-code-123&state="+stateNonce, nil),
	)
	require.Equal(t, http.StatusFound, rec.Code)
	require.Equal(t, "http://127.0.0.1:5173/call?foo=bar&streamplace_status=connected", rec.Header().Get("Location"))

	session, err := api.StatefulDB.LoadOAuthSession(jkt)
	require.NoError(t, err)
	require.NotNil(t, session)
	require.Equal(t, oatproxy.OAuthSessionStateReady, session.Status())
	require.True(t, session.DownstreamAccessToken != "")
	require.True(t, api.StatefulDB.HasReadySession("did:plc:alice"))

	// State is one-time use.
	rec = httptest.NewRecorder()
	api.HandleOAuthConnectCallback(context.Background()).ServeHTTP(
		rec,
		httptest.NewRequest(http.MethodGet, "/app-return/connect?code=down-code-123&state="+stateNonce, nil),
	)
	require.Equal(t, http.StatusBadRequest, rec.Code)
}
