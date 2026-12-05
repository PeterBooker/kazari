package cli

// Parsers of outside text for fuzz targets, and journald, which needs a real file.
var (
	NormalizeURL   = normalizeURL
	ExtractBundle  = extractBundle
	ErrUnsafeEntry = errUnsafeEntry
	Journald       = journald
)

func IgnoreMatch(rules, rel string, dir bool) (matched, include bool) {
	return parseIgnore(rules).match(rel, dir)
}
