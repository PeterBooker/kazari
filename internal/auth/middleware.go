package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/middleware"
)

const scope = "github.com/PeterBooker/kazari/internal/auth"

type Options struct {
	// Advertised as resource_metadata on 401s (RFC 9728).
	ResourceMetadataURL string
	Telemetry           instrument.Providers
	// Logger reports an authenticator's own failure; nil uses slog.Default().
	Logger *slog.Logger
}

// Values of kazari.auth.result. A refused token is invalid whether unknown, expired or revoked.
const (
	resultOK        = "ok"
	resultMissing   = "missing"
	resultInvalid   = "invalid"
	resultForbidden = "forbidden"
	// The authenticator failed, as when the database is down: the credential was never judged.
	resultError = "error"
)

const (
	ResultOK        = resultOK
	ResultMissing   = resultMissing
	ResultInvalid   = resultInvalid
	ResultForbidden = resultForbidden
)

// Sessions counts browser-session authentications, which pass through no bearer middleware.
type Sessions struct{ rec recorder }

func NewSessions(p instrument.Providers) Sessions { return Sessions{newRecorder(p)} }

func (s Sessions) Record(ctx context.Context, result string, p *Principal) {
	if result != ResultOK {
		p = nil
	}
	s.rec.record(ctx, SourceSession, result, p)
}

// PageKeys counts API-key authentications on artifact hosts, where the gate takes them.
type PageKeys struct{ rec recorder }

func NewPageKeys(p instrument.Providers) PageKeys { return PageKeys{newRecorder(p)} }

func (k PageKeys) Record(ctx context.Context, result string, p *Principal) {
	if result != ResultOK {
		p = nil
	}
	k.rec.record(ctx, SourceAPIKey, result, p)
}

type recorder struct {
	requests metric.Int64Counter
	attrs    *attrCache
}

// attrCache keeps the option of each attribute set, so counting a request
// allocates none; every part of a key is from a bounded set.
type attrCache struct {
	mu   sync.RWMutex
	sets map[attrKey][]metric.AddOption
}

type attrKey struct{ surface, source, result string }

func (c *attrCache) of(k attrKey) []metric.AddOption {
	c.mu.RLock()
	opts, ok := c.sets[k]
	c.mu.RUnlock()
	if ok {
		return opts
	}
	opts = []metric.AddOption{metric.WithAttributeSet(attribute.NewSet(
		instrument.Surface.String(k.surface),
		instrument.CredentialType.String(k.source),
		instrument.AuthResult.String(k.result),
	))}
	c.mu.Lock()
	c.sets[k] = opts
	c.mu.Unlock()
	return opts
}

func newRecorder(p instrument.Providers) recorder {
	return recorder{requests: instrument.Handle(p.Meter(scope).Int64Counter("kazari.auth.requests",
		metric.WithDescription("Authentications by credential type and result."),
		metric.WithUnit("{request}"))), attrs: &attrCache{sets: map[attrKey][]metric.AddOption{}}}
}

// record never names the handle or credential id: who did what stays in the audit log.
func (rec recorder) record(ctx context.Context, source, result string, p *Principal) {
	source = instrument.OneOf(source, SourceAPIKey, SourceOAuth, SourceAdminToken, SourceLocal, SourceSession)
	rec.requests.Add(ctx, 1, rec.attrs.of(attrKey{instrument.SurfaceFrom(ctx), source, result})...)
	if span := trace.SpanFromContext(ctx); p != nil && span.IsRecording() {
		attrs := []attribute.KeyValue{instrument.CredentialType.String(source)}
		if p.ClientID != "" {
			attrs = append(attrs, instrument.OAuthClientID.String(p.ClientID))
		}
		span.SetAttributes(attrs...)
	}
}

// Missing or invalid credentials get a JSON 401.
func RequireBearer(a Authenticator, opts Options) func(http.Handler) http.Handler {
	rec := newRecorder(opts.Telemetry)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token, ok := BearerToken(r)
			if !ok {
				rec.record(r.Context(), "", resultMissing, nil)
				unauthorized(w, r, opts, "missing bearer token")
				return
			}
			p, err := a.Authenticate(r.Context(), token)
			if err != nil && !errors.Is(err, ErrInvalidToken) {
				failed(w, r, opts, rec, CredentialType(a, token), err)
				return
			}
			if err != nil {
				rec.record(r.Context(), CredentialType(a, token), resultInvalid, nil)
				unauthorized(w, r, opts, "invalid or expired token")
				return
			}
			rec.record(r.Context(), p.Source, resultOK, &p)
			next.ServeHTTP(w, r.WithContext(ContextWithPrincipal(r.Context(), p)))
		})
	}
}

