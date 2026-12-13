// Package app wires every Kazari component from a config.Config and runs the
// listeners, the scheduler and the certificate source.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mholt/acmez/v3"
	"go.opentelemetry.io/otel/metric"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/PeterBooker/kazari/internal/account"
	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/buildinfo"
	"github.com/PeterBooker/kazari/internal/certs"
	"github.com/PeterBooker/kazari/internal/config"
	"github.com/PeterBooker/kazari/internal/dashboard"
	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/dirlock"
	"github.com/PeterBooker/kazari/internal/gate"
	"github.com/PeterBooker/kazari/internal/httpapi"
	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/memlimit"
	"github.com/PeterBooker/kazari/internal/middleware"
	"github.com/PeterBooker/kazari/internal/oauth"
	"github.com/PeterBooker/kazari/internal/oidc"
	"github.com/PeterBooker/kazari/internal/preflight"
	"github.com/PeterBooker/kazari/internal/scheduler"
	"github.com/PeterBooker/kazari/internal/signin"
	"github.com/PeterBooker/kazari/internal/site"
	"github.com/PeterBooker/kazari/internal/telemetry"
	"github.com/PeterBooker/kazari/internal/user"
)

const (
	uploadsExpireEvery = 10 * time.Minute
	oauthCleanupEvery  = time.Hour
	auditPruneEvery    = 24 * time.Hour
	// How soon the check retries after a provider that gave no answer;
	// auth.oidc.check_interval is how often each identity is due.
	oidcCheckEvery     = 15 * time.Minute
	updateCheckEvery   = 24 * time.Hour
	updateCheckTimeout = 15 * time.Second
	// An unreachable provider is retried every oidcRetryEvery while running.
	oidcStartTimeout = 10 * time.Second
	oidcRetryEvery   = 30 * time.Second
	staleTempAge     = time.Hour // older temp files are crash leftovers
	// The copy taken before a migration is the way back to the release before;
	// its pages need the blobs that pages deleted since then had.
	keepBlobsAfterMigrate = 24 * time.Hour
	// Stops a dead collector holding the process at shutdown.
	telemetryFlushTimeout = 5 * time.Second
)

type Options struct {
	Now    func() time.Time // nil means time.Now
	Logger *slog.Logger     // nil means slog.Default()

	// Stderr gets the first-run setup link, which the logger could export.
	// Nil means os.Stderr.
	Stderr io.Writer
	// UpdateURL and Version replace the update check's address and running version, for tests.
	UpdateURL, Version string
	// Argon2 replaces the password hash parameters, for tests: the real ones cost 64 MiB.
	Argon2 user.Argon2
	Origin config.Origin
	// OIDCClient replaces the HTTP client of the identity provider and CI token issuers, for tests.
	OIDCClient *http.Client

	// Memory replaces where the memory limit is read, for tests.
	Memory memlimit.Options
	// ManualJobs leaves the scheduler's timers off, for tests: a job then runs only when it is
	// triggered, never beside the trigger.
	ManualJobs bool

	// These replace their signal's OTLP exporter whatever the endpoint, for tests.
	SpanExporter sdktrace.SpanExporter
	MetricReader sdkmetric.Reader
	LogExporter  sdklog.Exporter
}

const scope = "github.com/PeterBooker/kazari/internal/app"

// Addrs holds the bound listener addresses, empty when not configured.
type Addrs struct {
	HTTPS  string
	HTTP   string
	Admin  string
	Socket string // the admin Unix socket's path
	// DNS lists the addresses of the challenge responder, with tls.dns_provider self.
	DNS []string
}

type App struct {
	cfg  config.Config
	log  *slog.Logger
	mode string

	db         *db.DB
	tel        *telemetry.Telemetry
	tracer     trace.Tracer
	obs        *middleware.Observer
	sched      *scheduler.Scheduler
	manualJobs bool
	users      *user.Service
	views      recorder // nil with analytics off
	ready      *preflight.Checker
	stderr     io.Writer
	certs      certs.Source     // nil in proxy mode
	dns        *certs.Responder // nil unless tls.dns_provider is self
	router     http.Handler
	admin      http.Handler // on cfg.Admin.Listen when set, else on the router
	adminLocal http.Handler // on the admin socket, without credentials
	idp        *oidc.Lazy   // nil without auth.oidc
	origin     config.Origin
	lock       *dirlock.Lock
	started    chan struct{}

	mu    sync.Mutex
	addrs Addrs

	closeOnce sync.Once
	closeErr  error
}

