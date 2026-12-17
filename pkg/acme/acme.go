package acme

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"strings"

	"github.com/caddyserver/certmagic"
	acmezacme "github.com/mholt/acmez/v3/acme"
	"go.uber.org/zap"

	"stream.place/streamplace/pkg/config"
	"stream.place/streamplace/pkg/log"
	"stream.place/streamplace/pkg/sptls"
	"stream.place/streamplace/pkg/statedb"
)

// CA shorthands accepted by --acme-ca.
const (
	CALetsEncrypt        = "letsencrypt"
	CALetsEncryptStaging = "letsencrypt-staging"
)

// ResolveCA turns a shorthand or URL into an ACME directory URL.
func ResolveCA(ca string) string {
	switch strings.ToLower(strings.TrimSpace(ca)) {
	case "", CALetsEncrypt, "production", "prod":
		return certmagic.LetsEncryptProductionCA
	case CALetsEncryptStaging, "staging":
		return certmagic.LetsEncryptStagingCA
	}
	return ca
}

// Manager owns the certmagic configuration for this node.
type Manager struct {
	cache   *certmagic.Cache
	cfg     *certmagic.Config
	issuer  *certmagic.ACMEIssuer
	domains []string
}

// Domains lists the hostnames a node must hold certificates for: the
// broadcaster (station) host, the server host when it is a distinct
// identity, and any extra names the operator asked for. Ports are stripped.
func Domains(cli *config.CLI) []string {
	var out []string
	seen := map[string]struct{}{}
	add := func(h string) {
		h = strings.ToLower(strings.TrimSpace(h))
		if host, _, err := net.SplitHostPort(h); err == nil {
			h = host
		}
		if h == "" {
			return
		}
		if _, dup := seen[h]; dup {
			return
		}
		seen[h] = struct{}{}
		out = append(out, h)
	}
	add(cli.BroadcasterHost)
	add(cli.ServerHost)
	for _, d := range cli.ACMEDomains {
		add(d)
	}
	return out
}

// ResolveKeyType parses --acme-key-type into a certmagic.KeyType, defaulting
// to ECDSA P-384.
func ResolveKeyType(keyType string) (certmagic.KeyType, error) {
	switch strings.ToLower(strings.TrimSpace(keyType)) {
	case "", "p384":
		return certmagic.P384, nil
	case "rsa4096":
		return certmagic.RSA4096, nil
	default:
		return "", fmt.Errorf("acme: unsupported key type %q (supported: p384, rsa4096)", keyType)
	}
}

// New builds the manager. It does not talk to the CA; call Manage for that.
func New(ctx context.Context, cli *config.CLI, state *statedb.StatefulDB) (*Manager, error) {
	keyType, err := ResolveKeyType(cli.ACMEKeyType)
	if err != nil {
		return nil, err
	}
	domains := Domains(cli)
	if len(domains) == 0 {
		return nil, fmt.Errorf("acme: no domains to manage; set --broadcaster-host")
	}
	for _, d := range domains {
		if ip := net.ParseIP(d); ip != nil || d == "localhost" {
			return nil, fmt.Errorf("acme: %q is not a public hostname a CA can validate", d)
		}
	}

	logger, err := zap.NewProduction()
	if err != nil {
		return nil, fmt.Errorf("acme: build logger: %w", err)
	}
	storage := NewStorage(state)

	m := &Manager{domains: domains}
	m.cache = certmagic.NewCache(certmagic.CacheOptions{
		GetConfigForCert: func(certmagic.Certificate) (*certmagic.Config, error) {
			return m.cfg, nil
		},
		Logger: logger,
	})
	m.cfg = certmagic.New(m.cache, certmagic.Config{
		Storage:           storage,
		Logger:            logger,
		DefaultServerName: domains[0],
		KeySource:         certmagic.StandardKeyGenerator{KeyType: keyType},
	})
	m.issuer = certmagic.NewACMEIssuer(m.cfg, certmagic.ACMEIssuer{
		CA:     ResolveCA(cli.ACMECA),
		Email:  cli.ACMEEmail,
		Agreed: true,
		Logger: logger,
		// Certmagic hardcodes P-256 in newAccount; upgrade new ACME account keys to P-384.
		NewAccountFunc: func(_ context.Context, _ *certmagic.ACMEIssuer, acct acmezacme.Account) (acmezacme.Account, error) {
			key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
			if err != nil {
				return acct, fmt.Errorf("acme: generate P-384 account key: %w", err)
			}
			acct.PrivateKey = key
			return acct, nil
		},
	})
	m.cfg.Issuers = []certmagic.Issuer{m.issuer}
	return m, nil
}

// Domains returns the managed hostnames.
func (m *Manager) Domains() []string {
	return append([]string(nil), m.domains...)
}

// Manage obtains any missing certificates in the background and keeps them
// renewed until ctx ends. Failures are retried by certmagic; the node keeps
// serving meanwhile, so a misconfigured DNS record shows up as TLS handshake
// errors and log lines rather than a node that refuses to start.
func (m *Manager) Manage(ctx context.Context) error {
	log.Log(ctx, "acme: managing certificates", "domains", strings.Join(m.domains, ","), "ca", m.issuer.CA)
	if err := m.cfg.ManageAsync(ctx, m.domains); err != nil {
		return fmt.Errorf("acme: manage %v: %w", m.domains, err)
	}
	<-ctx.Done()
	return nil
}

// TLSConfig serves the managed certificates and answers the TLS-ALPN-01
// challenge. Callers append their own application protocols.
func (m *Manager) TLSConfig() *tls.Config {
	return sptls.ServerConfig(m.cfg.TLSConfig())
}

// Certificate returns the cached certificate for name that expires last,
// or an error while none has been obtained or loaded yet. For callers
// outside a TLS handshake: TLSConfig's GetCertificate needs a real
// ClientHelloInfo (with a Conn) and panics on a synthetic one when the
// cache has no match, which is every fresh node's first seconds.
func (m *Manager) Certificate(name string) (*tls.Certificate, error) {
	var best *tls.Certificate
	for _, c := range m.cache.AllMatchingCertificates(name) {
		if c.Leaf == nil {
			continue
		}
		if best == nil || c.Leaf.NotAfter.After(best.Leaf.NotAfter) {
			cert := c.Certificate
			best = &cert
		}
	}
	if best == nil {
		return nil, fmt.Errorf("acme: no certificate for %s yet", name)
	}
	return best, nil
}

// HTTPChallengeHandler answers HTTP-01 challenges (for this node or any node
// sharing its statedb) on the plain-HTTP listener, passing everything else
// to next.
func (m *Manager) HTTPChallengeHandler(next http.Handler) http.Handler {
	return m.issuer.HTTPChallengeHandler(next)
}
