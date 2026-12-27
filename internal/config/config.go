// Package config loads and validates Kazari's configuration from a YAML file
// with ${NAME} references, an optional .env file and KAZARI_* overrides. No
// other package reads settings from files or the environment.
package config

import (
	"encoding"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/backup"
	"github.com/PeterBooker/kazari/internal/bytesize"
	"github.com/PeterBooker/kazari/internal/certs"
	"github.com/PeterBooker/kazari/internal/fetch"
	"github.com/PeterBooker/kazari/internal/review"
	"github.com/PeterBooker/kazari/internal/telemetry"
	"github.com/PeterBooker/kazari/internal/units"
	"github.com/PeterBooker/kazari/internal/user"
	"github.com/PeterBooker/kazari/internal/views"
)

// serve.compression_cache as a percentage is capped at MaxCompressionShare
// (hundredths of a percent) and MaxCompressionCache; FallbackCompressionCache
// applies when the memory limit is unknown.
const (
	MaxCompressionShare      = 50 * 100
	MaxCompressionCache      = units.GiB
	FallbackCompressionCache = 64 * units.MiB
)

// CompressionCacheBytes resolves the setting against limit bytes of memory from source (0 when unknown); basis says how.
func (s Serve) CompressionCacheBytes(limit int64, source string) (n int64, basis string) {
	m := s.CompressionCache
	switch {
	case m.Share <= 0 && m.Size == 0:
		return 0, "off"
	case m.Share <= 0:
		return int64(m.Size), "serve.compression_cache"
	case limit <= 0:
		return int64(FallbackCompressionCache), "the memory limit is unknown"
	}
	n = m.Of(limit)
	basis = fmt.Sprintf("%s of %s %s", m, bytesize.Format(limit), source)
	if n > int64(MaxCompressionCache) {
		n = int64(MaxCompressionCache)
		basis += ", capped at " + bytesize.Format(n)
	}
	return n, basis
}

const DefaultCSP = "default-src 'self'; " +
	"script-src 'self' 'unsafe-inline' https://cdnjs.cloudflare.com https://cdn.jsdelivr.net https://unpkg.com; " +
	"style-src 'self' 'unsafe-inline' https://fonts.googleapis.com https://cdnjs.cloudflare.com https://cdn.jsdelivr.net https://unpkg.com; " +
	"font-src 'self' https://fonts.gstatic.com https://cdnjs.cloudflare.com https://cdn.jsdelivr.net https://unpkg.com; " +
	"img-src 'self' data: https:; " +
	"connect-src 'self'; " +
	"frame-ancestors 'none'"

const (
	APIHost   = "api"
	MCPHost   = "mcp"
	AdminHost = "admin"
)

func HostLabels() []string { return []string{APIHost, MCPHost, AdminHost} }

var defaultReservedSlugs = []string{
	APIHost, MCPHost, AdminHost, "www", "mail", "ns1", "ns2", "autoconfig", "autodiscover", "localhost",
}

// Kazari's configuration file. deploy/kazari.reference.yaml, generated from
// these types and their doc comments, lists every key with its default, except
// base_domain, which has none: replace art.example.com, a placeholder that
// fails validation. deploy/kazari.yaml is the short file an instance starts
// from.
//
// Secrets are never written here: ${NAME}, or ${NAME:-default}, is replaced
// by the environment variable NAME, from the process environment or a dotenv
// file (/etc/kazari/kazari.env under systemd, .env beside compose.yml or in
// the working directory, or the file named by --env-file or
// $KAZARI_ENV_FILE). A reference to an unset variable without a default is an
// error, unless NAME_FILE names a file that holds the value.
//
// Any key can also be overridden by an environment variable: KAZARI_ and the
// key's path, upper-cased with dots as underscores, so listen.proxy_mode is
// KAZARI_LISTEN_PROXY_MODE. Lists are comma-separated. kazari.env beside this
// file is read as if named with --env-file; without it, the .env in the
// working directory, which nobody named, fills ${NAME} references only and
// overrides no key. A secret also reads KAZARI_<KEY>_FILE, the path of a file
// that holds it.
//
// Sizes take B, KiB, MiB, GiB, TiB, KB, MB, GB or TB; durations are Go
// durations (15m, 336h) and may start with whole days (14d).
type Config struct {
	// Artifacts are served at <slug>.<base_domain>: lower-case, without scheme, port or trailing dot.
	BaseDomain string `yaml:"base_domain"`
	// Holds kazari.db, blobs/, uploads/, certmagic/, admin.sock and kazari.lock.
	DataDir string `yaml:"data_dir"`
	// https or http. kazari serve --local uses http with external_port 8080
	// (http://demo.kazari.localhost:8080/).
	ExternalScheme string `yaml:"external_scheme"`
	// 0, or the scheme's default port, leaves the port out of public URLs.
	ExternalPort int `yaml:"external_port"`

	Listen    Listen             `yaml:"listen"`
	TLS       TLS                `yaml:"tls"`
	Limits    Limits             `yaml:"limits"`
	Lifecycle artifact.Lifecycle `yaml:"lifecycle"`
	Serve     Serve              `yaml:"serve"`
	Fetch     fetch.Config       `yaml:"fetch"`
	Auth      Auth               `yaml:"auth"`
	Admin     Admin              `yaml:"admin"`
	Analytics views.Config       `yaml:"analytics"`
	Review    review.Config      `yaml:"review"`
	Audit     audit.Config       `yaml:"audit"`
	Backup    backup.Config      `yaml:"backup"`
	Log       Log                `yaml:"log"`
	Telemetry telemetry.Config   `yaml:"telemetry"`
}

