package config_test

import (
	"encoding"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"go.yaml.in/yaml/v4"

	"github.com/PeterBooker/kazari/internal/config"
	"github.com/PeterBooker/kazari/internal/units"
)

var updateReference = flag.Bool("update", false, "rewrite deploy/kazari.reference.yaml")

const referencePath = "../../deploy/kazari.reference.yaml"

// referenceExamples are written in place of the default, verbatim: a key
// without a default, a secret as a reference to the environment, and the
// values of an optional block, which is written commented out.
var referenceExamples = map[string]string{
	"base_domain":                        "art.example.com",
	"tls.dns.api_token":                  "${KAZARI_TLS_DNS_API_TOKEN}",
	"auth.admin_token":                   "${KAZARI_AUTH_ADMIN_TOKEN:-}",
	"auth.local.enabled":                 "true",
	"auth.oidc.issuer":                   "https://login.microsoftonline.com/<tenant-id>/v2.0",
	"auth.oidc.client_secret":            "${KAZARI_AUTH_OIDC_CLIENT_SECRET}",
	"auth.oidc.allowed_domains":          "[example.com]",
	"auth.oidc.auto_provision":           "true",
	"auth.oidc.token_key":                "${KAZARI_AUTH_OIDC_TOKEN_KEY}",
	"telemetry.traces.sample_ratio":      "1.0",
	"telemetry.traces.site_sample_ratio": "0.01",
}

func TestReferenceFile(t *testing.T) {
	want, err := referenceYAML()
	if err != nil {
		t.Fatal(err)
	}
	if *updateReference {
		if err := os.WriteFile(referencePath, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(referencePath)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(strings.Split(want, "\n"), strings.Split(string(got), "\n")); diff != "" {
		t.Errorf("%s differs from the configuration structs (-generated +file):\n%s\nrun go test ./internal/config -run TestReferenceFile -update", referencePath, diff)
	}
}

// referenceYAML writes every key of config.Config with its default, and the
// doc comment of its field above or beside it. A section takes the doc comment
// of its struct type; one on the field that holds it is for Go readers.
func referenceYAML() (string, error) {
	t := reflect.TypeFor[config.Config]()
	w := &reference{
		docs:   map[string]map[string]typeDoc{},
		module: strings.TrimSuffix(t.PkgPath(), "/internal/config"),
		root:   filepath.Join("..", ".."),
		shown:  map[string]bool{},
	}
	head, err := w.typeDoc(t)
	if err != nil {
		return "", err
	}
	w.comment(head.doc, 0, -1)
	w.section(t, reflect.ValueOf(config.Default()), "", 0, -1)
	for key := range referenceExamples {
		if !w.shown[key] {
			w.errs = append(w.errs, fmt.Errorf("referenceExamples: %s is not a key", key))
		}
	}
	return w.b.String(), errors.Join(w.errs...)
}

type typeDoc struct {
	doc    string
	fields map[string]string
}

type reference struct {
	b            strings.Builder
	docs         map[string]map[string]typeDoc // by package path, then type name
	module, root string
	shown        map[string]bool // the examples written
	errs         []error
}

// typeDoc parses the Go source of t's package, found under the module root by its import path.
func (w *reference) typeDoc(t reflect.Type) (typeDoc, error) {
	pkg := t.PkgPath()
	types, ok := w.docs[pkg]
	if !ok {
		rel, found := strings.CutPrefix(pkg, w.module+"/")
		if !found {
			return typeDoc{}, fmt.Errorf("%s: not in module %s", pkg, w.module)
		}
		var err error
		if types, err = parseTypeDocs(filepath.Join(w.root, filepath.FromSlash(rel))); err != nil {
			return typeDoc{}, err
		}
		w.docs[pkg] = types
	}
	d, ok := types[t.Name()]
	if !ok {
		return typeDoc{}, fmt.Errorf("%s.%s: type not found in the source", pkg, t.Name())
	}
	return d, nil
}

func parseTypeDocs(dir string) (map[string]typeDoc, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	out := map[string]typeDoc{}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts := spec.(*ast.TypeSpec)
				doc := ts.Doc
				if doc == nil && len(gd.Specs) == 1 {
					doc = gd.Doc
				}
				d := typeDoc{doc: doc.Text(), fields: map[string]string{}}
				if st, ok := ts.Type.(*ast.StructType); ok {
					for _, field := range st.Fields.List {
						for _, n := range field.Names {
							d.fields[n.Name] = field.Doc.Text()
						}
					}
				}
				out[ts.Name.Name] = d
			}
		}
	}
	return out, nil
}

