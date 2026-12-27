// Package cli is the kazari command line: serve and check, and the client of the
// user and admin APIs, parsed by kong.
package cli

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/alecthomas/kong"
	"go.yaml.in/yaml/v4"

	"github.com/PeterBooker/kazari/internal/apiclient"
	"github.com/PeterBooker/kazari/internal/app"
	"github.com/PeterBooker/kazari/internal/buildinfo"
	"github.com/PeterBooker/kazari/internal/clix"
	"github.com/PeterBooker/kazari/internal/config"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/wire"
)

const (
	exitOK           = 0
	exitError        = 1
	exitUsage        = 2
	exitNotFound     = 3
	exitConflict     = 4
	exitRateLimited  = 5
	exitUnauthorized = 6
)

func exitCode(code string) int {
	switch code {
	case errcode.NotFound, errcode.VersionNotFound, errcode.FileNotFound:
		return exitNotFound
	case errcode.SlugTaken, errcode.VersionConflict, errcode.PublishedNotLatest, errcode.AnchorMismatch:
		return exitConflict
	case errcode.RateLimited:
		return exitRateLimited
	case errcode.Unauthorized, errcode.Forbidden:
		return exitUnauthorized
	}
	return exitError
}

// The flags apply to client commands; serve and check have their own.
type CLI struct {
	URL          string        `help:"User API URL, such as https://api.art.example.com (env KAZARI_URL)." placeholder:"URL"`
	Token        string        `help:"API key, kzk_... (env KAZARI_TOKEN)." placeholder:"KEY"`
	AdminURL     string        `name:"admin-url" help:"Admin API URL (env KAZARI_ADMIN_URL; default: admin. in place of api. in --url)." placeholder:"URL"`
	AdminToken   string        `name:"admin-token" help:"Admin token, or an admin user's key with the admin scope (env KAZARI_ADMIN_TOKEN; default: --token)." placeholder:"TOKEN"`
	AdminSocket  string        `name:"admin-socket" help:"Admin socket of a server on this host, used without a token (env KAZARI_ADMIN_SOCKET; default: found from the server's configuration)." placeholder:"PATH"`
	ClientConfig string        `name:"client-config" help:"Client configuration file (default: ~/.config/kazari/config.yaml)." placeholder:"PATH"`
	JSON         bool          `help:"Print the JSON response instead of text, and API errors as JSON on stderr."`
	Timeout      time.Duration `help:"Give up on a request after this long, such as 30s or 5m (default: no limit; the server must start answering within 60s)." placeholder:"DURATION"`
	AllowHTTP    bool          `name:"allow-http" help:"Send the key to an http:// URL whose host is not this machine (env KAZARI_ALLOW_HTTP=1)."`

	Serve      ServeCmd      `cmd:"" help:"Run the server."`
	Check      CheckCmd      `cmd:"" help:"Check the configuration and what the server needs before it starts: data directory, DNS records, DNS token, certificate files, ports, identity provider."`
	Init       InitCmd       `cmd:"" help:"Write the server's configuration from a few answers, check it, and start the service under systemd."`
	Login      LoginCmd      `cmd:"" help:"Save the API URL and a key in the client configuration, after checking them."`
	Logout     LogoutCmd     `cmd:"" help:"Remove the key from the client configuration."`
	Publish    PublishCmd    `cmd:"" help:"Publish a directory or a file as a new artifact."`
	Deploy     DeployCmd     `cmd:"" help:"Make an artifact match a directory: create it, or add a version that also deletes the files gone from the directory."`
	Pull       PullCmd       `cmd:"" help:"Write a version's files to a directory, to change them and deploy the directory again."`
	Import     ImportCmd     `cmd:"" help:"Copy a web page into a new artifact."`
	Update     UpdateCmd     `cmd:"" help:"Add files from a directory as a new version, keeping the others, and/or change fields."`
	Get        GetCmd        `cmd:"" help:"Show an artifact and its versions."`
	List       ListCmd       `cmd:"" help:"List artifacts."`
	Rm         RmCmd         `cmd:"" help:"Delete an artifact, or purge it with --hard."`
	Restore    RestoreCmd    `cmd:"" help:"Restore a deleted artifact that is not purged yet."`
	Stale      StaleCmd      `cmd:"" help:"Mark an artifact stale."`
	Unstale    UnstaleCmd    `cmd:"" help:"Clear the stale mark."`
	Visibility VisibilityCmd `cmd:"" help:"Set public, unlisted, members, private or unpublished."`
	Lock       LockCmd       `cmd:"" help:"Let only the owner and admins change an artifact."`
	Unlock     UnlockCmd     `cmd:"" help:"Let every writer change an artifact again, as the write policy allows."`
	Share      ShareCmd      `cmd:"" help:"Share links that open a members artifact."`
	// Features are the commands features add, from app.Commands.
	Features kong.Plugins `embed:""`
	Versions VersionsCmd  `cmd:"" help:"Delete versions, one by one or all but the newest."`
	Rollback RollbackCmd  `cmd:"" help:"Publish an earlier version, or a staged one; until the latest is published, update, deploy and edit need --base or --stage to say which version they build on."`
	Edit     EditCmd      `cmd:"" help:"Change text in a file and publish it as a new version, or stage it with --stage."`
	Files    FilesCmd     `cmd:"" help:"List and read an artifact's files."`
	Skill    SkillCmd     `cmd:"" help:"Print the instance's Agent Skill (SKILL.md)."`
	Me       MeCmd        `cmd:"" help:"Show the caller's identity."`
	Keys     KeysCmd      `cmd:"" help:"List, issue, rotate and revoke the caller's API keys."`
	CIKey    CIKeyCmd     `cmd:"" name:"ci-key" help:"In a CI job of a trusted publisher, print a key that lasts the job, in exchange for the job's OIDC token."`
	Admin    AdminCmd     `cmd:"" help:"Administer the instance: users, invites, keys, trusted publishers, identities, grants, artifacts, jobs, audit, views, backup and restore, readiness."`
	Version  VersionCmd   `cmd:"" help:"Print the version."`
	Help     HelpCmd      `cmd:"" help:"Show help for a command."`
}

