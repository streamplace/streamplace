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

// HandleOAuthPost wraps oatproxy's POST handler so loopback sessions survive
// app upgrades that change the requested scope or callback path inside the
// self-describing http://localhost?... client_id. Full DPoP, refresh token,
// and granted-scope checks remain enforced by oatproxy.
func (a *StreamplaceAPI) HandleOAuthPost(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.isLoopbackOAuth() && (r.URL.Path == "/oauth/token" || r.URL.Path == "/oauth/revoke") {
			a.normalizeLoopbackClientID(r)
		}
		next.ServeHTTP(w, r)
	})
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
	if r.URL.Path == "/oauth/token" && form.Get("grant_type") != "refresh_token" {
		restore(raw)
		return
	}

	origin := strings.TrimSuffix(a.CLI.OwnPublicURL(), "/")
	reqClientID := form.Get("client_id")
	if !isLocalLoopbackClientID(reqClientID, origin) {
		restore(raw)
		return
	}

	jkt, err := dpopHeaderJKT(dpopHeader)
	if err != nil {
		restore(raw)
		return
	}
	session, err := a.StatefulDB.LoadOAuthSession(jkt)
	if err != nil || session == nil || session.DownstreamClientID == "" {
		restore(raw)
		return
	}
	if reqClientID == session.DownstreamClientID || !isLocalLoopbackClientID(session.DownstreamClientID, origin) {
		restore(raw)
		return
	}

	form.Set("client_id", session.DownstreamClientID)
	restore([]byte(form.Encode()))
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
