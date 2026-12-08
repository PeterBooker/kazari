package auth_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/instrument"
)

// BenchmarkRequireBearer is the middleware around an authenticator that costs
// nothing, with metrics on: what every API and MCP request pays beside the
// lookup of its credential.
func BenchmarkRequireBearer(b *testing.B) {
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewManualReader()))
	b.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	p := auth.Principal{Handle: "peter", Role: "member", Scopes: []string{auth.ScopeRead}, Source: auth.SourceAPIKey}
	a := auth.AuthenticatorFunc(func(context.Context, string) (auth.Principal, error) { return p, nil })
	status := 0
	h := auth.RequireBearer(a, auth.Options{Telemetry: instrument.Providers{MeterProvider: mp}})(
		auth.RequireScope(auth.ScopeRead)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { status = http.StatusOK })))

	req := httptest.NewRequest(http.MethodGet, "/v1/artifacts", nil)
	req.Header.Set("Authorization", "Bearer kz_0123456789abcdef0123456789abcdef")
	w := httptest.NewRecorder()
	b.ReportAllocs()
	for b.Loop() {
		status = 0
		h.ServeHTTP(w, req)
		if status != http.StatusOK {
			b.Fatal("the handler behind RequireBearer was not reached")
		}
	}
}
