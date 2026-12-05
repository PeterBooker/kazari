package app_test

import (
	"errors"
	"go/build"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type layer string

const (
	base     layer = "base"
	leaf     layer = "leaf"
	platform layer = "platform"
	domain   layer = "domain"
	settings layer = "settings"
	convert  layer = "convert"
	surface  layer = "surface"
	wiring   layer = "wiring"
	command  layer = "command"
	program  layer = "program"
	support  layer = "support"
)

var mayImport = map[layer][]layer{
	base:     {},
	leaf:     {base},
	platform: {base, leaf, platform},
	domain:   {base, leaf, platform, domain},
	settings: {base, leaf, platform, domain, settings},
	convert:  {base, leaf, platform, domain, settings},
	surface:  {base, leaf, platform, domain, settings, convert},
	wiring:   {base, leaf, platform, domain, settings, convert, surface},
	command:  {base, leaf, platform, domain, settings, wiring},
	program:  {base, leaf, settings, command},
	support:  {base, leaf, platform, domain},
}

var layers = map[string]layer{
	"cmd/kazari": program,

	"internal/cli": command,
	"internal/app": wiring,

	"internal/account":   surface,
	"internal/dashboard": surface,
	"internal/httpapi":   surface,
	"internal/mcpserver": surface,
	"internal/site":      surface,

	"internal/intake":  convert,
	"internal/present": convert,

	"internal/artifact":  domain,
	"internal/auth":      domain,
	"internal/backup":    domain,
	"internal/fetch":     domain,
	"internal/gate":      domain,
	"internal/httpx":     domain,
	"internal/mcpx":      domain,
	"internal/oauth":     domain,
	"internal/oidc":      domain,
	"internal/passkey":   domain,
	"internal/publisher": domain,
	"internal/ratelimit": domain,
	"internal/review":    domain,
	"internal/session":   domain,
	"internal/signin":    domain,
	"internal/snapshot":  domain,
	"internal/upload":    domain,
	"internal/user":      domain,
	"internal/views":     domain,

	"internal/config":    settings,
	"internal/preflight": settings,

	"internal/apiclient":  platform,
	"internal/audit":      platform,
	"internal/blob":       platform,
	"internal/clix":       platform,
	"internal/certs":      platform,
	"internal/db":         platform,
	"internal/middleware": platform,
	"internal/scheduler":  platform,
	"internal/telemetry":  platform,
	"internal/update":     platform,

	"internal/api":        leaf,
	"internal/buildinfo":  leaf,
	"internal/cookie":     leaf,
	"internal/csp":        leaf,
	"internal/dirlock":    leaf,
	"internal/disk":       leaf,
	"internal/headers":    leaf,
	"internal/instrument": leaf,
	"internal/redirects":  leaf,
	"internal/seal":       leaf,
	"internal/textedit":   leaf,
	"internal/theme":      leaf,
	"internal/wire":       leaf,

	"internal/bytesize": base,
	"internal/units":    base,
	"internal/errcode":  base,
	"internal/lru":      base,
	"internal/memlimit": base,

	"internal/dbtemplate":                support,
	"internal/instrument/instrumenttest": support,
	"internal/leaktest":                  support,
	"internal/passkey/passkeytest":       support,
	"internal/publisher/publishertest":   support,
	"internal/wire/wiretest":             support,
}

var restricted = []struct {
	path      string
	only      []string
	onlyLayer layer
	// not may not import path; only and onlyLayer are left empty.
	not []string
}{
	{path: "internal/config", only: []string{"cmd/kazari", "internal/app", "internal/cli", "internal/dashboard", "internal/preflight"}},
	// Wire types are for what answers a client; domain packages name error codes via internal/errcode.
	// The limiter answers a client itself; intake reads request files; a feature with its own routes answers clients.
	{path: "internal/api", only: []string{"internal/account", "internal/apiclient", "internal/app", "internal/cli", "internal/clix", "internal/httpapi",
		"internal/httpx", "internal/intake", "internal/mcpserver", "internal/mcpx", "internal/present", "internal/ratelimit", "internal/review"}},
	{path: "database/sql", only: []string{"internal/artifact", "internal/db", "internal/oauth", "internal/publisher", "internal/review", "internal/signin", "internal/upload", "internal/user", "internal/views"}},
	{path: "github.com/ncruces/go-sqlite3", only: []string{"internal/db"}},
	// A feature's commands are structs with kong's tags, which cli embeds: the feature needs no kong.
	{path: "github.com/alecthomas/kong", only: []string{"internal/cli"}},
	// The feature registers its routes, tools and commands: the surfaces serve them without knowing it.
	{path: "internal/review", not: []string{"internal/cli", "internal/httpapi", "internal/mcpserver"}},
	{path: "github.com/google/go-cmp", onlyLayer: support},
	{path: "testing", onlyLayer: support},
}

func TestPackageDependencies(t *testing.T) {
	root := filepath.Join("..", "..")
	module := modulePath(t, root)
	pkgs := modulePackages(t, root)

	for name := range layers {
		if _, ok := pkgs[name]; !ok {
			t.Errorf("%s has a layer in deps_test.go but no Go files", name)
		}
	}
	names := make([]string, 0, len(pkgs))
	for name := range pkgs {
		names = append(names, name)
	}
	slices.Sort(names)

	for _, name := range names {
		pkg := pkgs[name]
		from, ok := layers[name]
		if !ok {
			t.Errorf("%s has no layer in deps_test.go", name)
			continue
		}
		for _, imp := range pkg.Imports {
			rel, own := relative(module, imp)
			if own {
				to, ok := layers[rel]
				switch {
				case !ok:
					t.Errorf("%s imports %s, which has no layer in deps_test.go", name, rel)
				case !slices.Contains(mayImport[from], to):
					t.Errorf("%s imports %s: a %s package may not import a %s package", name, rel, from, to)
				}
			}
			for _, r := range restricted {
				if rel != r.path && !strings.HasPrefix(rel, r.path+"/") {
					continue
				}
				if r.not != nil {
					if slices.Contains(r.not, name) {
						t.Errorf("%s imports %s: %s registers itself, so %s may not import it", name, rel, r.path, name)
					}
					continue
				}
				if slices.Contains(r.only, name) || (r.onlyLayer != "" && from == r.onlyLayer) {
					continue
				}
				who := strings.Join(r.only, ", ")
				if r.onlyLayer != "" {
					who = "the " + string(r.onlyLayer) + " packages"
				}
				t.Errorf("%s imports %s: only %s may import %s", name, rel, who, r.path)
			}
		}

		// Tests use the real store and surfaces, so layers do not bind them; a leaf stays a leaf.
		if from != leaf && from != base {
			continue
		}
		for _, imp := range slices.Concat(pkg.TestImports, pkg.XTestImports) {
			rel, own := relative(module, imp)
			if own && rel != name && layers[rel] != support {
				t.Errorf("the tests of %s import %s: a %s package's tests may import only it and a support package", name, rel, from)
			}
		}
	}
}

func relative(module, imp string) (rel string, own bool) {
	if rel, ok := strings.CutPrefix(imp, module+"/"); ok {
		return rel, true
	}
	return imp, false
}

func modulePath(t *testing.T, root string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(b)) {
		if mod, ok := strings.CutPrefix(line, "module "); ok {
			return strings.TrimSpace(mod)
		}
	}
	t.Fatalf("no module line in %s", filepath.Join(root, "go.mod"))
	return ""
}

// Reads every platform and build tag, so a rule holds for all.
func modulePackages(t *testing.T, root string) map[string]*build.Package {
	t.Helper()
	ctx := build.Default
	ctx.UseAllFiles = true
	pkgs := map[string]*build.Package{}
	err := filepath.WalkDir(root, func(dir string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		if name := d.Name(); dir != root && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata") {
			return filepath.SkipDir
		}
		pkg, err := ctx.ImportDir(dir, 0)
		if _, none := errors.AsType[*build.NoGoError](err); none {
			return nil
		}
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, dir)
		if err != nil {
			return err
		}
		pkgs[path.Clean(filepath.ToSlash(rel))] = pkg
		return nil
	})
	if err != nil {
		t.Fatalf("reading the packages under %s: %v", root, err)
	}
	return pkgs
}
