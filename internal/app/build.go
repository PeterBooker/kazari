package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/PeterBooker/kazari/internal/account"
	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/backup"
	"github.com/PeterBooker/kazari/internal/blob"
	"github.com/PeterBooker/kazari/internal/buildinfo"
	"github.com/PeterBooker/kazari/internal/bytesize"
	"github.com/PeterBooker/kazari/internal/certs"
	"github.com/PeterBooker/kazari/internal/config"
	"github.com/PeterBooker/kazari/internal/dashboard"
	"github.com/PeterBooker/kazari/internal/fetch"
	"github.com/PeterBooker/kazari/internal/gate"
	"github.com/PeterBooker/kazari/internal/httpapi"
	"github.com/PeterBooker/kazari/internal/httpx"
	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/mcpserver"
	"github.com/PeterBooker/kazari/internal/mcpx"
	"github.com/PeterBooker/kazari/internal/memlimit"
	"github.com/PeterBooker/kazari/internal/middleware"
	"github.com/PeterBooker/kazari/internal/oauth"
	"github.com/PeterBooker/kazari/internal/oidc"
	"github.com/PeterBooker/kazari/internal/passkey"
	"github.com/PeterBooker/kazari/internal/preflight"
	"github.com/PeterBooker/kazari/internal/publisher"
	"github.com/PeterBooker/kazari/internal/ratelimit"
	"github.com/PeterBooker/kazari/internal/review"
	"github.com/PeterBooker/kazari/internal/scheduler"
	"github.com/PeterBooker/kazari/internal/signin"
	"github.com/PeterBooker/kazari/internal/site"
	"github.com/PeterBooker/kazari/internal/snapshot"
	"github.com/PeterBooker/kazari/internal/update"
	"github.com/PeterBooker/kazari/internal/upload"
	"github.com/PeterBooker/kazari/internal/user"
	"github.com/PeterBooker/kazari/internal/views"
)

type urls struct {
	apex       string // https://<base>/
	apexOrigin string // https://<base>
	mcp        string // https://mcp.<base>/
	mcpOrigin  string // https://mcp.<base>
	api        string // the REST root, https://api.<base>/v1
	signIn     string
	signOut    string
	dashboard  string // "" when the dashboard is not served
	// plainHTTP is external_scheme http: no Secure cookies.
	plainHTTP bool
}

func newURLs(cfg config.Config) urls {
	u := urls{
		apex:      cfg.ExternalURL(""),
		mcp:       cfg.ExternalURL(config.MCPHost),
		api:       cfg.ExternalURL(config.APIHost) + "v1",
		dashboard: dashboardURL(cfg),
		plainHTTP: cfg.ExternalScheme == "http",
	}
	u.apexOrigin = strings.TrimSuffix(u.apex, "/")
	u.mcpOrigin = strings.TrimSuffix(u.mcp, "/")
	u.signIn = u.mcp + strings.TrimPrefix(signin.PathSignIn, "/")
	u.signOut = u.mcp + strings.TrimPrefix(signin.PathSignOut, "/")
	return u
}

type parts struct {
	now      func() time.Time
	tel      instrument.Providers
	fetchObs *fetch.Observer
	urls     urls
	limits   artifact.Limits

	blobs   *blob.FS
	audit   *audit.Log
	users   *user.Service
	fetcher *fetch.Client // nil with fetch off
	arts    *artifact.Service
	shares  *artifact.ShareLinks
	review  *review.Service
	uploads *upload.Service
	backups *backup.Service
	// publishers gives CI jobs keys for the OIDC tokens of their CI.
	publishers *publisher.Service
	viewsSvc   *views.Service  // nil with analytics off
	viewsRec   *views.Recorder // nil with analytics off

	idp      signin.IdentityProvider // nil without auth.oidc
	passkeys passkeys                // nil without built-in accounts or where passkeys cannot work
	signins  *signin.Service
	oauth    *oauth.Service
	authn    auth.Authenticator
	links    artifact.Links

	updates updates // nil with admin.update_check off

	features features

	compressionCache int64
}

// features are the registration points a feature's Register adds to.
type features struct {
	routes *httpx.Registry
	tools  *mcpx.Registry
	pages  *dashboard.Registry
	jobs   *scheduler.Registry
}

// register calls each feature's Register, one line per feature.
func (p *parts) register(log *slog.Logger) {
	f := features{routes: &httpx.Registry{}, tools: &mcpx.Registry{}, pages: &dashboard.Registry{}, jobs: &scheduler.Registry{}}
	review.Register(review.Deps{Service: p.review}, f.routes, f.tools)
	views.Register(views.Deps{Service: p.viewsSvc, Recorder: p.viewsRec, Logger: log}, f.routes, f.tools, f.jobs)
	p.features = f
}

