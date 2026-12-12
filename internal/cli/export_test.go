package cli

import "context"

// Parsers of outside text for fuzz targets, journald, which needs a real file, and the report of a carried configuration.
var (
	NormalizeURL   = normalizeURL
	ExtractBundle  = extractBundle
	ErrUnsafeEntry = errUnsafeEntry
	Journald       = journald
	CarriedText    = carriedText
)

func IgnoreMatch(rules, rel string, dir bool) (matched, include bool) {
	return parseIgnore(rules).match(rel, dir)
}

// PrepareStateDir is restore-backup's systemd step with the commands it runs replaced.
func PrepareStateDir(ctx context.Context, unit, libDir, dataDir string, run func(ctx context.Context, name string, args ...string) ([]byte, error)) (bool, error) {
	return stateDir{unit: unit, libDir: libDir, run: run}.prepare(ctx, dataDir)
}
