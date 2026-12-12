package config

import (
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Archived is what a backup keeps of the configuration, for a restore on another
// host: the file at path ("" when there is none) and the names, never the values,
// of the environment variables the instance reads. Those are the references
// without a default in the file, the KAZARI_* variables origin records and the
// variable of each secret written in the file itself, whose value the copy leaves
// empty. A file without such a secret is kept byte for byte, comments included.
func Archived(path string, origin Origin) (file []byte, variables []string, err error) {
	names := map[string]bool{}
	for _, s := range origin.Keys {
		if s.Env != "" {
			names[s.Env] = true
		}
	}
	if path != "" {
		if file, err = os.ReadFile(path); err != nil {
			return nil, nil, fmt.Errorf("config: %w", err)
		}
		if file, err = archivedFile(file, names); err != nil {
			return nil, nil, fmt.Errorf("config: %s: %w", path, err)
		}
	}
	return file, slices.Sorted(maps.Keys(names)), nil
}

func archivedFile(data []byte, names map[string]bool) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if doc.Kind == 0 {
		return data, nil
	}
	collectReferences(&doc, names, map[*yaml.Node]bool{})
	r := redactor{names: names, seen: map[*yaml.Node]bool{}}
	r.walk(&doc, reflect.TypeFor[Config](), "")
	if !r.changed {
		return data, nil
	}
	return yaml.Marshal(&doc)
}

// collectReferences adds each ${NAME} without a default: the file fails to load
// where NAME is unset.
func collectReferences(n *yaml.Node, names map[string]bool, seen map[*yaml.Node]bool) {
	if seen[n] {
		return
	}
	seen[n] = true
	if n.Kind == yaml.ScalarNode {
		for _, ref := range references(n.Value) {
			if name, _, hasDef := strings.Cut(ref, ":-"); !hasDef && isEnvName(name) {
				names[name] = true
			}
		}
	}
	for _, c := range n.Content {
		collectReferences(c, names, seen)
	}
}

// references returns what each ${...} in s holds, past $$ escapes, as expandNode reads them.
func references(s string) []string {
	var out []string
	for i := 0; i+1 < len(s); i++ {
		if s[i] != '$' {
			continue
		}
		switch s[i+1] {
		case '$':
			i++
		case '{':
			end := strings.IndexByte(s[i+2:], '}')
			if end < 0 {
				return out
			}
			out = append(out, s[i+2:i+2+end])
			i += 2 + end
		}
	}
	return out
}

type redactor struct {
	names   map[string]bool
	seen    map[*yaml.Node]bool
	changed bool
}

// walk follows the configuration's types, as checkKeysIn does, to the keys tagged secret.
func (r *redactor) walk(n *yaml.Node, t reflect.Type, prefix string) {
	if n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	if r.seen[n] {
		return
	}
	r.seen[n] = true
	if n.Kind == yaml.DocumentNode {
		for _, c := range n.Content {
			r.walk(c, t, prefix)
		}
		return
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || n.Kind != yaml.MappingNode {
		return
	}
	fields := map[string]reflect.StructField{}
	for f := range t.Fields() {
		if name := keyName(f); name != "" {
			fields[name] = f
		}
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.ShortTag() == "!!merge" {
			targets := []*yaml.Node{v}
			if v.Kind == yaml.SequenceNode {
				targets = v.Content
			}
			for _, m := range targets {
				r.walk(m, t, prefix)
			}
			continue
		}
		f, ok := fields[k.Value]
		if !ok {
			continue
		}
		key := k.Value
		if prefix != "" {
			key = prefix + "." + key
		}
		if f.Tag.Get("secret") == "true" {
			if r.empty(v) {
				r.changed = true
				r.names[envName(key)] = true
			}
			continue
		}
		r.walk(v, f.Type, key)
	}
}

// empty clears each value under n written without a reference, and reports whether it cleared one.
// A value with a reference keeps its text: "Bearer ${TOKEN}" holds the secret in TOKEN.
func (r *redactor) empty(n *yaml.Node) bool {
	switch n.Kind {
	case yaml.AliasNode:
		// The anchor's value stays where it is written, which is no secret key.
		if n.Alias == nil || !hasLiteral(n.Alias, map[*yaml.Node]bool{}) {
			return false
		}
		*n = yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Line: n.Line, Column: n.Column}
		return true
	case yaml.ScalarNode:
		if !literal(n) {
			return false
		}
		n.Value, n.Tag, n.Style = "", "!!str", yaml.DoubleQuotedStyle
		return true
	case yaml.MappingNode:
		cleared := false
		for i := 1; i < len(n.Content); i += 2 {
			cleared = r.empty(n.Content[i]) || cleared
		}
		return cleared
	case yaml.SequenceNode:
		cleared := false
		for _, c := range n.Content {
			cleared = r.empty(c) || cleared
		}
		return cleared
	}
	return false
}

func literal(n *yaml.Node) bool {
	return strings.TrimSpace(n.Value) != "" && n.ShortTag() != "!!null" && len(references(n.Value)) == 0
}

func hasLiteral(n *yaml.Node, seen map[*yaml.Node]bool) bool {
	if seen[n] {
		return false
	}
	seen[n] = true
	switch n.Kind {
	case yaml.ScalarNode:
		return literal(n)
	case yaml.AliasNode:
		return n.Alias != nil && hasLiteral(n.Alias, seen)
	}
	for _, c := range n.Content {
		if hasLiteral(c, seen) {
			return true
		}
	}
	return false
}

// envName is the KAZARI_* variable that overrides key, as applyEnv names it.
func envName(key string) string {
	return envPrefix + "_" + strings.ToUpper(strings.ReplaceAll(key, ".", "_"))
}
