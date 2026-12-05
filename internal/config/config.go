// Package config loads and validates Kazari's configuration from a YAML file
// with ${NAME} references, an optional .env file and KAZARI_* overrides. No
// other package reads settings from files or the environment.
package config

import (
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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/PeterBooker/kazari/internal/bytesize"
	"github.com/PeterBooker/kazari/internal/units"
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

// The yaml tags also name the KAZARI_* overrides; secret:"true" fields are redacted.
type Config struct {
	// Lower-case, without scheme, port or trailing dot.
	BaseDomain     string `yaml:"base_domain"`
	DataDir        string `yaml:"data_dir"`
	ExternalScheme string `yaml:"external_scheme"`
	// 0 or the scheme's default port is left out of public URLs.
	ExternalPort int `yaml:"external_port"`

	Listen    Listen    `yaml:"listen"`
	TLS       TLS       `yaml:"tls"`
	Limits    Limits    `yaml:"limits"`
	Lifecycle Lifecycle `yaml:"lifecycle"`
	Serve     Serve     `yaml:"serve"`
	Fetch     Fetch     `yaml:"fetch"`
	Auth      Auth      `yaml:"auth"`
	Admin     Admin     `yaml:"admin"`
	Analytics Analytics `yaml:"analytics"`
	Review    Review    `yaml:"review"`
	Log       Log       `yaml:"log"`
	Telemetry Telemetry `yaml:"telemetry"`
}

type Listen struct {
	HTTPS string `yaml:"https"`
	// Redirects to HTTPS, or is the only listener in proxy mode; empty
	// disables the redirect.
	HTTP string `yaml:"http"`
	// Plain HTTP only, trusting X-Forwarded-* from a TLS-terminating proxy.
	ProxyMode bool `yaml:"proxy_mode"`
	// In proxy mode, the one header the proxy sets to the client's address:
	// X-Real-IP or X-Forwarded-For (its last entry).
	ClientIPHeader string `yaml:"client_ip_header"`
}

type TLS struct {
	Mode        string `yaml:"mode"`
	Email       string `yaml:"email"`
	CA          string `yaml:"ca"`
	DNSProvider string `yaml:"dns_provider"`
	CertFile    string `yaml:"cert_file"`
	KeyFile     string `yaml:"key_file"`
	DNS         DNS    `yaml:"dns"`
}

// DNS credentials; which keys a provider reads is documented with certs.NewDNSProvider.
type DNS struct {
	// Unused for route53, which reads the AWS credential chain.
	APIToken string `yaml:"api_token" secret:"true"`
	// ovh: the API endpoint, ovh-eu by default.
	Endpoint string `yaml:"endpoint"`
	// namecheap: the API user.
	User string `yaml:"user"`
	// namecheap: the allow-listed client IP; discovered when empty.
	ClientIP string `yaml:"client_ip"`
}

type Limits struct {
	MaxVersionBytes     units.Bytes    `yaml:"max_version_bytes"`
	MaxFileBytes        units.Bytes    `yaml:"max_file_bytes"`
	MaxFiles            int            `yaml:"max_files"`
	MetadataMaxPairs    int            `yaml:"metadata_max_pairs"`
	WriteRatePerMinute  int            `yaml:"write_rate_per_minute"`
	DefaultUserQuota    units.Bytes    `yaml:"default_user_quota"`
	InlineGuidanceBytes units.Bytes    `yaml:"inline_guidance_bytes"`
	MaxChunkBytes       units.Bytes    `yaml:"max_chunk_bytes"`
	UploadTTL           units.Duration `yaml:"upload_ttl"`
	MaxOpenUploads      int            `yaml:"max_open_uploads"`
}

type Lifecycle struct {
	DefaultGrace  units.Duration `yaml:"default_grace"`
	Retention     units.Duration `yaml:"retention"`
	Tombstone     units.Duration `yaml:"tombstone"`
	SweepInterval units.Duration `yaml:"sweep_interval"`
	GCInterval    units.Duration `yaml:"gc_interval"`
	// KeepVersions counts newest versions kept besides the published and newer staged ones;
	// an artifact's kazari.keep_versions overrides it, 0 keeps all.
	KeepVersions int `yaml:"keep_versions"`
}

type Serve struct {
	CSP              string `yaml:"csp"` // empty sends none
	AllowCSPOverride bool   `yaml:"allow_csp_override"`
	// AllowEmbedding honours an artifact's kazari.frame_ancestors metadata.
	AllowEmbedding    bool           `yaml:"allow_embedding"`
	ReservedSlugs     []string       `yaml:"reserved_slugs"`
	DefaultVisibility string         `yaml:"default_visibility"`
	ShareLinkMaxTTL   units.Duration `yaml:"share_link_max_ttl"`
	// CompressionCache is a size or a share of the memory limit; 0 turns compression off.
	CompressionCache units.Memory `yaml:"compression_cache"`
}

type Fetch struct {
	Enabled bool `yaml:"enabled"`
	// Timeout bounds one request, Budget one whole import.
	Timeout units.Duration `yaml:"timeout"`
	Budget  units.Duration `yaml:"budget"`
}

type Auth struct {
	WritePolicy string    `yaml:"write_policy"`
	AdminToken  string    `yaml:"admin_token" secret:"true"`
	Tokens      Tokens    `yaml:"tokens"`
	Local       LocalAuth `yaml:"local"`
	// Nil when auth.oidc is absent: people sign in with a built-in account,
	// or with an API key when auth.local is off.
	OIDC *OIDC `yaml:"oidc"`
}

type LocalAuth struct {
	// Nil follows auth.oidc: on without a provider, off with one.
	Enabled           *bool          `yaml:"enabled"`
	MinPasswordLength int            `yaml:"min_password_length"`
	InviteTTL         units.Duration `yaml:"invite_ttl"`
	ResetTTL          units.Duration `yaml:"reset_ttl"`
}

// Bounds of auth.local.min_password_length; MaxPasswordLength is also the longest password accepted.
const (
	MinPasswordLength = 8
	MaxPasswordLength = 256
)

type Tokens struct {
	AccessTTL  units.Duration `yaml:"access_ttl"`
	RefreshTTL units.Duration `yaml:"refresh_ttl"`
	// How long a rotated refresh token is accepted once more; 0 never.
	RefreshReuseWindow units.Duration `yaml:"refresh_reuse_window"`
	// The longest an API key may live; 0 allows no expiry.
	MaxKeyTTL units.Duration `yaml:"max_key_ttl"`
}

type OIDC struct {
	Issuer         string   `yaml:"issuer"`
	ClientID       string   `yaml:"client_id"`
	ClientSecret   string   `yaml:"client_secret" secret:"true"`
	AllowedDomains []string `yaml:"allowed_domains"`
	AutoProvision  bool     `yaml:"auto_provision"` // true by default once auth.oidc is present
	AdminEmails    []string `yaml:"admin_emails"`
	// CheckInterval is how often each person's sign-in is renewed with the provider; 0 turns the check off and sign-in asks for no refresh tokens.
	CheckInterval units.Duration `yaml:"check_interval"`
	// TokenKey encrypts the stored refresh tokens; required with CheckInterval.
	TokenKey string `yaml:"token_key" secret:"true"`
}

const MinOIDCTokenKeyLen = 32

// MinOIDCCheckInterval: every run is a request to the provider for each person.
const MinOIDCCheckInterval = hour

func (o *OIDC) applyDefaults() {
	o.AutoProvision = true
}

type Admin struct {
	Listen string `yaml:"listen"`
	// Unix socket serving the admin API without a token, relative to data_dir unless absolute; empty disables it.
	Socket    string `yaml:"socket"`
	Dashboard bool   `yaml:"dashboard"`
	// Empty means https://admin.<base_domain>, or none with admin.listen set.
	PublicURL   string `yaml:"public_url"`
	UpdateCheck bool   `yaml:"update_check"`
}

type Analytics struct {
	Enabled   bool           `yaml:"enabled"`
	Readers   bool           `yaml:"readers"`
	Retention units.Duration `yaml:"retention"`
}

type Review struct {
	// Off removes the comment layer, routes, tools and events.
	Enabled bool `yaml:"enabled"`
	// Resolved threads do not count.
	MaxOpenThreads      int            `yaml:"max_open_threads"`
	MaxComments         int            `yaml:"max_comments"`
	MaxBody             units.Bytes    `yaml:"max_body"`
	GuestCommentsPerDay int            `yaml:"guest_comments_per_day"`
	ClaimTTL            units.Duration `yaml:"claim_ttl"`
}

const MinAnalyticsRetention = units.Duration(day)

const DefaultAdminSocket = "admin.sock"

type Log struct {
	Level  string `yaml:"level"`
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

// MaxKeepVersions is checked against artifact's by app's TestConfigDefaultsMatch.
const (
	DefaultKeepVersions = 25
	MaxKeepVersions     = 10000
)

// Default leaves BaseDomain empty; it must be set.
func Default() Config {
	return Config{
		DataDir:        DefaultDataDir,
		ExternalScheme: "https",
		Listen: Listen{
			HTTPS:          ":443",
			HTTP:           ":80",
			ClientIPHeader: "X-Real-IP",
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
		Lifecycle: Lifecycle{
			DefaultGrace:  units.Duration(14 * day),
			Retention:     units.Duration(30 * day),
			Tombstone:     units.Duration(90 * day),
			SweepInterval: units.Duration(15 * minute),
			GCInterval:    units.Duration(1 * hour),
			KeepVersions:  DefaultKeepVersions,
		},
		Serve: Serve{
			CSP:               DefaultCSP,
			AllowCSPOverride:  true,
			ReservedSlugs:     slices.Clone(defaultReservedSlugs),
			DefaultVisibility: "public",
			ShareLinkMaxTTL:   units.Duration(90 * day),
			CompressionCache:  units.Memory{Share: 5 * 100},
		},
		Fetch: Fetch{
			Enabled: true,
			Timeout: units.Duration(15 * second),
			Budget:  units.Duration(1 * minute),
		},
		Auth: Auth{
			WritePolicy: "shared",
			Tokens: Tokens{
				AccessTTL:          units.Duration(1 * hour),
				RefreshTTL:         units.Duration(90 * day),
				RefreshReuseWindow: units.Duration(30 * second),
			},
			Local: LocalAuth{
				MinPasswordLength: 15,
				InviteTTL:         units.Duration(7 * day),
				ResetTTL:          units.Duration(1 * day),
			},
		},
		Admin: Admin{
			Socket:      DefaultAdminSocket,
			Dashboard:   true,
			UpdateCheck: true,
		},
		Analytics: Analytics{
			Enabled:   true,
			Readers:   true,
			Retention: units.Duration(366 * day),
		},
		Review: Review{
			Enabled:             true,
			MaxOpenThreads:      500,
			MaxComments:         100,
			MaxBody:             4 * units.KiB,
			GuestCommentsPerDay: 200,
			ClaimTTL:            units.Duration(30 * minute),
		},
		Log: Log{
			Level:  "info",
			Format: "text",
		},
		Telemetry: defaultTelemetry(),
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
		if err := n.Decode(v.Addr().Interface()); err != nil {
			d.fail(n, key, describeDecodeError(err, n, t))
			return
		}
		d.lines[key] = n.Line
	}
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
	var te *yaml.TypeError
	if !errors.As(err, &te) {
		return err.Error()
	}
	if want := describeType(t); want != "" && !sameShape(n, t) {
		return "want " + want + ", got " + describeNode(n)
	}
	var msgs []string
	for _, e := range te.Errors {
		if m := yamlLine.ReplaceAllString(e, ""); !slices.Contains(msgs, m) {
			msgs = append(msgs, m)
		}
	}
	return strings.Join(msgs, "; ")
}

var yamlLine = regexp.MustCompile(`^line \d+: `)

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
func (c Config) LocalAccounts() bool {
	if c.Auth.Local.Enabled != nil {
		return *c.Auth.Local.Enabled
	}
	return c.Auth.OIDC == nil
}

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
