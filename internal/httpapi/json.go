// Package httpapi serves the user API on the api host and the admin API on the
// admin host, and the routes features register with httpx beside its own.
package httpapi

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/httpx"
	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/present"
)

// ErrGrantNotFound makes DELETE /v1/grants/{id} answer 404.
var ErrGrantNotFound = errcode.Shown(errcode.NotFound, "httpapi: grant not found", "grant not found")

type base struct {
	*httpx.Responder
	log   *slog.Logger
	links present.Links
}

func newBase(log *slog.Logger, links present.Links, p instrument.Providers) base {
	if log == nil {
		log = slog.Default()
	}
	return base{Responder: httpx.NewResponder(log, p), log: log, links: links}
}

func listQuery(r *http.Request) (artifact.ListQuery, error) {
	q := r.URL.Query()
	limit, err := httpx.QueryInt(r, "limit")
	if err != nil {
		return artifact.ListQuery{}, err
	}
	lq := artifact.ListQuery{
		Mine:       q.Get("mine"),
		Stale:      q.Get("stale"),
		Deleted:    q.Get("deleted"),
		Search:     q.Get("q"),
		Visibility: q.Get("visibility"),
		Cursor:     q.Get("cursor"),
		Limit:      limit,
	}
	for k, vs := range q {
		key, ok := strings.CutPrefix(k, "metadata.")
		if !ok || len(vs) == 0 {
			continue
		}
		if lq.Metadata == nil {
			lq.Metadata = map[string]string{}
		}
		lq.Metadata[key] = vs[0]
	}
	return lq, nil
}
