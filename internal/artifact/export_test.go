package artifact

import "github.com/PeterBooker/kazari/internal/csp"

func StoreOf(s *Service) *Store { return s.store }

// HookStore runs fn as each of s's store methods starts, with the method's
// span name, and what fn returns, when not nil, as the method ends.
func HookStore(s *Service, fn func(method string) func()) { s.store.hook = fn }

const (
	UnreferencedBlobsQuery = unreferencedBlobs
	ShareLinkQuery         = artifactShareLink
)

// SetGCBatch makes CollectGarbage select n blobs at a time.
func SetGCBatch(s *Service, n int) { s.gcBatch = n }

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
	return printable(c.out)
}

func CheckCacheSize(s *Service) (entries int, bytes int64) {
	return s.refs.Size()
}

// HoldBlobs takes the read side of blobMu, as a publish in progress does, until the returned func is called.
func HoldBlobs(s *Service) (release func()) {
	s.blobMu.RLock()
	return s.blobMu.RUnlock
}

// ListStatement is the statement and arguments List runs for q.
func ListStatement(q ListQuery) (string, []any, error) {
	query, args, _, err := listQuery(q)
	return query, args, err
}
