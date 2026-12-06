package publisher

import "github.com/PeterBooker/kazari/internal/db"

var (
	UnverifiedIssuer = unverifiedIssuer
	CleanRef         = cleanRef
	Pick             = pick
)

type Store = store

func NewStore(d *db.DB) *Store { return &store{db: d} }
