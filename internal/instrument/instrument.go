// Package instrument hands packages their OpenTelemetry meter and tracer through Options,
// falling back to no-ops, with the shared helpers and attribute keys. It depends on the
// OpenTelemetry API only, never the SDK.
package instrument

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/PeterBooker/kazari/internal/errcode"
)

// Providers are the meter and tracer providers in a package's Options; nil records nothing.
type Providers struct {
	TracerProvider trace.TracerProvider
	MeterProvider  metric.MeterProvider
}

// Meter's scope name is the import path of the package that records.
func (p Providers) Meter(name string) metric.Meter {
	if p.MeterProvider == nil {
		return metricnoop.Meter{}
	}
	return p.MeterProvider.Meter(name)
}

func (p Providers) Tracer(name string) trace.Tracer {
	if p.TracerProvider == nil {
		return tracenoop.Tracer{}
	}
	return p.TracerProvider.Tracer(name)
}

// Tracing reports whether spans are recorded, so a caller can skip building attributes.
func (p Providers) Tracing() bool { return p.TracerProvider != nil }

// StartChild starts a span only under a recording parent, else returns the parent unchanged
// without sampling or allocating, so an unsampled request costs one sampling decision.
func StartChild(ctx context.Context, t trace.Tracer, name string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	parent := trace.SpanFromContext(ctx)
	if !parent.IsRecording() {
		return ctx, parent
	}
	return t.Start(ctx, name, opts...)
}

// End sets error.type to code, Kazari's error code. Only internal errors become exception
// events, carrying the root cause's type and not its message, which names a handle, link or
// key; the log line of the same trace has the message.
func End(span trace.Span, err error, code string) {
	if err != nil && span.IsRecording() {
		if code == "" {
			code = CodeInternal
		}
		span.SetAttributes(semconv.ErrorTypeKey.String(code))
		span.SetStatus(codes.Error, code)
		if code == CodeInternal {
			span.AddEvent(semconv.ExceptionEventName, trace.WithAttributes(semconv.ExceptionType(rootType(err))))
		}
	}
	span.End()
}

// rootType says what failed where a wrapper's type says only that something was wrapped.
func rootType(err error) string {
	for {
		inner := errors.Unwrap(err)
		if inner == nil {
			return fmt.Sprintf("%T", err)
		}
		err = inner
	}
}

const CodeInternal = errcode.Internal

// Other is the value of a bounded attribute whose input is outside the known set.
const Other = "_OTHER"

// OneOf maps v outside allowed to Other, so a client-chosen value never creates a series.
func OneOf(v string, allowed ...string) string {
	if slices.Contains(allowed, v) {
		return v
	}
	return Other
}

// Handle passes on an instrument whose registration failed: the API returns a working no-op plus the error, which goes to the SDK's handler.
func Handle[T any](inst T, err error) T {
	if err != nil {
		otel.Handle(err)
	}
	return inst
}

const (
	Surface        = attribute.Key("kazari.surface")
	RequestID      = attribute.Key("kazari.request.id")
	ErrorCode      = attribute.Key("kazari.error.code")
	CredentialType = attribute.Key("kazari.credential.type")
	OAuthClientID  = attribute.Key("kazari.oauth.client.id")
	AuthResult     = attribute.Key("kazari.auth.result")
	RateLimitScope = attribute.Key("kazari.rate_limit.scope")
	JobName        = attribute.Key("kazari.job.name")
)

const (
	SurfaceSite  = "site"
	SurfaceAPI   = "api"
	SurfaceMCP   = "mcp"
	SurfaceAdmin = "admin"
	SurfaceApex  = "apex"
	// SurfaceAccount is control plane (passwords and keys), unlike the rest of the apex, one public page.
	SurfaceAccount   = "account"
	SurfaceRedirect  = "redirect"
	SurfaceScheduler = "scheduler"
)

// SurfaceKey's value is a string, or the HTTP middleware's per-request state, which reports the surface itself so a request carries one context value.
type SurfaceKey struct{}

func WithSurface(ctx context.Context, surface string) context.Context {
	return context.WithValue(ctx, SurfaceKey{}, surface)
}

func SurfaceFrom(ctx context.Context) string {
	switch v := ctx.Value(SurfaceKey{}).(type) {
	case string:
		return v
	case interface{ Surface() string }:
		return v.Surface()
	}
	return ""
}

const Redacted = "REDACTED"

// RedactAdminPath hides handles and credential ids in admin API, dashboard and account page
// paths; who did what stays in the audit log.
func RedactAdminPath(p string) string {
	api := strings.HasPrefix(p, "/v1/")
	root := "/"
	if api {
		root = "/v1/"
	}
	seg := strings.Split(p[len(root):], "/")
	switch {
	case len(seg) >= 2 && (api && seg[0] == "users" || !api && seg[0] == "people"):
		seg[1] = Redacted
		if len(seg) >= 4 && (seg[2] == "keys" || seg[2] == "apps") {
			seg[3] = Redacted
		}
	case len(seg) >= 2 && api && seg[0] == "grants":
		seg[1] = Redacted
	// "new" is the form that makes an invite, not one of them.
	case len(seg) >= 2 && seg[0] == "invites" && seg[1] != "new":
		seg[1] = Redacted
	case len(seg) >= 3 && !api && seg[0] == "account" && (seg[1] == "keys" || seg[1] == "apps"):
		seg[2] = Redacted
	// A share link's prefix names a credential as a key's does.
	case len(seg) >= 4 && !api && seg[0] == "pages" && seg[2] == "links":
		seg[3] = Redacted
	default:
		return p
	}
	return root + strings.Join(seg, "/")
}

// RedactQuery keeps keys and hides values: share tokens, OAuth codes and presigned signatures travel in query strings.
func RedactQuery(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for part := range strings.SplitSeq(raw, "&") {
		if b.Len() > 0 {
			b.WriteByte('&')
		}
		key, _, hasValue := strings.Cut(part, "=")
		b.WriteString(key)
		if hasValue {
			b.WriteString("=" + Redacted)
		}
	}
	return b.String()
}
