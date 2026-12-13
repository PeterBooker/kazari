package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/PeterBooker/kazari/internal/buildinfo"
	"github.com/PeterBooker/kazari/internal/certs"
	"github.com/PeterBooker/kazari/internal/config"
	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/middleware"
	"github.com/PeterBooker/kazari/internal/user"
)

// Stop a stalled client holding a connection, yet allow a full-size transfer at well under 1 Mbit/s.
const (
	readHeaderTimeout = 10 * time.Second
	readTimeout       = 10 * time.Minute
	writeTimeout      = 15 * time.Minute
	idleTimeout       = 120 * time.Second
	maxHeaderBytes    = 64 << 10
	shutdownTimeout   = 10 * time.Second
)

type server struct {
	name string
	srv  *http.Server
	ln   net.Listener
	tls  bool
}

// Run serves until ctx is done and returns nil; a bind or server failure returns that error. Call at most once.
func (a *App) Run(ctx context.Context) (err error) {
	defer func() {
		if cerr := a.Close(); err == nil {
			err = cerr
		}
	}()

	servers, err := a.listen(ctx)
	if err != nil {
		return err
	}
	addrs := a.Addrs()
	a.log.Info("kazari started",
		"version", buildinfo.Get().Version,
		"config", a.origin.Summary(),
		"base_domain", a.cfg.BaseDomain,
		"mode", a.mode,
		"https", addrs.HTTPS,
		"http", addrs.HTTP,
		"admin", addrs.Admin,
		"socket", addrs.Socket,
		"dns", strings.Join(addrs.DNS, ","),
		"oidc", a.idp != nil,
	)
	a.log.Info("serving",
		"pages", a.cfg.ExternalURL("<slug>"),
		"api", a.cfg.ExternalURL(config.APIHost),
		"mcp", a.cfg.ExternalURL(config.MCPHost),
		"admin", a.cfg.ExternalURL(config.AdminHost),
		"dashboard", a.cfg.DashboardEnabled(),
	)
	switch {
	case !a.cfg.Admin.Dashboard || a.cfg.DashboardEnabled():
	case a.cfg.AdminURL() == "":
		a.log.Warn("the dashboard is off: admin.listen moves the admin host and admin.public_url does not say where a browser reaches it",
			"next", "set admin.public_url, for example http://localhost:9443 for an SSH tunnel to admin.listen")
	default:
		a.log.Warn("the dashboard is off: its address is plain http on a host that is not this machine",
			"address", a.cfg.AdminURL(), "next", "serve the admin host over https, or set admin.public_url to an https address")
	}
	a.originHints()
	a.firstRunHint(context.WithoutCancel(ctx))
	// After the hint, so whoever waits for the listeners can read it.
	close(a.started)

	// Outlives the servers' shutdown so in-flight requests finish against a working system.
	bg, stopBG := context.WithCancel(context.WithoutCancel(ctx))
	defer stopBG()

	g, gctx := errgroup.WithContext(ctx)
	for _, s := range servers {
		g.Go(func() error {
			var err error
			if s.tls {
				err = s.srv.ServeTLS(s.ln, "", "")
			} else {
				err = s.srv.Serve(s.ln)
			}
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return fmt.Errorf("app: %s server: %w", s.name, err)
		})
	}
	if !a.manualJobs {
		g.Go(func() error { return a.sched.Run(bg) })
	}
	// Once at start so a broken configuration shows at once; after that on
	// demand, as one check writes a DNS record, which is no work for a timer.
	g.Go(func() error {
		if _, err := a.ready.Check(bg, false); err != nil && bg.Err() == nil {
			a.log.Warn("readiness checks at start", "err", err)
		}
		return nil
	})
	// The responder outlives the ACME client, so an order in flight at shutdown is still answered.
	dnsCtx, stopDNS := context.WithCancel(context.WithoutCancel(ctx))
	defer stopDNS()
	if a.dns != nil {
		g.Go(func() error {
			if err := a.dns.Serve(dnsCtx); err != nil {
				return fmt.Errorf("app: %w", err)
			}
			return nil
		})
	}
	if a.certs != nil {
		g.Go(func() error {
			defer stopDNS()
			if err := a.certs.Run(bg); err != nil {
				return fmt.Errorf("app: certificates: %w", err)
			}
			return nil
		})
	}
	g.Go(func() error {
		<-gctx.Done()
		defer stopBG()
		err := shutdown(context.WithoutCancel(ctx), servers)
		a.flushViews(context.WithoutCancel(ctx))
		return err
	})

	err = g.Wait()
	if err != nil {
		a.log.Error("kazari stopped", "err", err)
	} else {
		a.log.Info("kazari stopped")
	}
	return err
}