// exitRequest is kong's exit hook as a panic, so --help stops the parse without
// ending the process; run recovers it into an exit code.
type exitRequest int

type settings struct {
	URL, Token, AdminURL, AdminToken, AdminSocket string
}

type fileConfig struct {
	URL         string `yaml:"url"`
	Token       string `yaml:"token"`
	AdminURL    string `yaml:"admin_url"`
	AdminToken  string `yaml:"admin_token"`
	AdminSocket string `yaml:"admin_socket"`
}

type runner struct {
	clix.IO
	args          []string
	lookupEnv     func(string) (string, bool)
	isTerminal    func(any) bool
	transport     http.RoundTripper
	now           func() time.Time
	sleep         func(context.Context, time.Duration) error
	defaultConfig string
	systemd       *Systemd
	g             *CLI
	// for error hints
	apiURL string
}

// Used when neither --config nor $KAZARI_CONFIG names one.
const DefaultConfigPath = "/etc/kazari/kazari.yaml"

// Env is what a command reads and writes besides its arguments; a nil or empty field
// reaches nothing outside.
type Env struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	// KAZARI_*, HOME, XDG_CONFIG_HOME and APPDATA; the server reads the process environment
	// itself.
	LookupEnv func(string) (string, bool)
	// nil means neither Stdin nor Stdout is a terminal.
	IsTerminal func(stream any) bool
	// nil dials the network; the admin socket is always dialled.
	Transport http.RoundTripper
	Now       func() time.Time
	Sleep     func(context.Context, time.Duration) error
	// Server configuration read when it exists and neither --config nor
	// $KAZARI_CONFIG names one, normally DefaultConfigPath; "" reads none.
	// kazari init writes it when --config names no other.
	DefaultConfig string
	// nil means systemd does not manage this host.
	Systemd *Systemd
}

// Run returns the exit code: 0 on success, 1 when the command or server fails, 2 for
// usage and configuration errors. args excludes the program name; ctx ending stops
// the command.
func Run(ctx context.Context, args []string, env Env) int {
	r := &runner{
		Ctx:           ctx,
		Stdin:         cmp.Or[io.Reader](env.Stdin, strings.NewReader("")),
		Stdout:        cmp.Or[io.Writer](env.Stdout, io.Discard),
		Stderr:        cmp.Or[io.Writer](env.Stderr, io.Discard),
		args:          args,
		lookupEnv:     env.LookupEnv,
		isTerminal:    env.IsTerminal,
		transport:     env.Transport,
		now:           env.Now,
		sleep:         env.Sleep,
		defaultConfig: env.DefaultConfig,
		systemd:       env.Systemd,
		g:             &CLI{Features: app.Commands(), Admin: AdminCmd{Features: app.AdminCommands()}},
	}
	if r.lookupEnv == nil {
		r.lookupEnv = func(string) (string, bool) { return "", false }
	}
	if r.isTerminal == nil {
		r.isTerminal = func(any) bool { return false }
	}
	if r.now == nil {
		r.now = time.Now
	}
	if r.sleep == nil {
		r.sleep = apiclient.SleepContext
	}
	return r.exit(r.run(args))
}

