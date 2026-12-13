package cli

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/PeterBooker/kazari/internal/certs"
	"github.com/PeterBooker/kazari/internal/clix"
	"github.com/PeterBooker/kazari/internal/config"
)

type InitCmd struct {
	Config      string            `help:"The configuration file to write, with the secrets in kazari.env beside it (default: /etc/kazari/kazari.yaml)." placeholder:"PATH"`
	BaseDomain  string            `name:"base-domain" help:"The domain the pages are served under, as <slug>.<domain>." placeholder:"DOMAIN"`
	Email       string            `help:"Contact address for the Let's Encrypt account (optional)." placeholder:"ADDRESS"`
	DNSProvider string            `name:"dns-provider" help:"The DNS provider whose API answers the certificate's challenge, or self to answer it on port 53 behind one NS record." placeholder:"NAME"`
	DNS         map[string]string `name:"dns" mapsep:"none" help:"A key of tls.dns, such as api_token=... or user=...; the default is its variable, such as $KAZARI_TLS_DNS_API_TOKEN, which keeps a secret off the command line." placeholder:"KEY=VALUE"`
	Systemd     bool              `help:"Install the systemd unit unless one is installed, then enable and start the service. Needs root." xor:"systemd"`
	NoSystemd   bool              `name:"no-systemd" help:"Leave the service alone, without asking." xor:"systemd"`
	NoCheck     bool              `name:"no-check" help:"Validate the configuration without the other checks of kazari check, such as before the DNS records exist."`
	Yes         bool              `short:"y" help:"Ask nothing, as when standard input is not a terminal: every answer comes from the flags."`
	Force       bool              `help:"Replace kazari.yaml and kazari.env when they are neither as a package installs them nor as kazari init wrote them."`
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
	if err := replaceable(path, envPath, c.Force); err != nil {
		return err
	}
	if err := writable(filepath.Dir(path)); err != nil {
		return err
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
	yml, env, err := render(s)
	if err != nil {
		return err
	}
	install := c.Systemd
	if !c.Systemd && !c.NoSystemd && q.on && r.systemd != nil && r.systemd.Privileged {
		if err := canInstall(r.systemd, path); err != nil {
			fmt.Fprintf(r.Stderr, "Not offering to start the service: %v\n", err)
		} else if install, err = q.yes("Install and start the kazari service with systemd?"); err != nil {
			return err
		}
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

	// The same load as kazari check's, which the next steps send the operator to.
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
	case r.systemd != nil && r.systemd.configPath() == path:
		service = "none"
		if r.systemd.installedUnit() != "" {
			service = "installed"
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

// validate keys every problem by its YAML key, as config's Validate does, and refuses
// control characters, which would end a line of either file, and invalid UTF-8, which
// YAML would write as binary.
func (s setup) validate() error {
	cfg := config.Default()
	cfg.BaseDomain, cfg.TLS.Email, cfg.TLS.DNSProvider = s.base, s.email, s.provider
	v := reflect.ValueOf(&cfg.TLS.DNS).Elem()
	errs := []error{}
	control := func(key, value string) {
		switch {
		case !utf8.ValidString(value):
			errs = append(errs, fmt.Errorf("%s: is not valid UTF-8", key))
		case strings.ContainsFunc(value, isControl):
			errs = append(errs, fmt.Errorf("%s: holds a control character, such as a line break", key))
		}
	}
	control("base_domain", s.base)
	control("tls.email", s.email)
	control("tls.dns_provider", s.provider)
	for _, k := range dnsKeys() {
		v.Field(k.index).SetString(s.dns[k.name])
		control("tls.dns."+k.name, s.dns[k.name])
	}
	return errors.Join(append(errs, cfg.Validate())...)
}

func isControl(r rune) bool { return unicode.IsControl(r) || r == ' ' || r == ' ' }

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
		if _, set := s.dns[k.name]; !set {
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
		label := "tls.dns." + k.name + " for " + s.provider
		if k.name == "api_token" {
			label = "API token for " + s.provider + " (what it needs: " + providersDoc + ")"
		} else if !required(s, k.name) {
			continue
		}
		flag := "$" + dnsVariable(k.name) + " or --dns " + k.name + "=..."
		if err := q.answerWith(&s, s.dns[k.name], func(v string) { s.dns[k.name] = v }, "tls.dns."+k.name, flag, label, "", k.secret); err != nil {
			return s, err
		}
	}
	return s, nil
}

// required reports whether the configuration is invalid while the tls.dns key is empty.
func required(s setup, key string) bool {
	probe := s
	probe.dns = maps.Clone(s.dns)
	probe.dns[key] = ""
	return len(problems(probe.validate(), "tls.dns."+key)) > 0
}

type asker struct {
	r  *runner
	on bool
	in *bufio.Reader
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
