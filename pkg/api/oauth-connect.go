package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/streamplace/oatproxy/pkg/oatproxy"

	apierrors "stream.place/streamplace/pkg/errors"
	"stream.place/streamplace/pkg/log"
)

const (
	oauthConnectCallbackPath = "/app-return/connect"
	oauthConnectTTL          = 10 * time.Minute
	oauthConnectMaxPending   = 256
	oauthConnectMaxURL       = 2048
	oauthConnectMaxHandle    = 256
)

type oauthConnectPending struct {
	jkt      string
	verifier string
	returnTo string
	expires  time.Time
}

var oauthConnectStore = struct {
	sync.Mutex
	pending map[string]oauthConnectPending
}{pending: map[string]oauthConnectPending{}}

func randomURLToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// normalizeOAuthReturnTo validates a third-party redirect target. Plain HTTP is
// only allowed for loopback development origins; everything else must be HTTPS.
func normalizeOAuthReturnTo(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("return_to is required")
	}
	if len(raw) > oauthConnectMaxURL {
		return "", errors.New("return_to is too long")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return "", errors.New("return_to must be an absolute http(s) URL")
	}
	host := strings.ToLower(u.Hostname())
	switch u.Scheme {
	case "https":
	case "http":
		if host != "localhost" {
			ip := net.ParseIP(host)
			if ip == nil || !ip.IsLoopback() {
				return "", errors.New("http return_to is only allowed for loopback hosts")
			}
		}
	default:
		return "", errors.New("return_to must use http or https")
	}
	return u.String(), nil
}

// oauthPublicOrigin returns the origin users reach this node at, matching the
// client metadata registered on the OAuth proxy in cmd/streamplace.go.
func (a *StreamplaceAPI) oauthPublicOrigin() string {
	if a.CLI == nil {
		return ""
	}
	if a.CLI.PublicOAuth || a.CLI.UpstreamStation != "" {
		return strings.TrimSuffix(a.CLI.OwnPublicURL(), "/")
	}
	return fmt.Sprintf("https://%s", a.CLI.BroadcasterHost)
}

