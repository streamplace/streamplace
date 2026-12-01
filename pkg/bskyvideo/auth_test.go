package bskyvideo

import (
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
)

const accountDID = "did:plc:abcdefghijklmnopqrstuvwx"
const originDID = "did:web:video.example"
const pdsDID = "did:web:pds.example"

func testIdentity(t *testing.T, key atcrypto.PrivateKey) identity.Directory {
	t.Helper()
	pub, err := key.PublicKey()
	require.NoError(t, err)
	dir := identity.NewMockDirectory()
	dir.Insert(identity.Identity{DID: syntax.DID(accountDID), Handle: syntax.Handle("alice.example"), Keys: map[string]identity.VerificationMethod{"atproto": {Type: "Multikey", PublicKeyMultibase: pub.Multibase()}}, Services: map[string]identity.ServiceEndpoint{"atproto_pds": {Type: "AtprotoPersonalDataServer", URL: "https://pds.example"}}})
	return dir
}
func testJWT(t *testing.T, key atcrypto.PrivateKey, aud any, method string, expires time.Time) string {
	t.Helper()
	alg := "ES256K"
	if _, ok := key.(*atcrypto.PrivateKeyP256); ok {
		alg = "ES256"
	}
	encode := func(v any) string {
		b, err := json.Marshal(v)
		require.NoError(t, err)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	parts := encode(map[string]string{"alg": alg}) + "." + encode(map[string]any{"iss": accountDID, "aud": aud, "lxm": method, "exp": expires.Unix()})
	sig, err := key.HashAndSign([]byte(parts))
	require.NoError(t, err)
	return parts + "." + base64.RawURLEncoding.EncodeToString(sig)
}
func TestVideoTokenBindings(t *testing.T) {
	k, err := atcrypto.GeneratePrivateKeyK256()
	require.NoError(t, err)
	p, err := atcrypto.GeneratePrivateKeyP256()
	require.NoError(t, err)
	for _, key := range []atcrypto.PrivateKey{k, p} {
		s := Service{dir: testIdentity(t, key), cfg: Config{DID: originDID}}
		future := time.Now().Add(time.Hour)
		check := func(tok, method, account string, wantOK bool) {
			t.Helper()
			req := httptest.NewRequest("POST", "/?did="+account, nil)
			req.Header.Set("Authorization", "Bearer "+tok)
			a, err := s.authenticate(req, method)
			if !wantOK {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, accountDID, a.did)
			require.Equal(t, tok, a.token)
		}
		check(testJWT(t, key, []string{originDID}, limitsMethod, future), limitsMethod, "", true)
		check(testJWT(t, key, pdsDID, limitsMethod, future), limitsMethod, "", false)
		blob := testJWT(t, key, pdsDID, blobMethod, future)
		check(blob, blobMethod, accountDID, true)
		check(blob, blobMethod, "did:web:other.example", false)
		check(blob, limitsMethod, accountDID, false)
		check(testJWT(t, key, pdsDID, blobMethod, time.Now().Add(-time.Second)), blobMethod, accountDID, false)
		other, err := atcrypto.GeneratePrivateKeyK256()
		require.NoError(t, err)
		check(testJWT(t, other, originDID, limitsMethod, future), limitsMethod, "", false)
	}
}