func BearerToken(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	if len(h) < 7 || !strings.EqualFold(h[:7], "Bearer ") {
		return "", false
	}
	t := strings.TrimSpace(h[7:])
	return t, t != ""
}

// Admins pass. Must run after RequireBearer or RequireAdmin.
func RequireScope(scope string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := FromContext(r.Context())
			if !ok {
				unauthorized(w, r, Options{}, "missing bearer token")
				return
			}
			if !p.HasScope(scope) {
				writeError(w, r, http.StatusForbidden, errcode.Forbidden, fmt.Sprintf("scope %q required", scope))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// An empty token disables the token path.
func RequireAdmin(token string, fallback Authenticator, opts Options) func(http.Handler) http.Handler {
	var want [sha256.Size]byte
	if token != "" {
		want = sha256.Sum256([]byte(token))
	}
	rec := newRecorder(opts.Telemetry)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t, ok := BearerToken(r)
			if !ok {
				rec.record(r.Context(), "", resultMissing, nil)
				unauthorized(w, r, opts, "missing bearer token")
				return
			}
			if token != "" {
				got := sha256.Sum256([]byte(t))
				if subtle.ConstantTimeCompare(got[:], want[:]) == 1 {
					p := Principal{Handle: "admin", Admin: true, Role: "admin", Scopes: AllScopes, Source: SourceAdminToken}
					rec.record(r.Context(), p.Source, resultOK, &p)
					next.ServeHTTP(w, r.WithContext(ContextWithPrincipal(r.Context(), p)))
					return
				}
			}
			if fallback != nil {
				p, err := fallback.Authenticate(r.Context(), t)
				if err != nil && !errors.Is(err, ErrInvalidToken) {
					failed(w, r, opts, rec, CredentialType(fallback, t), err)
					return
				}
				if err == nil {
					if !p.Admin || !slices.Contains(p.Scopes, ScopeAdmin) {
						rec.record(r.Context(), p.Source, resultForbidden, &p)
						writeError(w, r, http.StatusForbidden, errcode.Forbidden, "admin role required")
						return
					}
					rec.record(r.Context(), p.Source, resultOK, &p)
					next.ServeHTTP(w, r.WithContext(ContextWithPrincipal(r.Context(), p)))
					return
				}
				rec.record(r.Context(), CredentialType(fallback, t), resultInvalid, nil)
			} else {
				rec.record(r.Context(), "", resultInvalid, nil)
			}
			unauthorized(w, r, opts, "invalid or expired token")
		})
	}
}

// RequireToken is for an endpoint that serves a machine rather than a principal.
func RequireToken(token string) func(http.Handler) http.Handler {
	want := sha256.Sum256([]byte(token))
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t, _ := BearerToken(r)
			got := sha256.Sum256([]byte(t))
			if subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
				unauthorized(w, r, Options{}, "invalid or missing bearer token")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// Only a listener whose transport is the credential, such as a Unix socket owned by the service user, may use it.
func AsLocalAdmin(opts Options) func(http.Handler) http.Handler {
	rec := newRecorder(opts.Telemetry)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := Principal{Handle: "admin", Admin: true, Role: "admin", Scopes: AllScopes, Source: SourceLocal}
			rec.record(r.Context(), p.Source, resultOK, &p)
			next.ServeHTTP(w, r.WithContext(ContextWithPrincipal(r.Context(), p)))
		})
	}
}

func unauthorized(w http.ResponseWriter, r *http.Request, opts Options, msg string) {
	challenge := `Bearer error="invalid_token"`
	if opts.ResourceMetadataURL != "" {
		challenge += fmt.Sprintf(`, resource_metadata=%q`, opts.ResourceMetadataURL)
	}
	w.Header().Set("WWW-Authenticate", challenge)
	writeError(w, r, http.StatusUnauthorized, errcode.Unauthorized, msg)
}

// failed answers a 500, not a 401: invalid_token would tell an OAuth client to drop a token that may be good.
func failed(w http.ResponseWriter, r *http.Request, opts Options, rec recorder, source string, err error) {
	rec.record(r.Context(), source, resultError, nil)
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	log.ErrorContext(r.Context(), "auth: authenticate", "err", err)
	writeError(w, r, http.StatusInternalServerError, errcode.Internal, "internal error")
}

func writeError(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	middleware.SetErrorCode(r.Context(), code)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{"code": code, "message": msg},
	})
}
