package headers

import (
	"slices"
	"strconv"
	"strings"
)

type directive struct {
	name    string
	seconds int64
	timed   bool
}

type directives []directive

var flags = []string{"public", "private", "no-cache", "no-store", "no-transform", "must-revalidate",
	"proxy-revalidate", "must-understand", "immutable"}

// Directives that give a cache time: fresh, and stale (how long past fresh a response may be used).
var (
	fresh = []string{"max-age", "s-maxage"}
	stale = []string{"stale-while-revalidate", "stale-if-error"}
)

// maxSeconds stands for any lifetime too long to count.
const maxSeconds = 1 << 40

// cacheControl returns the first part that is not a directive a file may set; caches disagree on odd values, so none are passed on.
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

// LimitCache cuts the time the value gives a cache so the freshest lifetime plus the stale time is at most limit seconds; unknown parts are dropped.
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

// Revalidate makes the value ask a cache to revalidate every time: what gives a cache time
// (fresh and stale lifetimes, immutable) is dropped and no-cache added; no-store and private stay.
func Revalidate(value string) string {
	var kept directives
	for part := range strings.SplitSeq(value, ",") {
		d, unknown := cacheControl(part)
		if unknown != "" {
			continue
		}
		for _, x := range d {
			if x.timed || x.name == "immutable" || x.name == "no-cache" {
				continue
			}
			kept = append(kept, x)
		}
	}
	return append(kept, directive{name: "no-cache"}).String()
}