// Optional parts are interfaces so an absent one is a nil interface, not a nil pointer in one.
type (
	passkeys interface {
		signin.Passkeys
		account.Passkeys
	}
	updates interface {
		Enabled() bool
		Check(ctx context.Context) error
		Result() update.Result
	}
	recorder interface {
		site.Views
		Flush(ctx context.Context) error
	}
)

func (a *App) build(ctx context.Context, now func() time.Time, opts Options) error {
	cfg, log := a.cfg, a.log
	p, err := a.domain(ctx, now, opts)
	if err != nil {
		return err
	}
	if err := a.identity(ctx, p, opts); err != nil {
		return err
	}
	a.obs = middleware.NewObserver(p.tel, cfg.Listen.ProxyMode)
	p.updates = a.updateChecker(p, opts)
	limit, _ := memlimit.Detect(opts.Memory)
	var basis string
	p.compressionCache, basis = cfg.Serve.CompressionCacheBytes(limit.Bytes, limit.Source)
	log.InfoContext(ctx, "compression cache "+bytesize.Format(p.compressionCache)+" ("+basis+")")
	p.register(log)
	a.sched = scheduler.New(scheduler.Options{Logger: log, Now: now, Telemetry: p.tel}, append(a.jobs(p, opts), p.features.jobs.Jobs()...)...)
	a.ready = preflight.NewChecker(cfg, preflight.ReadyOptions{
		HTTPClient: opts.OIDCClient,
		Now:        now, CertNotAfter: a.certNotAfter, CertError: a.certError, Started: now(), Providers: p.tel,
		LastBackup: p.backups.LastSuccess,
	}, 0)
	a.router = a.routes(a.surfaces(p))

	a.mode = tlsMode(cfg)
	if !cfg.Listen.ProxyMode {
		_, span := instrument.StartChild(ctx, a.tracer, "certs.init")
		if cfg.TLS.Mode == "acme" && cfg.TLS.DNSProvider == certs.SelfProvider {
			a.dns = certs.NewResponder(cfg.BaseDomain, certs.ResponderOptions{Addr: cfg.Listen.DNS, Logger: log, Now: now})
		}
		a.certs, err = certSource(cfg, log, now, a.dns)
		instrument.End(span, err, "")
		if err != nil {
			return err
		}
		observeExpiry(p.tel.Meter(scope), a.certs)
	}
	return nil
}

