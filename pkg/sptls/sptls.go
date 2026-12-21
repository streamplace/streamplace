// Package sptls defines Streamplace's shared TLS configuration policy:
// post-quantum key exchanges first, P-384/P-521 as the classical fallback,
// and no bare 256-bit elliptic curves (X25519 or P-256) on our servers.
package sptls

import "crypto/tls"

// CurvePreferences lists the TLS key exchange groups Streamplace allows.
// Go's crypto/tls selects groups using its own internal preference order
// (post-quantum hybrids and pure ML-KEM ahead of classical ECDHE), so omitting
// bare X25519 and CurveP256 ensures non-PQ peers negotiate P-384 or P-521.
var CurvePreferences = []tls.CurveID{
	tls.X25519MLKEM768,
	tls.SecP384r1MLKEM1024,
	tls.SecP256r1MLKEM768,
	tls.MLKEM1024,
	tls.CurveP384,
	tls.CurveP521,
}

// clientCurvePreferences adds X25519 and P-256 for outbound connections:
// Go still prefers the PQ groups, but many servers (bsky's PDSes) offer nothing else.
var clientCurvePreferences = append(append([]tls.CurveID(nil), CurvePreferences...), tls.X25519, tls.CurveP256)

// ServerConfig clones base (or creates a new tls.Config) with Streamplace's
// server TLS defaults applied.
func ServerConfig(base *tls.Config) *tls.Config {
	return applyDefaults(base, CurvePreferences)
}

// ClientConfig clones base (or creates a new tls.Config) with Streamplace's
// client TLS defaults applied.
func ClientConfig(base *tls.Config) *tls.Config {
	return applyDefaults(base, clientCurvePreferences)
}

func applyDefaults(base *tls.Config, curves []tls.CurveID) *tls.Config {
	var cfg *tls.Config
	if base != nil {
		cfg = base.Clone()
	} else {
		cfg = &tls.Config{}
	}
	if cfg.MinVersion < tls.VersionTLS12 {
		cfg.MinVersion = tls.VersionTLS12
	}
	if len(cfg.CurvePreferences) == 0 {
		cfg.CurvePreferences = append([]tls.CurveID(nil), curves...)
	}
	return cfg
}
