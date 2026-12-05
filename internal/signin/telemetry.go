package signin

import (
	"context"
	"net/http"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/instrument"
)

const scope = "github.com/PeterBooker/kazari/internal/signin"

const (
	signInMethodKey = attribute.Key("kazari.sign_in.method")
	signInResultKey = attribute.Key("kazari.sign_in.result")
)

const (
	resultOK          = "ok"
	resultNotAdmitted = "not_admitted"
	resultFailed      = "failed"
	resultDelayed     = "delayed" // refused unseen, too soon after failures
)

type signInCounter struct{ c metric.Int64Counter }

func newSignInCounter(m metric.Meter) signInCounter {
	return signInCounter{instrument.Handle(m.Int64Counter("kazari.user.sign_ins",
		metric.WithUnit("{sign_in}"), metric.WithDescription("Sign-ins by method and result.")))}
}

func (s *Service) signedIn(ctx context.Context, method, result string) {
	s.signIns.c.Add(ctx, 1, metric.WithAttributes(signInMethodKey.String(method), signInResultKey.String(result)))
	if span := trace.SpanFromContext(ctx); span.IsRecording() {
		span.SetAttributes(signInMethodKey.String(method), signInResultKey.String(result))
	}
}

func (s *Service) CheckKey(ctx context.Context, key string) (auth.Principal, error) {
	p, err := s.keys.Authenticate(ctx, key)
	result := resultOK
	if err != nil {
		result = resultFailed
	}
	s.signedIn(ctx, ViaAPIKey, result)
	return p, err
}

func (s *Service) handle(r *http.Request, name string) (*http.Request, trace.Span) {
	ctx, span := instrument.StartChild(r.Context(), s.tracer, name)
	return r.WithContext(ctx), span
}
