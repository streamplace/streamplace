package sptls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func selfSignedP384Cert(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	leaf, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
}

func handshake(t *testing.T, serverCfg, clientCfg *tls.Config) (tls.ConnectionState, error) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()

	srvErr := make(chan error, 1)
	go func() {
		raw, err := ln.Accept()
		if err != nil {
			srvErr <- err
			return
		}
		defer raw.Close()
		srv := tls.Server(raw, serverCfg)
		srvErr <- srv.Handshake()
	}()

	cli, err := tls.Dial("tcp", ln.Addr().String(), clientCfg)
	if err != nil {
		return tls.ConnectionState{}, errors.Join(err, <-srvErr)
	}
	defer cli.Close()
	if err := <-srvErr; err != nil {
		return tls.ConnectionState{}, err
	}
	return cli.ConnectionState(), nil
}

func TestServerNegotiatesPostQuantumAndRejectsBare256BitECC(t *testing.T) {
	cert := selfSignedP384Cert(t)
	roots := x509.NewCertPool()
	roots.AddCert(cert.Leaf)

	serverCfg := ServerConfig(&tls.Config{Certificates: []tls.Certificate{cert}})

	t.Run("default client negotiates PQ hybrid", func(t *testing.T) {
		state, err := handshake(t, serverCfg, ClientConfig(&tls.Config{
			ServerName: "localhost",
			RootCAs:    roots,
		}))
		require.NoError(t, err)
		require.Equal(t, uint16(tls.VersionTLS13), state.Version)
		require.Equal(t, tls.X25519MLKEM768, state.CurveID)
	})

	t.Run("pure MLKEM1024 client negotiates MLKEM1024", func(t *testing.T) {
		state, err := handshake(t, serverCfg, &tls.Config{
			ServerName:       "localhost",
			RootCAs:          roots,
			MinVersion:       tls.VersionTLS13,
			CurvePreferences: []tls.CurveID{tls.MLKEM1024},
		})
		require.NoError(t, err)
		require.Equal(t, tls.MLKEM1024, state.CurveID)
	})

	t.Run("SecP384r1MLKEM1024 client negotiates SecP384r1MLKEM1024", func(t *testing.T) {
		state, err := handshake(t, serverCfg, &tls.Config{
			ServerName:       "localhost",
			RootCAs:          roots,
			MinVersion:       tls.VersionTLS13,
			CurvePreferences: []tls.CurveID{tls.SecP384r1MLKEM1024},
		})
		require.NoError(t, err)
		require.Equal(t, tls.SecP384r1MLKEM1024, state.CurveID)
	})

	t.Run("classical TLS 1.3 client with P-256 and P-384 negotiates P-384", func(t *testing.T) {
		state, err := handshake(t, serverCfg, &tls.Config{
			ServerName:       "localhost",
			RootCAs:          roots,
			MinVersion:       tls.VersionTLS13,
			CurvePreferences: []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384},
		})
		require.NoError(t, err)
		require.Equal(t, tls.CurveP384, state.CurveID)
	})

	t.Run("TLS 1.2 client with P-256 and P-384 negotiates P-384", func(t *testing.T) {
		state, err := handshake(t, serverCfg, &tls.Config{
			ServerName:       "localhost",
			RootCAs:          roots,
			MinVersion:       tls.VersionTLS12,
			MaxVersion:       tls.VersionTLS12,
			CurvePreferences: []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384},
		})
		require.NoError(t, err)
		require.Equal(t, uint16(tls.VersionTLS12), state.Version)
		require.Equal(t, tls.CurveP384, state.CurveID)
	})

	t.Run("client offering only bare 256-bit curves is rejected", func(t *testing.T) {
		_, err := handshake(t, serverCfg, &tls.Config{
			ServerName:       "localhost",
			RootCAs:          roots,
			MinVersion:       tls.VersionTLS13,
			CurvePreferences: []tls.CurveID{tls.X25519, tls.CurveP256},
		})
		require.Error(t, err)
	})

	t.Run("ML-DSA certificate works with ServerConfig", func(t *testing.T) {
		priv, err := mldsa.GenerateKey(mldsa.MLDSA65())
		require.NoError(t, err)
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(2),
			Subject:      pkix.Name{CommonName: "localhost"},
			DNSNames:     []string{"localhost"},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, priv.Public(), priv)
		require.NoError(t, err)
		leaf, err := x509.ParseCertificate(der)
		require.NoError(t, err)
		mlRoots := x509.NewCertPool()
		mlRoots.AddCert(leaf)
		mlCert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv, Leaf: leaf}

		state, err := handshake(t,
			ServerConfig(&tls.Config{Certificates: []tls.Certificate{mlCert}}),
			ClientConfig(&tls.Config{ServerName: "localhost", RootCAs: mlRoots}),
		)
		require.NoError(t, err)
		require.Equal(t, tls.X25519MLKEM768, state.CurveID)
	})
}

// Outbound connections must still reach servers that offer only classical 256-bit groups.
func TestClientReachesClassicalOnlyServer(t *testing.T) {
	cert := selfSignedP384Cert(t)
	roots := x509.NewCertPool()
	roots.AddCert(cert.Leaf)
	for _, curve := range []tls.CurveID{tls.X25519, tls.CurveP256} {
		state, err := handshake(t,
			&tls.Config{Certificates: []tls.Certificate{cert}, CurvePreferences: []tls.CurveID{curve}},
			ClientConfig(&tls.Config{ServerName: "localhost", RootCAs: roots}),
		)
		require.NoError(t, err)
		require.Equal(t, curve, state.CurveID)
	}
}

func TestConfigPreservesHigherMinVersion(t *testing.T) {
	cfg := ClientConfig(&tls.Config{MinVersion: tls.VersionTLS13})
	require.Equal(t, uint16(tls.VersionTLS13), cfg.MinVersion)
}
