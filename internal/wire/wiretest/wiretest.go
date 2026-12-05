// Package wiretest checks conversions to wire types: a wire field still zero after a
// conversion must be named by the test, so a field forgotten in its conversion fails.
package wiretest

import (
	"reflect"
	"slices"
	"time"
)

// Unset names v's fields left zero, as Type.Field.Field, sorted; a field named in skip is
// never named, for one a conversion leaves to someone else.
func Unset(v any, skip ...string) []string {
	rv := reflect.Indirect(reflect.ValueOf(v))
	var out []string
	walk(rv, rv.Type().Name(), skip, &out)
	slices.Sort(out)
	return slices.Compact(out)
}

func walk(v reflect.Value, path string, skip []string, out *[]string) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			walk(v.Elem(), path, skip, out)
		}
	case reflect.Slice:
		for i := range v.Len() {
			walk(v.Index(i), path, skip, out)
		}
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			return
		}
		for i := range v.NumField() {
			field := v.Type().Field(i).Name
			if slices.Contains(skip, field) {
				continue
			}
			name := path + "." + field
			if v.Field(i).IsZero() {
				*out = append(*out, name)
				continue
			}
			walk(v.Field(i), name, skip, out)
		}
	}
}
