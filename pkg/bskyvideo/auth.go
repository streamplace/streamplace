package bskyvideo

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/syntax"
)

const (
	limitsMethod = "app.bsky.video.getUploadLimits"
	blobMethod   = "com.atproto.repo.uploadBlob"
)

type uploadAuth struct {
	did, token, endpoint string
	expires              time.Time
}

// Use atcrypto directly: importing indigo's atproto/auth would replace the
// process-wide golang-jwt signing methods and break OAuth DPoP verification.
func (s *Service) authenticate(r *http.Request, method string) (uploadAuth, error) {
	var auth uploadAuth
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		return auth, errors.New("missing token")
	}
	parts := strings.SplitN(token, ".", 4)
	decode := func(part string, dest any) bool {
		b, err := base64.RawURLEncoding.DecodeString(part)
		return err == nil && json.Unmarshal(b, dest) == nil
	}
	var h struct{ Alg string }
	var c struct {
		Iss, Lxm string
		Aud      json.RawMessage
		Iat, Exp int64
	}
	if len(parts) != 3 || !decode(parts[0], &h) || !decode(parts[1], &c) || (h.Alg != "ES256" && h.Alg != "ES256K") {
		return auth, errors.New("invalid token")
	}
	now := time.Now()
	if c.Exp <= now.Unix() {
		return auth, errors.New("token expired")
	}
	if c.Iat > now.Add(5*time.Second).Unix() || c.Lxm != method {
		return auth, errors.New("invalid token claims")
	}
	if method == limitsMethod {
		var aud string
		var audiences []string
		matches := json.Unmarshal(c.Aud, &aud) == nil && aud == s.cfg.DID
		if !matches && (json.Unmarshal(c.Aud, &audiences) != nil || !slices.Contains(audiences, s.cfg.DID)) {
			return auth, errors.New("incorrect token audience")
		}
	} else if c.Iss != r.URL.Query().Get("did") {
		return auth, errors.New("incorrect token issuer")
	}
	did, err := syntax.ParseDID(c.Iss)
	if err != nil {
		return auth, errors.New("invalid token issuer")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return auth, errors.New("malformed signature")
	}
	ident, err := s.dir.LookupDID(r.Context(), did)
	if err != nil || ident.DID != did {
		return auth, errors.New("cannot resolve token issuer")
	}
	pub, err := ident.PublicKey()
	if err != nil {
		return auth, errors.New("missing issuer key")
	}
	switch pub.(type) {
	case *atcrypto.PublicKeyK256:
		if h.Alg != "ES256K" {
			return auth, errors.New("incorrect signing algorithm")
		}
	case *atcrypto.PublicKeyP256:
		if h.Alg != "ES256" {
			return auth, errors.New("incorrect signing algorithm")
		}
	default:
		return auth, errors.New("unsupported signing key")
	}
	if err = pub.HashAndVerifyLenient([]byte(token[:len(parts[0])+1+len(parts[1])]), sig); err != nil {
		return auth, errors.New("invalid token signature")
	}
	u, err := url.Parse(ident.PDSEndpoint())
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return auth, errors.New("invalid issuer PDS endpoint")
	}
	// Never transmit a bearer token in cleartext outside an explicitly
	// trusted development network.
	trustedHTTP := u.Scheme == "http" && os.Getenv("SP_TRUST_PRIVATE_NETWORK") == "true"
	if u.Scheme != "https" && !trustedHTTP {
		return auth, errors.New("issuer PDS must use HTTPS")
	}
	return uploadAuth{did: c.Iss, token: token, endpoint: strings.TrimRight(u.String(), "/"), expires: time.Unix(c.Exp, 0)}, nil
}

func (s *Service) permits(a uploadAuth) bool {
	if len(s.cfg.DIDPrefixes) == 0 && len(s.cfg.PDSHosts) == 0 {
		return true
	}
	for _, prefix := range s.cfg.DIDPrefixes {
		if prefix != "" && strings.HasPrefix(a.did, prefix) {
			return true
		}
	}
	u, err := url.Parse(a.endpoint)
	if err != nil {
		return false
	}
	for _, host := range s.cfg.PDSHosts {
		if strings.EqualFold(u.Host, host) {
			return true
		}
	}
	return false
}
