package backup

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// The archive's config/ carries what a restore on another host needs besides the
// data: the configuration file the server started with and the names of the
// environment variables it reads, never their values. A restore leaves it out of
// the data directory, where the server would never read it, and reports it.
const (
	carriedDir    = "config"
	configEntry   = carriedDir + "/kazari.yaml"
	variablesName = carriedDir + "/variables"
)

// maxVariables bounds what a restore reads of a list of names from an archive.
const maxVariables = 64 << 10

var ErrVariables = errors.New("backup: config/variables is not a list of variable names, one a line")

const variablesHeader = "# The environment variables the configuration reads, one a line; their values are not kept.\n" +
	"# A name followed by \"default\" has a default in kazari.yaml, which applies where it is unset.\n"

// defaultMark follows a name that has a default.
const defaultMark = "default"

// FormatVariables lists the names that must be set, then those with a default.
func FormatVariables(variables, defaults []string) []byte {
	var b bytes.Buffer
	b.WriteString(variablesHeader)
	for _, n := range variables {
		b.WriteString(n)
		b.WriteByte('\n')
	}
	for _, n := range defaults {
		b.WriteString(n + " " + defaultMark + "\n")
	}
	return b.Bytes()
}

// ParseVariables reads FormatVariables: blank lines and # comments aside, each line
// is one name, followed by "default" when it has one, which the restore prints. A
// name listed both ways must be set.
func ParseVariables(data []byte) (variables, defaults []string, err error) {
	if len(data) > maxVariables {
		return nil, nil, ErrVariables
	}
	for line := range bytes.Lines(data) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		name, mark, marked := bytes.Cut(line, []byte(" "))
		if !isVariable(name) || marked && string(bytes.TrimSpace(mark)) != defaultMark {
			return nil, nil, ErrVariables
		}
		if marked {
			defaults = append(defaults, string(name))
		} else {
			variables = append(variables, string(name))
		}
	}
	slices.Sort(variables)
	variables = slices.Compact(variables)
	slices.Sort(defaults)
	defaults = slices.DeleteFunc(slices.Compact(defaults), func(n string) bool {
		_, found := slices.BinarySearch(variables, n)
		return found
	})
	return variables, defaults, nil
}

func isVariable(s []byte) bool {
	for i, c := range s {
		switch {
		case c == '_', c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9' && i > 0:
		default:
			return false
		}
	}
	return len(s) > 0
}

// Carried is what a backup holds of the instance's configuration.
type Carried struct {
	// Config is true when the backup holds config/kazari.yaml.
	Config    bool     `json:"config"`
	Variables []string `json:"variables,omitempty"`
	// Defaults have a default in the file, which applies where they are unset.
	Defaults []string `json:"defaults,omitempty"`
}

// readCarried reads what dir, a backup directory or an unpacked archive, carries; a backup without config/ carries nothing.
func readCarried(dir string) (Carried, error) {
	var c Carried
	fi, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(configEntry)))
	switch {
	case err == nil:
		c.Config = fi.Mode().IsRegular()
	case !errors.Is(err, fs.ErrNotExist):
		return c, fmt.Errorf("backup: %w", err)
	}
	f, err := os.Open(filepath.Join(dir, filepath.FromSlash(variablesName)))
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, fmt.Errorf("backup: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxVariables+1))
	if err != nil {
		return c, fmt.Errorf("backup: %w", err)
	}
	c.Variables, c.Defaults, err = ParseVariables(data)
	return c, err
}
