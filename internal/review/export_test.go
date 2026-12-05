package review

import "github.com/PeterBooker/kazari/internal/db"

type Store = store

func NewStore(d *db.DB) *Store { return &store{db: d} }

// SpanSteps returns how many bytes of text spans looks at to find every
// place exact is in it, and how many places there are.
func SpanSteps(text, exact string) (steps, places int) {
	for range countedSpans(text, exact, &steps) {
		places++
	}
	return steps, places
}

// Kept returns the bytes of element text a document holds.
func (d *Document) Kept() int {
	n := 0
	for _, e := range d.elements {
		n += len(e.own) + len(e.all)
	}
	return n
}
