package transcode

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/golang-jwt/jwt/v5"
)

// ServiceAuthMethod is the atproto service-auth lxm for submitting MoQ transcode jobs.
const ServiceAuthMethod = "place.stream.transcode.submit"

const serviceAuthLeeway = 5 * time.Second

var transcodeES256K = transcodeES256KMethod{}

func init() {
	jwt.RegisterSigningMethod(transcodeES256K.Alg(), func() jwt.SigningMethod { return transcodeES256K })
}

type transcodeES256KMethod struct{}

func (transcodeES256KMethod) Alg() string { return "ES256K" }

func (transcodeES256KMethod) Verify(signingString string, sig []byte, key any) error {
	pub, ok := key.(*atcrypto.PublicKeyK256)
	if !ok {
		return jwt.ErrInvalidKeyType
	}
	if len(sig) != 64 {
		return jwt.ErrTokenSignatureInvalid
	}
	return pub.HashAndVerifyLenient([]byte(signingString), sig)
}

func (transcodeES256KMethod) Sign(string, any) ([]byte, error) {
	return nil, errors.New("use SignServiceAuth for ES256K signing")
}

type serviceAuthClaims struct {
	jwt.RegisteredClaims
	Lxm string `json:"lxm"`
}

// SignServiceAuth mints a short-lived atproto ES256K service-auth JWT authorizing
// issDID to submit a MoQ transcode job to audDID.
func SignServiceAuth(priv *atcrypto.PrivateKeyK256, issDID, audDID string, ttl time.Duration) (string, error) {
	if priv == nil {
		return "", errors.New("service auth private key is required")
	}
	if issDID == "" || audDID == "" {
		return "", errors.New("service auth requires both iss and aud DIDs")
	}
	if ttl <= 0 {
		ttl = time.Minute
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", fmt.Errorf("generate jti: %w", err)
	}
	now := time.Now().UTC()
	headerJSON, err := json.Marshal(map[string]string{"alg": "ES256K", "typ": "JWT"})
	if err != nil {
		return "", err
	}
	claimsJSON, err := json.Marshal(map[string]any{
		"iss": issDID,
		"aud": audDID,
		"lxm": ServiceAuthMethod,
		"iat": now.Unix(),
		"exp": now.Add(ttl).Unix(),
		"jti": base64.RawURLEncoding.EncodeToString(nonce[:]),
	})
	if err != nil {
		return "", err
	}
	input := base64.RawURLEncoding.EncodeToString(headerJSON) + "." + base64.RawURLEncoding.EncodeToString(claimsJSON)
	sig, err := priv.HashAndSign([]byte(input))
	if err != nil {
		return "", fmt.Errorf("sign service auth jwt: %w", err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// VerifyServiceAuth verifies an incoming MoQ transcode service-auth JWT against
// audiences, lxm, the issuer's DID document public key, and allowedCallers.
// Only when wideOpen is true and allowedCallers is empty may an omitted token
// proceed (local dev); invalid tokens are always rejected.
func VerifyServiceAuth(ctx context.Context, rawToken string, audiences []string, allowedCallers []string, wideOpen bool, dir identity.Directory) (string, error) {
	if rawToken == "" {
		if wideOpen && len(allowedCallers) == 0 {
			return "wide-open", nil
		}
		return "", errors.New("missing service-auth JWT")
	}
	if dir == nil {
		return "", errors.New("identity directory not configured for service-auth verification")
	}
	if len(audiences) == 0 {
		return "", errors.New("transcoder audiences not configured")
	}

	validator := jwt.NewValidator(
		jwt.WithAudience(audiences...),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithLeeway(serviceAuthLeeway),
	)
	parser := jwt.NewParser(
		jwt.WithValidMethods([]string{jwt.SigningMethodES256.Alg(), transcodeES256K.Alg()}),
		jwt.WithoutClaimsValidation(),
	)

	claims := &serviceAuthClaims{}
	_, err := parser.ParseWithClaims(rawToken, claims, func(token *jwt.Token) (any, error) {
		c := token.Claims.(*serviceAuthClaims)
		if err := validator.Validate(c); err != nil {
			return nil, err
		}
		if c.IssuedAt == nil {
			return nil, errors.New("iat is required")
		}
		if c.Lxm != ServiceAuthMethod {
			return nil, fmt.Errorf("lxm %q does not match %q", c.Lxm, ServiceAuthMethod)
		}
		did, err := syntax.ParseDID(c.Issuer)
		if err != nil {
			return nil, fmt.Errorf("invalid iss DID: %w", err)
		}
		ident, err := dir.LookupDID(ctx, did)
		if err != nil {
			return nil, fmt.Errorf("resolve issuer %s: %w", did, err)
		}
		pub, err := ident.PublicKey()
		if err != nil {
			return nil, fmt.Errorf("public key for %s: %w", did, err)
		}
		if p256, ok := pub.(*atcrypto.PublicKeyP256); ok {
			return ecdsa.ParseUncompressedPublicKey(elliptic.P256(), p256.UncompressedBytes())
		}
		return pub, nil
	})
	if err != nil {
		return "", fmt.Errorf("invalid service-auth JWT: %w", err)
	}

	if !wideOpen || len(allowedCallers) > 0 {
		if !slices.Contains(allowedCallers, claims.Issuer) {
			return "", fmt.Errorf("caller %s is not in allowed transcode callers", claims.Issuer)
		}
	}
	return claims.Issuer, nil
}