type Listen struct {
	// host:port; ":443" is every address.
	HTTPS string `yaml:"https"`
	// Redirects to HTTPS, or is the only listener in proxy mode; "" disables it.
	HTTP string `yaml:"http"`
	// Plain HTTP on listen.http, trusting X-Forwarded-* from a TLS-terminating
	// proxy; then bind listen.http to the proxy's side, such as "127.0.0.1:8080".
	ProxyMode bool `yaml:"proxy_mode"`
	// In proxy mode, the one header the proxy sets to the client's address:
	// X-Real-IP, or X-Forwarded-For (its last entry). The other is ignored.
	ClientIPHeader string `yaml:"client_ip_header"`
	// With tls.dns_provider self: where the challenge is answered, on UDP
	// and TCP. ":53" binds every address, or each of the host's addresses when
	// another program, such as systemd-resolved, holds the port on one of them.
	DNS string `yaml:"dns"`
}

type TLS struct {
	// acme, files or self-signed.
	Mode string `yaml:"mode"`
	// Optional ACME account contact.
	Email string `yaml:"email"`
	// letsencrypt, letsencrypt-staging or an https ACME directory URL.
	CA string `yaml:"ca"`
	// A provider from https://kazari.io/docs/certificates/#providers, or self,
	// which answers the challenge on listen.dns behind the NS record
	// _acme-challenge.<base_domain> NS <base_domain>, with no token.
	DNSProvider string `yaml:"dns_provider"`
	// With mode files: the PEM certificate chain.
	CertFile string `yaml:"cert_file"`
	// With mode files: the PEM private key.
	KeyFile string `yaml:"key_file"`
	DNS     DNS    `yaml:"dns"`
}

// DNSConfig is what certs.NewDNSProvider builds tls.dns_provider from.
func (t TLS) DNSConfig() certs.DNSConfig {
	return certs.DNSConfig{
		Provider: t.DNSProvider,
		APIToken: t.DNS.APIToken,
		Endpoint: t.DNS.Endpoint,
		User:     t.DNS.User,
		ClientIP: t.DNS.ClientIP,
	}
}

// The DNS provider's credentials, for mode acme.
type DNS struct {
	// The provider's credential. route53 uses the AWS credential chain when
	// empty, or ACCESS_KEY_ID:SECRET_ACCESS_KEY; ovh takes
	// APPLICATION_KEY:APPLICATION_SECRET:CONSUMER_KEY; porkbun
	// API_KEY:SECRET_API_KEY; rfc2136 the TSIG key,
	// [ALGORITHM:]KEY_NAME:SECRET, hmac-sha256 when the algorithm is left out.
	APIToken string `yaml:"api_token" secret:"true"`
	// ovh: ovh-eu (when empty), ovh-ca or ovh-us. rfc2136: the server that
	// accepts updates, as host or host:port (port 53 when left out).
	Endpoint string `yaml:"endpoint"`
	// namecheap: the API user.
	User string `yaml:"user"`
	// namecheap: the allow-listed IP; discovered when empty.
	ClientIP string `yaml:"client_ip"`
}

type Limits struct {
	MaxVersionBytes    units.Bytes `yaml:"max_version_bytes"`
	MaxFileBytes       units.Bytes `yaml:"max_file_bytes"`
	MaxFiles           int         `yaml:"max_files"`
	MetadataMaxPairs   int         `yaml:"metadata_max_pairs"`
	WriteRatePerMinute int         `yaml:"write_rate_per_minute"`
	DefaultUserQuota   units.Bytes `yaml:"default_user_quota"`
	// Quoted in tool descriptions as the point to switch to an upload.
	InlineGuidanceBytes units.Bytes `yaml:"inline_guidance_bytes"`
	// Per upload_chunk call, after base64 decoding.
	MaxChunkBytes units.Bytes    `yaml:"max_chunk_bytes"`
	UploadTTL     units.Duration `yaml:"upload_ttl"`
	// Per user.
	MaxOpenUploads int `yaml:"max_open_uploads"`
}

