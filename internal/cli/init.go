package cli

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/PeterBooker/kazari/deploy"
	"github.com/PeterBooker/kazari/internal/certs"
	"github.com/PeterBooker/kazari/internal/clix"
	"github.com/PeterBooker/kazari/internal/config"
)

type InitCmd struct {
	Config      string            `help:"The configuration file to write, with the secrets in kazari.env beside it (default: /etc/kazari/kazari.yaml)." placeholder:"PATH"`
	BaseDomain  string            `name:"base-domain" help:"The domain the pages are served under, as <slug>.<domain>." placeholder:"DOMAIN"`
	Email       string            `help:"Contact address for the Let's Encrypt account (optional)." placeholder:"ADDRESS"`
	DNSProvider string            `name:"dns-provider" help:"The DNS provider whose API answers the certificate's challenge, or self to answer it on port 53 behind one NS record." placeholder:"NAME"`
	DNS         map[string]string `name:"dns" help:"A key of tls.dns, such as api_token=... or user=...; a secret's default is its variable, such as $KAZARI_TLS_DNS_API_TOKEN, which keeps it off the command line." placeholder:"KEY=VALUE"`
	Systemd     bool              `help:"Install the systemd unit unless one is installed, then enable and start the service. Needs root." xor:"systemd"`
	NoSystemd   bool              `name:"no-systemd" help:"Leave the service alone, without asking." xor:"systemd"`
	NoCheck     bool              `name:"no-check" help:"Validate the configuration without the other checks of kazari check, such as before the DNS records exist."`
	Yes         bool              `short:"y" help:"Ask nothing, as when standard input is not a terminal: every answer comes from the flags."`
	Force       bool              `help:"Replace kazari.yaml and kazari.env when they differ from the files a package installs."`
}

const providersDoc = "https://kazari.io/docs/certificates/#providers"

func (c *InitCmd) Run(r *runner) error {
	if err := serverOnly("init"); err != nil {
		return err
	}
	path := cmp.Or(c.Config, r.defaultConfig)
	if path == "" {
		return clix.Usagef("init: name the configuration file to write with --config")
	}
	envPath := filepath.Join(filepath.Dir(path), config.EnvFileName)
	if c.Systemd {
		if err := canInstall(r.systemd, path); err != nil {
			return clix.Usagef("init: --systemd: %v", err)
		}
	}
	for _, f := range []struct {
		path    string
		shipped []byte
	}{{path, deploy.Config}, {envPath, deploy.Env}} {
		if err := replaceable(f.path, f.shipped, c.Force); err != nil {
			return err
		}
	}

	q := &asker{r: r, on: !c.Yes && r.terminal(), in: bufio.NewReader(r.Stdin)}
	if q.on {
		fmt.Fprintf(r.Stderr, "This writes %s and %s, checks them, and can start the service.\n"+
			"The base domain and its wildcard need A records that point at this host: https://kazari.io/docs/install/#before-you-start\n\n", path, envPath)
	}
	s, err := c.answers(q)
	if err != nil {
		return err
	}
	if err := s.validate(); err != nil {
		return clix.Usagef("init: %v", err)
	}
	install := c.Systemd
	if !c.Systemd && !c.NoSystemd && q.on && canInstall(r.systemd, path) == nil {
		if install, err = q.yes("Install and start the kazari service with systemd?"); err != nil {
			return err
		}
	}

	yml, err := renderConfig(deploy.Config, s)
	if err != nil {
		return err
	}
	env, err := renderEnv(deploy.Env, s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return asRoot(err)
	}
	// The service's user is dynamic, so it reads the configuration as anyone; the secrets are root's.
	if err := writeFileAtomic(path, yml, 0o644); err != nil {
		return asRoot(err)
	}
	if err := writeFileAtomic(envPath, env, 0o600); err != nil {
		return asRoot(err)
	}
	fmt.Fprintf(r.Stdout, "wrote %s\nwrote %s (mode 0600)\n\n", path, envPath)

	cfg, origin, err := config.Load(path, envPath)
	if err != nil {
		return r.wrapConfig(err, origin, "init")
	}
	checked := r.preflight(cfg, origin, c.NoCheck)
	if checked != nil && !errors.Is(checked, errChecksFailed) {
		return checked
	}

	service := ""
	switch {
	case install:
		if err := installUnit(r, r.systemd, checked == nil); err != nil {
			return err
		}
		service = "enabled"
		if checked == nil {
			service = "started"
		}
	case r.systemd != nil && r.systemd.ConfigPath == path:
		if installedUnit(r.systemd) != "" {
			service = "installed"
		} else {
			service = "none"
		}
	}
	nextSteps(r.Stdout, s, path, service, checked != nil)
	return checked
}

