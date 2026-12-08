package oauth

import "github.com/PeterBooker/kazari/internal/db"

type Store = store

func NewStore(d *db.DB) *Store { return &store{db: d} }

var (
	ParseDocument = parseDocument
	CacheLifetime = cacheLifetime
)

const (
	CIMDMaxBytes   = cimdMaxBytes
	CIMDDefaultAge = cimdDefaultAge
	CIMDMinAge     = cimdMinAge
	CIMDMaxAge     = cimdMaxAge
	ExpiredBatch   = expiredBatch
)