func (a *App) domain(ctx context.Context, now func() time.Time, opts Options) (*parts, error) {
	cfg, log := a.cfg, a.log
	tel := a.tel.Providers()
	p := &parts{now: now, tel: tel, fetchObs: fetch.NewObserver(tel), urls: newURLs(cfg), limits: artifact.Limits{
		MaxVersionBytes: int64(cfg.Limits.MaxVersionBytes),
		MaxFileBytes:    int64(cfg.Limits.MaxFileBytes),
		MaxFiles:        cfg.Limits.MaxFiles,
		MaxChunkBytes:   int64(cfg.Limits.MaxChunkBytes),
	}}

	var err error
	p.blobs, err = blob.NewFS(cfg.BlobDir(), blob.Options{Telemetry: tel})
	if err != nil {
		return nil, fmt.Errorf("app: %w", err)
	}
	p.audit = audit.NewLog(a.db)

	userOpts := user.Options{DefaultQuota: int64(cfg.Limits.DefaultUserQuota), MaxKeyTTL: cfg.Auth.Tokens.MaxKeyTTL.Std(),
		Now: now, Telemetry: tel,
		LocalAccounts: cfg.LocalAccounts(),
		Local:         cfg.Auth.Local,
		Argon2:        opts.Argon2,
	}
	if o := cfg.Auth.OIDC; o != nil {
		userOpts.AllowedDomains = o.AllowedDomains
		userOpts.AutoProvision = o.AutoProvision
		userOpts.AdminEmails = o.AdminEmails
		if o.CheckInterval > 0 {
			userOpts.IdentityCheckEvery = o.CheckInterval.Std()
			userOpts.IdentityTokens = user.NewTokenSealer(o.TokenKey, o.Issuer, o.ClientID)
		}
	}
	// p.shares is set below, p.oauth and p.signins by identity, all before any request.
	userOpts.OnDisable = func(ctx context.Context, handle string) error {
		actor := artifact.Actor{Handle: "admin"}
		if pr, ok := auth.FromContext(ctx); ok && pr.Handle != "" {
			actor = artifact.ActorOf(pr)
		}
		return errors.Join(p.oauth.RevokeAllForUser(ctx, handle), p.shares.RevokeUserShareLinks(ctx, actor, handle))
	}
	userOpts.EndSessions = func(ctx context.Context, handle string, keep int64) error {
		return p.signins.EndSessions(ctx, handle, keep)
	}
	userOpts.RevokeGrants = func(ctx context.Context, handle string) error { return p.oauth.RevokeAllForUser(ctx, handle) }
	p.users = user.New(a.db, p.audit, userOpts)
	a.users = p.users
	p.publishers = publisher.New(a.db, p.users, p.audit, publisher.Options{
		Audience: strings.TrimSuffix(p.urls.api, "/v1"), HTTPClient: opts.OIDCClient, Now: p.now,
		MaxKeyTTL: cfg.Auth.Tokens.MaxKeyTTL.Std(), Logger: log,
	})

	artOpts := artifact.Options{
		Limits:            p.limits,
		MaxMetadataPairs:  cfg.Limits.MetadataMaxPairs,
		ReservedSlugs:     cfg.Serve.ReservedSlugs,
		Lifecycle:         cfg.Lifecycle,
		WritePolicy:       cfg.Auth.WritePolicy,
		DefaultVisibility: artifact.Visibility(cfg.Serve.DefaultVisibility),
		MaxShareLinkTTL:   cfg.Serve.ShareLinkMaxTTL.Std(),
		CSP:               cfg.Serve.CSP,
		AllowCSPOverride:  cfg.Serve.AllowCSPOverride,
		AllowEmbedding:    cfg.Serve.AllowEmbedding,
		Passwords:         p.users,
		Review:            cfg.Review.Enabled,
		Now:               now,
		Logger:            log,
		Telemetry:         tel,
	}
	if cfg.Fetch.Enabled {
		p.fetcher = fetch.New(fetch.Options{
			Config:    cfg.Fetch,
			Dir:       tempDir(cfg),
			UserAgent: "Kazari/" + buildinfo.Get().Version + " (+https://kazari.io)",
			Observer:  p.fetchObs,
		})
		artOpts.Pages = snapshot.New(p.fetcher, snapshot.Options{
			CSP:    cfg.Serve.CSP,
			Limits: p.limits,
		})
	}
	if cfg.Review.Enabled {
		// p.review is set below, before any version is added.
		artOpts.OnVersion = func(ctx context.Context, slug string, version int) {
			if err := p.review.Track(ctx, slug, version); err != nil {
				log.ErrorContext(ctx, "review: looking for the comments in a new version", "slug", slug, "version", version, "err", err)
			}
		}
	}
	if p.arts, err = artifact.New(a.db, p.blobs, p.users, p.audit, artOpts); err != nil {
		return nil, err
	}
	p.shares = artifact.NewShareLinks(p.arts)
	p.review = review.New(a.db, p.arts, p.audit, review.Options{
		Config: cfg.Review,
		Render: site.MarkdownPage,
		Now:    now,
		Logger: log,
	})

	p.uploads = upload.New(a.db, upload.Options{
		Telemetry:       tel,
		Dir:             cfg.UploadDir(),
		Limits:          p.limits,
		TTL:             cfg.Limits.UploadTTL.Std(),
		MaxOpenPerOwner: cfg.Limits.MaxOpenUploads,
		Now:             now,
	})

	// Read once, so each backup carries the file the server runs with, not a later edit.
	carried, err := config.Archived(opts.Origin.File, opts.Origin)
	if err != nil {
		log.Warn("backups will not carry the configuration", "err", err)
	}
	p.backups = backup.New(a.db, backup.Options{
		DBPath: cfg.DBPath(), BlobDir: cfg.BlobDir(), CertDir: cfg.CertStorageDir(), TempDir: tempDir(cfg),
		Now: now, Logger: log, Audit: p.audit, Telemetry: tel,
		ConfigFile: carried.File, Variables: carried.Variables, Defaults: carried.Defaults,
	})
	if err := p.backups.Load(ctx, p.audit); err != nil {
		return nil, err
	}
	if cfg.Analytics.Enabled {
		p.viewsSvc = views.New(a.db, p.arts, views.Options{Config: cfg.Analytics, Now: now})
		p.viewsRec = views.NewRecorder(a.db, views.RecorderOptions{Config: cfg.Analytics, BaseDomain: cfg.BaseDomain, Now: now, Telemetry: tel})
		if err := p.viewsRec.Load(ctx); err != nil {
			return nil, fmt.Errorf("views: %w", err)
		}
		a.views = p.viewsRec
	} else if err := views.Forget(ctx, a.db, cfg.Analytics); err != nil {
		return nil, fmt.Errorf("views: %w", err)
	}
	return p, nil
}