var errInterrupted = errors.New("interrupted")

// interruptibly returns errInterrupted as soon as ctx ends: a terminal read returns
// only on a typed line, and a prompt with echo off must restore the terminal on
// Ctrl-C.
func interruptibly[T any](ctx context.Context, read func() (T, error)) (T, error) {
	type result struct {
		v   T
		err error
	}
	done := make(chan result, 1)
	go func() {
		v, err := read()
		done <- result{v, err}
	}()
	select {
	case res := <-done:
		return res.v, res.err
	case <-ctx.Done():
		var zero T
		return zero, errInterrupted
	}
}

func (r *runner) readLine(in *bufio.Reader) (string, error) {
	return interruptibly(r.Ctx, func() (string, error) {
		s, err := in.ReadString('\n')
		if errors.Is(err, io.EOF) {
			err = nil
		}
		return s, err
	})
}

func (r *runner) terminal() bool { return r.isTerminal(r.Stdin) }

// Gives up on no connection within 10s or no response header within 60s. A socket
// path dials the admin socket.
func (r *runner) transportFor(socket string) http.RoundTripper {
	if socket == "" && r.transport != nil {
		return r.transport
	}
	d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	t := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           d.DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          10,
		IdleConnTimeout:       90 * time.Second,
	}
	if socket != "" {
		t.Proxy = nil
		t.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return d.DialContext(ctx, "unix", socket)
		}
	}
	return t
}

// --timeout bounds the whole request, upload included.
func (r *runner) newClient(base, token, socket string, opts apiclient.Options) *apiclient.Client {
	opts.HTTP = &http.Client{Timeout: r.g.Timeout, Transport: r.transportFor(socket)}
	opts.Sleep, opts.Now = r.sleep, r.now
	return apiclient.New(base, token, opts)
}

func (r *runner) run(args []string) (err error) {
	defer func() {
		if p := recover(); p != nil {
			code, ok := p.(exitRequest)
			if !ok {
				panic(p)
			}
			err = nil
			if code != 0 {
				err = fmt.Errorf("exit %d", code)
			}
		}
	}()
	k, err := kong.New(r.g,
		kong.Name("kazari"),
		kong.Description("Kazari hosts static pages, one origin per artifact. "+
			"serve runs the server; the other commands talk to a running instance."),
		kong.Writers(r.Stdout, r.Stderr),
		kong.Exit(func(code int) { panic(exitRequest(code)) }),
		kong.ConfigureHelp(kong.HelpOptions{Compact: true, NoExpandSubcommands: true}),
		kong.Help(focusedHelp),
		kong.Bind(r, &r.IO),
		kong.BindToProvider(r.userClient),
		kong.BindToProvider(func() (clix.AdminAPI, error) { return r.adminClient(true) }),
	)
	if err != nil {
		return err
	}
	ctx, err := k.Parse(args)
	if err != nil {
		return err
	}
	r.JSON = r.g.JSON
	return ctx.Run()
}

// focusedHelp drops global flags a command does not read: every client flag for
// serve, check and init, all but --json for restore-backup and verify-backup (no server), and the user API's
// for other admin commands.
func focusedHelp(options kong.HelpOptions, ctx *kong.Context) error {
	selected := ctx.Selected()
	top := selected
	for top != nil && top.Parent != ctx.Model.Node {
		top = top.Parent
	}
	var hide func(name string) bool
	switch {
	case top == nil:
	case top.Name == "serve" || top.Name == "check" || top.Name == "init":
		hide = func(name string) bool { return name != "help" }
	case top.Name == "admin" && (selected.Name == "restore-backup" || selected.Name == "verify-backup"):
		hide = func(name string) bool { return name != "help" && name != "json" }
	case top.Name == "admin":
		hide = func(name string) bool { return name == "url" || name == "token" }
	}
	if hide != nil {
		for _, f := range ctx.Model.Flags {
			if !f.Hidden && hide(f.Name) {
				f.Hidden = true
				defer func() { f.Hidden = false }()
			}
		}
	}
	return kong.DefaultHelpPrinter(options, ctx)
}

