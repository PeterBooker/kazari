package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

type Origin struct {
	File   string
	Preset string
	// EnvFiles are the dotenv files read; "(references only)" marks one that fed no KAZARI_* overrides.
	EnvFiles []string
	// Unreadable is a dotenv file that exists but could not be read, with the reason; it was skipped.
	Unreadable string
	// Ignored are KAZARI_* variables of a references-only dotenv file that no reference used.
	Ignored []string
	// Keys is absent for a key left at its default.
	Keys map[string]Source
}

// Source is where a key was set: a file line, a KAZARI_* variable, or both (the variable wins).
type Source struct {
	Line int // in Origin.File; 0 when the file does not set it
	// EnvFile is "" for the process environment.
	Env, EnvFile string
}

func (o Origin) Describe(key string) string {
	s, ok := o.Keys[key]
	if !ok {
		return "default"
	}
	var parts []string
	if s.Env != "" {
		env := s.Env
		if s.EnvFile != "" {
			env += " in " + s.EnvFile
		} else {
			env += " in the environment"
		}
		parts = append(parts, env)
	}
	if s.Line > 0 {
		line := fmt.Sprintf("line %d of %s", s.Line, o.File)
		if s.Env != "" {
			line = "over " + line
		}
		parts = append(parts, line)
	}
	return strings.Join(parts, ", ")
}

func (o Origin) Overrides() []string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(o.Keys)) {
		if o.Keys[k].Env != "" {
			out = append(out, k)
		}
	}
	return out
}

func (o Origin) Sources() map[string]string {
	out := make(map[string]string, len(o.Keys))
	for k := range o.Keys {
		out[k] = o.Describe(k)
	}
	return out
}

func (o Origin) Summary() string {
	src := o.File
	switch {
	case o.Preset != "":
		src = o.Preset
	case src == "":
		src = "environment only"
	}
	if len(o.EnvFiles) > 0 {
		src += " with " + strings.Join(o.EnvFiles, ", ")
	}
	return src
}
