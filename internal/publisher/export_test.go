package publisher

import "github.com/PeterBooker/kazari/internal/db"

var UnverifiedIssuer = unverifiedIssuer

type Store = store

func NewStore(d *db.DB) *Store { return &store{db: d} }
