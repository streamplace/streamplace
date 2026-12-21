package aqhttp

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"flag"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestPDSLogsDeprecatedTLSKeyExchange(t *testing.T) {
	verbosity := flag.Lookup("v")
	oldVerbosity := verbosity.Value.String()
	require.NoError(t, verbosity.Value.Set("2"))
	t.Cleanup(func() { require.NoError(t, verbosity.Value.Set(oldVerbosity)) })

	var logs bytes.Buffer
	logger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(logger) })

	startPDS := func(version uint16, groups ...tls.CurveID) *httptest.Server {
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		server.Config.ErrorLog = log.New(io.Discard, "", 0)
		server.TLS = &tls.Config{MinVersion: version, MaxVersion: version, CurvePreferences: groups}
		server.StartTLS()
		t.Cleanup(server.Close)
		return server
	}
	legacy12 := startPDS(tls.VersionTLS12, tls.CurveP256)
	legacy13 := startPDS(tls.VersionTLS13, tls.X25519)
	modern := startPDS(tls.VersionTLS13, tls.X25519MLKEM768, tls.X25519)

	trusted := NewTrustedTransport()
	base := trusted.Base.(*http.Transport)
	base.TLSClientConfig.RootCAs = x509.NewCertPool()
	base.TLSClientConfig.RootCAs.AddCert(legacy12.Certificate())
	dialer := &net.Dialer{}
	base.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		_, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		return dialer.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
	}
	otherBase := base.Clone()
	t.Cleanup(base.CloseIdleConnections)
	t.Cleanup(otherBase.CloseIdleConnections)
	client := &http.Client{Transport: trusted}
	otherClient := &http.Client{Transport: &UntrustedTransport{Base: otherBase}}

	fetch := func(client *http.Client, server *httptest.Server, host string) error {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
		require.NoError(t, err)
		req.URL.Host = net.JoinHostPort(host, req.URL.Port())
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		require.NoError(t, resp.Body.Close())
		require.Equal(t, http.StatusNoContent, resp.StatusCode)
		return nil
	}
	host := "pds-" + uuid.NewString() + ".example.com"
	require.NoError(t, fetch(client, modern, host))
	require.Error(t, fetch(client, legacy13, "unverified.invalid"))
	require.Empty(t, logs.String())

	require.NoError(t, fetch(client, legacy12, host))
	require.NoError(t, fetch(otherClient, legacy13, strings.ToUpper(host)+"."))
	require.NoError(t, fetch(client, legacy13, "other-"+host))
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	require.Len(t, lines, 2)
	require.Contains(t, lines[0], `msg="deprecated TLS key exchange" host=`+host+` group=CurveP256 tlsVersion="TLS 1.2"`)
	require.Contains(t, lines[1], `msg="deprecated TLS key exchange" host=other-`+host+` group=X25519 tlsVersion="TLS 1.3"`)
}

func TestClientRedirects(t *testing.T) {
	// Temporarily disable the test override to test actual Client behavior
	originalOverride := defaultClientOptions.OverrideInTest
	defaultClientOptions.OverrideInTest = false

	// Reinitialize the Client with SSRF protection
	Client = http.Client{
		Transport: NewUntrustedTransport(),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Timeout: 30 * time.Second,
	}

	defer func() {
		defaultClientOptions.OverrideInTest = originalOverride
		// Restore to TrustedClient for other tests
		Client = TrustedClient
	}()

	redirectCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			redirectCount++
			http.Redirect(w, r, "/end", http.StatusTemporaryRedirect)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	req, err := http.NewRequest("GET", server.URL+"/start", nil)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// The Client should block localhost/127.0.0.1 due to SSRF protection
	_, err = Do(ctx, req)
	require.Error(t, err, "Client should block requests to localhost")
	require.Contains(t, err.Error(), "private/invalid", "Error should mention private/invalid IPs")
}

func TestClientCanAccessExternal(t *testing.T) {
	// Temporarily disable the test override to test actual Client behavior
	originalOverride := defaultClientOptions.OverrideInTest
	defaultClientOptions.OverrideInTest = false

	// Reinitialize the Client with SSRF protection
	Client = http.Client{
		Transport: NewUntrustedTransport(),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Timeout: 30 * time.Second,
	}

	defer func() {
		defaultClientOptions.OverrideInTest = originalOverride
		// Restore to TrustedClient for other tests
		Client = TrustedClient
	}()

	req, err := http.NewRequest("GET", "https://plc.directory", nil)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err = Do(ctx, req)
	require.NoError(t, err, "Client shouldn't block requests to plc.directory")
	//require.Contains(t, err.Error(), "private/invalid", "Error should mention private/invalid IPs")
}

func TestTrustedClientFollowsRedirects(t *testing.T) {
	redirectCount := 0
	finalCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			redirectCount++
			http.Redirect(w, r, "/end", http.StatusTemporaryRedirect)
			return
		}
		finalCount++
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	req, err := http.NewRequest("GET", server.URL+"/start", nil)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	resp, err := DoTrusted(ctx, req)
	require.NoError(t, err)
	require.NotNil(t, resp)
	defer resp.Body.Close()

	require.Equal(t, http.StatusOK, resp.StatusCode, "TrustedClient should follow redirects")
	require.Equal(t, 1, redirectCount, "Redirect handler should have been called once")
	require.Equal(t, 1, finalCount, "Final handler should have been called once")
}

func TestClientTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	req, err := http.NewRequest("GET", server.URL, nil)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	_, err = Do(ctx, req)
	require.Error(t, err, "Request should timeout")
}

func TestTrustedClientTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	req, err := http.NewRequest("GET", server.URL, nil)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	_, err = DoTrusted(ctx, req)
	require.Error(t, err, "Request should timeout")
}

func TestSuccessfulRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, err := w.Write([]byte("success"))
		if err != nil {
			http.Error(w, "failed to write response", http.StatusInternalServerError)
		}
	}))
	defer server.Close()

	req, err := http.NewRequest("GET", server.URL, nil)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	resp, err := Do(ctx, req)
	require.NoError(t, err)
	require.NotNil(t, resp)
	defer resp.Body.Close()

	require.Equal(t, http.StatusOK, resp.StatusCode)
}