func redirectWithOAuthStatus(w http.ResponseWriter, r *http.Request, returnTo, status, errMsg string) {
	u, err := url.Parse(returnTo)
	if err != nil {
		apierrors.WriteHTTPBadRequest(w, "invalid return_to", err)
		return
	}
	q := u.Query()
	q.Set("streamplace_status", status)
	if errMsg != "" {
		q.Set("streamplace_error", errMsg)
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

// resolveOAuthConnectHandle resolves a handle or DID to a DID and PDS.
var resolveOAuthConnectHandle = func(ctx context.Context, handle string) (string, string, *echo.HTTPError) {
	client := &http.Client{Timeout: 10 * time.Second}
	return oatproxy.ResolveHandleAndServiceWithClient(ctx, handle, client)
}

func (a *StreamplaceAPI) resolveOAuthConnectIdentity(ctx context.Context, handle string) (string, string, *echo.HTTPError) {
	handle = strings.TrimSpace(handle)
	handle = strings.TrimPrefix(handle, "@")
	if len(handle) == 0 || len(handle) > oauthConnectMaxHandle {
		return "", "", echo.NewHTTPError(http.StatusBadRequest, "handle is required")
	}
	if !strings.HasPrefix(handle, "did:") {
		handle = strings.ToLower(handle)
	}
	return resolveOAuthConnectHandle(ctx, handle)
}

// HandleOAuthConnectStatus reports whether this node has a usable server-side
// OAuth session for the account (so Colibri can skip the Streamplace bounce).
func (a *StreamplaceAPI) HandleOAuthConnectStatus(ctx context.Context) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if a.StatefulDB == nil {
			apierrors.WriteHTTPInternalServerError(w, "oauth sessions are not configured", nil)
			return
		}
		rawHandle := strings.TrimSpace(strings.TrimPrefix(r.URL.Query().Get("handle"), "@"))
		var did string
		if strings.HasPrefix(rawHandle, "did:") {
			if _, err := syntax.ParseDID(rawHandle); err != nil {
				apierrors.WriteHTTPBadRequest(w, "invalid DID", err)
				return
			}
			did = rawHandle
		} else {
			var httpErr *echo.HTTPError
			did, _, httpErr = a.resolveOAuthConnectIdentity(r.Context(), rawHandle)
			if httpErr != nil {
				apierrors.WriteHTTPBadRequest(w, httpErr.Error(), nil)
				return
			}
		}
		out := map[string]any{
			"connected": a.StatefulDB.HasReadySession(did),
			"did":       did,
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(out); err != nil {
			log.Error(ctx, "error writing OAuth connect status", "error", err)
		}
	}
}

// HandleOAuthConnect starts a server-side OAuth session for the given handle
// and bounces the browser through the account's PDS authorization server. On
// success the user is redirected back to return_to with streamplace_status=connected.
func (a *StreamplaceAPI) HandleOAuthConnect(ctx context.Context) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if a.op == nil || a.StatefulDB == nil {
			apierrors.WriteHTTPInternalServerError(w, "OAuth proxy is not configured", nil)
			return
		}
		query := r.URL.Query()
		returnTo, err := normalizeOAuthReturnTo(query.Get("return_to"))
		if err != nil {
			apierrors.WriteHTTPBadRequest(w, err.Error(), nil)
			return
		}
		rawHandle := strings.TrimSpace(strings.TrimPrefix(query.Get("handle"), "@"))
		if strings.HasPrefix(rawHandle, "did:") {
			if _, err := syntax.ParseDID(rawHandle); err == nil && a.StatefulDB.HasReadySession(rawHandle) {
				redirectWithOAuthStatus(w, r, returnTo, "connected", "")
				return
			}
		}
		did, pdsURL, httpErr := a.resolveOAuthConnectIdentity(r.Context(), rawHandle)
		if httpErr != nil {
			redirectWithOAuthStatus(w, r, returnTo, "error", "could not resolve account")
			return
		}
		if a.StatefulDB.HasReadySession(did) {
			redirectWithOAuthStatus(w, r, returnTo, "connected", "")
			return
		}

		sessionHandle := strings.ToLower(rawHandle)
		if strings.HasPrefix(rawHandle, "did:") {
			sessionHandle = did
		}

		jkt, err := randomURLToken(32)
		if err != nil {
			apierrors.WriteHTTPInternalServerError(w, "could not generate OAuth key", err)
			return
		}
		verifier, err := randomURLToken(32)
		if err != nil {
			apierrors.WriteHTTPInternalServerError(w, "could not generate PKCE verifier", err)
			return
		}
		stateNonce, err := randomURLToken(24)
		if err != nil {
			apierrors.WriteHTTPInternalServerError(w, "could not generate OAuth state", err)
			return
		}
		uu, err := uuid.NewV7()
		if err != nil {
			apierrors.WriteHTTPInternalServerError(w, "could not generate OAuth request id", err)
			return
		}
		urn := fmt.Sprintf("urn:ietf:params:oauth:request_uri:%s-%s", uu.String(), jkt)
		challengeBytes := sha256.Sum256([]byte(verifier))
		challenge := base64.RawURLEncoding.EncodeToString(challengeBytes[:])

		callbackURL := a.oauthPublicOrigin() + oauthConnectCallbackPath
		meta, err := a.op.GetDownstreamMetadata(callbackURL)
		if err != nil {
			apierrors.WriteHTTPInternalServerError(w, "could not build OAuth client metadata", err)
			return
		}

		now := time.Now()
		oauthConnectStore.Lock()
		for key, pending := range oauthConnectStore.pending {
			if now.After(pending.expires) {
				delete(oauthConnectStore.pending, key)
			}
		}
		if len(oauthConnectStore.pending) >= oauthConnectMaxPending {
			oauthConnectStore.Unlock()
			apierrors.WriteHTTPTooManyRequests(w, "too many pending OAuth logins")
			return
		}
		oauthConnectStore.Unlock()

		session := &oatproxy.OAuthSession{
			DID:                     did,
			Handle:                  sessionHandle,
			PDSUrl:                  pdsURL,
			DownstreamDPoPJKT:       jkt,
			DownstreamClientID:      meta.ClientID,
			DownstreamPARRequestURI: urn,
			DownstreamCodeChallenge: challenge,
			DownstreamState:         stateNonce,
			DownstreamRedirectURI:   callbackURL,
		}
		if err := a.StatefulDB.CreateOAuthSession(jkt, session); err != nil {
			apierrors.WriteHTTPInternalServerError(w, "could not create OAuth session", err)
			return
		}

		authURL, authErr := a.op.Authorize(r.Context(), urn, meta.ClientID)
		if authErr != nil {
			a.revokeOAuthConnectSession(jkt)
			redirectWithOAuthStatus(w, r, returnTo, "error", authErr.Error())
			return
		}

		oauthConnectStore.Lock()
		oauthConnectStore.pending[stateNonce] = oauthConnectPending{
			jkt:      jkt,
			verifier: verifier,
			returnTo: returnTo,
			expires:  now.Add(oauthConnectTTL),
		}
		oauthConnectStore.Unlock()

		http.Redirect(w, r, authURL, http.StatusFound)
	}
}