func (a *App) identity(ctx context.Context, p *parts, opts Options) error {
	cfg, log, now, tel, u := a.cfg, a.log, p.now, p.tel, p.urls
	if o := cfg.Auth.OIDC; o != nil {
		idp, err := oidc.NewLazy(oidc.Config{
			Issuer:       o.Issuer,
			ClientID:     o.ClientID,
			ClientSecret: o.ClientSecret,
			RedirectURL:  u.mcp + strings.TrimPrefix(oauth.PathCallback, "/"),
			HTTPClient:   opts.OIDCClient,
			Telemetry:    tel,
			Fetch:        p.fetchObs,
			Offline:      o.CheckInterval > 0,
		})
		if err != nil {
			return fmt.Errorf("app: %w", err)
		}
		// Only sign-in waits for the provider.
		dctx, cancel := context.WithTimeout(ctx, oidcStartTimeout)
		err = idp.Discover(dctx)
		cancel()
		if err != nil {
			log.WarnContext(ctx, "identity provider unreachable: sign-in answers that it is temporarily unavailable until it is reached",
				"issuer", o.Issuer, "err", err, "retry", oidcRetryEvery.String(), "next", "kazari check tests auth.oidc.issuer")
		}
		p.idp = idp
		a.idp = idp
	}
	var (
		passwords  signin.Passwords
		recoverURL string
	)
	if cfg.LocalAccounts() {
		passwords = p.users
		recoverURL = u.apex + "account/recover"
	}
	if cfg.LocalAccounts() && passkey.Supported(cfg.BaseDomain) {
		// Same base domain, so a passkey made on the account page signs in on the sign-in page.
		pk, err := passkey.New(p.users, passkey.Options{
			RPID:    cfg.BaseDomain,
			Origins: []string{u.apexOrigin, u.mcpOrigin},
			Now:     now,
		})
		if err != nil {
			return fmt.Errorf("app: %w", err)
		}
		p.passkeys = pk
	}
	p.signins = signin.New(a.db, signin.Deps{
		Users: p.users, Keys: p.users, Passwords: passwords, Passkeys: p.passkeys, IdP: p.idp, Audit: p.audit,
		ViewCallback: viewCallback(cfg), ViewHost: viewHost(cfg, p.arts), ControlCallback: controlCallback(u),
	}, signin.Options{
		Origin:          u.mcpOrigin,
		RecoverURL:      recoverURL,
		InsecureCookies: u.plainHTTP,
		Now:             now,
		Logger:          log,
		Telemetry:       tel,
	})
	p.oauth = oauth.New(a.db, oauth.Deps{
		Users: p.users, Keys: p.users, IdP: p.idp, SignIn: p.signins, Audit: p.audit,
	}, oauth.Options{
		Issuer:             u.mcpOrigin,
		Resource:           u.mcp,
		AccessTTL:          cfg.Auth.Tokens.AccessTTL.Std(),
		RefreshTTL:         cfg.Auth.Tokens.RefreshTTL.Std(),
		RefreshReuseWindow: cfg.Auth.Tokens.RefreshReuseWindow.Std(),
		Now:                now,
		Logger:             log,
		InsecureCookies:    u.plainHTTP,
		Fetch:              p.fetchObs,
		Telemetry:          tel,
	})
	p.authn = auth.Chain(p.oauth, p.users)
	p.links = artifact.Links{URL: cfg.ExternalURL}
	return nil
}

// The one call Kazari makes on its own account: a failure is only logged.
func (a *App) updateChecker(p *parts, opts Options) updates {
	if !a.cfg.Admin.UpdateCheck {
		return nil
	}
	// Public addresses only, except in a test standing in for the releases API on this machine.
	var transport http.RoundTripper = fetch.Transport()
	if opts.UpdateURL != "" {
		transport = http.DefaultTransport
	}
	return update.New(update.Options{Current: runningVersion(opts), URL: opts.UpdateURL, Now: p.now, Telemetry: p.tel,
		HTTPClient: &http.Client{Timeout: updateCheckTimeout, Transport: p.fetchObs.Transport(transport)}})
}

func runningVersion(opts Options) string {
	if opts.Version != "" {
		return opts.Version
	}
	return buildinfo.Get().Version
}

