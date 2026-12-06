package views

import "github.com/PeterBooker/kazari/internal/db"

type Store = store

func NewStore(d *db.DB) *Store { return &store{db: d} }

type Filter = filter

// Mine is the pages owner holds within slugs; Every is every page within them.
func Mine(owner string, slugs ...string) Filter {
	return filter{owner: owner, mine: true, slugs: slugs}
}

func Every(slugs ...string) Filter { return filter{slugs: slugs} }
