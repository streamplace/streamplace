package sptls

import (
	"context"
	"crypto/tls"
	"net/http/httptrace"
	"strings"
	"sync"
	"time"

	"stream.place/streamplace/pkg/log"
)

const warningInterval = 24 * time.Hour

var deprecatedKeyExchangeWarnings hostWarnings

type hostWarnings struct {
	mu        sync.Mutex
	next      map[string]time.Time
	nextSweep time.Time
}

func (w *hostWarnings) allow(host string, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.next == nil {
		w.next = make(map[string]time.Time)
	}
	if !now.Before(w.nextSweep) {
		for host, next := range w.next {
			if !now.Before(next) {
				delete(w.next, host)
			}
		}
		w.nextSweep = now.Add(warningInterval)
	}
	if now.Before(w.next[host]) {
		return false
	}
	w.next[host] = now.Add(warningInterval)
	return true
}

// LogKeyExchange warns once per host per 24 hours when a completed outbound handshake used a deprecated group.
func LogKeyExchange(ctx context.Context, host string, state tls.ConnectionState) {
	if state.CurveID != tls.X25519 && state.CurveID != tls.CurveP256 {
		return
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if deprecatedKeyExchangeWarnings.allow(host, time.Now()) {
		log.Warn(ctx, "deprecated TLS key exchange", "host", host, "group", state.CurveID.String(), "tlsVersion", tls.VersionName(state.Version))
	}
}

// TraceKeyExchange logs the negotiated group after a successful HTTPS or WSS handshake.
func TraceKeyExchange(ctx context.Context, host string) context.Context {
	// VerifyConnection runs before Go records the negotiated group on TLS 1.2 clients.
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		TLSHandshakeDone: func(state tls.ConnectionState, err error) {
			if err == nil {
				LogKeyExchange(ctx, host, state)
			}
		},
	})
}
