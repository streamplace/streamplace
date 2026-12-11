package api

import (
	"bytes"
	"crypto"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/lestrrat-go/jwx/v2/jwk"
)

const maxOAuthLoopbackBody = 64 * 1024

// HandleOAuthPost wraps oatproxy's POST handler to normalize loopback client_id
// across app upgrades, emit RFC 6749 invalid_grant errors on rejected refresh
// tokens, and attach WWW-Authenticate: DPoP error="invalid_token" on
// /oauth/introspect 401s so OAuth clients refresh or drop dead sessions.
func (a *StreamplaceAPI) HandleOAuthPost(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		isRefreshToken := false
		if r.URL.Path == "/oauth/token" {
			isRefreshToken = a.prepareTokenPost(r)
		} else if a.isLoopbackOAuth() && r.URL.Path == "/oauth/revoke" {
			a.normalizeLoopbackClientID(r)
		}

		if !isRefreshToken && r.URL.Path != "/oauth/introspect" {
			next.ServeHTTP(w, r)
			return
		}

		bw := newBufferedResponseWriter()
		next.ServeHTTP(bw, r)
		bw.Header().Set("Access-Control-Expose-Headers", "DPoP-Nonce, WWW-Authenticate")

		if isRefreshToken && (bw.code == http.StatusBadRequest || bw.code == http.StatusUnauthorized) {
			if msg, ok := terminalRefreshErrorMessage(bw.body.Bytes()); ok {
				copyHeaders(w.Header(), bw.Header())
				w.Header().Set("Content-Type", "application/json; charset=UTF-8")
				w.Header().Del("Content-Length")
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"error":             "invalid_grant",
					"error_description": msg,
				})
				return
			}
		}

		if r.URL.Path == "/oauth/introspect" && bw.code == http.StatusUnauthorized && bw.Header().Get("WWW-Authenticate") == "" {
			bw.Header().Set("WWW-Authenticate", `DPoP error="invalid_token"`)
		}

		copyHeaders(w.Header(), bw.Header())
		w.WriteHeader(bw.code)
		_, _ = w.Write(bw.body.Bytes())
	})
}

type bufferedResponseWriter struct {
	header http.Header
	body   bytes.Buffer
	code   int
}

func newBufferedResponseWriter() *bufferedResponseWriter {
	return &bufferedResponseWriter{
		header: make(http.Header),
		code:   http.StatusOK,
	}
}

func (b *bufferedResponseWriter) Header() http.Header { return b.header }
func (b *bufferedResponseWriter) WriteHeader(code int) {
	b.code = code
}
func (b *bufferedResponseWriter) Write(p []byte) (int, error) {
	return b.body.Write(p)
}

func copyHeaders(dst, src http.Header) {
	for k, vals := range src {
		dst[k] = append([]string(nil), vals...)
	}
}

func terminalRefreshErrorMessage(body []byte) (string, bool) {
	var payload struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || payload.Error != "" {
		return "", false
	}
	switch payload.Message {
	case "oauth session not found",
		"session not found",
		"session is not in ready state",
		"invalid refresh token":
		return payload.Message, true
	default:
		return "", false
	}
}

func (a *StreamplaceAPI) prepareTokenPost(r *http.Request) bool {
	if r.Body == nil {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/x-www-form-urlencoded" {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxOAuthLoopbackBody+1))
	_ = r.Body.Close()
	if err != nil || len(raw) > maxOAuthLoopbackBody {
		r.Body = io.NopCloser(bytes.NewReader(raw))
		return false
	}
	restore := func(b []byte) {
		r.Body = io.NopCloser(bytes.NewReader(b))
		r.ContentLength = int64(len(b))
	}
	form, err := url.ParseQuery(string(raw))
	if err != nil {
		restore(raw)
		return false
	}
	isRefresh := form.Get("grant_type") == "refresh_token"
	if isRefresh && a.isLoopbackOAuth() {
		if a.rewriteLoopbackClientID(r.Header.Get("DPoP"), form) {
			restore([]byte(form.Encode()))
			return true
		}
	}
	restore(raw)
	return isRefresh
}

func (a *StreamplaceAPI) isLoopbackOAuth() bool {
	if a.CLI == nil || a.StatefulDB == nil {
		return false
	}
	return strings.HasPrefix(a.CLI.OwnPublicURL(), "http://")
}

func (a *StreamplaceAPI) normalizeLoopbackClientID(r *http.Request) {
	dpopHeader := r.Header.Get("DPoP")
	if dpopHeader == "" || r.Body == nil {
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/x-www-form-urlencoded" {
		return
	}

	raw, err := io.ReadAll(io.LimitReader(r.Body, maxOAuthLoopbackBody+1))
	_ = r.Body.Close()
	if err != nil || len(raw) > maxOAuthLoopbackBody {
		// Restore whatever was read (or let downstream reject oversized bodies).
		r.Body = io.NopCloser(bytes.NewReader(raw))
		return
	}
	restore := func(b []byte) {
		r.Body = io.NopCloser(bytes.NewReader(b))
		r.ContentLength = int64(len(b))
	}

	form, err := url.ParseQuery(string(raw))
	if err != nil {
		restore(raw)
		return
	}
	if a.rewriteLoopbackClientID(dpopHeader, form) {
		restore([]byte(form.Encode()))
		return
	}
	restore(raw)
}

func (a *StreamplaceAPI) rewriteLoopbackClientID(dpopHeader string, form url.Values) bool {
	if dpopHeader == "" {
		return false
	}
	origin := strings.TrimSuffix(a.CLI.OwnPublicURL(), "/")
	reqClientID := form.Get("client_id")
	if !isLocalLoopbackClientID(reqClientID, origin) {
		return false
	}

	jkt, err := dpopHeaderJKT(dpopHeader)
	if err != nil {
		return false
	}
	session, err := a.StatefulDB.LoadOAuthSession(jkt)
	if err != nil || session == nil || session.DownstreamClientID == "" {
		return false
	}
	if reqClientID == session.DownstreamClientID || !isLocalLoopbackClientID(session.DownstreamClientID, origin) {
		return false
	}

	form.Set("client_id", session.DownstreamClientID)
	return true
}

func isLocalLoopbackClientID(clientID, origin string) bool {
	u, err := url.Parse(clientID)
	if err != nil || u.Scheme != "http" || u.Host != "localhost" || u.User != nil || u.Path != "" || u.Fragment != "" {
		return false
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(q["redirect_uri"]) != 1 {
		return false
	}
	redir, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || redir.Scheme+"://"+redir.Host != origin {
		return false
	}
	return true
}

func dpopHeaderJKT(dpopJWT string) (string, error) {
	parts := strings.Split(dpopJWT, ".")
	if len(parts) != 3 {
		return "", io.ErrUnexpectedEOF
	}
	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", err
	}
	var hdr struct {
		JWK json.RawMessage `json:"jwk"`
	}
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil || len(hdr.JWK) == 0 {
		return "", io.ErrUnexpectedEOF
	}
	key, err := jwk.ParseKey(hdr.JWK)
	if err != nil {
		return "", err
	}
	thumb, err := key.Thumbprint(crypto.SHA256)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(thumb), nil
}