func (a *App) jobs(p *parts, opts Options) []scheduler.Job {
	cfg, log, now := a.cfg, a.log, p.now
	jobs := []scheduler.Job{
		{Name: "sweep", About: "Moves stale pages to the bin when their grace ends, and empties the bin.", Every: cfg.Lifecycle.SweepInterval.Std(), Run: func(ctx context.Context) error {
			rep, err := p.arts.Sweep(ctx)
			if rep != (artifact.SweepReport{}) {
				log.InfoContext(ctx, "sweep", "soft_deleted", rep.SoftDeleted, "purged", rep.Purged, "freed", rep.Freed,
					"versions_deleted", rep.VersionsDeleted)
			}
			return err
		}},
		{Name: "gc", About: "Deletes the files no page uses any more, and leftover temporary files.", Every: cfg.Lifecycle.GCInterval.Std(), Run: func(ctx context.Context) error {
			// A blob collected between the database copy and the blob copy would be missing from the archive.
			release, ok := p.backups.HoldGC()
			if !ok {
				log.InfoContext(ctx, "gc: skipped, a backup is running")
				return nil
			}
			defer release()
			var err error
			if keep := a.db.CopiedAt().Add(keepBlobsAfterMigrate); now().Before(keep) {
				log.InfoContext(ctx, "gc: blobs kept after the migration", "until", keep)
			} else {
				var n int
				n, err = p.arts.CollectGarbage(ctx)
				if n > 0 {
					log.InfoContext(ctx, "gc", "blobs_deleted", n)
				}
			}
			orphans, oerr := p.arts.SweepOrphans(ctx)
			if orphans.Removed > 0 {
				log.InfoContext(ctx, "gc", "orphans_removed", orphans.Removed, "orphan_bytes", orphans.Bytes)
			}
			cutoff := now().Add(-staleTempAge)
			puts, perr := p.blobs.RemoveStaleTemp(cutoff)
			spills, serr := httpapi.RemoveStaleSpills(tempDir(cfg), cutoff)
			downloads, derr := fetch.RemoveStale(tempDir(cfg), cutoff)
			copies, berr := backup.RemoveStale(tempDir(cfg), cutoff)
			if puts+spills+downloads+copies > 0 {
				log.InfoContext(ctx, "gc", "temp_files_removed", puts+spills+downloads+copies)
			}
			return errors.Join(err, oerr, perr, serr, derr, berr)
		}},
		{Name: "uploads-expire", About: "Drops uploads that were started and never finished.", Every: uploadsExpireEvery, Run: func(ctx context.Context) error {
			n, err := p.uploads.ExpireStale(ctx)
			if n > 0 {
				log.InfoContext(ctx, "uploads expired", "count", n)
			}
			return err
		}},
		{Name: "oauth-cleanup", About: "Forgets expired sign-ins, tokens and applications that never connected.", Every: oauthCleanupEvery, Run: func(ctx context.Context) error {
			n, err := p.oauth.Cleanup(ctx)
			m, serr := p.signins.Cleanup(ctx)
			n, err = n+m, errors.Join(err, serr)
			if n > 0 {
				log.DebugContext(ctx, "oauth cleanup", "rows", n)
			}
			return err
		}},
	}
	if keep := cfg.Audit.Retention.Std(); keep > 0 {
		jobs = append(jobs, scheduler.Job{Name: "audit-prune", About: "Deletes the events of the activity log older than audit.retention.", Every: auditPruneEvery, Run: func(ctx context.Context) error {
			n, err := p.audit.Prune(ctx, now().Add(-keep))
			if n > 0 {
				log.InfoContext(ctx, "audit pruned", "events", n)
			}
			return err
		}})
	}
	if a.idp != nil {
		jobs = append(jobs, scheduler.Job{Name: "oidc-discovery", About: "Reaches for the identity provider until it answers, which is when sign-in through it works.", Every: oidcRetryEvery, Run: func(ctx context.Context) error {
			if a.idp.Ready() == nil {
				return nil
			}
			if err := a.idp.Discover(ctx); err != nil {
				return err
			}
			log.InfoContext(ctx, "identity provider reached: sign-in is available", "issuer", a.idp.Issuer())
			return nil
		}})
	}
	if o := cfg.Auth.OIDC; a.idp != nil && o.CheckInterval > 0 {
		// Last run's counts: a lasting state is logged when it changes, not every run.
		var last user.CheckReport
		jobs = append(jobs, scheduler.Job{Name: "oidc-check", About: "Asks the identity provider to renew each person's sign-in, and cuts off the people it refuses until they sign in again.", Every: oidcCheckEvery, Run: func(ctx context.Context) error {
			if err := a.idp.Ready(); err != nil {
				return err
			}
			rep, err := p.users.CheckIdentities(ctx, a.idp)
			if rep.Refused > 0 {
				log.WarnContext(ctx, "oidc check: the identity provider refused people, who are cut off until they sign in again",
					"refused", rep.Refused, "next", "kazari admin audit --action user.update names them")
			}
			if rep.Unchecked != last.Unchecked || rep.Unreadable != last.Unreadable {
				log.InfoContext(ctx, "oidc check: people who cannot be checked until they sign in again",
					"unchecked", rep.Unchecked, "unreadable", rep.Unreadable)
			}
			last = rep
			return err
		}})
	}
	if c := cfg.Backup; c.Dir != "" {
		jobs = append(jobs, scheduler.Job{Name: "backup", About: "Writes a backup into backup.dir and removes the oldest beyond backup.keep.", Every: c.Interval.Std(), Run: func(ctx context.Context) error {
			triggered := scheduler.Triggered(ctx)
			rep, err := p.backups.Scheduled(ctx, c, triggered)
			if len(rep.Future) > 0 {
				names := make([]string, len(rep.Future))
				for i, d := range rep.Future {
					names[i] = d.Name
				}
				log.WarnContext(ctx, "backup: named ahead of the clock, so kept out of backup.keep; remove them once the clock is right",
					"dir", c.Dir, "backups", names)
			}
			if rep.Skipped != "" {
				log.InfoContext(ctx, "backup: skipped, "+rep.Skipped, "next", "kazari admin jobs run backup takes one now")
				return err
			}
			if rep.Written.Name != "" {
				log.InfoContext(ctx, "backup written", "dir", filepath.Join(c.Dir, rep.Written.Name), "files", rep.Written.Files,
					"linked", rep.Written.Linked, "copied", rep.Written.Copied, "removed", rep.Removed)
			}
			return err
		}})
	}
	if updates := p.updates; updates != nil && updates.Enabled() {
		jobs = append(jobs, scheduler.Job{Name: "update-check", About: "Asks GitHub for the newest Kazari release, once a day.", Every: updateCheckEvery, Run: func(ctx context.Context) error {
			if err := updates.Check(fetch.WithPurpose(ctx, fetch.PurposeUpdate)); err != nil {
				return err
			}
			if r := updates.Result(); r.Newer {
				log.InfoContext(ctx, "a newer release is available", "latest", r.Latest, "running", runningVersion(opts))
			}
			return nil
		}})
	}
	return jobs
}

