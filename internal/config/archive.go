package config

import (
	"bytes"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Archive is what a backup keeps of the configuration, for a restore on another
// host: never a secret's value, only the names of the variables that hold them.
type Archive struct {
	// File is the configuration file without its comments, a secret written in it
	// left empty; nil when the server runs without one.
	File []byte
	// Variables must be set on the new host: the references without a default,
	// the KAZARI_* variables origin records and the variable of each secret the
	// copy leaves empty.
	Variables []string
	// Defaults are referenced with a default, which applies where they are unset.
	Defaults []string
}

// Archived reads the file at path ("" when there is none) into an Archive.
func Archived(path string, origin Origin) (Archive, error) {
	names := map[string]bool{}
	for _, s := range origin.Keys {
		if s.Env != "" {
			names[s.Env] = true
		}
	}
	var a Archive
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return Archive{}, fmt.Errorf("config: %w", err)
		}
		if a.File, err = archivedFile(data, names); err != nil {
			return Archive{}, fmt.Errorf("config: %s: %w", path, err)
		}
	}
	for name, required := range names {
		if required {
			a.Variables = append(a.Variables, name)
		} else {
			a.Defaults = append(a.Defaults, name)
		}
	}
	slices.Sort(a.Variables)
	slices.Sort(a.Defaults)
	return a, nil
}

// archivedFile marks in names each variable data refers to, true where it has no
// default, and returns data with its secrets emptied. Comments go too: an old
// value left commented out is still a secret.
func archivedFile(data []byte, names map[string]bool) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if doc.Kind == 0 {
		return []byte{}, nil
	}
	collectReferences(&doc, names, map[*yaml.Node]bool{})
	r := redactor{names: names, seen: map[*yaml.Node]bool{}}
	r.walk(&doc, reflect.TypeFor[Config](), "")
	stripComments(&doc, map[*yaml.Node]bool{})
	out, err := yaml.Marshal(&doc)
	if err != nil {
		return nil, err
	}
	// A document of nothing, such as a lone tag, is no file at all, as it reads back.
	if len(bytes.TrimSpace(out)) == 0 {
		return []byte{}, nil
	}
	return out, nil
}

func stripComments(n *yaml.Node, seen map[*yaml.Node]bool) {
	if seen[n] {
		return
	}
	seen[n] = true
	n.HeadComment, n.LineComment, n.FootComment = "", "", ""
	for _, c := range n.Content {
		stripComments(c, seen)
	}
}

// collectReferences marks each ${NAME} in names, true when it has no default: the
// file fails to load where such a NAME is unset.
func collectReferences(n *yaml.Node, names map[string]bool, seen map[*yaml.Node]bool) {
	if seen[n] {
		return
	}
	seen[n] = true
	if n.Kind == yaml.ScalarNode {
		for _, ref := range references(n.Value) {
			name, _, hasDef := strings.Cut(ref, ":-")
			if isEnvName(name) {
				names[name] = names[name] || !hasDef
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
	names map[string]bool
	seen  map[*yaml.Node]bool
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
				r.names[envName(key)] = true
			}
			continue
		}
		r.walk(v, f.Type, key)
	}
}

// empty clears each value under n but a lone ${NAME}, and reports whether it
// cleared one. Text around a reference, or a reference's default, may be the
// secret itself, so "Bearer ${TOKEN}" is cleared too.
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
	if strings.TrimSpace(n.Value) == "" || n.ShortTag() == "!!null" {
		return false
	}
	name, ok := strings.CutPrefix(n.Value, "${")
	if !ok {
		return true
	}
	name, ok = strings.CutSuffix(name, "}")
	return !ok || !isEnvName(name)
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