func (a *App) flushViews(ctx context.Context) {
	if a.views == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, shutdownTimeout)
	defer cancel()
	if err := a.views.Flush(ctx); err != nil {
		a.log.Warn("views not saved at shutdown", "err", err)
	}
}

func (a *App) originHints() {
	if a.origin.Unreadable != "" {
		a.log.Warn("dotenv file skipped", "file", a.origin.Unreadable,
			"next", "the variables it holds apply only if the environment has them, as under systemd's EnvironmentFile")
	}
	if len(a.origin.Ignored) > 0 {
		a.log.Warn("variables in .env changed nothing", "variables", strings.Join(a.origin.Ignored, ","),
			"next", "beside a configuration file an unnamed .env only fills ${NAME} references; name it with --env-file, or move them to kazari.env beside the configuration file")
	}
}

// The setup link goes straight to stderr: a log line may be exported, and the
// link makes whoever opens it the admin.
func (a *App) firstRunHint(ctx context.Context) {
	users, err := a.users.ListUsers(ctx)
	if err != nil || len(users) > 0 {
		return
	}
	if a.cfg.LocalAccounts() {
		l, token, err := a.users.SetupLink(ctx)
		if err != nil {
			a.log.WarnContext(ctx, "no users yet, and no setup link could be made", "err", err, "next", "kazari admin setup-link")
			return
		}
		link := user.AccountLinkURL(a.cfg.ExternalURL(""), user.PurposeSetup, token)
		fmt.Fprintf(a.stderr, "\nKazari has no users yet. Open this link to create the first admin:\n\n    %s\n\n"+
			"It works once, until %s. For a fresh one run: kazari admin setup-link\n\n",
			link, l.ExpiresAt.UTC().Format("15:04 UTC"))
		a.log.WarnContext(ctx, "no users yet", "next", "open the setup link printed on stderr, or run kazari admin setup-link")
		return
	}
	if o := a.cfg.Auth.OIDC; o != nil && len(o.AdminEmails) == 0 && (len(o.AllowedDomains) == 0 || !o.AutoProvision) {
		a.log.WarnContext(ctx, "no users yet, and nobody can sign in at the identity provider: auth.oidc names no admin_emails, and allowed_domains with auto_provision creates nobody",
			"next", "list your address under auth.oidc.admin_emails and restart, or create a user and link the identity with kazari admin identities link")
	}
	how := "set KAZARI_AUTH_ADMIN_TOKEN and run it with KAZARI_ADMIN_URL=" + strings.TrimSuffix(a.cfg.ExternalURL(config.AdminHost), "/")
	if socket := a.Addrs().Socket; socket != "" {
		how = "run it on this host (as the service user or root, or with docker exec), which uses the admin socket " + socket
	}
	a.log.WarnContext(ctx, "no users yet", "next", "kazari admin users create <handle> --role admin, then kazari admin keys issue <handle>", "how", how)
}

func (a *App) listen(ctx context.Context) (servers []server, err error) {
	defer func() {
		if err != nil {
			for _, s := range servers {
				s.ln.Close()
			}
		}
	}()
	bind := func(name, addr string, h http.Handler, tlsConfig *tls.Config) (string, error) {
		ln, err := new(net.ListenConfig).Listen(ctx, "tcp", addr)
		if err != nil {
			return "", fmt.Errorf("app: listen %s on %s: %w", name, addr, err)
		}
		srv := a.newServer(h)
		srv.TLSConfig = tlsConfig
		servers = append(servers, server{name: name, srv: srv, ln: ln, tls: tlsConfig != nil})
		return ln.Addr().String(), nil
	}

	var addrs Addrs
	if a.cfg.Listen.ProxyMode {
		if addrs.HTTP, err = bind("http", a.cfg.Listen.HTTP, a.router, nil); err != nil {
			return servers, err
		}
	} else {
		if addrs.HTTPS, err = bind("https", a.cfg.Listen.HTTPS, a.router, certs.TLSConfig(a.certs)); err != nil {
			return servers, err
		}
		if a.cfg.Listen.HTTP != "" {
			redirect := middleware.Chain(redirectHandler(a.cfg),
				middleware.RequestID(), middleware.RealIP(""), a.obs.Observe(instrument.SurfaceRedirect, middleware.ObserveOptions{NoTraces: true}), middleware.Logger(a.log, probePaths...), middleware.Recover(a.log))
			if addrs.HTTP, err = bind("http", a.cfg.Listen.HTTP, redirect, nil); err != nil {
				return servers, err
			}
		}
	}
	if a.cfg.Admin.Listen != "" {
		if addrs.Admin, err = bind("admin", a.cfg.Admin.Listen, a.admin, nil); err != nil {
			return servers, err
		}
	}
	if path := a.cfg.AdminSocketPath(); path != "" {
		if addrs.Socket, err = a.bindSocket(ctx, path, &servers); err != nil {
			return servers, err
		}
	}
	// Last, so that nothing after it can fail and leave its sockets open.
	if a.dns != nil {
		if err := a.dns.Listen(ctx); err != nil {
			return servers, fmt.Errorf("app: %w", err)
		}
		addrs.DNS = a.dns.Addrs()
	}

	a.mu.Lock()
	a.addrs = addrs
	a.mu.Unlock()
	return servers, nil
}

