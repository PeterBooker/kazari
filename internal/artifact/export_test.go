package artifact

import "github.com/PeterBooker/kazari/internal/csp"

// GCWaiting reports whether CollectGarbage waits on blobMu (a pending writer
// makes TryRLock fail), so tests need no sleep. Only meaningful while a
// publish holds the read side.
func GCWaiting(s *Service) bool {
	if s.blobMu.TryRLock() {
		s.blobMu.RUnlock()
		return false
	}
	return true
}

var SplitLinkCookie = splitLinkCookie

func CheckPage(policy string, override bool, page string, data []byte, paths ...string) []string {
	have := map[string]bool{page: true}
	for _, p := range paths {
		have[p] = true
	}
	c := checker{have: have, policy: csp.Parse(policy), checkCSP: policy != "", override: override, seen: map[string]bool{}}
	kind := checkKind(page)
	if kind == "" {
		kind = "html"
	}
	c.check(page, parseRefs(kind, page, data))
	return c.out
}

func CheckCacheSize(s *Service) (entries int, bytes int64) {
	return s.refs.Size()
}
