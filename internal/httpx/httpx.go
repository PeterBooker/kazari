// Package httpx is how Kazari answers a REST client: a route is a pattern, the scope
// it needs and whether it spends the credential's write budget; its handler returns
// an error, which becomes the JSON error body in one place. Features add routes to a
// Registry, which the user API and the admin API serve beside their own.
package httpx

import (
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"

	"go.opentelemetry.io/otel/metric"

	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/middleware"
	"github.com/PeterBooker/kazari/internal/ratelimit"
	"github.com/PeterBooker/kazari/internal/wire"
)

// HandlerFunc answers a request of the principal p; an error it returns is written by the Responder.
type HandlerFunc func(w http.ResponseWriter, r *http.Request, p auth.Principal) error

// Route: Scope "" means any credential; Write spends the credential's write budget.
type Route struct {
	Pattern string
	Scope   string
	Write   bool
	Handler HandlerFunc
}

// Registry holds the routes features add to the user API and to the admin API.
type Registry struct{ routes, admin []Route }

func (g *Registry) Add(routes ...Route) { g.routes = append(g.routes, routes...) }

// AddAdmin adds routes to the admin API, which needs an admin for all of them: their Scope and Write are not read.
func (g *Registry) AddAdmin(routes ...Route) { g.admin = append(g.admin, routes...) }

// Routes is nil for a nil Registry.
func (g *Registry) Routes() []Route {
	if g == nil {
		return nil
	}
	return g.routes
}

// AdminRoutes is nil for a nil Registry.
func (g *Registry) AdminRoutes() []Route {
	if g == nil {
		return nil
	}
	return g.admin
}

// The meter keeps the scope it was registered under, so the metric's series stay one.
const scope = "github.com/PeterBooker/kazari/internal/httpapi"

// Responder serves HandlerFuncs, writing their errors and counting them by code.
type Responder struct {
	log    *slog.Logger
	errors metric.Int64Counter
}

func NewResponder(log *slog.Logger, p instrument.Providers) *Responder {
	if log == nil {
		log = slog.Default()
	}
	return &Responder{log: log, errors: instrument.Handle(p.Meter(scope).Int64Counter("kazari.api.errors",
		metric.WithDescription("Error responses of the REST and admin APIs by error code."),
		metric.WithUnit("{error}")))}
}

func (rs *Responder) Serve(fn HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.FromContext(r.Context())
		if err := fn(w, r, p); err != nil {
			rs.WriteError(w, r, err)
		}
	})
}

// Guard serves rt behind its scope and, for a write, the per-credential budget in writes (nil: none).
func (rs *Responder) Guard(rt Route, writes *ratelimit.Limiter) http.Handler {
	next := rs.Serve(rt.Handler)
	if rt.Write {
		next = rs.Limit(writes, credentialKey)(next)
	}
	if rt.Scope != "" {
		next = auth.RequireScope(rt.Scope)(next)
	}
	return next
}

func credentialKey(r *http.Request) string {
	p, _ := auth.FromContext(r.Context())
	return ratelimit.CredentialKey(p)
}

func (rs *Responder) Limit(l *ratelimit.Limiter, key func(*http.Request) string) func(http.Handler) http.Handler {
	return ratelimit.Middleware(l, key, func(w http.ResponseWriter, r *http.Request, d time.Duration) {
		rs.WriteError(w, r, &StatusError{Status: http.StatusTooManyRequests,
			Code: errcode.RateLimited, Message: "too many requests", RetryAfter: d})
	})
}

// WriteError is the single place an error becomes a response; a 5xx body is always generic.
func (rs *Responder) WriteError(w http.ResponseWriter, r *http.Request, err error) {
	status, body, retry := errorResponse(err)
	ctx := r.Context()
	middleware.SetErrorCode(ctx, body.Code)
	rs.errors.Add(ctx, 1, metric.WithAttributes(
		instrument.Surface.String(instrument.OneOf(instrument.SurfaceFrom(ctx), instrument.SurfaceAPI, instrument.SurfaceAdmin)),
		instrument.ErrorCode.String(instrument.OneOf(body.Code, errcode.Codes...)),
	))
	// Shedding load is not a fault.
	if status >= http.StatusInternalServerError && body.Code != errcode.Busy {
		rs.log.ErrorContext(r.Context(), "httpapi: request failed",
			"method", r.Method, "path", r.URL.Path, "status", status, "err", err)
	}
	if status == http.StatusTooManyRequests || retry > 0 {
		secs := int64(math.Ceil(retry.Seconds()))
		w.Header().Set("Retry-After", strconv.FormatInt(max(secs, 1), 10))
	}
	WriteJSON(w, status, wire.ErrorResponse{Error: body})
}

// Fallback answers what mux has no route for in JSON, keeping the mux's Allow header.
func (rs *Responder) Fallback(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h, pattern := mux.Handler(r)
		middleware.SetRoute(r.Context(), pattern)
		if pattern != "" {
			mux.ServeHTTP(w, r)
			return
		}
		probe := &probeWriter{header: http.Header{}}
		h.ServeHTTP(probe, r)
		if probe.status == http.StatusMethodNotAllowed {
			w.Header().Set("Allow", probe.header.Get("Allow"))
			rs.WriteError(w, r, &StatusError{Status: http.StatusMethodNotAllowed,
				Code: errcode.MethodNotAllowed, Message: r.Method + " is not allowed here"})
			return
		}
		rs.WriteError(w, r, &StatusError{Status: http.StatusNotFound, Code: errcode.NotFound, Message: "no such route"})
	})
}

type probeWriter struct {
	header http.Header
	status int
}

func (p *probeWriter) Header() http.Header { return p.header }

func (p *probeWriter) Write(b []byte) (int, error) {
	if p.status == 0 {
		p.status = http.StatusOK
	}
	return len(b), nil
}

func (p *probeWriter) WriteHeader(status int) {
	if p.status == 0 {
		p.status = status
	}
}
