package acme

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/tls"
	"testing"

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
