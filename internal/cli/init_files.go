package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/PeterBooker/kazari/deploy"
	"github.com/PeterBooker/kazari/internal/certs"
	"github.com/PeterBooker/kazari/internal/clix"
	"github.com/PeterBooker/kazari/internal/config"
)

// render fills in the shipped kazari.yaml and kazari.env, then loads them as the server
// will, so an answer that would not arrive as given is refused before anything is written.
func render(s setup) (yml, env []byte, err error) {
	if yml, err = renderConfig(deploy.Config, s); err != nil {
		return nil, nil, err
	}
	if env, err = renderEnv(deploy.Env, s); err != nil {
		return nil, nil, err
	}
	cfg, err := loadRendered(yml, env)
	if err != nil {
		return nil, nil, fmt.Errorf("init: the files these answers make do not load: %w", err)
	}
	if got, want := setupOf(cfg), s.normal(); !got.equal(want) {
		return nil, nil, fmt.Errorf("init: the files these answers make load as %+v, not %+v", got, want)
	}
	return yml, env, nil
}

// loadRendered reads the configuration with nothing but the dotenv file around it, as the unit runs it.
func loadRendered(yml, env []byte) (config.Config, error) {
	vars, err := config.ParseEnv(env, config.EnvFileName)
	if err != nil {
		return config.Config{}, err
	}
	return config.LoadData(yml, "kazari.yaml", func(k string) (string, bool) {
		v, ok := vars[k]
		return v, ok
	})
}

// setupOf is the answers a configuration holds.
func setupOf(cfg config.Config) setup {
	s := setup{base: cfg.BaseDomain, email: cfg.TLS.Email, provider: cfg.TLS.DNSProvider, dns: map[string]string{}}
	v := reflect.ValueOf(cfg.TLS.DNS)
	for _, k := range dnsKeys() {
		s.dns[k.name] = v.Field(k.index).String()
	}
	return s.normal()
}

// normal drops what is not written: empty tls.dns values, and every one with self.
func (s setup) normal() setup {
	s.dns = maps.Clone(s.dns)
	maps.DeleteFunc(s.dns, func(_, v string) bool { return v == "" || s.provider == certs.SelfProvider })
	return s
}

func (s setup) equal(o setup) bool {
	return s.base == o.base && s.email == o.email && s.provider == o.provider && maps.Equal(s.dns, o.dns)
}

// ownOutput reports whether the files are what init writes for the answers they hold,
// so a second run may replace them, unlike files someone edited.
func ownOutput(yml, env []byte) bool {
	cfg, err := loadRendered(yml, env)
	if err != nil {
		return false
	}
	y, e, err := render(setupOf(cfg))
	return err == nil && bytes.Equal(y, yml) && bytes.Equal(e, env)
}

// replaceable refuses, unless forced, to write over a file the operator may have edited:
// one that is neither as a package installs it nor as init wrote it.
func replaceable(path, envPath string, force bool) error {
	if force {
		return nil
	}
	yml, yerr := os.ReadFile(path)
	env, eerr := os.ReadFile(envPath)
	for _, err := range []error{yerr, eerr} {
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return asRoot(err)
		}
	}
	if yerr == nil && eerr == nil && ownOutput(yml, env) {
		return nil
	}
	for _, f := range []struct {
		path    string
		data    []byte
		err     error
		shipped []byte
	}{{path, yml, yerr, deploy.Config}, {envPath, env, eerr, deploy.Env}} {
		if f.err == nil && !bytes.Equal(f.data, f.shipped) {
			return clix.Usagef("init: %s exists and is neither the file a package installs nor one kazari init wrote: keep it and run kazari check, or replace it with --force", f.path)
		}
	}
	return nil
}

// writable fails before any question when the directory, or the first of its parents
// that exists, cannot be written.
func writable(dir string) error {
	for d := dir; ; d = filepath.Dir(d) {
		info, err := os.Stat(d)
		switch {
		case err == nil && !info.IsDir():
			return fmt.Errorf("init: %s is not a directory", d)
		case err == nil:
			f, err := os.CreateTemp(d, ".kazari-init-*")
			if err != nil {
				return asRoot(err)
			}
			f.Close()
			return os.Remove(f.Name())
		case !errors.Is(err, fs.ErrNotExist) || filepath.Dir(d) == d:
			return asRoot(err)
		}
	}
}

func asRoot(err error) error {
	if errors.Is(err, fs.ErrPermission) {
		return clix.Usagef("init: %v; run it as root (sudo kazari init), or name a file you can write with --config", err)
	}
	return err
}

// writeFileAtomic leaves the old file or the new one, whole, after a crash too.
func writeFileAtomic(path string, data []byte, mode fs.FileMode) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	err = errors.Join(err, f.Chmod(mode), f.Sync(), f.Close())
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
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

// yamlScalar escapes "$" as "$$", which Kazari's ${NAME} references would otherwise read.
func yamlScalar(v string) string {
	b, err := yaml.Marshal(strings.ReplaceAll(v, "$", "$$"))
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
			return nil, clix.Usagef("init: %s: %v", dnsVariable(k.name), err)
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
	if strings.ContainsFunc(v, func(r rune) bool { return r == '\'' || isControl(r) }) {
		return "", errors.New("holds a quote or a control character, which kazari.env cannot hold as written; put it in the file by hand")
	}
	return "'" + v + "'", nil
}
