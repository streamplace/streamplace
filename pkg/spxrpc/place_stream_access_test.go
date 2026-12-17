package spxrpc

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/labstack/echo/v4"
	"github.com/lestrrat-go/jwx/v2/jwk"
	"github.com/streamplace/oatproxy/pkg/oatproxy"
	"github.com/stretchr/testify/require"

	"stream.place/streamplace/pkg/access"
	"stream.place/streamplace/pkg/accessctl"
	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/model"
	"stream.place/streamplace/pkg/placestream"
	"stream.place/streamplace/pkg/statedb"
)

func newAccessTestServer(t *testing.T, cli *config.CLI) *Server {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cli.BroadcasterHost = "node.example"
	cli.DBURL = ":memory:"
	cli.DataDir = t.TempDir()
	mod, err := model.MakeDB(":memory:")
	require.NoError(t, err)
	state, err := statedb.MakeDB(ctx, cli, nil, mod)
	require.NoError(t, err)
	ctl, err := accessctl.New(ctx, cli, state, mod)
	require.NoError(t, err)
	cli.Access = ctl
	return &Server{
		cli:        cli,
		model:      mod,
		statefulDB: state,
	}
}

func ctxWithCaller(did string) context.Context {
	return context.WithValue(context.Background(), pdsAuthContextKey, did)
}

func TestAccessXRPC(t *testing.T) {
	const (
		adminDID = "did:plc:ewvi7nxzyoun6zhxrhs64oiz"
		aliceDID = "did:plc:44ybard66vv44zksje25o7dz"
	)
	s := newAccessTestServer(t, &config.CLI{AdminDIDs: []string{adminDID}})

	// Anonymous getStatus returns open roles and no did / storedSession.
	anon, err := s.handlePlaceStreamAccessGetStatus(context.Background())
	require.NoError(t, err)
	require.Nil(t, anon.Did)
	require.Nil(t, anon.StoredSession)
	require.Equal(t, access.SpaceURI("did:web:node.example"), anon.Space)
	require.ElementsMatch(t, []string{access.RoleStreamer, access.RoleVOD}, anon.Roles)

	// Authenticated admin without stored session gets all roles and storedSession=false.
	adminStatus, err := s.handlePlaceStreamAccessGetStatus(ctxWithCaller(adminDID))
	require.NoError(t, err)
	require.NotNil(t, adminStatus.Did)
	require.Equal(t, adminDID, *adminStatus.Did)
	require.NotNil(t, adminStatus.StoredSession)
	require.False(t, *adminStatus.StoredSession)
	require.ElementsMatch(t, access.Roles, adminStatus.Roles)

	// Storing an OAuth session flips storedSession to true.
	require.NoError(t, s.statefulDB.CreateOAuthSession("jkt-alice", &oatproxy.OAuthSession{
		DownstreamDPoPJKT: "jkt-alice",
		DID:               aliceDID,
	}))
	aliceStatus, err := s.handlePlaceStreamAccessGetStatus(ctxWithCaller(aliceDID))
	require.NoError(t, err)
	require.NotNil(t, aliceStatus.StoredSession)
	require.True(t, *aliceStatus.StoredSession)

	// Non-admin cannot list, create, delete, or updatePolicy.
	_, err = s.handlePlaceStreamAccessListGrants(ctxWithCaller(aliceDID), "")
	require.Error(t, err)
	_, err = s.handlePlaceStreamAccessUpdatePolicy(ctxWithCaller(aliceDID), &placestream.AccessUpdatePolicy_Input{
		Roles: []placestream.AccessDefs_RoleMode{{Role: access.RoleStreamer, Mode: access.ModeAllowlist}},
	})
	require.Error(t, err)

	// Admin switches streamer to allowlist, grants alice, then deletes grant.
	_, err = s.handlePlaceStreamAccessUpdatePolicy(ctxWithCaller(adminDID), &placestream.AccessUpdatePolicy_Input{
		Roles: []placestream.AccessDefs_RoleMode{{Role: access.RoleStreamer, Mode: access.ModeAllowlist}},
	})
	require.NoError(t, err)

	aliceStatus, err = s.handlePlaceStreamAccessGetStatus(ctxWithCaller(aliceDID))
	require.NoError(t, err)
	require.NotContains(t, aliceStatus.Roles, access.RoleStreamer)

	created, err := s.handlePlaceStreamAccessCreateGrant(ctxWithCaller(adminDID), &placestream.AccessCreateGrant_Input{
		Subject: aliceDID,
		Role:    access.RoleStreamer,
	})
	require.NoError(t, err)
	require.NotNil(t, created.Grant.Uri)

	aliceStatus, err = s.handlePlaceStreamAccessGetStatus(ctxWithCaller(aliceDID))
	require.NoError(t, err)
	require.Contains(t, aliceStatus.Roles, access.RoleStreamer)

	// Deleting an environment grant (empty URI) returns 400 with a clear error.
	_, err = s.handlePlaceStreamAccessDeleteGrant(ctxWithCaller(adminDID), &placestream.AccessDeleteGrant_Input{Uri: ""})
	var httpErr *echo.HTTPError
	require.ErrorAs(t, err, &httpErr)
	require.Equal(t, http.StatusBadRequest, httpErr.Code)

	delOut, err := s.handlePlaceStreamAccessDeleteGrant(ctxWithCaller(adminDID), &placestream.AccessDeleteGrant_Input{Uri: *created.Grant.Uri})
	require.NoError(t, err)
	require.True(t, delOut.Success)
}

