package oauth_test

import (
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/oauth"
	"github.com/PeterBooker/kazari/internal/wire/wiretest"
)

func TestGrantView(t *testing.T) {
	created, expires, revoked := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC),
		time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	got := oauth.Token{ID: 9, Hash: "the-hash", Kind: oauth.KindRefresh, ClientID: "c1", UserHandle: "ana", Scopes: []string{"artifacts:read"},
		Resource: "https://mcp.art.test/", KeyPrefix: "kzk_ab12", CreatedAt: created, ExpiresAt: expires, RevokedAt: &revoked,
		FamilyID: 7}.View("Claude")
	want := oauth.Grant{ID: 7, ClientID: "c1", Client: "Claude", User: "ana", Scopes: []string{"artifacts:read"}, KeyPrefix: "kzk_ab12",
		CreatedAt: created, ExpiresAt: expires, RevokedAt: &revoked}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Token.View() (-want +got):\n%s", diff)
	}
	if unset := wiretest.Unset(got); len(unset) != 0 {
		t.Errorf("Token.View() leaves %v unset", unset)
	}
}
