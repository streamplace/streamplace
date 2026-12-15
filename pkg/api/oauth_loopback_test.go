package api

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lestrrat-go/jwx/v2/jwa"
	"github.com/lestrrat-go/jwx/v2/jwk"
	"github.com/lestrrat-go/jwx/v2/jws"
	"github.com/lestrrat-go/jwx/v2/jwt"
	"github.com/streamplace/oatproxy/pkg/oatproxy"
	"github.com/stretchr/testify/require"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/statedb"
)

var testDPoPJTI atomic.Int64

func makeDPoPProof(t *testing.T, priv *ecdsa.PrivateKey, method, htu, nonce string) (string, string) {
	t.Helper()
	pubJWK, err := jwk.FromRaw(priv.Public())
	require.NoError(t, err)
	thumb, err := pubJWK.Thumbprint(crypto.SHA256)
	require.NoError(t, err)
	jkt := base64.RawURLEncoding.EncodeToString(thumb)

	b := jwt.NewBuilder().
		JwtID(fmt.Sprintf("test-jti-%d", testDPoPJTI.Add(1))).
		Claim("htm", method).
		Claim("htu", htu).
		IssuedAt(time.Now())
	if nonce != "" {
		b = b.Claim("nonce", nonce)
	}
	tok, err := b.Build()
	require.NoError(t, err)

	hdrs := jws.NewHeaders()
	require.NoError(t, hdrs.Set(jws.TypeKey, "dpop+jwt"))
	require.NoError(t, hdrs.Set(jws.JWKKey, pubJWK))

	signed, err := jwt.Sign(tok, jwt.WithKey(jwa.ES256, priv, jws.WithProtectedHeaders(hdrs)))
	require.NoError(t, err)
	return string(signed), jkt
}

func dpopPost(t *testing.T, handler http.Handler, key *ecdsa.PrivateKey, targetURL string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	send := func(nonce string) *httptest.ResponseRecorder {
		proof, _ := makeDPoPProof(t, key, http.MethodPost, targetURL, nonce)
		req := httptest.NewRequest(http.MethodPost, targetURL, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("DPoP", proof)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	rec := send("")
	if nonce := rec.Header().Get("DPoP-Nonce"); nonce != "" && (rec.Code == http.StatusBadRequest || rec.Code == http.StatusUnauthorized) {
		rec = send(nonce)
	}
	return rec
}

func loopbackClientID(redirectURI, scope string) string {
	q := url.Values{}
	q.Set("redirect_uri", redirectURI)
	q.Set("scope", scope)
	return "http://localhost?" + q.Encode()
}

func newLoopbackOAuthFixture(t *testing.T) (*StreamplaceAPI, *ecdsa.PrivateKey, string, string) {
	t.Helper()
	dir := t.TempDir()
	cli := &config.CLI{
		HTTPAddr:        "127.0.0.1:38080",
		PublicOAuth:     true,
		UpstreamStation: "did:web:stream.place",
		DataDir:         dir,
		DBURL:           "sqlite://" + filepath.Join(dir, "state.sqlite"),
	}
	state, err := statedb.MakeDB(t.Context(), cli, nil, nil)
	require.NoError(t, err)

	downRaw, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	downJWK, err := jwk.FromRaw(downRaw)
	require.NoError(t, err)
	upRaw, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	upJWK, err := jwk.FromRaw(upRaw)
	require.NoError(t, err)

	oldScope := "atproto repo?collection=place.stream.livestream"
	newScope := oldScope + " space:place.stream.personal?action=read"
	oldRedirect := "http://127.0.0.1:38080/app-return/desktop/old-token"
	oldClientID := loopbackClientID(oldRedirect, oldScope)

	clientKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	_, jkt := makeDPoPProof(t, clientKey, http.MethodPost, "http://127.0.0.1:38080/oauth/token", "")

	op := oatproxy.New(&oatproxy.Config{
		Host:               "127.0.0.1:38080",
		BaseURL:            "http://127.0.0.1:38080",
		Public:             true,
		Scope:              newScope,
		UpstreamJWK:        upJWK,
		DownstreamJWK:      downJWK,
		CreateOAuthSession: state.CreateOAuthSession,
		UpdateOAuthSession: state.UpdateOAuthSession,
		GetOAuthSession:    state.LoadOAuthSession,
		Lock:               state.GetNamedLock,
		ClientMetadata: &oatproxy.OAuthClientMetadata{
			Scope:        newScope,
			ClientName:   "Streamplace",
			RedirectURIs: []string{"http://127.0.0.1:38080/login"},
		},
	})

	exp := time.Now().Add(time.Hour)
	require.NoError(t, state.CreateOAuthSession(jkt, &oatproxy.OAuthSession{
		DID:                    "did:plc:tester",
		PDSUrl:                 "https://stream.place",
		DownstreamDPoPJKT:      jkt,
		DownstreamDPoPNoncePad: "test-nonce-pad",
		DownstreamClientID:     oldClientID,
		DownstreamRedirectURI:  oldRedirect,
		DownstreamAccessToken:  "old-access-token",
		DownstreamRefreshToken: "refresh-token-123",
		DownstreamScope:        oldScope,
		UpstreamAccessToken:    "upstream-access",
		UpstreamAccessTokenExp: &exp,
		UpstreamRefreshToken:   "upstream-refresh",
	}))

	a := &StreamplaceAPI{
		CLI:        cli,
		StatefulDB: state,
		op:         op,
	}
	return a, clientKey, newScope, oldScope
}

func TestLoopbackOAuthRefreshAndRevokeAfterScopeUpgrade(t *testing.T) {
	a, clientKey, newScope, oldScope := newLoopbackOAuthFixture(t)
	handler := a.HandleOAuthPost(a.op.Handler())
	newClientID := loopbackClientID("http://127.0.0.1:38080/app-return/desktop/new-token", newScope)

	// Refresh with upgraded loopback client_id succeeds and keeps original granted scope.
	rec := dpopPost(t, handler, clientKey, "http://127.0.0.1:38080/oauth/token", url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {"refresh-token-123"},
		"client_id":     {newClientID},
	})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `"scope":"`+oldScope+`"`)

	// Revoke with upgraded loopback client_id also succeeds instead of failing with invalid client_id.
	revokeRec := dpopPost(t, handler, clientKey, "http://127.0.0.1:38080/oauth/revoke", url.Values{
		"token":     {"refresh-token-123"},
		"client_id": {newClientID},
	})
	require.Equal(t, http.StatusOK, revokeRec.Code, revokeRec.Body.String())
}

