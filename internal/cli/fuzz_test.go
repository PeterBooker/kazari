package cli_test

import (
	"archive/tar"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/cli"
	"github.com/PeterBooker/kazari/internal/config"
)

func FuzzIgnore(f *testing.F) {
	f.Add("*.map\nnode_modules/\n!keep.map\n", "a/keep.map", false)
	f.Add("/docs/**/draft-*\n# c\n", "docs/x/draft-1", false)
	f.Add("**\n!**/", "a/b", true)
	f.Add("[", "[", false)
	f.Fuzz(func(t *testing.T, rules, rel string, dir bool) {
		matched, include, err := cli.IgnoreMatch(rules, rel, dir)
		if err != nil {
			return
		}
		if include && !matched {
			t.Errorf("IgnoreMatch(%q, %q) includes without a matching rule", rules, rel)
		}
		if rel == "" || strings.ContainsAny(rel, "*?[\\\n\r") || strings.HasPrefix(rel, "!") || strings.HasPrefix(rel, "#") ||
			strings.HasSuffix(rel, "/") || strings.Contains(rel, "//") || strings.TrimRight(rel, " \t") != rel {
			return
		}
		if m, inc, err := cli.IgnoreMatch(rules+"\n/"+rel+"\n", rel, dir); err != nil || !m || inc {
			t.Errorf("rules %q then /%s: match(%q) = %t, %t, %v; want left out", rules, rel, rel, m, inc, err)
		}
		if m, inc, err := cli.IgnoreMatch(rules+"\n!/"+rel+"\n", rel, dir); err != nil || !m || !inc {
			t.Errorf("rules %q then !/%s: match(%q) = %t, %t, %v; want sent", rules, rel, rel, m, inc, err)
		}
	})
}

func FuzzNormalizeURL(f *testing.F) {
	for _, s := range []string{"api.art.test", "https://api.art.test/v1/", "http://127.0.0.1:8080", "ftp://x", "", " https://a/b/v1 ", "https://[::1]:1/"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		got, err := cli.NormalizeURL(raw)
		if err != nil {
			return
		}
		again, err := cli.NormalizeURL(got)
		if err != nil || again != got {
			t.Errorf("cli.NormalizeURL(%q) = %q, then %q, %v; want the same again", raw, got, again, err)
		}
		if strings.HasSuffix(got, "/") {
			t.Errorf("cli.NormalizeURL(%q) = %q, which ends in /", raw, got)
		}
	})
}

// Mutates the tar inside the gzip stream, where names and types are.
func FuzzExtractBundle(f *testing.F) {
	f.Add(rawTar(f, tarEntry{Name: "index.html", Content: "<h1>x</h1>"}, tarEntry{Name: "a/b.css", Content: "b{}"}))
	f.Add(rawTar(f, tarEntry{Name: "../escape", Content: "x"}))
	f.Add(rawTar(f, tarEntry{Name: "link", Type: tar.TypeSymlink}))
	f.Add(rawTar(f, tarEntry{Name: "a", Type: tar.TypeDir}, tarEntry{Name: "a", Content: "x"}))
	f.Add(rawTar(f, tarEntry{Name: "a", Content: "xx"}, tarEntry{Name: "./a", Content: "y"}))
	f.Fuzz(func(t *testing.T, raw []byte) {
		archive := gz(t, raw)
		parent := t.TempDir()
		dir := filepath.Join(parent, "out")
		pulled, size, err := cli.ExtractBundle(bytes.NewReader(archive), dir)
		entries, rerr := os.ReadDir(parent)
		if rerr != nil {
			t.Fatal(rerr)
		}
		if len(entries) > 1 || (len(entries) == 1 && entries[0].Name() != "out") {
			t.Fatalf("extractBundle wrote beside its directory: %v", entries)
		}
		if err != nil {
			return
		}
		var sum int64
		for _, p := range pulled {
			fi, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(p)))
			if err != nil || !fi.Mode().IsRegular() {
				t.Fatalf("extractBundle reported %q, which is not a regular file in the directory: %v", p, err)
			}
			sum += fi.Size()
		}
		if sum != size {
			t.Errorf("extractBundle reported %d bytes, the files hold %d", size, sum)
		}
		if _, _, err := cli.ExtractBundle(bytes.NewReader(archive), dir); errors.Is(err, cli.ErrUnsafeEntry) {
			t.Errorf("extractBundle refused an archive the second time that it took the first: %v", err)
		}
	})
}

// FuzzInitRender holds kazari init to answers that pass validation arriving in the server's
// configuration as given, through YAML quoting, ${} references and the dotenv file.
func FuzzInitRender(f *testing.F) {
	f.Add("art.mysite.dev", "ops@mysite.dev", "namecheap", "apiuser", "tok-123", "")
	f.Add("art.mysite.dev", "", "cloudflare", "", "ab$$cd${HOME}#x y", "")
	f.Add("art.mysite.dev", "a$b@mysite.dev", "ovh", "ab$$cd${HOME}", "a:b:c", "ovh-ca")
	f.Add("art.mysite.dev", "a@x.dev\nx", "self", "ab\ncd", "", "")
	f.Add("art.mysite.dev", "", "route53", "", "", "'quoted: yes'")
	f.Fuzz(func(t *testing.T, base, email, provider, user, token, endpoint string) {
		dns := map[string]string{"user": user, "api_token": token, "endpoint": endpoint}
		if cli.ValidateInit(base, email, provider, dns) != nil {
			return
		}
		yml, env, err := cli.RenderInit(base, email, provider, dns)
		if err != nil {
			// kazari.env holds a secret in single quotes, so a quote in one is refused.
			if provider == "self" || !strings.Contains(token, "'") {
				t.Errorf("RenderInit(%q, %q, %q, %q) = %v; want files for answers that pass validation", base, email, provider, dns, err)
			}
			return
		}
		vars, err := config.ParseEnv(env, "kazari.env")
		if err != nil {
			t.Fatalf("ParseEnv of what RenderInit(%q, %q, %q, %q) wrote: %v", base, email, provider, dns, err)
		}
		cfg, err := config.LoadData(yml, "kazari.yaml", func(k string) (string, bool) { v, ok := vars[k]; return v, ok })
		if err != nil {
			t.Fatalf("LoadData of what RenderInit(%q, %q, %q, %q) wrote: %v", base, email, provider, dns, err)
		}
		got := []string{cfg.BaseDomain, cfg.TLS.Email, cfg.TLS.DNSProvider}
		want := []string{base, email, provider}
		if provider != "self" {
			got = append(got, cfg.TLS.DNS.User, cfg.TLS.DNS.APIToken, cfg.TLS.DNS.Endpoint)
			want = append(want, user, token, endpoint)
		}
		if !slices.Equal(got, want) {
			t.Errorf("RenderInit(%q, %q, %q, %q) loads as %q, want %q", base, email, provider, dns, got, want)
		}
	})
}
