package config_test

import (
	"bufio"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/config"
)

const configurationDoc = "../../docs/configuration.md"

// TestDocumentedKeys checks the key tables under "## Keys" in docs/configuration.md
// against config.Config: a "### `section`" heading per section ("### Top level"
// for the keys outside one), and a row per key in that section's table.
func TestDocumentedKeys(t *testing.T) {
	documented, err := documentedKeys(configurationDoc)
	if err != nil {
		t.Fatal(err)
	}
	keys := configKeys(reflect.TypeFor[config.Config](), "")
	for _, key := range keys {
		if !documented[key] {
			t.Errorf("%s: key %s has no row in its section's table", configurationDoc, key)
		}
	}
	for key := range documented {
		if !slices.Contains(keys, key) {
			t.Errorf("%s: documents %s, which is not a key", configurationDoc, key)
		}
	}
}

// configKeys lists the dotted path of every key that holds a value, not a section.
func configKeys(t reflect.Type, path string) []string {
	var keys []string
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if !f.IsExported() || name == "" || name == "-" {
			continue
		}
		if path != "" {
			name = path + "." + name
		}
		ft := f.Type
		if ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if isSection(ft) {
			keys = append(keys, configKeys(ft, name)...)
			continue
		}
		keys = append(keys, name)
	}
	return keys
}

var (
	sectionHeading = regexp.MustCompile("^### (?:`([a-z_.]+)`|(Top level))$")
	keyRow         = regexp.MustCompile("^\\| `([a-z_]+)` +\\|")
)

func documentedKeys(path string) (map[string]bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	keys := map[string]bool{}
	inKeys, section, inSection := false, "", false
	s := bufio.NewScanner(f)
	for s.Scan() {
		line := s.Text()
		switch {
		case strings.HasPrefix(line, "## "):
			inKeys, inSection = line == "## Keys", false
		case strings.HasPrefix(line, "### "):
			m := sectionHeading.FindStringSubmatch(line)
			inSection = inKeys && m != nil
			if inSection {
				section = m[1]
			}
		case inSection:
			if m := keyRow.FindStringSubmatch(line); m != nil {
				key := m[1]
				if section != "" {
					key = section + "." + key
				}
				keys[key] = true
			}
		}
	}
	return keys, s.Err()
}