type Serve struct {
	// "" sends none. frame-ancestors 'none' also keeps the MCP preview app to
	// links; list an MCP host's app origins there to let it embed pages
	// (docs/mcp.md, Preview app).
	CSP string `yaml:"csp"`
	// kazari.csp metadata adds sources to csp for that artifact.
	AllowCSPOverride bool `yaml:"allow_csp_override"`
	// kazari.frame_ancestors metadata names the sites that may frame that artifact.
	AllowEmbedding bool `yaml:"allow_embedding"`
	// A list replaces this one; api, mcp and admin, Kazari's own hosts, stay
	// reserved either way.
	ReservedSlugs []string `yaml:"reserved_slugs"`
	// Visibility of artifacts created without one: public, unlisted, members or
	// private. members pages open only for people who sign in to this instance
	// (or hold a share link); members is the safer default for an internal
	// instance. private pages open only for their owner and admins.
	DefaultVisibility string `yaml:"default_visibility"`
	// The longest a share link may stay valid.
	ShareLinkMaxTTL units.Duration `yaml:"share_link_max_ttl"`
	// Memory for text files kept compressed, from 1 KiB to 4 MiB each, the least
	// recently sent pushed out first: a size (64MiB), or a share of the memory
	// the server may use (its cgroup limit, Go's limit or the machine's memory,
	// whichever is lowest), from above 0% to 50% and at most 1GiB; 0 sends every
	// file as stored. The start log shows what it comes to.
	CompressionCache units.Memory `yaml:"compression_cache"`
	// Requests a minute one client address may make to artifact pages, each file
	// of a page being one, with a burst of the same size; 0 sets no limit. Behind
	// a proxy or CDN the address is the one it reports.
	RequestsPerMinute int `yaml:"requests_per_minute"`
}

type Auth struct {
	// shared or owner.
	WritePolicy string `yaml:"write_policy"`
	// Optional; on this host the admin socket needs none.
	AdminToken string           `yaml:"admin_token" secret:"true"`
	Tokens     Tokens           `yaml:"tokens"`
	Local      user.LocalConfig `yaml:"local"`
	// Nil when auth.oidc is absent: people sign in with a built-in account,
	// or with an API key when auth.local is off.
	OIDC *OIDC `yaml:"oidc"`
}

// How long credentials live. An MCP client's connection lapses when it is not
// refreshed for refresh_ttl, so keep that above the longest pause of a
// scheduled agent.
type Tokens struct {
	// An OAuth access token.
	AccessTTL units.Duration `yaml:"access_ttl"`
	// An OAuth refresh token, renewed on every use.
	RefreshTTL units.Duration `yaml:"refresh_ttl"`
	// How long a rotated refresh token is accepted once more; 0 never.
	RefreshReuseWindow units.Duration `yaml:"refresh_reuse_window"`
	// The longest an API key may live; 0 allows keys without an expiry.
	MaxKeyTTL units.Duration `yaml:"max_key_ttl"`
}

// Sign-in through the organisation's OpenID Connect provider, in place of the
// built-in accounts. Register https://mcp.<base_domain>/oauth/callback as the
// redirect URI; it serves MCP clients and people opening members pages alike.
type OIDC struct {
	// Such as https://accounts.google.com.
	Issuer       string `yaml:"issuer"`
	ClientID     string `yaml:"client_id"`
	ClientSecret string `yaml:"client_secret" secret:"true"`
	// Verified email domains that may sign in.
	AllowedDomains []string `yaml:"allowed_domains"`
	// Create a member on first sign-in from an allowed domain; on by default.
	AutoProvision bool `yaml:"auto_provision"`
	// Provisioned as admins on first sign-in, whatever allowed_domains says;
	// existing admins link by email only when listed.
	AdminEmails []string `yaml:"admin_emails"`
	// How long after the last renewal each person's sign-in is renewed with the
	// provider, such as 24h; those it refuses are cut off. 0 turns the check off,
	// and sign-in asks for no refresh tokens.
	CheckInterval units.Duration `yaml:"check_interval"`
	// Encrypts the refresh tokens the check keeps: required with check_interval,
	// at least 32 characters.
	TokenKey string `yaml:"token_key" secret:"true"`
}

const MinOIDCTokenKeyLen = 32

// MinOIDCCheckInterval: every run is a request to the provider for each person.
const MinOIDCCheckInterval = hour

