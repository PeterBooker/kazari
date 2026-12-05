package publisher_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/publisher"
	"github.com/PeterBooker/kazari/internal/user"
)

func TestStore(t *testing.T) {
	db := openDB(t)
	ctx := t.Context()
	if _, err := db.ExecContext(ctx, `INSERT INTO user (handle, role, created_at) VALUES ('ci', 'member', 0)`); err != nil {
		t.Fatalf("create user: %v", err)
	}
	s := publisher.NewStore(db)
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	const issuer = "https://token.actions.githubusercontent.com"
	site := &publisher.Publisher{Issuer: issuer, Repository: "acme/site", Handle: "ci", Slugs: []string{"site-pr-*", "site"},
		Scopes: []string{"artifacts:read", "artifacts:write"}, TTL: 30 * time.Minute, CreatedBy: "boss", CreatedAt: at}
	docs := &publisher.Publisher{Issuer: "https://gitlab.com", Repository: "group/docs", Handle: "ci", Slugs: []string{"docs"},
		Scopes: []string{"artifacts:read"}, TTL: time.Hour, CreatedAt: at.Add(time.Minute)}
	for _, p := range []*publisher.Publisher{site, docs} {
		if err := s.CreatePublisher(ctx, p); err != nil {
			t.Fatalf("CreatePublisher(%s): %v", p.Repository, err)
		}
		if p.ID == 0 {
			t.Errorf("CreatePublisher(%s) set no ID", p.Repository)
		}
	}

	again := *site
	again.Repository = "ACME/Site"
	if err := s.CreatePublisher(ctx, &again); !errors.Is(err, publisher.ErrExists) {
		t.Errorf("CreatePublisher for a repository that has one, in another case = %v, want ErrExists", err)
	}
	elsewhere := *site
	elsewhere.Issuer = "https://gitlab.com"
	if err := s.CreatePublisher(ctx, &elsewhere); err != nil {
		t.Errorf("CreatePublisher for the same name at another issuer: %v", err)
	}
	onMain := *site
	onMain.Ref, onMain.Environment = "refs/heads/main", "production"
	if err := s.CreatePublisher(ctx, &onMain); err != nil {
		t.Errorf("CreatePublisher for a repository that has one, with conditions: %v", err)
	}
	mainAgain := onMain
	mainAgain.Repository = "Acme/Site"
	if err := s.CreatePublisher(ctx, &mainAgain); !errors.Is(err, publisher.ErrExists) ||
		!strings.Contains(err.Error(), "for jobs on refs/heads/main in the environment production") {
		t.Errorf("CreatePublisher with the conditions of one there = %v, want ErrExists that names them", err)
	}
	nobody := *site
	nobody.Repository, nobody.Handle = "acme/other", "nobody"
	if err := s.CreatePublisher(ctx, &nobody); !errors.Is(err, user.ErrNotFound) {
		t.Errorf("CreatePublisher for an unknown user = %v, want user.ErrNotFound", err)
	}

	all, err := s.ListPublishers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]publisher.Publisher{*site, *docs, elsewhere, onMain}, all); diff != "" {
		t.Errorf("ListPublishers (-want +got):\n%s", diff)
	}

	found, err := s.FindPublishers(ctx, issuer, "Acme/SITE")
	if err != nil {
		t.Fatalf("FindPublishers in another case: %v", err)
	}
	if diff := cmp.Diff([]publisher.Publisher{*site, onMain}, found); diff != "" {
		t.Errorf("FindPublishers (-want +got):\n%s", diff)
	}
	if found, err := s.FindPublishers(ctx, issuer, "group/docs"); err != nil || len(found) != 0 {
		t.Errorf("FindPublishers for a repository of another issuer = %v, %v; want none", found, err)
	}
	for iss, want := range map[string]bool{issuer: true, "https://gitlab.com": true, "https://ci.example.com": false} {
		if got, err := s.TrustsIssuer(ctx, iss); err != nil || got != want {
			t.Errorf("TrustsIssuer(%q) = %v, %v; want %v", iss, got, err, want)
		}
	}

	used := at.Add(time.Hour)
	for _, id := range []string{"4242", "9999"} {
		if err := s.UsePublisher(ctx, site.ID, used, id); err != nil {
			t.Fatalf("UsePublisher: %v", err)
		}
	}
	found, err = s.FindPublishers(ctx, issuer, "acme/site")
	if err != nil || len(found) == 0 {
		t.Fatal(found, err)
	}
	if got := found[0]; got.RepositoryID != "4242" || got.LastUsedAt == nil || !got.LastUsedAt.Equal(used) {
		t.Errorf("after UsePublisher twice = %+v, want the first id kept and the time set", got)
	}

	if err := s.DeletePublisher(ctx, site.ID); err != nil {
		t.Fatalf("DeletePublisher: %v", err)
	}
	if err := s.DeletePublisher(ctx, site.ID); !errors.Is(err, publisher.ErrNotFound) {
		t.Errorf("DeletePublisher twice = %v, want ErrNotFound", err)
	}
	if err := s.DeletePublisher(ctx, onMain.ID); err != nil {
		t.Fatalf("DeletePublisher: %v", err)
	}
	if ok, err := s.TrustsIssuer(ctx, issuer); err != nil || ok {
		t.Errorf("TrustsIssuer after its only publisher went = %v, %v; want false", ok, err)
	}
}