func (a *StreamplaceAPI) revokeOAuthConnectSession(jkt string) {
	if a.StatefulDB == nil || jkt == "" {
		return
	}
	session, err := a.StatefulDB.LoadOAuthSession(jkt)
	if err != nil || session == nil {
		return
	}
	now := time.Now()
	session.RevokedAt = &now
	if err := a.StatefulDB.UpdateOAuthSession(jkt, session); err != nil {
		log.Error(context.Background(), "could not revoke pending OAuth session", "error", err)
	}
}

// HandleOAuthConnectCallback receives the OAuth proxy's downstream redirect
// (code + state) and exchanges the code for a server-side session, then sends
// the browser back to the caller's return_to URL.
func (a *StreamplaceAPI) HandleOAuthConnectCallback(ctx context.Context) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		query := r.URL.Query()
		stateNonce := query.Get("state")
		if stateNonce == "" {
			apierrors.WriteHTTPBadRequest(w, "missing OAuth state", nil)
			return
		}

		oauthConnectStore.Lock()
		pending, ok := oauthConnectStore.pending[stateNonce]
		delete(oauthConnectStore.pending, stateNonce)
		oauthConnectStore.Unlock()
		if !ok || time.Now().After(pending.expires) {
			apierrors.WriteHTTPBadRequest(w, "invalid or expired OAuth state", nil)
			return
		}

		if errCode := query.Get("error"); errCode != "" {
			a.revokeOAuthConnectSession(pending.jkt)
			redirectWithOAuthStatus(w, r, pending.returnTo, "error", query.Get("error_description"))
			return
		}
		code := query.Get("code")
		if code == "" {
			a.revokeOAuthConnectSession(pending.jkt)
			redirectWithOAuthStatus(w, r, pending.returnTo, "error", "missing authorization code")
			return
		}
		if a.op == nil || a.StatefulDB == nil {
			redirectWithOAuthStatus(w, r, pending.returnTo, "error", "OAuth proxy is not configured")
			return
		}

		session, err := a.StatefulDB.LoadOAuthSession(pending.jkt)
		if err != nil || session == nil || session.Status() != oatproxy.OAuthSessionStateDownstream || session.DownstreamAuthorizationCode != code {
			a.revokeOAuthConnectSession(pending.jkt)
			redirectWithOAuthStatus(w, r, pending.returnTo, "error", "invalid OAuth callback")
			return
		}
		_, err = a.op.AccessToken(r.Context(), &oatproxy.TokenRequest{
			GrantType:    "authorization_code",
			RedirectURI:  session.DownstreamRedirectURI,
			Code:         code,
			CodeVerifier: pending.verifier,
			ClientID:     session.DownstreamClientID,
		}, session)
		if err != nil {
			a.revokeOAuthConnectSession(pending.jkt)
			redirectWithOAuthStatus(w, r, pending.returnTo, "error", err.Error())
			return
		}
		redirectWithOAuthStatus(w, r, pending.returnTo, "connected", "")
	}
}