// A stale socket file is replaced, one a live server answers on is not.
func (a *App) bindSocket(ctx context.Context, path string, servers *[]server) (string, error) {
	if conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "unix", path); err == nil {
		conn.Close()
		return "", fmt.Errorf("app: another server answers on the admin socket %s; stop it, or set admin.socket to another path", path)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("app: remove stale admin socket %s: %w", path, err)
	}
	ln, err := listenSocket(ctx, path, new(net.ListenConfig).Listen)
	if err != nil {
		return "", err
	}
	own, err := os.Stat(path)
	if err != nil {
		ln.Close()
		return "", fmt.Errorf("app: admin socket %s: %w", path, err)
	}
	*servers = append(*servers, server{name: "admin socket", srv: a.newServer(a.adminLocal), ln: ownedSocket{Listener: ln, path: path, own: own}})
	return path, nil
}

// Renamed to path once 0600, so it never appears there with other permissions.
// The listener must not unlink on close: its bound name is gone and path is the caller's.
func listenSocket(ctx context.Context, path string, listen func(ctx context.Context, network, address string) (net.Listener, error)) (net.Listener, error) {
	dir, err := os.MkdirTemp(filepath.Dir(path), ".")
	if err != nil {
		return nil, fmt.Errorf("app: admin socket %s: %w", path, err)
	}
	defer os.RemoveAll(dir)
	bound := filepath.Join(dir, "s")
	ln, err := listen(ctx, "unix", bound)
	if err != nil {
		return nil, fmt.Errorf("app: listen admin socket on %s: %w", path, err)
	}
	if ul, ok := ln.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false)
	}
	if err := os.Chmod(bound, 0o600); err != nil {
		ln.Close()
		return nil, fmt.Errorf("app: admin socket %s: %w", path, err)
	}
	if err := os.Rename(bound, path); err != nil {
		ln.Close()
		return nil, fmt.Errorf("app: admin socket %s: %w", path, err)
	}
	return ln, nil
}

// Removes the file on Close only if it is still this listener's own.
type ownedSocket struct {
	net.Listener
	path string
	own  os.FileInfo
}

func (s ownedSocket) Close() error {
	err := s.Listener.Close()
	if fi, serr := os.Stat(s.path); serr == nil && os.SameFile(fi, s.own) {
		// Left behind, bindSocket replaces it as stale at the next start.
		_ = os.Remove(s.path)
	}
	return err
}

func (a *App) newServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          log.New(errorLogWriter{a.log}, "", 0),
	}
}

func shutdown(ctx context.Context, servers []server) error {
	ctx, cancel := context.WithTimeout(ctx, shutdownTimeout)
	defer cancel()
	errs := make(chan error, len(servers))
	for _, s := range servers {
		go func() {
			err := s.srv.Shutdown(ctx)
			if err != nil {
				s.srv.Close()
				err = fmt.Errorf("app: shut down %s server: %w", s.name, err)
			}
			errs <- err
		}()
	}
	var all []error
	for range servers {
		all = append(all, <-errs)
	}
	return errors.Join(all...)
}

// TLS handshake failures are routine on a public listener.
type errorLogWriter struct{ log *slog.Logger }

func (w errorLogWriter) Write(p []byte) (int, error) {
	msg := strings.TrimSpace(string(p))
	level := slog.LevelWarn
	if strings.Contains(msg, "TLS handshake error") {
		level = slog.LevelDebug
	}
	w.log.Log(context.Background(), level, "http server", "error", msg)
	return len(p), nil
}