func (o *OIDC) applyDefaults() {
	o.AutoProvision = true
}

type Admin struct {
	// Such as "127.0.0.1:9443": serve the admin host here only, not publicly.
	Listen string `yaml:"listen"`
	// Unix socket that serves the admin API to this host without a token;
	// relative to data_dir unless absolute, "" disables it.
	Socket string `yaml:"socket"`
	// Serve the dashboard at the root of the admin host.
	Dashboard bool `yaml:"dashboard"`
	// The address a browser reaches the admin host at; "" is
	// https://admin.<base_domain>, or none with listen set. Required for the
	// dashboard when listen is set, such as http://localhost:9443 through an
	// SSH tunnel; plain http is accepted for localhost and loopback addresses
	// only.
	PublicURL string `yaml:"public_url"`
	// Ask GitHub once a day for the newest release.
	UpdateCheck bool `yaml:"update_check"`
}

const DefaultAdminSocket = "admin.sock"

type Log struct {
	// debug, info, warn or error.
	Level string `yaml:"level"`
	// text or json.
	Format string `yaml:"format"`
}

const (
	second = time.Second
	minute = time.Minute
	hour   = time.Hour
	day    = 24 * time.Hour
)

// DefaultDataDir matches the systemd unit's StateDirectory and the image's data volume.
const DefaultDataDir = "/var/lib/kazari"

// Default leaves BaseDomain empty; it must be set.
func Default() Config {
	return Config{
		DataDir:        DefaultDataDir,
		ExternalScheme: "https",
		Listen: Listen{
			HTTPS:          ":443",
			HTTP:           ":80",
			ClientIPHeader: "X-Real-IP",
			DNS:            ":53",
		},
		TLS: TLS{
			Mode:        "acme",
			CA:          "letsencrypt",
			DNSProvider: "cloudflare",
		},
		Limits: Limits{
			MaxVersionBytes:     50 * units.MiB,
			MaxFileBytes:        25 * units.MiB,
			MaxFiles:            2000,
			MetadataMaxPairs:    64,
			WriteRatePerMinute:  60,
			DefaultUserQuota:    2 * units.GiB,
			InlineGuidanceBytes: 2 * units.MiB,
			MaxChunkBytes:       4 * units.MiB,
			UploadTTL:           units.Duration(1 * hour),
			MaxOpenUploads:      5,
		},
		Lifecycle: artifact.DefaultLifecycle(),
		Serve: Serve{
			CSP:               DefaultCSP,
			AllowCSPOverride:  true,
			ReservedSlugs:     slices.Clone(defaultReservedSlugs),
			DefaultVisibility: "public",
			ShareLinkMaxTTL:   units.Duration(90 * day),
			CompressionCache:  units.Memory{Share: 5 * 100},
		},
		Fetch: fetch.DefaultConfig(),
		Auth: Auth{
			WritePolicy: "shared",
			Tokens: Tokens{
				AccessTTL:          units.Duration(1 * hour),
				RefreshTTL:         units.Duration(90 * day),
				RefreshReuseWindow: units.Duration(30 * second),
			},
			Local: user.DefaultLocalConfig(),
		},
		Admin: Admin{
			Socket:      DefaultAdminSocket,
			Dashboard:   true,
			UpdateCheck: true,
		},
		Analytics: views.DefaultConfig(),
		Review:    review.DefaultConfig(),
		Audit:     audit.DefaultConfig(),
		Backup:    backup.DefaultConfig(),
		Log: Log{
			Level:  "info",
			Format: "text",
		},
		Telemetry: telemetry.DefaultConfig(),
	}
}

// Local is the preset of kazari serve --local; browsers resolve kazari.localhost to this machine.
func Local() Config {
	c := Default()
	// Not bare localhost: passkeys need a registrable domain that the apex and sign-in host share.
	c.BaseDomain = "kazari.localhost"
	c.DataDir = "./.data"
	c.ExternalScheme = "http"
	c.ExternalPort = 8080
	c.Listen = Listen{HTTP: "127.0.0.1:8080", ProxyMode: true, ClientIPHeader: c.Listen.ClientIPHeader}
	c.TLS.Mode = "self-signed"
	c.Log.Level = "debug"
	c.Backup.MaxAge = 0
	return c
}

const DefaultEnvFile = ".env"

// EnvFileName is the dotenv file beside a configuration file; the systemd unit names it as its EnvironmentFile.
const EnvFileName = "kazari.env"