// viewCounter is nil with analytics off, as an interface and not a nil pointer in one.
func (p *parts) viewCounter() httpapi.ViewCounter {
	if p.viewsSvc == nil {
		return nil
	}
	return p.viewsSvc
}

func (p *parts) ipLimiter() *ratelimit.Limiter {
	return ratelimit.New(ratelimit.DefaultIPPerMinute, ratelimit.Options{Now: p.now, Scope: ratelimit.ScopeIP, Telemetry: p.tel})
}

func (a *App) surfaces(p *parts) hosts {
	cfg, log, now, tel, u := a.cfg, a.log, p.now, p.tel, p.urls
	grants := grantsAndSessions{p.oauth, p.signins}
	// One write budget per credential across the user API and MCP.
	writes := ratelimit.New(cfg.Limits.WriteRatePerMinute, ratelimit.Options{Now: now, Scope: ratelimit.ScopeCredential, Telemetry: tel})

	mcpOpts := mcpserver.Options{
		BaseDomain:          cfg.BaseDomain,
		ResourceMetadataURL: u.mcp + strings.TrimPrefix(oauth.PathResourceMeta, "/"),
		AllowedOrigins:      []string{u.mcpOrigin},
		InlineGuidanceBytes: int64(cfg.Limits.InlineGuidanceBytes),
		Limits:              p.limits,
		CSP:                 cfg.Serve.CSP,
		AllowCSPOverride:    cfg.Serve.AllowCSPOverride,
		AllowEmbedding:      cfg.Serve.AllowEmbedding,
		ReservedSlugs:       cfg.Serve.ReservedSlugs,
		APIBaseURL:          u.api,
		MCPURL:              u.mcp,
		DefaultVisibility:   cfg.Serve.DefaultVisibility,
		MaxShareLinkTTL:     cfg.Serve.ShareLinkMaxTTL.Std(),
		Lifecycle:           cfg.Lifecycle,
		Fetch:               cfg.Fetch,
		Review:              cfg.Review.Enabled,
		Now:                 now,
		Telemetry:           tel,
	}
	apiH := httpapi.NewUserAPI(httpapi.UserDeps{
		Artifacts: p.arts, Uploads: p.uploads, Users: p.users, Auth: p.authn, Links: p.links, Logger: log, Writes: writes, Fetch: p.fetcher,
		ShareLinks: p.shares, IPs: p.ipLimiter(), Publishers: p.publishers, Routes: p.features.routes, Comments: review.APIHooks{Service: p.review},
		Views: p.viewCounter(),
	}, httpapi.UserOptions{
		MaxBodyBytes: p.limits.MaxVersionBytes + 1<<20,
		Limits:       p.limits,
		Now:          now,
		TempDir:      tempDir(cfg),
		APIBaseURL:   u.api,
		Skill:        mcpserver.Skill(p.links, mcpOpts, p.features.tools),
		Telemetry:    tel,
	})
	mcpH := mcpserver.NewHandler(mcpserver.Deps{
		Artifacts: p.arts, Uploads: p.uploads, Auth: p.authn, Links: p.links, Logger: log, Writes: writes, Fetch: p.fetcher,
		ShareLinks: p.shares, Tools: p.features.tools, Comments: review.MCPHooks{Service: p.review}, Views: p.viewCounter(),
	}, mcpOpts)
	siteOpts := site.Options{
		BaseDomain:       cfg.BaseDomain,
		ReservedSlugs:    cfg.Serve.ReservedSlugs,
		DefaultCSP:       cfg.Serve.CSP,
		AllowCSPOverride: cfg.Serve.AllowCSPOverride,
		AllowEmbedding:   cfg.Serve.AllowEmbedding,
		ImmutableMaxAge:  cfg.Lifecycle.Tombstone.Std(),
		URL:              cfg.ExternalURL,
		Logger:           log,
		Views:            a.views,
		InsecureCookies:  u.plainHTTP,
		ReviewWrites:     ratelimit.New(site.ReviewWritesPerMinute, ratelimit.Options{Now: now, Scope: ratelimit.ScopeIP, Telemetry: tel}),
		Requests:         ratelimit.New(cfg.Serve.RequestsPerMinute, ratelimit.Options{Now: now, Scope: ratelimit.ScopeIP, Telemetry: tel}),
		Now:              now,
		Admin: func(ctx context.Context, handle string) (bool, error) {
			u, err := p.users.GetUser(ctx, handle)
			if err != nil {
				return false, err
			}
			return u.Role == user.RoleAdmin && u.DisabledAt == nil, nil
		},
		CompressionCache: p.compressionCache,
		Telemetry:        tel,
		Gate: gate.New(p.signins, p.shares, gate.Options{
			SignInURL:       u.signIn,
			SignOutURL:      u.signOut,
			InsecureCookies: u.plainHTTP,
			Keys:            p.users,
			Now:             now,
			Logger:          log,
			Telemetry:       tel,
		}),
	}
	if cfg.Review.Enabled {
		siteOpts.Reviews = p.review
	}
	siteH := site.NewHandler(p.arts, p.blobs, siteOpts)
	accountDeps := account.Deps{
		Sessions: p.signins, Users: p.users, Grants: grants, Artifacts: p.arts, Audit: p.audit, Links: p.links, Logger: log,
		ShareLinks: p.shares, Passkeys: p.passkeys, Comments: p.review,
	}
	if p.viewsSvc != nil {
		accountDeps.Views = p.viewsSvc
	}
	accountH := account.New(accountDeps, account.Options{
		URL:             u.apexOrigin,
		SignInURL:       u.signIn,
		AdminURL:        u.dashboard,
		MCPURL:          u.mcp,
		APIURL:          u.api,
		LocalAccounts:   cfg.LocalAccounts(),
		MaxKeyTTL:       cfg.Auth.Tokens.MaxKeyTTL.Std(),
		MaxShareLinkTTL: cfg.Serve.ShareLinkMaxTTL.Std(),
		InsecureCookies: u.plainHTTP,
		Now:             now,
		Telemetry:       tel,
	})
	// The link pages take a token from anyone, so they get the per-IP budget too.
	accountLimit := ratelimit.Middleware(p.ipLimiter(), ratelimit.IPKey, nil)
	front := account.NewFront(account.FrontOptions{
		URL: u.apexOrigin, MCPURL: u.mcp, APIURL: u.api, AdminURL: u.dashboard,
	})

	a.admin = a.surface(instrument.SurfaceAdmin, true, a.adminHost(p, grants))
	publicAdmin := a.admin
	if cfg.Admin.Listen != "" {
		publicAdmin = a.surface(instrument.SurfaceAdmin, true, http.NotFoundHandler())
	}
	// One per-IP budget for OAuth and MCP.
	mcpLimit := ratelimit.Middleware(p.ipLimiter(), ratelimit.IPKey, nil)
	return hosts{
		api:     a.surface(instrument.SurfaceAPI, true, apiHost(front.API, apiH)),
		mcp:     a.surface(instrument.SurfaceMCP, true, mcpLimit(frontPage(front.Connector, mcpMux(p.oauth.Handler(), mcpH)))),
		admin:   publicAdmin,
		apex:    a.surface(instrument.SurfaceApex, true, apexHandler(front.Home)),
		account: a.surface(instrument.SurfaceAccount, true, accountLimit(accountH)),
		site:    a.surface(instrument.SurfaceSite, false, siteH),
	}
}