// New opens everything but listens on nothing until Run.
func New(ctx context.Context, cfg config.Config, opts Options) (*App, error) {
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("app: invalid config:\n%w", err)
	}
	cfg.Serve.ReservedSlugs = reservedSlugs(cfg.Serve.ReservedSlugs)
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}

	if err := os.MkdirAll(cfg.DataDir, 0o750); err != nil {
		return nil, fmt.Errorf("app: create data directory: %w", err)
	}
	// First: two servers on one database would each run the jobs, and the
	// second's exit would take the first's admin socket with it.
	lock, err := dirlock.Acquire(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("app: %w; stop it first, or give this one another data_dir", err)
	}
	for _, dir := range []string{cfg.BlobDir(), cfg.UploadDir(), cfg.CertStorageDir(), tempDir(cfg)} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			lock.Release()
			return nil, fmt.Errorf("app: create data directory: %w", err)
		}
	}

	tel, err := telemetry.New(ctx, telemetryOptions(cfg, opts, log, now))
	if err != nil {
		lock.Release()
		return nil, fmt.Errorf("app: %w", err)
	}
	log = tel.Logger(log)
	a := &App{cfg: cfg, log: log, tel: tel, tracer: tel.Providers().Tracer(scope), started: make(chan struct{}), stderr: opts.Stderr,
		origin: opts.Origin, lock: lock, manualJobs: opts.ManualJobs}
	if a.stderr == nil {
		a.stderr = os.Stderr
	}
	if err := a.start(ctx, now, opts); err != nil {
		if a.db == nil {
			a.flushTelemetry()
			a.lock.Release()
		} else {
			a.Close()
		}
		return nil, err
	}
	return a, nil
}

// Traced as kazari.start to show why a start was slow.
func (a *App) start(ctx context.Context, now func() time.Time, opts Options) (err error) {
	ctx, span := a.tracer.Start(ctx, "kazari.start")
	defer func() { instrument.End(span, err, "") }()
	migrateCtx, migrate := instrument.StartChild(ctx, a.tracer, "sqlite.migrate")
	a.db, err = db.Open(migrateCtx, a.cfg.DBPath(), db.Options{Telemetry: a.tel.Providers()})
	instrument.End(migrate, err, "")
	if newer, ok := errors.AsType[*db.NewerSchemaError](err); ok {
		return fmt.Errorf("app: %w; %s", err, goBack(newer, now()))
	}
	if err != nil {
		return fmt.Errorf("app: %w", err)
	}
	return a.build(ctx, now, opts)
}

// goBack says how to return to this release. A copy older than the gc hold may refer
// to blobs gc has since deleted, and loses everything the newer release did since.
func goBack(e *db.NewerSchemaError, now time.Time) string {
	switch {
	case e.Copy == "":
		return "run that release again, or restore a backup taken before the upgrade"
	case now.Sub(e.CopiedAt) > keepBlobsAfterMigrate:
		return fmt.Sprintf("run that release again, or restore a backup taken before the upgrade; the copy taken before it migrated, %s, is from %s, and pages deleted since may miss their files", e.Copy, e.CopiedAt.UTC().Format("2006-01-02 15:04 UTC"))
	default:
		return "run that release again, or stop the server and go back to the copy taken before it migrated: kazari admin restore-backup " + e.Copy + " --force"
	}
}

func TelemetryOptions(cfg config.Config) telemetry.Options {
	o := telemetry.Options{Config: cfg.Telemetry, ServiceVersion: buildinfo.Get().Version, LogLevel: cfg.SlogLevel()}
	if l := cfg.Telemetry.Logs.Level; l != "" {
		o.LogLevel = config.ParseLevel(l)
	}
	return o
}

func telemetryOptions(cfg config.Config, opts Options, log *slog.Logger, now func() time.Time) telemetry.Options {
	o := TelemetryOptions(cfg)
	o.Logger, o.Now = log, now
	o.SpanExporter, o.MetricReader, o.LogExporter = opts.SpanExporter, opts.MetricReader, opts.LogExporter
	return o
}