// service is "" without systemd, else what init left: none, installed, enabled or started.
func nextSteps(w io.Writer, s setup, path, service string, failed bool) {
	fmt.Fprintln(w, "\nNext:")
	if s.provider == certs.SelfProvider {
		fmt.Fprintf(w, "  Add the record  _acme-challenge.%s.  NS  %s.  at your DNS host, and open port 53 on UDP and TCP.\n", s.base, s.base)
	}
	if failed {
		fmt.Fprintf(w, "  Correct what the checks name, in %s or kazari.env beside it, until this passes: sudo kazari check\n", path)
	}
	switch service {
	case "started":
	case "enabled":
		fmt.Fprintln(w, "  Start the service: sudo systemctl start kazari")
	case "installed":
		fmt.Fprintln(w, "  Start the service: sudo systemctl enable --now kazari")
	case "none":
		fmt.Fprintln(w, "  Install and start the service: https://kazari.io/docs/install/#running-under-systemd")
	default:
		fmt.Fprintf(w, "  Start the server: kazari serve --config %s\n", path)
	}
	fmt.Fprintln(w, "  Create the first admin: sudo kazari admin setup-link, and open the link it prints.")
	fmt.Fprintln(w, "Guide: https://kazari.io/docs/install/")
}

// setup holds the answers; dns is keyed by the YAML keys of config.DNS.
type setup struct {
	base, email, provider string
	dns                   map[string]string
}

func (s setup) validate() error {
	cfg := config.Default()
	cfg.BaseDomain, cfg.TLS.Email, cfg.TLS.DNSProvider = s.base, s.email, s.provider
	v := reflect.ValueOf(&cfg.TLS.DNS).Elem()
	for _, k := range dnsKeys() {
		v.Field(k.index).SetString(s.dns[k.name])
	}
	return cfg.Validate()
}

type dnsKey struct {
	name   string
	secret bool
	index  int
}

// dnsKeys are config.DNS's keys, so a key a provider adds there is asked for and written too.
func dnsKeys() []dnsKey {
	t := reflect.TypeFor[config.DNS]()
	var keys []dnsKey
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if name == "" || name == "-" || f.Type.Kind() != reflect.String {
			continue
		}
		keys = append(keys, dnsKey{name: name, secret: f.Tag.Get("secret") == "true", index: i})
	}
	return keys
}

func dnsVariable(key string) string { return "KAZARI_TLS_DNS_" + strings.ToUpper(key) }