// Load is LoadWith over the process environment and a dotenv file: envFile
// (must exist), else EnvFileName beside path, else DefaultEnvFile, if they
// exist. Beside a config file an unnamed DefaultEnvFile feeds ${NAME} only: a
// KAZARI_* override from it could send a secret to another destination. The
// Origin is filled as far as loading got, also on error.
func Load(path, envFile string) (Config, Origin, error) {
	origin := Origin{File: path}
	dot, err := findDotenv(path, envFile, &origin)
	if err != nil {
		return Config{}, origin, err
	}
	used := map[string]bool{}
	refs := func(key string) (string, bool) {
		used[key] = true
		return dot.lookup(key)
	}
	overrides := dot.lookup
	if path != "" && !dot.named {
		overrides = os.LookupEnv
	}
	cfg, err := load(Default(), path, refs, overrides, dot.where, &origin)
	if path != "" && !dot.named {
		for _, k := range slices.Sorted(maps.Keys(dot.vars)) {
			if _, set := os.LookupEnv(k); strings.HasPrefix(k, envPrefix+"_") && !used[k] && !set {
				origin.Ignored = append(origin.Ignored, k)
			}
		}
	}
	if err != nil {
		return Config{}, origin, err
	}
	cfg, err = validated(cfg, origin)
	return cfg, origin, err
}

type dotenv struct {
	file  string
	named bool // named by the caller or found beside the config file
	vars  map[string]string
}

func (d dotenv) lookup(key string) (string, bool) {
	if v, ok := os.LookupEnv(key); ok {
		return v, true
	}
	v, ok := d.vars[key]
	return v, ok
}

func (d dotenv) where(key string) string {
	if _, ok := os.LookupEnv(key); ok {
		return ""
	}
	if _, ok := d.vars[key]; ok {
		return d.file
	}
	return ""
}

func findDotenv(path, envFile string, origin *Origin) (dotenv, error) {
	if envFile != "" {
		vars, err := LoadEnvFile(envFile)
		if err != nil {
			return dotenv{}, err
		}
		origin.EnvFiles = append(origin.EnvFiles, envFile)
		return dotenv{file: envFile, named: true, vars: vars}, nil
	}
	if path != "" {
		beside := filepath.Join(filepath.Dir(path), EnvFileName)
		vars, err := LoadEnvFile(beside)
		switch {
		case err == nil:
			origin.EnvFiles = append(origin.EnvFiles, beside)
			return dotenv{file: beside, named: true, vars: vars}, nil
		case errors.Is(err, fs.ErrPermission):
			// Under systemd the service has the variables from EnvironmentFile but cannot read the file.
			origin.Unreadable = beside + ": permission denied"
		case !errors.Is(err, fs.ErrNotExist):
			return dotenv{}, err
		}
	}
	vars, err := LoadEnvFile(DefaultEnvFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return dotenv{}, nil
	case err != nil:
		return dotenv{}, err
	}
	label := DefaultEnvFile
	if path != "" {
		label += " (references only)"
	}
	origin.EnvFiles = append(origin.EnvFiles, label)
	return dotenv{file: DefaultEnvFile, named: path == "", vars: vars}, nil
}

// LoadLocal is Load for the Local preset; external_port follows listen.http's port unless set.
func LoadLocal(envFile string) (Config, Origin, error) {
	origin := Origin{Preset: "--local"}
	dot, err := findDotenv("", envFile, &origin)
	if err != nil {
		return Config{}, origin, err
	}
	return loadLocal(dot.lookup, dot.where, origin)
}

func LoadLocalWith(lookup func(key string) (string, bool)) (Config, error) {
	cfg, _, err := loadLocal(lookup, nil, Origin{Preset: "--local"})
	return cfg, err
}

func loadLocal(lookup func(string) (string, bool), where func(string) string, origin Origin) (Config, Origin, error) {
	cfg, err := load(Local(), "", lookup, lookup, where, &origin)
	if err != nil {
		return Config{}, origin, err
	}
	if _, set := origin.Keys["external_port"]; !set {
		if _, port, err := net.SplitHostPort(cfg.Listen.HTTP); err == nil {
			if n, err := strconv.Atoi(port); err == nil && n > 0 {
				cfg.ExternalPort = n
			}
		}
	}
	cfg, err = validated(cfg, origin)
	return cfg, origin, err
}

// LoadWith applies Default, the YAML file at path (skipped when empty; a
// missing file satisfies fs.ErrNotExist; unknown keys are errors), the
// KAZARI_<PATH> overrides (a non-empty KAZARI_AUTH_OIDC_* enables auth.oidc),
// then Validate. lookup resolves both ${NAME} references and overrides.
func LoadWith(path string, lookup func(key string) (string, bool)) (Config, error) {
	return LoadWithBase(Default(), path, lookup)
}