// Reported so an alert fires well before a failing renewal runs out.
func observeExpiry(m metric.Meter, src certs.Source) {
	gauge := instrument.Handle(m.Float64ObservableGauge("kazari.certificate.expiry.timestamp",
		metric.WithUnit("s"), metric.WithDescription("When the served certificate expires, in seconds since the Unix epoch.")))
	_ = instrument.Handle(m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		if t := src.NotAfter(); !t.IsZero() {
			o.ObserveFloat64(gauge, float64(t.UnixNano())/1e9)
		}
		return nil
	}, gauge))
}

func tlsMode(cfg config.Config) string {
	if cfg.Listen.ProxyMode {
		return "proxy"
	}
	return cfg.TLS.Mode
}

func (a *App) certError() error {
	if s, ok := a.certs.(interface{ LastError() error }); ok {
		return s.LastError()
	}
	return nil
}

func (a *App) certNotAfter() time.Time {
	if a.certs == nil {
		return time.Time{}
	}
	return a.certs.NotAfter()
}

// The dashboard's session cookie never reaches the API, which reads bearer credentials alone.
func adminMux(api, dash http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/v1/", api)
	mux.Handle("/health", api)
	mux.Handle("/metrics", api)
	mux.Handle("/", dash)
	return mux
}

// Plain http is accepted on this machine alone; its cookies cannot carry Secure or __Host-.
func plainHTTP(address string) bool {
	u, err := url.Parse(address)
	return err == nil && u.Scheme == "http"
}

// Both come from the configuration, never from a request.
func controlCallback(u urls) func(host string) (string, bool) {
	admin := u.dashboard
	if admin != "" {
		admin += dashboard.CallbackPath
	}
	apex := u.apex + strings.TrimPrefix(account.CallbackPath, "/")
	return func(host string) (string, bool) {
		switch host {
		case signin.HostAdmin:
			return admin, admin != ""
		case signin.HostAccount:
			return apex, true
		}
		return "", false
	}
}

