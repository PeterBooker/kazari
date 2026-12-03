package headers

import (
	"slices"
	"strconv"
	"strings"
)

// directive is one Cache-Control directive: a name, and seconds when it
// takes them.
type directive struct {
	name    string
	seconds int64
	timed   bool
}

type directives []directive

// flags are the directives without a value that a file may set.
var flags = []string{"public", "private", "no-cache", "no-store", "no-transform", "must-revalidate",
	"proxy-revalidate", "must-understand", "immutable"}

// The directives that give a cache time: for how long a response is fresh,
// and for how long past that it may still be used.
var (
	fresh = []string{"max-age", "s-maxage"}
	stale = []string{"stale-while-revalidate", "stale-if-error"}
)

// maxSeconds stands for any lifetime too long to count.
const maxSeconds = 1 << 40

// cacheControl reads a Cache-Control value as a list of the directives a
// file may set, and returns the first part that is not one of them. Caches
// disagree on what an odd value means, so nothing else is passed on.
func cacheControl(value string) (directives, string) {
	var out directives
	for part := range strings.SplitSeq(value, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, arg, hasArg := strings.Cut(part, "=")
		name = strings.ToLower(name)
		switch {
		case !hasArg && slices.Contains(flags, name):
			out = append(out, directive{name: name})
		case hasArg && (slices.Contains(fresh, name) || slices.Contains(stale, name)):
			n, ok := seconds(arg)
			if !ok {
				return nil, part
			}
			out = append(out, directive{name: name, seconds: n, timed: true})
		default:
			return nil, part
		}
	}
	return out, ""
}

func seconds(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n > maxSeconds {
		return maxSeconds, true
	}
	return n, true
}

func (d directives) String() string {
	parts := make([]string, len(d))
	for i, x := range d {
		parts[i] = x.name
		if x.timed {
			parts[i] += "=" + strconv.FormatInt(x.seconds, 10)
		}
	}
	return strings.Join(parts, ", ")
}

// LimitCache returns the Cache-Control value with the time it gives a cache
// cut to limit seconds: the freshest lifetime and the time a stale response
// may be used after it add up to limit at most. A part that is not a
// directive a file may set is dropped.
func LimitCache(value string, limit int64) string {
	var kept directives
	for part := range strings.SplitSeq(value, ",") {
		if d, unknown := cacheControl(part); unknown == "" {
			kept = append(kept, d...)
		}
	}
	limit = max(limit, 0)
	var longest int64
	for i := range kept {
		if slices.Contains(fresh, kept[i].name) {
			kept[i].seconds = min(kept[i].seconds, limit)
			longest = max(longest, kept[i].seconds)
		}
	}
	for i := range kept {
		if slices.Contains(stale, kept[i].name) {
			kept[i].seconds = min(kept[i].seconds, limit-longest)
		}
	}
	return kept.String()
}
