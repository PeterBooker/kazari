package app_test

import (
	"errors"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type kind int

const (
	_ kind = iota
	// A leaf's tests import only it and support packages, so it stays usable alone.
	leaf
	// A support package is a test helper, the only kind that may import testing and go-cmp.
	support
)

// order lists every package from the bottom up, and a package may import only the packages above
// its row: features import each other only downwards. Leaves and shared mechanisms come first, each
// feature after those it builds on, the surfaces and programs last.
var order = []struct {
	pkg  string
	kind kind
}{
	{pkg: "internal/errcode", kind: leaf},
	{pkg: "internal/units", kind: leaf},
	{pkg: "internal/bytesize", kind: leaf},
	{pkg: "internal/lru", kind: leaf},
	{pkg: "internal/memlimit", kind: leaf},
	{pkg: "internal/buildinfo", kind: leaf},
	{pkg: "internal/cookie", kind: leaf},
	{pkg: "internal/csp", kind: leaf},
	{pkg: "internal/dirlock", kind: leaf},
	{pkg: "internal/disk", kind: leaf},
	{pkg: "internal/seal", kind: leaf},
	{pkg: "internal/theme", kind: leaf},
	{pkg: "internal/wire", kind: leaf},
	{pkg: "internal/headers", kind: leaf},
	{pkg: "internal/redirects", kind: leaf},
	{pkg: "internal/textedit", kind: leaf},
	{pkg: "internal/instrument", kind: leaf},

	{pkg: "internal/dbtemplate", kind: support},
	{pkg: "internal/leaktest", kind: support},
	{pkg: "internal/theme/themetest", kind: support},
	{pkg: "internal/wire/wiretest", kind: support},
	{pkg: "internal/instrument/instrumenttest", kind: support},
	{pkg: "internal/passkey/passkeytest", kind: support},
	{pkg: "internal/publisher/publishertest", kind: support},
	{pkg: "internal/certs/certstest", kind: support},

	{pkg: "internal/db"},
	{pkg: "internal/middleware"},
	{pkg: "internal/scheduler"},
	{pkg: "internal/certs"},
	{pkg: "internal/telemetry"},
	{pkg: "internal/update"},
	{pkg: "internal/auth"},
	{pkg: "internal/ratelimit"},

	{pkg: "internal/blob"},
	{pkg: "internal/audit"},
	{pkg: "internal/backup"},
	{pkg: "internal/artifact"},
	{pkg: "internal/fetch"},
	{pkg: "internal/snapshot"},
	{pkg: "internal/upload"},
	{pkg: "internal/intake"},
	{pkg: "internal/user"},
	{pkg: "internal/publisher"},
	{pkg: "internal/passkey"},
	{pkg: "internal/signin"},
	{pkg: "internal/session"},
	{pkg: "internal/oidc"},
	{pkg: "internal/oauth"},
	{pkg: "internal/gate"},
	// The registries return artifact's errors, and clix wraps the client.
	{pkg: "internal/httpx"},
	{pkg: "internal/mcpx"},
	{pkg: "internal/apiclient"},
	{pkg: "internal/clix"},
	{pkg: "internal/views"},
	{pkg: "internal/review"},

	{pkg: "internal/config"},
	{pkg: "internal/preflight"},
	{pkg: "internal/site"},
	{pkg: "internal/account"},
	{pkg: "internal/dashboard"},
	{pkg: "internal/httpapi"},
	{pkg: "internal/mcpserver"},
	{pkg: "internal/app"},
	{pkg: "internal/cli"},
	{pkg: "cmd/kazari"},
}

var restricted = []struct {
	path     string
	only     []string
	onlyKind kind
	// not may not import path; only and onlyKind are left empty.
	not []string
}{
	{path: "internal/config", only: []string{"cmd/kazari", "internal/app", "internal/cli", "internal/dashboard", "internal/preflight"}},
	{path: "database/sql", only: []string{"internal/artifact", "internal/db", "internal/oauth", "internal/publisher", "internal/review", "internal/signin", "internal/upload", "internal/user", "internal/views"}},
	{path: "github.com/ncruces/go-sqlite3", only: []string{"internal/db"}},
	// A feature's commands are structs with kong's tags, which cli embeds: the feature needs no kong.
	{path: "github.com/alecthomas/kong", only: []string{"internal/cli"}},
	// The feature registers its routes, tools and commands: the surfaces serve them without knowing it.
	{path: "internal/review", not: []string{"internal/cli", "internal/httpapi", "internal/mcpserver"}},
	{path: "internal/views", not: []string{"internal/cli", "internal/httpapi", "internal/mcpserver"}},
	{path: "github.com/google/go-cmp", onlyKind: support},
	{path: "testing", onlyKind: support},
}

func TestPackageDependencies(t *testing.T) {
	root := filepath.Join("..", "..")
	module := modulePath(t, root)
	pkgs := modulePackages(t, root)

	rank := map[string]int{}
	kinds := map[string]kind{}
	for i, row := range order {
		if _, dup := rank[row.pkg]; dup {
			t.Errorf("%s has two rows in deps_test.go", row.pkg)
		}
		rank[row.pkg], kinds[row.pkg] = i, row.kind
		if _, ok := pkgs[row.pkg]; !ok {
			t.Errorf("%s has a row in deps_test.go but no Go files", row.pkg)
		}
	}
	names := make([]string, 0, len(pkgs))
	for name := range pkgs {
		names = append(names, name)
	}
	slices.Sort(names)

	for _, name := range names {
		pkg := pkgs[name]
		from, ok := rank[name]
		if !ok {
			t.Errorf("%s has no row in deps_test.go", name)
			continue
		}
		for _, imp := range pkg.Imports {
			rel, own := relative(module, imp)
			if own {
				to, ok := rank[rel]
				switch {
				case !ok:
					t.Errorf("%s imports %s, which has no row in deps_test.go", name, rel)
				case to >= from:
					t.Errorf("%s imports %s, whose row in deps_test.go is not above its own: imports go only downwards", name, rel)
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
				if slices.Contains(r.only, name) || (r.onlyKind != 0 && kinds[name] == r.onlyKind) {
					continue
				}
				who := strings.Join(r.only, ", ")
				if r.onlyKind == support {
					who = "the support packages"
				}
				t.Errorf("%s imports %s: only %s may import %s", name, rel, who, r.path)
			}
		}

		// Other tests use the real database and surfaces, so the order does not bind them.
		if kinds[name] != leaf {
			continue
		}
		for _, imp := range slices.Concat(pkg.TestImports, pkg.XTestImports) {
			rel, own := relative(module, imp)
			if own && rel != name && kinds[rel] != support {
				t.Errorf("the tests of %s import %s: a leaf's tests may import only it and a support package", name, rel)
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

// A feature that declares Register has a row in restricted that keeps the
// surfaces from importing it, and a row there names a feature that registers.
func TestRegisteringFeaturesAreRestricted(t *testing.T) {
	root := filepath.Join("..", "..")
	pkgs := modulePackages(t, root)
	restrictedNot := map[string]bool{}
	for _, r := range restricted {
		if r.not != nil {
			restrictedNot[r.path] = true
		}
	}
	for _, row := range order {
		pkg, ok := pkgs[row.pkg]
		if !ok {
			continue
		}
		registers := false
		for _, name := range pkg.GoFiles {
			f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(pkg.Dir, name), nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("parse %s: %v", filepath.Join(pkg.Dir, name), err)
			}
			for _, decl := range f.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "Register" {
					registers = true
				}
			}
		}
		switch {
		case registers && !restrictedNot[row.pkg]:
			t.Errorf("%s declares Register but has no row in restricted that keeps the surfaces from importing it", row.pkg)
		case !registers && restrictedNot[row.pkg]:
			t.Errorf("%s has a row in restricted for a feature that registers, but declares no Register", row.pkg)
		}
	}
}