// A list that replaces the default must not make the hosts' labels creatable,
// nor serve their version hosts as artifacts.
func reservedSlugs(configured []string) []string {
	out := slices.Clone(configured)
	for _, l := range config.HostLabels() {
		if !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out
}

func dashboardURL(cfg config.Config) string {
	if !cfg.DashboardEnabled() {
		return ""
	}
	return cfg.AdminURL()
}

// Only a canonical artifact label (<slug> or <slug>--v<N>, never reserved) has one.
func viewCallback(cfg config.Config) func(host string) (string, bool) {
	return func(host string) (string, bool) {
		h, ok := site.ParseHost(cfg.Host(host), cfg.BaseDomain)
		if !ok || slices.Contains(cfg.Serve.ReservedSlugs, h.Slug) || h.Label() != host {
			return "", false
		}
		return cfg.ExternalURL(host) + strings.TrimPrefix(gate.CallbackPath, "/"), true
	}
}

// A staged version or an artifact not open to everyone opens only to a
// sign-in; any other host, and one that is not there, asks nobody.
func viewHost(cfg config.Config, arts site.Resolver) func(ctx context.Context, host string) (signin.ViewNeed, error) {
	return func(ctx context.Context, host string) (signin.ViewNeed, error) {
		h, ok := site.ParseHost(cfg.Host(host), cfg.BaseDomain)
		if !ok {
			return signin.ViewOpen, nil
		}
		var (
			p   *artifact.Published
			err error
		)
		if h.Version == 0 {
			p, err = arts.ResolvePublished(ctx, h.Slug)
		} else {
			p, err = arts.ResolveVersion(ctx, h.Slug, h.Version)
		}
		if errors.Is(err, artifact.ErrNotFound) || errors.Is(err, artifact.ErrVersionNotFound) {
			return signin.ViewOpen, nil
		}
		if err != nil {
			return signin.ViewOpen, err
		}
		switch {
		case p.Gated():
			return signin.ViewMembers, nil
		case p.Review && cfg.Review.Enabled:
			return signin.ViewComment, nil
		}
		return signin.ViewOpen, nil
	}
}

// certSource answers DNS-01 with responder when it is not nil, else through the provider's API.
func certSource(cfg config.Config, log *slog.Logger, now func() time.Time, responder *certs.Responder) (certs.Source, error) {
	switch cfg.TLS.Mode {
	case "self-signed":
		s, err := certs.NewSelfSigned([]string{cfg.BaseDomain}, certs.SelfSignedOptions{Now: now})
		if err != nil {
			return nil, fmt.Errorf("app: %w", err)
		}
		return s, nil
	case "files":
		s, err := certs.NewFiles(cfg.TLS.CertFile, cfg.TLS.KeyFile, certs.FilesOptions{Logger: log})
		if err != nil {
			return nil, fmt.Errorf("app: %w", err)
		}
		return s, nil
	case "acme":
		var solver acmez.Solver = responder
		if responder == nil {
			dns, err := certs.NewDNSProvider(cfg.TLS.DNSConfig())
			if err != nil {
				return nil, fmt.Errorf("app: %w", err)
			}
			solver = certs.ProviderSolver(dns, log)
		}
		s, err := certs.NewACME(certs.ACMEConfig{
			Email:       cfg.TLS.Email,
			CA:          cfg.TLS.CA,
			Domains:     []string{cfg.BaseDomain, "*." + cfg.BaseDomain},
			StorageDir:  cfg.CertStorageDir(),
			Logger:      log,
			DNSProvider: cfg.TLS.DNSProvider,
		}, solver)
		if err != nil {
			return nil, fmt.Errorf("app: %w", err)
		}
		return s, nil
	default:
		return nil, fmt.Errorf("app: unknown tls.mode %q", cfg.TLS.Mode)
	}
}

func tempDir(cfg config.Config) string { return filepath.Join(cfg.DataDir, "tmp") }

func (a *App) Handler() http.Handler { return a.router }

// Scheduler is for triggering jobs in tests.
func (a *App) Scheduler() *scheduler.Scheduler { return a.sched }

func (a *App) Started() <-chan struct{} { return a.started }

func (a *App) Addrs() Addrs {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.addrs
}

// Close is idempotent; Run calls it on exit.
func (a *App) Close() error {
	a.closeOnce.Do(func() {
		if s, ok := a.certs.(interface{ Stop() }); ok {
			s.Stop()
		}
		a.flushTelemetry()
		if err := a.db.Close(); err != nil {
			a.closeErr = fmt.Errorf("app: close database: %w", err)
		}
		if err := a.lock.Release(); err != nil {
			a.closeErr = errors.Join(a.closeErr, fmt.Errorf("app: release the data directory: %w", err))
		}
	})
	return a.closeErr
}

// A failed flush is logged, not returned: losing the last export is no reason for a non-zero exit.
func (a *App) flushTelemetry() {
	ctx, cancel := context.WithTimeout(context.Background(), telemetryFlushTimeout)
	defer cancel()
	if err := a.tel.Shutdown(ctx); err != nil {
		a.log.Warn("telemetry: final flush failed", "err", err)
	}
}

type grantsAndSessions struct {
	grants   *oauth.Service
	sessions *signin.Service
}

func (g grantsAndSessions) ListGrants(ctx context.Context, handle string) ([]oauth.Token, error) {
	return g.grants.ListGrants(ctx, handle)
}

func (g grantsAndSessions) RevokeGrant(ctx context.Context, id int64) error {
	return g.grants.RevokeGrant(ctx, id)
}

func (g grantsAndSessions) GetClient(ctx context.Context, id string) (*oauth.Client, error) {
	return g.grants.GetClient(ctx, id)
}

func (g grantsAndSessions) EndSessions(ctx context.Context, handle string, keep int64) error {
	return g.sessions.EndSessions(ctx, handle, keep)
}

func (g grantsAndSessions) CountSessions(ctx context.Context, handle string) (int, error) {
	return g.sessions.CountSessions(ctx, handle)
}

type grantStore struct{ svc *oauth.Service }

func (g grantStore) ListGrants(ctx context.Context, handle string) ([]oauth.Grant, error) {
	toks, err := g.svc.ListGrants(ctx, handle)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	out := make([]oauth.Grant, 0, len(toks))
	for _, t := range toks {
		name, ok := names[t.ClientID]
		if !ok {
			// A client since removed leaves its grants without a name.
			c, err := g.svc.GetClient(ctx, t.ClientID)
			switch {
			case err == nil:
				name = c.Name
			case !errors.Is(err, oauth.ErrNotFound):
				return nil, err
			}
			names[t.ClientID] = name
		}
		out = append(out, t.View(name))
	}
	return out, nil
}

func (g grantStore) RevokeGrant(ctx context.Context, id int64) error {
	err := g.svc.RevokeGrant(ctx, id)
	if errors.Is(err, oauth.ErrNotFound) {
		return fmt.Errorf("%w: %d", httpapi.ErrGrantNotFound, id)
	}
	return err
}