func LoadWithBase(base Config, path string, lookup func(key string) (string, bool)) (Config, error) {
	origin := Origin{File: path}
	cfg, err := load(base, path, lookup, lookup, nil, &origin)
	if err != nil {
		return Config{}, err
	}
	return validated(cfg, origin)
}

// LoadData is LoadWith over a document in memory, which name stands for in errors.
func LoadData(data []byte, name string, lookup func(key string) (string, bool)) (Config, error) {
	cfg := Default()
	if err := decodeData(data, name, &cfg, lookup, map[string]int{}); err != nil {
		return Config{}, err
	}
	if err := applyEnv(&cfg, lookup, map[string]string{}); err != nil {
		return Config{}, fmt.Errorf("config: environment: %w", err)
	}
	return validated(cfg, Origin{File: name})
}

func validated(cfg Config, origin Origin) (Config, error) {
	err := cfg.Validate()
	if err == nil {
		return cfg, nil
	}
	if cfg.Auth.OIDC != nil && strings.Contains(err.Error(), "auth.oidc.") {
		if _, ok := origin.Keys["auth.oidc"]; ok {
			err = errors.Join(err, fmt.Errorf("auth.oidc: on because of %s; remove that to sign in with built-in accounts",
				origin.Describe("auth.oidc")))
		}
	}
	return Config{}, fmt.Errorf("config: invalid:\n%w", err)
}

// Peek is LoadWith without Validate, for a client to find the data directory and admin socket.
// A ${NAME} the client lacks (a secret only the service reads) expands to "".
func Peek(path string, lookup func(key string) (string, bool)) (Config, error) {
	cfg := Default()
	if path != "" {
		lenient := func(key string) (string, bool) {
			if v, ok := lookup(key); ok {
				return v, true
			}
			return "", true
		}
		if err := decodeFile(path, &cfg, lenient, map[string]int{}); err != nil {
			return Config{}, err
		}
	}
	if err := applyEnv(&cfg, lookup, map[string]string{}); err != nil {
		return Config{}, fmt.Errorf("config: environment: %w", err)
	}
	return cfg, nil
}

// load resolves references through refs and overrides through overrides; where may be nil.
func load(base Config, path string, refs, overrides func(key string) (string, bool), where func(string) string, origin *Origin) (Config, error) {
	cfg := base
	lines := map[string]int{}
	if path != "" {
		if err := decodeFile(path, &cfg, refs, lines); err != nil {
			return Config{}, err
		}
	}
	envs := map[string]string{}
	if err := applyEnv(&cfg, overrides, envs); err != nil {
		return Config{}, fmt.Errorf("config: environment: %w", err)
	}
	origin.Keys = make(map[string]Source, len(lines)+len(envs))
	for k, line := range lines {
		origin.Keys[k] = Source{Line: line}
	}
	for k, name := range envs {
		s := origin.Keys[k]
		s.Env = name
		if where != nil {
			s.EnvFile = where(name)
		}
		origin.Keys[k] = s
	}
	return cfg, nil
}

// decodeFile decodes key by key, so every error names its line and key and none stops the others.
func decodeFile(path string, cfg *Config, lookup func(string) (string, bool), lines map[string]int) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	return decodeData(data, path, cfg, lookup, lines)
}

func decodeData(data []byte, path string, cfg *Config, lookup func(string) (string, bool), lines map[string]int) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("config: %s: %w", path, err)
	}
	if doc.Kind == 0 {
		return nil // empty, or nothing but comments
	}
	keysErr := checkKeys(&doc, path)
	expandErr := expandNode(&doc, path, lookup)
	d := decoder{path: path, lines: lines}
	d.decode(&doc, reflect.ValueOf(cfg).Elem(), "")
	return errors.Join(keysErr, expandErr, errors.Join(d.errs...))
}

type decoder struct {
	path  string
	lines map[string]int
	errs  []error
}

func (d *decoder) fail(n *yaml.Node, key, msg string) {
	d.errs = append(d.errs, fmt.Errorf("config: %s: line %d: %s: %s", d.path, n.Line, key, msg))
}