func (r *runner) exit(err error) int {
	ue, usage := errors.AsType[*clix.UsageError](err)
	he, httpErr := errors.AsType[*apiclient.HTTPError](err)
	pe, parse := errors.AsType[*kong.ParseError](err)
	switch {
	case err == nil:
		return exitOK
	case usage:
		// Also inside the parse error a command's Validate makes, whose usage
		// lines would bury the message.
		fmt.Fprintf(r.Stderr, "kazari: %s\n", ue.Msg)
		return exitUsage
	case parse:
		// The usage line, then the mistake, on stderr; a mistyped command
		// gets the mistake and kong's suggestion alone, not the whole list.
		if pe.Context != nil && !unknownCommand(pe) {
			stdout := pe.Context.Kong.Stdout
			pe.Context.Kong.Stdout = r.Stderr
			_ = pe.Context.PrintUsage(true)
			pe.Context.Kong.Stdout = stdout
		}
		fmt.Fprintf(r.Stderr, "kazari: %s\n", pe.Error())
		if unknownCommand(pe) {
			fmt.Fprintln(r.Stderr, "run kazari --help for the commands")
		}
		return exitUsage
	case httpErr:
		if r.g.JSON {
			enc := json.NewEncoder(clix.TermSafe(r.Stderr))
			enc.SetEscapeHTML(false)
			_ = enc.Encode(wire.ErrorResponse{Error: he.Err})
			return exitCode(he.Err.Code)
		}
		fmt.Fprintf(clix.TermSafe(r.Stderr), "kazari: %s: %s\n", he.Err.Code, he.Err.Message)
		r.printHints(err, he)
		return exitCode(he.Err.Code)
	default:
		fmt.Fprintf(clix.TermSafe(r.Stderr), "kazari: %v\n", err)
		r.printHints(err, nil)
		return exitError
	}
}

func (r *runner) printHints(err error, he *apiclient.HTTPError) {
	var hints []string
	if hint, ok := errors.AsType[*clix.HintError](err); ok {
		hints = hint.Hints
	}
	if he != nil && he.Err.Code == errcode.Unauthorized {
		h := "check KAZARI_TOKEN or run kazari login"
		if base := baseDomain(r.apiURL); base != "" {
			h += "; keys are on https://" + base + "/account/"
		}
		hints = append(hints, h)
	}
	for _, h := range hints {
		fmt.Fprintln(clix.TermSafe(r.Stderr), h)
	}
}

func unknownCommand(pe *kong.ParseError) bool {
	return pe.Context != nil && pe.Context.Command() == "" && strings.HasPrefix(pe.Error(), "unexpected argument")
}

func (r *runner) env(name string) string {
	v, _ := r.lookupEnv(name)
	return v
}

// An explicitly named path must exist.
func (r *runner) configPath() (string, bool) {
	if r.g.ClientConfig != "" {
		return r.g.ClientConfig, true
	}
	if x := r.env("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "kazari", "config.yaml"), false
	}
	if h := r.env("HOME"); h != "" {
		return filepath.Join(h, ".config", "kazari", "config.yaml"), false
	}
	// Windows sets neither of the above, unless a Unix-like shell does.
	if a := r.env("APPDATA"); a != "" {
		return filepath.Join(a, "kazari", "config.yaml"), false
	}
	return "", false
}

var configKeys = []string{"url", "token", "admin_url", "admin_token", "admin_socket"}

// Rejects unknown keys and a file other users can read; skips a missing file unless
// named with --client-config.
func (r *runner) loadConfigFile() (fileConfig, error) {
	var fc fileConfig
	path, explicit := r.configPath()
	if path == "" {
		return fc, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !explicit && errors.Is(err, os.ErrNotExist) {
			return fc, nil
		}
		return fc, clix.Usagef("config %s: %v", path, err)
	}
	var keys map[string]any
	if err := yaml.Unmarshal(data, &keys); err != nil {
		return fc, clix.Usagef("config %s: %v", path, err)
	}
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		if !slices.Contains(configKeys, k) {
			return fc, clix.Usagef("unknown key %q in %s (known: %s)", k, path, strings.Join(configKeys, ", "))
		}
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&fc); err != nil && !errors.Is(err, io.EOF) {
		return fileConfig{}, clix.Usagef("config %s: %v", path, err)
	}
	if fc.Token != "" || fc.AdminToken != "" {
		if err := checkPrivate(path); err != nil {
			return fileConfig{}, err
		}
	}
	return fc, nil
}

