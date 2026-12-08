package user_test

import (
	"context"
	"testing"

	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/user"
)

// BenchmarkAuthenticate is the check of an API key: every REST request and
// every MCP request that carries one pays it.
func BenchmarkAuthenticate(b *testing.B) {
	f := newFixture(b, user.Options{})
	f.mustCreate(b, "peter", "peter@example.com", user.RoleMember)
	_, secret := f.mustIssue(b, "peter", []string{auth.ScopeRead, auth.ScopeWrite}, 0)
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		if _, err := f.svc.Authenticate(ctx, secret); err != nil {
			b.Fatalf("Authenticate: %v", err)
		}
	}
}