func (d *decoder) decode(n *yaml.Node, v reflect.Value, key string) {
	if n.Kind == yaml.DocumentNode {
		for _, c := range n.Content {
			d.decode(c, v, key)
		}
		return
	}
	if n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	t := v.Type()
	switch {
	case t.Kind() == reflect.Pointer && t.Elem().Kind() == reflect.Struct:
		if isNull(n) {
			v.SetZero()
			return
		}
		if v.IsNil() {
			p := reflect.New(t.Elem())
			if def, ok := p.Interface().(interface{ applyDefaults() }); ok {
				def.applyDefaults()
			}
			v.Set(p)
		}
		d.lines[key] = n.Line
		d.decode(n, v.Elem(), key)
	case t.Kind() == reflect.Struct && !isTextUnmarshaler(v):
		if isNull(n) {
			return
		}
		if n.Kind != yaml.MappingNode {
			what := key
			if what == "" {
				what = "the file"
			}
			d.fail(n, what, "want a mapping of keys, got "+describeNode(n))
			return
		}
		d.mapping(n, v, key, map[*yaml.Node]bool{})
	default:
		if err := decodeValue(n, v); err != nil {
			d.fail(n, key, describeDecodeError(err, n, t))
			return
		}
		d.lines[key] = n.Line
	}
}

// decodeValue lets a map that also reads from text, for its environment
// variable (telemetry.Headers), be written in YAML as a mapping: yaml gives a
// TextUnmarshaler scalars only.
func decodeValue(n *yaml.Node, v reflect.Value) error {
	t := v.Type()
	if n.Kind == yaml.ScalarNode || t.Kind() != reflect.Map || !isTextUnmarshaler(v) {
		return n.Decode(v.Addr().Interface())
	}
	p := reflect.New(reflect.MapOf(t.Key(), t.Elem()))
	if err := n.Decode(p.Interface()); err != nil {
		return err
	}
	v.Set(p.Elem().Convert(t))
	return nil
}

// mapping applies merged mappings first, so its own keys win. checkKeys handles unknown keys.
func (d *decoder) mapping(n *yaml.Node, v reflect.Value, key string, merged map[*yaml.Node]bool) {
	fields := map[string]int{}
	for i := range v.NumField() {
		if name := keyName(v.Type().Field(i)); name != "" {
			fields[name] = i
		}
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].ShortTag() != "!!merge" {
			continue
		}
		m := n.Content[i+1]
		targets := []*yaml.Node{m}
		if m.Kind == yaml.SequenceNode {
			targets = m.Content
		}
		for _, t := range targets {
			if t.Kind == yaml.AliasNode && t.Alias != nil {
				t = t.Alias
			}
			if t.Kind == yaml.MappingNode && !merged[t] {
				merged[t] = true
				d.mapping(t, v, key, merged)
			}
		}
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i]
		if k.ShortTag() == "!!merge" {
			continue
		}
		idx, ok := fields[k.Value]
		if !ok {
			continue
		}
		path := k.Value
		if key != "" {
			path = key + "." + k.Value
		}
		d.decode(n.Content[i+1], v.Field(idx), path)
		if _, set := d.lines[path]; set {
			d.lines[path] = k.Line // the key's, for a value on the lines below it
		}
	}
}

func isNull(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null"
}

func describeDecodeError(err error, n *yaml.Node, t reflect.Type) string {
	var le *yaml.LoadErrors
	if !errors.As(err, &le) {
		return err.Error()
	}
	// A scalar that the type reads itself failed for a reason the type's own error gives best.
	readsText := n.Kind == yaml.ScalarNode && reflect.PointerTo(t).Implements(reflect.TypeFor[encoding.TextUnmarshaler]())
	if want := describeType(t); want != "" && !sameShape(n, t) && !readsText {
		return "want " + want + ", got " + describeNode(n)
	}
	var msgs []string
	for _, e := range le.Errors {
		if !slices.Contains(msgs, e.Message) {
			msgs = append(msgs, e.Message)
		}
	}
	return strings.Join(msgs, "; ")
}

func sameShape(n *yaml.Node, t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Slice:
		return n.Kind == yaml.SequenceNode
	case reflect.Map:
		return n.Kind == yaml.MappingNode
	}
	return false
}

func describeType(t reflect.Type) string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t {
	case reflect.TypeFor[units.Bytes]():
		return "a size such as 50MiB"
	case reflect.TypeFor[units.Duration]():
		return "a duration such as 90s, 15m or 14d"
	}
	switch t.Kind() {
	case reflect.String:
		return "a string"
	case reflect.Bool:
		return "true or false"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return "a whole number"
	case reflect.Float32, reflect.Float64:
		return "a number"
	case reflect.Slice:
		return "a list"
	case reflect.Map:
		return "a mapping"
	}
	return ""
}

func describeNode(n *yaml.Node) string {
	switch n.Kind {
	case yaml.SequenceNode:
		return "a list"
	case yaml.MappingNode:
		return "a mapping"
	}
	return strconv.Quote(n.Value)
}

func (c Config) DBPath() string { return filepath.Join(c.DataDir, "kazari.db") }

func (c Config) BlobDir() string { return filepath.Join(c.DataDir, "blobs") }