func checkPrivate(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	st, err := os.Stat(path)
	if err != nil {
		return clix.Usagef("config %s: %v", path, err)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return clix.Usagef("config %s holds a key but other users may read it (mode %04o); run chmod 600 %s",
			path, st.Mode().Perm(), path)
	}
	return nil
}

// Flag, then environment, then config file. A missing admin token falls back to the
// user token: an admin-role key works on the admin host.
func (r *runner) settings() (settings, error) {
	fc, err := r.loadConfigFile()
	if err != nil {
		return settings{}, err
	}
	pick := func(flagVal, envName, fileVal string) string {
		if flagVal != "" {
			return flagVal
		}
		if v := r.env(envName); v != "" {
			return v
		}
		return fileVal
	}
	s := settings{
		URL:         pick(r.g.URL, "KAZARI_URL", fc.URL),
		Token:       pick(r.g.Token, "KAZARI_TOKEN", fc.Token),
		AdminURL:    pick(r.g.AdminURL, "KAZARI_ADMIN_URL", fc.AdminURL),
		AdminToken:  pick(r.g.AdminToken, "KAZARI_ADMIN_TOKEN", fc.AdminToken),
		AdminSocket: pick(r.g.AdminSocket, "KAZARI_ADMIN_SOCKET", fc.AdminSocket),
	}
	if s.URL, err = normalizeURL(s.URL); err != nil {
		return settings{}, err
	}
	if s.AdminURL, err = normalizeURL(s.AdminURL); err != nil {
		return settings{}, err
	}
	if s.AdminToken == "" {
		s.AdminToken = s.Token
	}
	if s.AdminURL == "" {
		s.AdminURL = adminFromUserURL(s.URL)
	}
	return s, nil
}

// Takes an API URL as people write it: no scheme means https (http for this
// machine); a trailing / or /v1 is dropped, the client adds it.
func normalizeURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if !strings.Contains(raw, "://") {
		scheme := "https://"
		if u, err := url.Parse("http://" + raw); err == nil && localHost(u.Hostname()) {
			scheme = "http://"
		}
		raw = scheme + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", clix.Usagef("API URL %q is not an http or https URL; it looks like https://api.<base>", raw)
	}
	for p := ""; p != u.Path; {
		p = u.Path
		u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/v1")
	}
	u.RawPath, u.RawQuery, u.Fragment = "", "", ""
	return strings.TrimRight(u.String(), "/"), nil
}

func baseDomain(apiURL string) string {
	u, err := url.Parse(apiURL)
	if err != nil || u.Host == "" {
		return ""
	}
	for _, p := range []string{"api.", "mcp.", "admin."} {
		if rest, ok := strings.CutPrefix(u.Host, p); ok {
			return rest
		}
	}
	return u.Host
}

func localHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Stops a key going over plain http to another machine unless --allow-http or
// KAZARI_ALLOW_HTTP=1.
func (r *runner) checkScheme(rawURL, token string) error {
	if token == "" {
		return nil
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return clix.Usagef("API URL %q: %v", rawURL, err)
	}
	if u.Scheme != "http" || localHost(u.Hostname()) {
		return nil
	}
	if r.g.AllowHTTP || r.env("KAZARI_ALLOW_HTTP") == "1" {
		return nil
	}
	return clix.Usagef("not sending the key to %s over plain http: use https, or pass --allow-http (KAZARI_ALLOW_HTTP=1)", rawURL)
}

func adminFromUserURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || !strings.HasPrefix(u.Host, "api.") {
		return ""
	}
	u.Host = "admin." + strings.TrimPrefix(u.Host, "api.")
	return u.String()
}

func (r *runner) userClient() (clix.UserAPI, error) {
	s, err := r.settings()
	if err != nil {
		return clix.UserAPI{}, err
	}
	if s.URL == "" {
		return clix.UserAPI{}, clix.Usagef("no API URL: run kazari login --url https://api.<base>, or set --url, KAZARI_URL or url in %s", r.configHint())
	}
	if s.Token == "" {
		return clix.UserAPI{}, clix.Usagef("no API token: run kazari login, or set --token, KAZARI_TOKEN or token in %s", r.configHint())
	}
	if err := r.checkScheme(s.URL, s.Token); err != nil {
		return clix.UserAPI{}, err
	}
	r.apiURL = s.URL
	return clix.UserAPI{Client: r.newClient(s.URL, s.Token, "", apiclient.Options{})}, nil
}