func TestBetaGetStatusAgreesWithAllowed(t *testing.T) {
	const (
		adminDID  = "did:plc:ewvi7nxzyoun6zhxrhs64oiz"
		aliceDID  = "did:plc:44ybard66vv44zksje25o7dz"
		issuerDID = "did:plc:issuer0000000000000000000"
	)
	s := newAccessTestServer(t, &config.CLI{
		AdminDIDs:     []string{adminDID},
		BetaInviteDID: issuerDID,
	})

	// Bare beta invite does NOT grant access without a space grant.
	putInvite(t, s.model, issuerDID, aliceDID, "vod")
	out, err := s.handlePlaceStreamBetaGetStatus(context.Background(), aliceDID, "vod")
	require.NoError(t, err)
	require.Equal(t, "none", out.Status)

	// A beta request moves status to "requested".
	reqURI, err := syntax.ParseATURI("at://" + aliceDID + "/place.stream.beta.request/3jui7kd54zh2y")
	require.NoError(t, err)
	require.NoError(t, s.model.UpsertBetaRequest(context.Background(), placestream.BetaRequest{
		Feature:   "vod",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}, reqURI))
	out, err = s.handlePlaceStreamBetaGetStatus(context.Background(), aliceDID, "vod")
	require.NoError(t, err)
	require.Equal(t, "requested", out.Status)

	// Granting the vod role makes beta.getStatus report "granted" and allowVODUpload succeed.
	_, err = s.cli.Access.CreateGrant(context.Background(), adminDID, aliceDID, access.RoleVOD, nil)
	require.NoError(t, err)
	out, err = s.handlePlaceStreamBetaGetStatus(context.Background(), aliceDID, "vod")
	require.NoError(t, err)
	require.Equal(t, "granted", out.Status)
	require.NoError(t, s.allowVODUpload(context.Background(), aliceDID))

	// Unknown feature is never granted via Allowed, even for admins.
	out, err = s.handlePlaceStreamBetaGetStatus(context.Background(), adminDID, "unknown-feature")
	require.NoError(t, err)
	require.Equal(t, "none", out.Status)
}

func TestStreamerGatesRejectUnallowedAccounts(t *testing.T) {
	const (
		adminDID = "did:plc:ewvi7nxzyoun6zhxrhs64oiz"
		aliceDID = "did:plc:44ybard66vv44zksje25o7dz"
	)
	s := newAccessTestServer(t, &config.CLI{
		AdminDIDs:    []string{adminDID},
		AccessPolicy: map[string]string{access.RoleStreamer: access.ModeAllowlist},
	})

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	jwkKey, err := jwk.FromRaw(priv)
	require.NoError(t, err)
	keyJSON, err := json.Marshal(jwkKey)
	require.NoError(t, err)

	sess := &oatproxy.OAuthSession{
		DID:                    aliceDID,
		PDSUrl:                 "http://127.0.0.1:1",
		UpstreamAccessToken:    "test-token",
		UpstreamDPoPPrivateJWK: string(keyJSON),
	}
	oauthCtx := context.WithValue(context.Background(), oatproxy.OATProxyContextKey, &oatproxy.OATProxy{})
	oauthCtx = context.WithValue(oauthCtx, oatproxy.OAuthSessionContextKey, sess)

	// startLivestream rejects a non-granted account with 403.
	_, err = s.handlePlaceStreamLiveStartLivestream(oauthCtx, &placestream.LiveStartLivestream_Input{
		Streamer: aliceDID,
	})
	var httpErr *echo.HTTPError
	require.ErrorAs(t, err, &httpErr)
	require.Equal(t, http.StatusForbidden, httpErr.Code)

	// Creating a place.stream.key record via HandleWildcard rejects a non-granted account with 403.
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/xrpc/com.atproto.repo.createRecord", bytes.NewBufferString(`{"collection":"place.stream.key","repo":"`+aliceDID+`","record":{}}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	req = req.WithContext(oauthCtx)
	rec := httptest.NewRecorder()
	err = s.HandleWildcard(e.NewContext(req, rec))
	require.ErrorAs(t, err, &httpErr)
	require.Equal(t, http.StatusForbidden, httpErr.Code)
}
