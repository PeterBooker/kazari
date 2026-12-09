package review

import "github.com/PeterBooker/kazari/internal/db"

type Store = store

func NewStore(d *db.DB) *Store { return &store{db: d} }

func SpanSteps(text, exact string) (steps, places int) {
	for range countedSpans(text, exact, &steps) {
		places++
	}
	return steps, places
}

func (d *Document) Kept() int {
	n := 0
	for _, e := range d.elements {
		n += len(e.own) + len(e.all)
	}
	return n
}

var SetOpenThreads = setOpenThreads

// The statements of an Activity that names no slug.
var (
	ScopeSizeQuery                                                            = scopeSize
	ActivityScopeHeadQuery, ActivityScopeRowsQuery, ActivityScopeSkippedQuery = activityScope.head, activityScope.rows, activityScope.skipped
	ActivityHeadQuery                                                         = activityHeadOfEach
)