func (c *InitCmd) answers(q *asker) (setup, error) {
	s := setup{base: c.BaseDomain, email: c.Email, provider: c.DNSProvider, dns: map[string]string{}}
	keys := dnsKeys()
	for k, v := range c.DNS {
		if !slices.ContainsFunc(keys, func(d dnsKey) bool { return d.name == k }) {
			names := make([]string, len(keys))
			for i, d := range keys {
				names[i] = d.name
			}
			return s, clix.Usagef("init: --dns %s: not a key of tls.dns; the keys are %s", k, strings.Join(names, ", "))
		}
		s.dns[k] = v
	}
	for _, k := range keys {
		if _, set := s.dns[k.name]; !set && k.secret {
			if v, ok := q.r.lookupEnv(dnsVariable(k.name)); ok {
				s.dns[k.name] = v
			}
		}
	}

	err := q.answer(&s, &s.base, "base_domain", "--base-domain", "Base domain, under which each page is <slug>.<domain>", "", false)
	if err != nil {
		return s, err
	}
	err = q.answer(&s, &s.email, "tls.email", "--email", "Email for Let's Encrypt's notices about the certificate", "", false)
	if err != nil {
		return s, err
	}
	if q.on && s.provider == "" {
		fmt.Fprintf(q.r.Stderr, "\nThe wildcard certificate needs a DNS provider whose API Kazari can use (%s),\n"+
			"or self, which answers on port 53 behind one NS record, with any DNS host and no token.\n", providersDoc)
	}
	err = q.answer(&s, &s.provider, "tls.dns_provider", "--dns-provider",
		"DNS provider: "+strings.Join(config.DNSProviders, ", "), config.Default().TLS.DNSProvider, false)
	if err != nil {
		return s, err
	}
	if s.provider == certs.SelfProvider {
		if q.on {
			fmt.Fprintf(q.r.Stderr, "With self, add the record  _acme-challenge.%s.  NS  %s.  at your DNS host,\n"+
				"and open port 53 on UDP and TCP: https://kazari.io/docs/certificates/#answering-the-challenge-without-a-token\n", s.base, s.base)
		}
		return s, nil
	}
	for _, k := range keys {
		flag := "--dns " + k.name + "=..."
		if k.secret {
			flag = "$" + dnsVariable(k.name) + " or " + flag
		}
		label := "tls.dns." + k.name + " for " + s.provider
		if k.name == "api_token" {
			label = "API token for " + s.provider + " (what it needs: " + providersDoc + ")"
		} else if !required(s, k.name) {
			continue
		}
		if err := q.answerWith(&s, s.dns[k.name], func(v string) { s.dns[k.name] = v }, "tls.dns."+k.name, flag, label, "", k.secret); err != nil {
			return s, err
		}
	}
	return s, nil
}

type asker struct {
	r  *runner
	on bool
	in *bufio.Reader
}

// required reports whether the configuration is invalid while the tls.dns key is empty.
func required(s setup, key string) bool {
	probe := s
	probe.dns = maps.Clone(s.dns)
	probe.dns[key] = ""
	return len(problems(probe.validate(), "tls.dns."+key)) > 0
}

// answer leaves a given value as it is, once it passes validation of key, and otherwise
// asks until it does, offering def; without a terminal, an empty value that validation
// refuses names the flag that gives it.
func (q *asker) answer(s *setup, value *string, key, flag, label, def string, secret bool) error {
	return q.answerWith(s, *value, func(v string) { *value = v }, key, flag, label, def, secret)
}

func (q *asker) answerWith(s *setup, value string, set func(string), key, flag, label, def string, secret bool) error {
	given := value != ""
	if given || !q.on {
		p := problems(s.validate(), key)
		switch {
		case len(p) == 0:
			return nil
		case given:
			return clix.Usagef("init: %s: %s", flag, strings.Join(p, "; "))
		}
		return clix.Usagef("init: %s: %s; give it with %s", key, strings.Join(p, "; "), flag)
	}
	optional := len(problems(s.validate(), key)) == 0
	prompt := label
	switch {
	case def != "":
		prompt += " [" + def + "]"
	case optional:
		prompt += " (Enter to leave it empty)"
	}
	for {
		line, err := q.line(prompt+": ", secret)
		if err != nil {
			return err
		}
		set(cmp.Or(line, def))
		p := problems(s.validate(), key)
		if len(p) == 0 {
			return nil
		}
		fmt.Fprintf(q.r.Stderr, "  %s\n", strings.Join(p, "; "))
	}
}