// adminClient prefers an explicit socket, then an explicit admin URL (with
// a token unless the command needs none), then a socket found on this host.
func (r *runner) adminClient(needToken bool) (clix.AdminAPI, error) {
	s, err := r.settings()
	if err != nil {
		return clix.AdminAPI{}, err
	}
	if s.AdminSocket != "" {
		return clix.AdminAPI{Client: r.socketClient(s.AdminSocket)}, nil
	}
	if s.AdminURL != "" && (s.AdminToken != "" || !needToken) {
		if err := r.checkScheme(s.AdminURL, s.AdminToken); err != nil {
			return clix.AdminAPI{}, err
		}
		return clix.AdminAPI{Client: r.newClient(s.AdminURL, s.AdminToken, "", apiclient.Options{Host: "admin"})}, nil
	}
	if socket := r.discoverSocket(); socket != "" {
		return clix.AdminAPI{Client: r.socketClient(socket)}, nil
	}
	if s.AdminURL == "" {
		return clix.AdminAPI{}, clix.Usagef("no admin API: run this on the server's host (as its user, as root, or with docker exec) to use the admin socket, " +
			"or set --admin-url (KAZARI_ADMIN_URL) and --admin-token (KAZARI_ADMIN_TOKEN)")
	}
	return clix.AdminAPI{}, clix.Usagef("no admin token: set --admin-token, KAZARI_ADMIN_TOKEN or admin_token in %s", r.configHint())
}

// serverConfig reads, unvalidated, the config of a server on this host:
// $KAZARI_CONFIG, else /etc/kazari/kazari.yaml, with kazari.env beside it when
// readable, under the environment's KAZARI_* variables. A kazari.env that does not
// parse is an error: read as absent, it would leave its keys unset without a word.
func (r *runner) serverConfig() (config.Config, error) {
	path := r.env("KAZARI_CONFIG")
	if path == "" {
		path = r.existingDefaultConfig()
	}
	lookup := r.lookupEnv
	if path != "" {
		dotenv, err := config.LoadEnvFile(filepath.Join(filepath.Dir(path), config.EnvFileName))
		if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, fs.ErrPermission) {
			return config.Config{}, err
		}
		if err == nil {
			env := lookup
			lookup = func(key string) (string, bool) {
				if v, ok := env(key); ok {
					return v, true
				}
				v, ok := dotenv[key]
				return v, ok
			}
		}
	}
	return config.Peek(path, lookup)
}

// discoverSocket finds the admin socket from serverConfig, else the --local preset's
// data directory; "" unless a socket file exists.
func (r *runner) discoverSocket() string {
	var candidates []string
	if cfg, err := r.serverConfig(); err == nil && cfg.DataDir != "" {
		candidates = append(candidates, cfg.AdminSocketPath())
	}
	candidates = append(candidates, config.Local().AdminSocketPath())
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if info, err := os.Stat(c); err == nil && info.Mode().Type() == fs.ModeSocket {
			return c
		}
	}
	return ""
}

// No token is needed on the socket.
func (r *runner) socketClient(path string) *apiclient.Client {
	return r.newClient("http://kazari", "", path, apiclient.Options{Host: "admin", Local: true})
}

func (r *runner) existingDefaultConfig() string {
	if r.defaultConfig == "" {
		return ""
	}
	if _, err := os.Stat(r.defaultConfig); err != nil {
		return ""
	}
	return r.defaultConfig
}

func (r *runner) configHint() string {
	if p, _ := r.configPath(); p != "" {
		return p
	}
	return "~/.config/kazari/config.yaml"
}

type VersionCmd struct{}

func (c *VersionCmd) Run(r *runner) error {
	info := buildinfo.Get()
	return r.Emit(info, func(w io.Writer) error {
		fmt.Fprintf(w, "kazari %s\n", info)
		return nil
	})
}

type HelpCmd struct {
	Command []string `arg:"" optional:"" help:"Command to show help for, such as admin users."`
}

func (c *HelpCmd) Run(k *kong.Kong) error {
	_, err := k.Parse(append(append([]string(nil), c.Command...), "--help"))
	return err
}
