package views

import (
	"net/http"
	"strconv"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/httpx"
)

// ErrOff is every views route's answer with analytics off.
var ErrOff = errcode.New(errcode.NotFound, "analytics is off on this instance; set analytics.enabled to count page views")

// rest serves the views routes; s is nil with analytics off.
type rest struct{ s *Service }

func (h rest) routes() []httpx.Route {
	return []httpx.Route{
		{Pattern: "GET /v1/views", Scope: auth.ScopeRead, Handler: h.summary},
		{Pattern: "GET /v1/artifacts/{slug}/views", Scope: auth.ScopeRead, Handler: h.report},
	}
}

// adminRoutes serve the admin, for whom the summary is always the instance's.
func (h rest) adminRoutes() []httpx.Route {
	return []httpx.Route{
		{Pattern: "GET /v1/views", Handler: h.instance},
		{Pattern: "GET /v1/artifacts/{slug}/views", Handler: h.report},
	}
}

// days reads ?days, or the default range; the service checks it.
func (h rest) days(r *http.Request) (int, error) {
	if h.s == nil {
		return 0, ErrOff
	}
	q := r.URL.Query().Get("days")
	if q == "" {
		return h.s.DefaultRange(), nil
	}
	days, err := strconv.Atoi(q)
	if err != nil {
		return 0, httpx.Invalid("days must be a whole number")
	}
	return days, nil
}

func (h rest) summary(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	if h.s == nil {
		return ErrOff
	}
	scope, err := ParseScope(r.URL.Query().Get("scope"))
	if err != nil {
		return err
	}
	return h.serveSummary(w, r, p, scope)
}

func (h rest) instance(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	return h.serveSummary(w, r, p, ScopeInstance)
}

func (h rest) serveSummary(w http.ResponseWriter, r *http.Request, p auth.Principal, scope Scope) error {
	days, err := h.days(r)
	if err != nil {
		return err
	}
	s, err := h.s.Summary(r.Context(), artifact.ActorOf(p), scope, days)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, s.View())
	return nil
}

func (h rest) report(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	days, err := h.days(r)
	if err != nil {
		return err
	}
	rep, err := h.s.Report(r.Context(), artifact.ActorOf(p), r.PathValue("slug"), days)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, rep.View())
	return nil
}