func (c Config) UploadDir() string { return filepath.Join(c.DataDir, "uploads") }

func (c Config) CertStorageDir() string { return filepath.Join(c.DataDir, "certmagic") }

func (c Config) AdminSocketPath() string {
	if c.Admin.Socket == "" || filepath.IsAbs(c.Admin.Socket) {
		return c.Admin.Socket
	}
	return filepath.Join(c.DataDir, c.Admin.Socket)
}

func (c Config) Host(sub string) string {
	if sub == "" {
		return c.BaseDomain
	}
	return sub + "." + c.BaseDomain
}

// ExternalURL ends in "/".
func (c Config) ExternalURL(sub string) string {
	scheme := c.ExternalScheme
	if scheme == "" {
		scheme = "https"
	}
	host := c.Host(sub)
	port := c.ExternalPort
	if port != 0 && !(scheme == "https" && port == 443) && !(scheme == "http" && port == 80) {
		host += ":" + strconv.Itoa(port)
	}
	return scheme + "://" + host + "/"
}

// LocalAccounts: auth.local.enabled, which without a value is on exactly when no identity provider is configured.
func (c Config) LocalAccounts() bool { return c.Auth.Local.On(c.Auth.OIDC != nil) }

// AdminURL has no trailing slash. It is "" when admin.listen moves the host off
// the public listener and admin.public_url does not say where to.
func (c Config) AdminURL() string {
	if c.Admin.PublicURL != "" {
		return strings.TrimSuffix(c.Admin.PublicURL, "/")
	}
	if c.Admin.Listen != "" {
		return ""
	}
	return strings.TrimSuffix(c.ExternalURL(AdminHost), "/")
}

// DashboardEnabled also checks the address with CheckAdminURL: the default one under external_scheme http was never validated.
func (c Config) DashboardEnabled() bool {
	return c.Admin.Dashboard && c.AdminURL() != "" && CheckAdminURL(c.AdminURL()) == nil
}

func (c Config) SlogLevel() slog.Level { return ParseLevel(c.Log.Level) }

// ParseLevel returns info when level is unrecognised.
func ParseLevel(level string) slog.Level {
	switch level {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// Logger with journal set prefixes each line with its syslog priority.
func (c Config) Logger(w io.Writer, journal bool) *slog.Logger {
	opts := &slog.HandlerOptions{Level: c.SlogLevel()}
	handler := func(w io.Writer) slog.Handler {
		if c.Log.Format == "json" {
			return slog.NewJSONHandler(w, opts)
		}
		return slog.NewTextHandler(w, opts)
	}
	if journal {
		return slog.New(newPriorityHandler(w, handler))
	}
	return slog.New(handler(w))
}

// Redacted returns a JSON-friendly map keyed like the YAML file, with set secrets as "***".
func (c Config) Redacted() map[string]any {
	m := redactStruct(reflect.ValueOf(c))
	// The key may be unset to follow auth.oidc; report the effective value.
	if auth, ok := m["auth"].(map[string]any); ok {
		if local, ok := auth["local"].(map[string]any); ok {
			local["enabled"] = c.LocalAccounts()
		}
	}
	return m
}

func redactStruct(v reflect.Value) map[string]any {
	t := v.Type()
	m := make(map[string]any, t.NumField())
	for i := range t.NumField() {
		f := t.Field(i)
		name := keyName(f)
		if name == "" {
			continue
		}
		m[name] = redactValue(v.Field(i), f.Tag.Get("secret") == "true")
	}
	return m
}

func redactValue(v reflect.Value, secret bool) any {
	// Before the Stringer check, so a secret with a String method never prints.
	if secret {
		return redactSecret(v)
	}
	if s, ok := v.Interface().(fmt.Stringer); ok {
		return s.String()
	}
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return nil
		}
		return redactValue(v.Elem(), secret)
	case reflect.Struct:
		return redactStruct(v)
	case reflect.Slice:
		out := make([]any, v.Len())
		for i := range v.Len() {
			out[i] = redactValue(v.Index(i), secret)
		}
		return out
	case reflect.String:
		return v.String()
	default:
		return v.Interface()
	}
}

// redactSecret keeps map keys (header names) and whether a value is set.
func redactSecret(v reflect.Value) any {
	switch {
	case v.Kind() == reflect.Map:
		out := make(map[string]any, v.Len())
		for _, k := range v.MapKeys() {
			out[fmt.Sprint(k.Interface())] = "***"
		}
		return out
	case v.IsZero():
		return ""
	default:
		return "***"
	}
}

func keyName(f reflect.StructField) string {
	if !f.IsExported() {
		return ""
	}
	name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
	if name == "-" || name == "" {
		return ""
	}
	return name
}