func (q *asker) yes(prompt string) (bool, error) {
	for {
		line, err := q.line(prompt+" [Y/n]: ", false)
		if err != nil {
			return false, err
		}
		switch strings.ToLower(line) {
		case "", "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		}
	}
}

// line reads one answer, with echo off for a secret; the end of the input is an error,
// so a question is never asked in a loop of empty answers.
func (q *asker) line(prompt string, secret bool) (string, error) {
	fmt.Fprint(q.r.Stderr, prompt)
	var s string
	read := func() error {
		var err error
		s, err = interruptibly(q.r.Ctx, func() (string, error) {
			s, err := q.in.ReadString('\n')
			if errors.Is(err, io.EOF) && s != "" {
				err = nil
			}
			return s, err
		})
		return err
	}
	var err error
	if secret {
		err = withoutEcho(q.r.Stdin, read)
		fmt.Fprintln(q.r.Stderr)
	} else {
		err = read()
	}
	if errors.Is(err, io.EOF) {
		return "", errors.New("init: the input ended before every question was answered")
	}
	return strings.TrimSpace(s), err
}

// problems are the messages of Validate's errors for key, each "key: message".
func problems(err error, key string) []string {
	var out []string
	var walk func(error)
	walk = func(e error) {
		if j, ok := e.(interface{ Unwrap() []error }); ok {
			for _, inner := range j.Unwrap() {
				walk(inner)
			}
			return
		}
		if msg, ok := strings.CutPrefix(e.Error(), key+": "); ok {
			out = append(out, msg)
		}
	}
	if err != nil {
		walk(err)
	}
	return out
}

// replaceable lets init write over the file a package installed, unchanged, but over
// nothing the operator edited unless forced.
func replaceable(path string, shipped []byte, force bool) error {
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist), err == nil && bytes.Equal(b, shipped), err == nil && force:
		return nil
	case err != nil:
		return asRoot(err)
	}
	return clix.Usagef("init: %s exists and is not the file a package installs: keep it and run kazari check, or replace it with --force", path)
}

func asRoot(err error) error {
	if errors.Is(err, fs.ErrPermission) {
		return clix.Usagef("init: %v; run it as root (sudo kazari init), or name a file you can write with --config", err)
	}
	return err
}

func writeFileAtomic(path string, data []byte, mode fs.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// renderConfig fills in deploy/kazari.yaml line by line, keeping its comments.
func renderConfig(tmpl []byte, s setup) ([]byte, error) {
	lines := strings.SplitAfter(string(tmpl), "\n")
	find := func(prefix string) int {
		return slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), prefix) })
	}
	base, email, provider, dns, token := find("base_domain:"), find("# email:"), find("dns_provider:"), find("dns:"), find("api_token:")
	if base < 0 || email < 0 || provider < 0 || dns != provider+1 || token != dns+1 {
		return nil, errors.New("init: deploy/kazari.yaml lacks the base_domain, email, dns_provider, dns and api_token lines it fills in")
	}
	indent := func(i int) string { return lines[i][:len(lines[i])-len(strings.TrimLeft(lines[i], " "))] }
	in, inner := indent(provider), indent(token)

	lines[base] = "base_domain: " + yamlScalar(s.base) + "    # pages are served at <slug>." + s.base + "\n"
	if s.email != "" {
		lines[email] = indent(email) + "email: " + yamlScalar(s.email) + "    # the Let's Encrypt account's contact\n"
	}
	lines[provider] = in + "dns_provider: " + yamlScalar(s.provider) + "\n"
	var block strings.Builder
	end := token + 1
	if s.provider == certs.SelfProvider {
		for end < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[end]), "#") {
			end++
		}
		fmt.Fprintf(&block, "%s# Answered on listen.dns, port 53, behind the record\n%s# _acme-challenge.%s NS %s:\n"+
			"%s# https://kazari.io/docs/certificates/#answering-the-challenge-without-a-token\n", in, in, s.base, s.base, in)
	} else {
		block.WriteString(lines[dns])
		for _, k := range dnsKeys() {
			switch v := s.dns[k.name]; {
			case k.secret && (v != "" || k.name == "api_token"):
				fmt.Fprintf(&block, "%s%s: ${%s}\n", inner, k.name, dnsVariable(k.name))
			case !k.secret && v != "":
				fmt.Fprintf(&block, "%s%s: %s\n", inner, k.name, yamlScalar(v))
			}
		}
	}
	out := slices.Concat(lines[:dns], []string{block.String()}, lines[end:])
	return []byte(strings.Join(out, "")), nil
}

