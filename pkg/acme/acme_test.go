package acme

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"testing"
	"time"

	"github.com/caddyserver/certmagic"
	acmezacme "github.com/mholt/acmez/v3/acme"
	"github.com/stretchr/testify/require"

	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/sptls"
)

func TestManagerUsesP384AndPQTLSDefaults(t *testing.T) {
	ctx := context.Background()
	state := newStorage(t).state

	mgr, err := New(ctx, &config.CLI{BroadcasterHost: "stream.example.com"}, state)
	require.NoError(t, err)

	priv, err := mgr.cfg.KeySource.GenerateKey()
	require.NoError(t, err)
	ecKey, ok := priv.(*ecdsa.PrivateKey)
	require.True(t, ok, "default ACME certificate key should be ECDSA, got %T", priv)
	require.Equal(t, elliptic.P384(), ecKey.Curve)

	require.NotNil(t, mgr.issuer.NewAccountFunc)
	acct, err := mgr.issuer.NewAccountFunc(ctx, mgr.issuer, acmezacme.Account{})
	require.NoError(t, err)
	acctKey, ok := acct.PrivateKey.(*ecdsa.PrivateKey)
	require.True(t, ok, "new ACME account key should be ECDSA, got %T", acct.PrivateKey)
	require.Equal(t, elliptic.P384(), acctKey.Curve)

	tlsCfg := mgr.TLSConfig()
	require.Equal(t, uint16(tls.VersionTLS12), tlsCfg.MinVersion)
	require.Equal(t, sptls.CurvePreferences, tlsCfg.CurvePreferences)
	require.Contains(t, tlsCfg.NextProtos, "acme-tls/1")
	require.NotNil(t, tlsCfg.GetCertificate)
}

// A fresh node's MoQ listener asks for its certificate before ACME has one;
// that must be an error to retry on, not the panic GetCertificate gives a
// synthetic ClientHelloInfo.
func TestManagerCertificateBeforeAndAfterIssuance(t *testing.T) {
	ctx := context.Background()
	mgr, err := New(ctx, &config.CLI{BroadcasterHost: "stream.example.com"}, newStorage(t).state)
	require.NoError(t, err)

	_, err = mgr.Certificate("stream.example.com")
	require.Error(t, err)

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "stream.example.com"},
		DNSNames:     []string{"stream.example.com"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	_, err = mgr.cfg.CacheUnmanagedTLSCertificate(ctx, tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil)
	require.NoError(t, err)

	cert, err := mgr.Certificate("stream.example.com")
	require.NoError(t, err)
	require.Equal(t, der, cert.Certificate[0])
	_, err = mgr.Certificate("other.example.com")
	require.Error(t, err)
}

func TestManagerSupportsRSA4096AndRejectsUnknownKeyType(t *testing.T) {
	ctx := context.Background()
	state := newStorage(t).state

	mgr, err := New(ctx, &config.CLI{
		BroadcasterHost: "stream.example.com",
		ACMEKeyType:     "rsa4096",
	}, state)
	require.NoError(t, err)
	require.Equal(t, certmagic.StandardKeyGenerator{KeyType: certmagic.RSA4096}, mgr.cfg.KeySource)

	priv, err := mgr.cfg.KeySource.GenerateKey()
	require.NoError(t, err)
	rsaKey, ok := priv.(*rsa.PrivateKey)
	require.True(t, ok, "rsa4096 ACME key should be RSA, got %T", priv)
	require.Equal(t, 4096, rsaKey.N.BitLen())

	_, err = New(ctx, &config.CLI{
		BroadcasterHost: "stream.example.com",
		ACMEKeyType:     "p256",
	}, state)
	require.Error(t, err)
}
