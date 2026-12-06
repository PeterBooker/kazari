package views

import (
	"net/http"
	"strconv"

	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/httpx"
)

// ErrOff is every views route's answer with analytics off.
var ErrOff = errcode.New(errcode.NotFound, "analytics is off on this instance; set analytics.enabled to count page views")

// rest serves the views routes; s is nil with analytics off.
type rest struct{ s *Service }

func (h rest) adminRoutes() []httpx.Route {
	return []httpx.Route{
		{Pattern: "GET /v1/views", Handler: h.summary},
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

func (h rest) summary(w http.ResponseWriter, r *http.Request, _ auth.Principal) error {
	days, err := h.days(r)
	if err != nil {
		return err
	}
	s, err := h.s.Summary(r.Context(), days)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, s.View())
	return nil
}

func (h rest) report(w http.ResponseWriter, r *http.Request, _ auth.Principal) error {
	days, err := h.days(r)
	if err != nil {
		return err
	}
	rep, err := h.s.Report(r.Context(), r.PathValue("slug"), days)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, rep.View())
	return nil
}