func yamlScalar(v string) string {
	b, err := yaml.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%q", v)
	}
	return strings.TrimSuffix(string(b), "\n")
}

// renderEnv sets each secret in deploy/kazari.env.example, on its own line where the
// file has one.
func renderEnv(tmpl []byte, s setup) ([]byte, error) {
	lines := strings.SplitAfter(string(tmpl), "\n")
	for _, k := range dnsKeys() {
		v, set := s.dns[k.name]
		if !k.secret || !set || s.provider == certs.SelfProvider {
			continue
		}
		value, err := envValue(v)
		if err != nil {
			return nil, fmt.Errorf("init: %s: %w", dnsVariable(k.name), err)
		}
		line := dnsVariable(k.name) + "=" + value + "\n"
		if i := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, dnsVariable(k.name)+"=") }); i >= 0 {
			lines[i] = line
		} else {
			if n := len(lines); n > 0 && !strings.HasSuffix(lines[n-1], "\n") {
				lines[n-1] += "\n"
			}
			lines = append(lines, line)
		}
	}
	return []byte(strings.Join(lines, "")), nil
}

var plainEnvValue = regexp.MustCompile(`^[A-Za-z0-9_./:@+=,%-]*$`)

// envValue quotes what systemd's EnvironmentFile and Kazari's dotenv parser would otherwise read differently.
func envValue(v string) (string, error) {
	if plainEnvValue.MatchString(v) {
		return v, nil
	}
	if strings.ContainsFunc(v, func(r rune) bool { return r == '\'' || r < ' ' || r == 0x7f }) {
		return "", errors.New("holds a quote or a control character, which kazari.env cannot hold as written; put it in the file by hand")
	}
	return "'" + v + "'", nil
}

func canInstall(sd *Systemd, path string) error {
	switch {
	case sd == nil:
		return errors.New("systemd does not manage this host")
	case !sd.Root:
		return errors.New("installing the service needs root: sudo kazari init")
	case path != sd.ConfigPath:
		return fmt.Errorf("the unit reads %s, not %s", sd.ConfigPath, path)
	}
	return nil
}

const unitName = "kazari.service"

func installedUnit(sd *Systemd) string {
	for _, dir := range sd.UnitDirs {
		if p := filepath.Join(dir, unitName); fileExists(p) {
			return p
		}
	}
	return ""
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// installUnit enables the service, and starts or restarts it when start is set; a
// package's unit is used as it is.
func installUnit(r *runner, sd *Systemd, start bool) error {
	unit := installedUnit(sd)
	if unit == "" {
		unit = filepath.Join(sd.UnitDirs[0], unitName)
		if err := writeFileAtomic(unit, deploy.Unit, 0o644); err != nil {
			return fmt.Errorf("init: install the unit: %w", err)
		}
		fmt.Fprintf(r.Stdout, "\nwrote %s\n", unit)
	}
	calls := [][]string{{"daemon-reload"}, {"enable", unitName}}
	if start {
		calls = append(calls, []string{"restart", unitName})
	}
	for _, args := range calls {
		if err := sd.Systemctl(r.Ctx, args...); err != nil {
			return fmt.Errorf("init: %w", err)
		}
	}
	if start {
		fmt.Fprintf(r.Stdout, "started the service from %s; its log: journalctl -u kazari -f\n", unit)
	} else {
		fmt.Fprintf(r.Stdout, "enabled the service from %s, without starting it while a check fails\n", unit)
	}
	return nil
}
