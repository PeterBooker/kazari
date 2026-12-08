package oauth_test

import (
	"context"
	"log/slog"
	"testing"
)

// BenchmarkAuthenticate is the check of an OAuth access token, which every MCP
// request of a signed-in client pays: the token, its user and the key that
// approved the grant.
func BenchmarkAuthenticate(b *testing.B) {
	e := newEnv(b, envOptions{logger: slog.New(slog.DiscardHandler)})
	_, tr := e.flow("")
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		if _, err := e.svc.Authenticate(ctx, tr.AccessToken); err != nil {
			b.Fatalf("Authenticate: %v", err)
		}
	}
}
