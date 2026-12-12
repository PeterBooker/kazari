package certs

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caddyserver/certmagic"
	"github.com/mholt/acmez/v3"
)

type ACMEConfig struct {
	Email string // account contact; optional
	// CA is "letsencrypt" (default), "letsencrypt-staging" or an ACME directory URL.
	CA         string
	Domains    []string // normally the base domain and its wildcard
	StorageDir string
	// Sync makes Run obtain or renew every certificate first and fail if that fails; otherwise failures are only logged.
	Sync   bool
	Logger *slog.Logger // nil means slog.Default()
	// DNSProvider is tls.dns_provider, which names the advice on a failed order.
	DNSProvider string
}

// ACME uses DNS-01, which wildcard certificates require.
type ACME struct {
	magic      *certmagic.Config
	cache      *certmagic.Cache
	stopOnce   sync.Once
	domains    []string
	manageSync bool
	lastErr    atomic.Pointer[error]
}

var _ Source = (*ACME)(nil)

// ProviderSolver solves DNS-01 by writing the record through a DNS provider's API.
func ProviderSolver(p certmagic.DNSProvider, logger *slog.Logger) acmez.Solver {
	if logger == nil {
		logger = slog.Default()
	}
	return &certmagic.DNS01Solver{DNSProvider: p, Logger: newZapLogger(logger.With("component", "certmagic"))}
}

// NewACME does no network I/O; certificates are obtained when Run starts. solver answers DNS-01:
// ProviderSolver or a Responder.
func NewACME(cfg ACMEConfig, solver acmez.Solver) (*ACME, error) {
	if solver == nil {
		return nil, errors.New("certs: acme: a DNS-01 solver is required")
	}
	if len(cfg.Domains) == 0 {
		return nil, errors.New("certs: acme: at least one domain is required")
	}
	if cfg.StorageDir == "" {
		return nil, errors.New("certs: acme: storage dir is required")
	}
	ca, err := caURL(cfg.CA)
	if err != nil {
		return nil, err
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	zl := newZapLogger(logger.With("component", "certmagic"))

	// The cache asks for each certificate's config, which exists only after the cache does, hence atomic.
	var current atomic.Pointer[certmagic.Config]
	cache := certmagic.NewCache(certmagic.CacheOptions{
		GetConfigForCert: func(certmagic.Certificate) (*certmagic.Config, error) {
			return current.Load(), nil
		},
		Logger: zl,
	})
	a := &ACME{
		cache:      cache,
		domains:    append([]string(nil), cfg.Domains...),
		manageSync: cfg.Sync,
	}
	magic := certmagic.New(cache, certmagic.Config{
		Storage: &certmagic.FileStorage{Path: cfg.StorageDir},
		Logger:  zl,
		OnEvent: a.certEvents(logger, cfg.DNSProvider),
	})
	issuer := certmagic.NewACMEIssuer(magic, certmagic.ACMEIssuer{
		CA:          ca,
		Email:       cfg.Email,
		Agreed:      true,
		DNS01Solver: solver,
		Logger:      zl,
	})
	magic.Issuers = []certmagic.Issuer{issuer}
	current.Store(magic)
	a.magic = magic
	return a, nil
}

func (a *ACME) LastError() error {
	if p := a.lastErr.Load(); p != nil {
		return *p
	}
	return nil
}

func (a *ACME) GetCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	return a.magic.GetCertificate(hello)
}

func (a *ACME) NotAfter() time.Time {
	var earliest time.Time
	for _, d := range a.domains {
		for _, c := range a.cache.AllMatchingCertificates(d) {
			if c.Leaf != nil && (earliest.IsZero() || c.Leaf.NotAfter.Before(earliest)) {
				earliest = c.Leaf.NotAfter
			}
		}
	}
	return earliest
}

// Run returns an error if the initial obtain fails and ACMEConfig.Sync is set.
func (a *ACME) Run(ctx context.Context) error {
	defer a.Stop()
	manage := a.magic.ManageAsync
	if a.manageSync {
		manage = a.magic.ManageSync
	}
	if err := manage(ctx, a.domains); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("certs: acme: manage %v: %w", a.domains, err)
	}
	<-ctx.Done()
	return nil
}

// Stop is idempotent; maintenance starts with NewACME, not Run.
func (a *ACME) Stop() {
	a.stopOnce.Do(a.cache.Stop)
}

// certEvents logs each order's outcome in plain words, so an operator learns whether the wildcard arrived without reading CertMagic's lines, and keeps the last failure for LastError.
func (a *ACME) certEvents(logger *slog.Logger, provider string) func(context.Context, string, map[string]any) error {
	return func(ctx context.Context, event string, data map[string]any) error {
		name, _ := data["identifier"].(string)
		renewal, _ := data["renewal"].(bool)
		switch event {
		case "cert_obtaining":
			logger.InfoContext(ctx, "obtaining certificate", "name", name, "renewal", renewal)
		case "cert_obtained":
			a.lastErr.Store(nil)
			logger.InfoContext(ctx, "certificate obtained", "name", name, "renewal", renewal, "issuer", data["issuer"])
		case "cert_failed":
			err, ok := data["error"].(error)
			if !ok {
				err = fmt.Errorf("%v", data["error"])
			}
			a.lastErr.Store(&err)
			logger.ErrorContext(ctx, "certificate not obtained", "name", name, "renewal", renewal, "error", err,
				"hint", ObtainHint(provider, err))
		}
		return nil
	}
}

func caURL(ca string) (string, error) {
	switch ca {
	case "", "letsencrypt":
		return certmagic.LetsEncryptProductionCA, nil
	case "letsencrypt-staging":
		return certmagic.LetsEncryptStagingCA, nil
	}
	u, err := url.Parse(ca)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", fmt.Errorf("certs: acme: CA %q is not letsencrypt, letsencrypt-staging or a directory URL", ca)
	}
	return ca, nil
}