// section writes the fields of the struct v at indent; from commentAt on (-1: nowhere) every line is commented out.
func (w *reference) section(t reflect.Type, v reflect.Value, path string, indent, commentAt int) {
	owner, err := w.typeDoc(t)
	if err != nil {
		w.errs = append(w.errs, err)
		return
	}
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if !f.IsExported() || name == "" || name == "-" {
			continue
		}
		key := name
		if path != "" {
			key = path + "." + name
		}
		doc := owner.fields[f.Name]
		fv := v.Field(i)
		ft := f.Type
		at := commentAt
		if ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
			if fv.IsNil() {
				fv = reflect.New(ft).Elem()
				if at < 0 {
					at = indent
				}
			} else {
				fv = fv.Elem()
			}
		}
		if isSection(ft) {
			sd, err := w.typeDoc(ft)
			if err != nil {
				w.errs = append(w.errs, err)
				continue
			}
			if indent == 0 {
				w.b.WriteString("\n")
			}
			w.comment(sd.doc, indent, at)
			w.line(name+":", indent, at)
			w.section(ft, fv, key, indent+2, at)
			continue
		}
		value, ok := referenceExamples[key]
		w.shown[key] = ok
		if !ok {
			if at >= 0 && commentAt < 0 {
				w.errs = append(w.errs, fmt.Errorf("%s: unset by default, so it needs an example in referenceExamples", key))
				continue
			}
			if value, err = formatValue(fv); err != nil {
				w.errs = append(w.errs, fmt.Errorf("%s: %w", key, err))
				continue
			}
		}
		w.scalar(name+": "+value, doc, indent, at)
	}
}

func isSection(t reflect.Type) bool {
	return t.Kind() == reflect.Struct && !t.Implements(reflect.TypeFor[encoding.TextMarshaler]())
}

const (
	commentColumn = 37
	inlineWidth   = 100
	wrapWidth     = 80
)

// scalar puts a one-line doc beside the key when it fits, else above it.
func (w *reference) scalar(text, doc string, indent, commentAt int) {
	doc = strings.TrimSpace(doc)
	prefix := linePrefix(indent, commentAt) + text
	if doc != "" && !strings.Contains(doc, "\n\n") {
		one := strings.Join(strings.Fields(doc), " ")
		pad := max(commentColumn-len(prefix), 1)
		if len(prefix)+pad+2+len(one) <= inlineWidth {
			w.b.WriteString(prefix + strings.Repeat(" ", pad) + "# " + one + "\n")
			return
		}
	}
	if indent == 0 && doc != "" {
		w.b.WriteString("\n")
	}
	w.comment(doc, indent, commentAt)
	w.b.WriteString(prefix + "\n")
}

func (w *reference) line(text string, indent, commentAt int) {
	w.b.WriteString(linePrefix(indent, commentAt) + text + "\n")
}

// comment writes doc wrapped, its paragraphs kept apart by an empty comment line.
func (w *reference) comment(doc string, indent, commentAt int) {
	doc = strings.TrimSpace(doc)
	if doc == "" {
		return
	}
	prefix := linePrefix(indent, commentAt) + "#"
	for i, para := range strings.Split(doc, "\n\n") {
		if i > 0 {
			w.b.WriteString(prefix + "\n")
		}
		line := prefix
		for word := range strings.FieldsSeq(para) {
			if line != prefix && len(line)+1+len(word) > wrapWidth {
				w.b.WriteString(line + "\n")
				line = prefix
			}
			line += " " + word
		}
		w.b.WriteString(line + "\n")
	}
}

func linePrefix(indent, commentAt int) string {
	if commentAt < 0 {
		return strings.Repeat(" ", indent)
	}
	return strings.Repeat(" ", commentAt) + "# " + strings.Repeat(" ", indent-commentAt)
}

func formatValue(v reflect.Value) (string, error) {
	switch x := v.Interface().(type) {
	case units.Duration:
		d := x.Std()
		switch {
		case d == 0:
			return "0", nil
		case d%(24*time.Hour) == 0:
			return strconv.FormatInt(int64(d/(24*time.Hour)), 10) + "d", nil
		}
		return x.String(), nil
	case encoding.TextMarshaler:
		text, err := x.MarshalText()
		if err != nil {
			return "", err
		}
		return yamlString(string(text)), nil
	}
	switch v.Kind() {
	case reflect.String:
		return yamlString(v.String()), nil
	case reflect.Bool:
		return strconv.FormatBool(v.Bool()), nil
	case reflect.Int, reflect.Int64:
		return strconv.FormatInt(v.Int(), 10), nil
	case reflect.Float64:
		return strconv.FormatFloat(v.Float(), 'g', -1, 64), nil
	case reflect.Slice:
		items := make([]string, v.Len())
		for i := range items {
			s, err := formatValue(v.Index(i))
			if err != nil {
				return "", err
			}
			items[i] = s
		}
		return "[" + strings.Join(items, ", ") + "]", nil
	case reflect.Map:
		var pairs []string
		for _, k := range v.MapKeys() {
			val, err := formatValue(v.MapIndex(k))
			if err != nil {
				return "", err
			}
			pairs = append(pairs, yamlString(k.String())+": "+val)
		}
		slices.Sort(pairs)
		return "{" + strings.Join(pairs, ", ") + "}", nil
	}
	return "", fmt.Errorf("no format for %s", v.Type())
}

var plainScalar = regexp.MustCompile(`^[A-Za-z0-9/][A-Za-z0-9_./@<>%:+-]*$`)

// yamlString writes s plain when YAML reads it back as the same string, else double-quoted.
func yamlString(s string) string {
	if plainScalar.MatchString(s) {
		var back any
		if err := yaml.Unmarshal([]byte(s), &back); err == nil && back == s {
			return s
		}
	}
	var q strings.Builder
	enc := json.NewEncoder(&q)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(q.String(), "\n")
}
