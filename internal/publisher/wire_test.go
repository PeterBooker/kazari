package publisher_test

import (
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/publisher"
	"github.com/PeterBooker/kazari/internal/wire/wiretest"
)

func TestPublisherView(t *testing.T) {
	at, used := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC), time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	got := (&publisher.Publisher{ID: 3, Issuer: "https://token.actions.githubusercontent.com", Repository: "acme/site",
		RepositoryID: "42", Handle: "ci", Ref: "refs/heads/main", Environment: "production", Slugs: []string{"site-*"},
		Scopes: []string{"artifacts:read"}, TTL: 30 * time.Minute,
		CreatedBy: "boss", CreatedAt: at, LastUsedAt: &used}).View()
	want := publisher.View{ID: 3, Issuer: "https://token.actions.githubusercontent.com", Repository: "acme/site",
		RepositoryID: "42", Handle: "ci", Ref: "refs/heads/main", Environment: "production", Slugs: []string{"site-*"},
		Scopes: []string{"artifacts:read"}, TTL: "30m",
		CreatedBy: "boss", CreatedAt: at, LastUsedAt: &used}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Publisher.View() (-want +got):\n%s", diff)
	}
	if unset := wiretest.Unset(got); len(unset) != 0 {
		t.Errorf("Publisher.View() leaves %v unset", unset)
	}
}