func (a *App) adminHost(p *parts, grants grantsAndSessions) http.Handler {
	cfg, log, now, tel, u := a.cfg, a.log, p.now, p.tel, p.urls
	adminDeps := httpapi.AdminDeps{
		Comments:   review.APIHooks{Service: p.review},
		Views:      p.viewCounter(),
		Artifacts:  p.arts,
		Users:      p.users,
		Auth:       p.authn,
		Audit:      p.audit,
		Jobs:       a.sched,
		Grants:     grantStore{p.oauth},
		Sessions:   p.signins,
		Backup:     p.backups,
		Ready:      a.ready,
		Publishers: p.publishers,
		Settings:   cfg.Redacted,
		Sources:    a.origin.Sources,
		Metrics:    a.tel.MetricsHandler(),
		Routes:     p.features.routes,
		Updates:    p.updates,
		Links:      p.links,
		Logger:     log,
		IPs:        p.ipLimiter(),
	}
	if cfg.AdminSocketPath() != "" {
		a.adminLocal = a.surface(instrument.SurfaceAdmin, true, httpapi.NewAdminAPI(adminDeps,
			httpapi.AdminOptions{Local: true, Now: now, Telemetry: tel, BackupName: cfg.BaseDomain}))
	}
	adminOpts := httpapi.AdminOptions{AdminToken: cfg.Auth.AdminToken, Now: now, Telemetry: tel, BackupName: cfg.BaseDomain}
	if cfg.Admin.Listen == "" && !config.IsLocalhost(cfg.BaseDomain) {
		// On the public listener, gauges and exemplar trace ids are for the operator's scraper alone.
		adminOpts.MetricsToken = cfg.Telemetry.Metrics.Token
		if adminOpts.MetricsToken == "" {
			adminDeps.Metrics = nil
		}
	}
	adminH := httpapi.NewAdminAPI(adminDeps, adminOpts)
	if !cfg.DashboardEnabled() {
		return adminH
	}
	deps := dashboard.Deps{
		Sessions: p.signins, Users: p.users, Artifacts: p.arts, Grants: grants, Audit: p.audit, Recorder: p.audit,
		Jobs: a.sched, Ready: a.ready, Backup: p.backups, Settings: cfg.Redacted, Views: p.viewsSvc, Links: p.links, Logger: log,
		Flags: p.users, ShareLinks: p.shares, Updates: p.updates, Publishers: p.publishers, Features: p.features.pages,
	}
	if p.review.Enabled() {
		deps.Comments = p.review
	}
	return adminMux(adminH, dashboard.New(deps, dashboard.Options{
		URL:             cfg.AdminURL(),
		SignInURL:       u.signIn,
		AccountURL:      u.apex + "account/",
		MCPURL:          u.mcp,
		APIURL:          u.api,
		BaseDomain:      cfg.BaseDomain,
		LocalAccounts:   cfg.LocalAccounts(),
		InsecureCookies: plainHTTP(cfg.AdminURL()),
		Now:             now,
		Started:         now(),
		Build:           buildinfo.Get(),
		DataDir:         cfg.DataDir,
		BackupDir:       cfg.Backup.Dir,
		TLSMode:         tlsMode(cfg),
		CertNotAfter:    a.certNotAfter,
		Lifecycle:       cfg.Lifecycle,
		MaxKeyTTL:       cfg.Auth.Tokens.MaxKeyTTL.Std(),
		MaxShareLinkTTL: cfg.Serve.ShareLinkMaxTTL.Std(),
		DefaultQuota:    int64(cfg.Limits.DefaultUserQuota),
		Analytics:       cfg.Analytics,
		Telemetry:       tel,
	}))
}
