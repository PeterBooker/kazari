package middleware

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/PeterBooker/kazari/internal/instrument"
)

// BenchmarkChain is what every request pays before its handler: the chain of
// the package comment around a handler that answers 204, with metrics on.
func BenchmarkChain(b *testing.B) {
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewManualReader()))
	b.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	obs := NewObserver(instrument.Providers{MeterProvider: mp}, true)
	log := slog.New(slog.DiscardHandler)
	h := Chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		SetRoute(r.Context(), "/{path...}")
		w.WriteHeader(http.StatusNoContent)
	}), RequestID(), RealIP("X-Forwarded-For"), obs.Observe(instrument.SurfaceSite, ObserveOptions{}), Logger(log), Recover(log))

	req := httptest.NewRequest(http.MethodGet, "http://bench.art.test/app.css", nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.7")
	req.Header.Set("X-Forwarded-Proto", "https")
	w := &benchWriter{header: http.Header{}}
	b.ReportAllocs()
	for b.Loop() {
		clear(w.header)
		w.status = 0
		h.ServeHTTP(w, req)
		if w.status != http.StatusNoContent {
			b.Fatalf("status %d, want %d", w.status, http.StatusNoContent)
		}
	}
}

type benchWriter struct {
	header http.Header
	status int
}

func (w *benchWriter) Header() http.Header         { return w.header }
func (w *benchWriter) WriteHeader(status int)      { w.status = status }
func (w *benchWriter) Write(p []byte) (int, error) { return len(p), nil }
