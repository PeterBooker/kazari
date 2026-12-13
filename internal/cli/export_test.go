package cli

// Parsers of outside text for fuzz targets, and journald, which needs a real file.
var (
	NormalizeURL   = normalizeURL
	ExtractBundle  = extractBundle
	ErrUnsafeEntry = errUnsafeEntry
	Journald       = journald
	UnchangedAfter = unchangedAfter
)

func IgnoreMatch(rules, rel string, dir bool) (matched, include bool, err error) {
	r, err := parseIgnore(rules)
	if err != nil {
		return false, false, err
	}
	matched, include = r.match(rel, dir)
	return matched, include, nil
}

// ValidateInit is kazari init's check of its answers; RenderInit what it writes for them.
func ValidateInit(base, email, provider string, dns map[string]string) error {
	return setup{base: base, email: email, provider: provider, dns: dns}.validate()
}

func RenderInit(base, email, provider string, dns map[string]string) (yml, env []byte, err error) {
	return render(setup{base: base, email: email, provider: provider, dns: dns})
}