func TestLoopbackOAuthRejectsForeignOriginOrWrongKey(t *testing.T) {
	a, clientKey, newScope, _ := newLoopbackOAuthFixture(t)
	handler := a.HandleOAuthPost(a.op.Handler())

	t.Run("foreign redirect origin is not rewritten", func(t *testing.T) {
		rec := dpopPost(t, handler, clientKey, "http://127.0.0.1:38080/oauth/token", url.Values{
			"grant_type":    {"refresh_token"},
			"refresh_token": {"refresh-token-123"},
			"client_id":     {loopbackClientID("http://127.0.0.1:9999/cb", newScope)},
		})
		require.Equal(t, http.StatusBadRequest, rec.Code)
	})

	t.Run("wrong DPoP key is rejected", func(t *testing.T) {
		otherKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err)
		rec := dpopPost(t, handler, otherKey, "http://127.0.0.1:38080/oauth/token", url.Values{
			"grant_type":    {"refresh_token"},
			"refresh_token": {"refresh-token-123"},
			"client_id":     {loopbackClientID("http://127.0.0.1:38080/app-return/desktop/new-token", newScope)},
		})
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Contains(t, rec.Body.String(), `"error":"invalid_grant"`)
	})
}

func TestOAuthPostNormalizesRevokedRefreshAndIntrospect(t *testing.T) {
	a, clientKey, newScope, _ := newLoopbackOAuthFixture(t)
	handler := a.HandleOAuthPost(a.op.Handler())
	clientID := loopbackClientID("http://127.0.0.1:38080/app-return/desktop/new-token", newScope)

	t.Run("invalid refresh token returns RFC 6749 invalid_grant", func(t *testing.T) {
		rec := dpopPost(t, handler, clientKey, "http://127.0.0.1:38080/oauth/token", url.Values{
			"grant_type":    {"refresh_token"},
			"refresh_token": {"wrong-refresh-token"},
			"client_id":     {clientID},
		})
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Contains(t, rec.Body.String(), `"error":"invalid_grant"`)
	})

	t.Run("revoked session returns invalid_grant on refresh and invalid_token on introspect", func(t *testing.T) {
		// Revoke the session via /oauth/revoke first.
		revokeRec := dpopPost(t, handler, clientKey, "http://127.0.0.1:38080/oauth/revoke", url.Values{
			"token":     {"refresh-token-123"},
			"client_id": {clientID},
		})
		require.Equal(t, http.StatusOK, revokeRec.Code, revokeRec.Body.String())

		refreshRec := dpopPost(t, handler, clientKey, "http://127.0.0.1:38080/oauth/token", url.Values{
			"grant_type":    {"refresh_token"},
			"refresh_token": {"refresh-token-123"},
			"client_id":     {clientID},
		})
		require.Equal(t, http.StatusBadRequest, refreshRec.Code, refreshRec.Body.String())
		require.Contains(t, refreshRec.Body.String(), `"error":"invalid_grant"`)

		proof, _ := makeDPoPProof(t, clientKey, http.MethodPost, "http://127.0.0.1:38080/oauth/introspect", "")
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:38080/oauth/introspect", nil)
		req.Header.Set("Authorization", "DPoP old-access-token")
		req.Header.Set("DPoP", proof)
		introspectRec := httptest.NewRecorder()
		handler.ServeHTTP(introspectRec, req)
		require.Equal(t, http.StatusUnauthorized, introspectRec.Code, introspectRec.Body.String())
		require.Equal(t, `DPoP error="invalid_token"`, introspectRec.Header().Get("WWW-Authenticate"))
		require.Contains(t, introspectRec.Header().Get("Access-Control-Expose-Headers"), "WWW-Authenticate")
	})
}
