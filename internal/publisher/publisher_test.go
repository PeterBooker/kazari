package publisher_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"maps"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/dbtemplate"
	"github.com/PeterBooker/kazari/internal/publisher"
	"github.com/PeterBooker/kazari/internal/publisher/publishertest"
	"github.com/PeterBooker/kazari/internal/user"
)

var emptyDB = dbtemplate.New(func(ctx context.Context, path string) error {
	db, err := db.Open(ctx, path, db.Options{})
	if err != nil {
		return err
	}
	return db.Close()
})

const audience = "https://api.art.test"

var t0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

type fixture struct {
	svc    *publisher.Service
	db     *db.DB
	users  *user.Service
	audit  *audit.Memory
	issuer *publishertest.Issuer
	now    time.Time
}

func openDB(t *testing.T) *db.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kazari.db")
	emptyDB.Copy(t, path)
	db, err := db.Open(t.Context(), path, db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db := openDB(t)
	f := &fixture{db: db, audit: &audit.Memory{}, issuer: publishertest.New(t), now: t0}
	clock := func() time.Time { return f.now }
	f.users = user.New(db, f.audit, user.Options{Now: clock})
	f.svc = publisher.New(db, f.users, f.audit,
		publisher.Options{Audience: audience, HTTPClient: f.issuer.Client(), Now: clock})
	if _, err := f.users.CreateUser(t.Context(), user.CreateUserRequest{Handle: "ci", Email: "ci@example.com", Role: user.RoleMember}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) add(t *testing.T) *publisher.Publisher {
	t.Helper()
	p, err := f.svc.Add(t.Context(), publisher.AddRequest{Issuer: f.issuer.URL, Repository: "acme/site", Handle: "ci", Slugs: []string{"site-pr-*"}})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	return p
}

func (f *fixture) github(t *testing.T, claims map[string]any) string {
	t.Helper()
	all := map[string]any{"repository": "acme/site", "repository_id": "4242", "run_id": "77", "ref": "refs/pull/7/merge", "sha": "fedcba9"}
	maps.Copy(all, claims)
	return f.issuer.Token(t, f.now, audience, all)
}

func TestAdd(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	p, err := f.svc.Add(ctx, publisher.AddRequest{Issuer: " GitHub ", Repository: "/acme/site/", Handle: "ci",
		Slugs: []string{" site-pr-* ", "site", "site"}, Scopes: []string{auth.ScopeWrite, auth.ScopeRead, auth.ScopeShare}, TTL: 30 * time.Minute})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	want := &publisher.Publisher{ID: p.ID, Issuer: publisher.GitHubIssuer, Repository: "acme/site", Handle: "ci",
		Slugs: []string{"site-pr-*", "site"}, Scopes: []string{auth.ScopeRead, auth.ScopeWrite, auth.ScopeShare},
		TTL: 30 * time.Minute, CreatedBy: "admin", CreatedAt: t0}
	if diff := cmp.Diff(want, p); diff != "" {
		t.Errorf("Add (-want +got):\n%s", diff)
	}
	all, err := f.svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]publisher.Publisher{*want}, all); diff != "" {
		t.Errorf("List (-want +got):\n%s", diff)
	}
	ev := f.audit.Events[len(f.audit.Events)-1]
	if ev.Action != audit.PublisherCreate || ev.Actor != "admin" || ev.Subject != "ci" || ev.Details["repository"] != "acme/site" ||
		ev.Details["slugs"] != "site-pr-* site" {
		t.Errorf("audit event = %+v, want publisher.create for acme/site", ev)
	}

	defaults, err := f.svc.Add(ctx, publisher.AddRequest{Issuer: "gitlab", Repository: "group/sub/project", Handle: "ci", Slugs: []string{"docs"}})
	if err != nil {
		t.Fatalf("Add with defaults: %v", err)
	}
	if defaults.Issuer != publisher.GitLabIssuer || defaults.TTL != publisher.DefaultTTL ||
		!cmp.Equal(defaults.Scopes, []string{auth.ScopeRead, auth.ScopeWrite}) {
		t.Errorf("Add with defaults = %+v, want GitLab's issuer, an hour, read and write", defaults)
	}
}

func TestAddRefuses(t *testing.T) {
	f := newFixture(t)
	f.add(t)
	base := publisher.AddRequest{Issuer: f.issuer.URL, Repository: "acme/other", Handle: "ci", Slugs: []string{"other-*"}}
	tests := []struct {
		name   string
		change func(r *publisher.AddRequest)
		want   error
		text   string
	}{
		{"issuer over http", func(r *publisher.AddRequest) { r.Issuer = "http://ci.example.com" }, publisher.ErrInvalid, "must be github, gitlab or an https address"},
		{"issuer with a query", func(r *publisher.AddRequest) { r.Issuer = "https://ci.example.com/?a=1" }, publisher.ErrInvalid, "https address"},
		{"issuer that is a word", func(r *publisher.AddRequest) { r.Issuer = "bitbucket" }, publisher.ErrInvalid, "https address"},
		{"repository without an owner", func(r *publisher.AddRequest) { r.Repository = "site" }, publisher.ErrInvalid, "an owner and a name"},
		{"repository with a pattern", func(r *publisher.AddRequest) { r.Repository = "acme/*" }, publisher.ErrInvalid, "an owner and a name"},
		{"repository with dot segments", func(r *publisher.AddRequest) { r.Repository = "acme/../site" }, publisher.ErrInvalid, "an owner and a name"},
		{"no slugs", func(r *publisher.AddRequest) { r.Slugs = []string{" "} }, publisher.ErrInvalid, "name the slugs its jobs may publish"},
		{"every slug", func(r *publisher.AddRequest) { r.Slugs = []string{"*"} }, publisher.ErrInvalid, "slugs"},
		{"admin scope", func(r *publisher.AddRequest) { r.Scopes = []string{auth.ScopeAdmin} }, publisher.ErrInvalid, `not "admin"`},
		{"unknown scope", func(r *publisher.AddRequest) { r.Scopes = []string{"artifacts:everything"} }, publisher.ErrInvalid, "artifacts:everything"},
		{"key that lasts a minute", func(r *publisher.AddRequest) { r.TTL = time.Minute }, publisher.ErrInvalid, "lasts from 5m to 24h"},
		{"key that lasts a week", func(r *publisher.AddRequest) { r.TTL = 7 * 24 * time.Hour }, publisher.ErrInvalid, "lasts from"},
		{"unknown user", func(r *publisher.AddRequest) { r.Handle = "nobody" }, user.ErrNotFound, ""},
		{"repository that has one", func(r *publisher.AddRequest) { r.Repository = "ACME/Site" }, publisher.ErrExists, "remove it first"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := base
			tt.change(&req)
			_, err := f.svc.Add(t.Context(), req)
			if !errors.Is(err, tt.want) || !strings.Contains(err.Error(), tt.text) {
				t.Errorf("Add(%+v) = %v, want %v with %q", req, err, tt.want, tt.text)
			}
		})
	}
	if all, _ := f.svc.List(t.Context()); len(all) != 1 {
		t.Errorf("List holds %d publishers after the refusals, want the one added first", len(all))
	}
}

func TestExchange(t *testing.T) {
	f := newFixture(t)
	p := f.add(t)
	ctx := t.Context()
	k, key, err := f.svc.Exchange(ctx, f.github(t, nil))
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	expires := t0.Add(publisher.DefaultTTL)
	if k.UserHandle != "ci" || k.Label != "CI acme/site run 77" || k.ExpiresAt == nil || !k.ExpiresAt.Equal(expires) {
		t.Errorf("Exchange issued %+v, want a key of ci labelled with the run that ends at %s", k, expires)
	}
	who, err := f.users.Authenticate(ctx, key)
	if err != nil {
		t.Fatalf("Authenticate with the job's key: %v", err)
	}
	want := auth.Principal{Handle: "ci", Scopes: []string{auth.ScopeRead, auth.ScopeWrite}, Slugs: []string{"site-pr-*"}}
	if who.Handle != want.Handle || !cmp.Equal(who.Scopes, want.Scopes) || !cmp.Equal(who.Slugs, want.Slugs) || who.Admin {
		t.Errorf("the job's key is %+v, want %+v", who, want)
	}
	ev := f.audit.Events[len(f.audit.Events)-2]
	if ev.Action != audit.KeyIssue || ev.Details["label"] != "CI acme/site run 77" || ev.Details["slugs"] != "site-pr-*" {
		t.Errorf("audit event = %+v, want key.issue for the run", ev)
	}
	wantDetails := map[string]string{"id": strconv.FormatInt(p.ID, 10), "issuer": f.issuer.URL, "repository": "acme/site", "repository_id": "4242",
		"run": "77", "ref": "refs/pull/7/merge", "sha": "fedcba9", "prefix": k.Prefix, "handle": "ci"}
	ev = f.audit.Events[len(f.audit.Events)-1]
	if ev.Action != audit.PublisherKey || ev.Actor != "ci" || ev.Subject != "ci" || !cmp.Equal(ev.Details, wantDetails) {
		t.Errorf("audit event = %+v, want publisher.key with %v", ev, wantDetails)
	}
	all, err := f.svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].ID != p.ID || all[0].RepositoryID != "4242" || all[0].LastUsedAt == nil || !all[0].LastUsedAt.Equal(t0) {
		t.Errorf("after the exchange List = %+v, want the repository's id kept and the time it was used", all)
	}

	f.now = t0.Add(publisher.DefaultTTL)
	if _, err := f.users.Authenticate(ctx, key); !errors.Is(err, auth.ErrInvalidToken) {
		t.Errorf("Authenticate with the job's key after it expired: %v, want it refused", err)
	}
}

func TestExchangeForGitLab(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	if _, err := f.svc.Add(ctx, publisher.AddRequest{Issuer: f.issuer.URL, Repository: "group/sub/project", Handle: "ci", Slugs: []string{"docs"}}); err != nil {
		t.Fatal(err)
	}
	token := f.issuer.Token(t, f.now, audience, map[string]any{"project_path": "Group/Sub/Project", "project_id": 22, "pipeline_id": 9001})
	k, _, err := f.svc.Exchange(ctx, token)
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if k.Label != "CI group/sub/project run 9001" {
		t.Errorf("the key's label = %q, want the project and the pipeline", k.Label)
	}
	if all, _ := f.svc.List(ctx); len(all) != 1 || all[0].RepositoryID != "22" {
		t.Errorf("List = %+v, want the project's id kept", all)
	}
}

func TestExchangeRefuses(t *testing.T) {
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name     string
		claims   map[string]any
		audience string
		age      time.Duration
		forged   bool
		raw      string
		text     string
	}{
		{name: "another audience", claims: map[string]any{"repository": "acme/site"}, audience: "https://api.other.test",
			text: "a job asks its CI for a token with the audience " + audience},
		{name: "expired", claims: map[string]any{"repository": "acme/site"}, age: time.Hour, text: "the token was refused: it has expired"},
		{name: "signed by someone else", claims: map[string]any{"repository": "acme/site"}, forged: true,
			text: "the token was refused: its signature does not verify"},
		{name: "another repository", claims: map[string]any{"repository": "mallory/site", "repository_id": "1"},
			text: "no publisher names the repository mallory/site"},
		{name: "no repository", claims: map[string]any{}, text: "it names no repository"},
		{name: "not a token", raw: "kzk_abcdefgh_secret", text: "it is not a signed token"},
		{name: "too long", raw: strings.Repeat("a", 17<<10), text: "it is longer than"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.add(t)
			token := tt.raw
			switch {
			case tt.forged:
				claims := map[string]any{"iss": f.issuer.URL, "aud": audience, "exp": f.now.Add(time.Minute).Unix()}
				maps.Copy(claims, tt.claims)
				token = publishertest.Sign(t, other, claims)
			case tt.claims != nil:
				aud := audience
				if tt.audience != "" {
					aud = tt.audience
				}
				token = f.issuer.Token(t, f.now.Add(-tt.age), aud, tt.claims)
			}
			_, key, err := f.svc.Exchange(t.Context(), token)
			if !errors.Is(err, publisher.ErrRefused) || !strings.Contains(err.Error(), tt.text) || key != "" {
				t.Errorf("Exchange = %q, %v; want no key, refused with %q", key, err, tt.text)
			}
			if keys, _ := f.users.ListKeys(t.Context(), "ci"); len(keys) != 0 {
				t.Errorf("the refusal left %d keys", len(keys))
			}
		})
	}
}

// Only an issuer that an admin named is ever asked for its keys.
func TestExchangeAsksNoUnknownIssuer(t *testing.T) {
	f := newFixture(t)
	if _, err := f.svc.Add(t.Context(), publisher.AddRequest{Issuer: "github", Repository: "acme/site", Handle: "ci", Slugs: []string{"site"}}); err != nil {
		t.Fatal(err)
	}
	_, _, err := f.svc.Exchange(t.Context(), f.github(t, nil))
	if !errors.Is(err, publisher.ErrRefused) || !strings.Contains(err.Error(), "no publisher names its issuer") {
		t.Errorf("Exchange of a token from an issuer no publisher names = %v, want it refused", err)
	}
	if n := f.issuer.Requests(); n != 0 {
		t.Errorf("the issuer was asked %d times, want 0", n)
	}
}

// A repository's name can pass to someone else; the id a publisher first
// saw cannot.
func TestExchangeHoldsTheRepositoryID(t *testing.T) {
	f := newFixture(t)
	f.add(t)
	ctx := t.Context()
	if _, _, err := f.svc.Exchange(ctx, f.github(t, nil)); err != nil {
		t.Fatalf("first Exchange: %v", err)
	}
	if _, _, err := f.svc.Exchange(ctx, f.github(t, map[string]any{"run_id": "78"})); err != nil {
		t.Fatalf("second Exchange of the same repository: %v", err)
	}
	_, _, err := f.svc.Exchange(ctx, f.github(t, map[string]any{"repository_id": "9999"}))
	if !errors.Is(err, publisher.ErrRefused) || !strings.Contains(err.Error(), "its id was 4242 and is 9999") {
		t.Errorf("Exchange for a repository of the same name and another id = %v, want it refused", err)
	}
}

func TestExchangeWhenTheMemberCannotHoldAKey(t *testing.T) {
	f := newFixture(t)
	f.add(t)
	disabled := true
	if _, err := f.users.UpdateUser(t.Context(), "ci", user.UpdateUserRequest{Disabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.Exchange(t.Context(), f.github(t, nil)); !errors.Is(err, user.ErrDisabled) {
		t.Errorf("Exchange for a disabled member = %v, want user.ErrDisabled", err)
	}
}

// An issuer that does not answer is no refusal of the token, and what it
// answers instead is not passed on to the caller, who is anyone.
func TestExchangeWhenTheIssuerIsDown(t *testing.T) {
	f := newFixture(t)
	f.add(t)
	ctx := t.Context()
	f.issuer.SetDown(true)
	_, _, err := f.svc.Exchange(ctx, f.github(t, nil))
	if !errors.Is(err, publisher.ErrIssuerDown) || strings.Contains(err.Error(), "503") || strings.Contains(err.Error(), f.issuer.URL) {
		t.Errorf("Exchange while the issuer is down = %v, want ErrIssuerDown and nothing of its answer", err)
	}
	f.issuer.SetDown(false)
	if _, _, err := f.svc.Exchange(ctx, f.github(t, nil)); err != nil {
		t.Errorf("Exchange once the issuer answers again: %v", err)
	}

	// With the discovery known, a token signed with a key the issuer has to
	// be asked for meets the same outage.
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	forged := publishertest.Sign(t, other, map[string]any{"iss": f.issuer.URL, "aud": audience, "exp": f.now.Add(time.Minute).Unix(), "repository": "acme/site"})
	f.issuer.SetDown(true)
	_, _, err = f.svc.Exchange(ctx, forged)
	if !errors.Is(err, publisher.ErrIssuerDown) || strings.Contains(err.Error(), "503") {
		t.Errorf("Exchange while the issuer's keys cannot be fetched = %v, want ErrIssuerDown and nothing of its answer", err)
	}
}

// A token exchanged again replaces the key it got: however often a job, or
// whoever holds its token, asks, the token holds one key.
func TestExchangeAgainReplacesTheKey(t *testing.T) {
	f := newFixture(t)
	f.add(t)
	ctx := t.Context()
	token := f.github(t, nil)
	var last string
	for i := range 60 {
		_, key, err := f.svc.Exchange(ctx, token)
		if err != nil {
			t.Fatalf("Exchange %d of one token: %v", i+1, err)
		}
		if last != "" {
			if _, err := f.users.Authenticate(ctx, last); !errors.Is(err, auth.ErrInvalidToken) {
				t.Fatalf("the key of exchange %d still works after exchange %d: %v", i, i+1, err)
			}
		}
		last = key
	}
	keys, err := f.users.ListKeys(ctx, "ci")
	if err != nil {
		t.Fatal(err)
	}
	live := 0
	for _, k := range keys {
		if k.RevokedAt == nil {
			live++
		}
	}
	if live != 1 {
		t.Errorf("60 exchanges of one token left %d live keys, want 1", live)
	}
	if _, _, err := f.svc.Exchange(ctx, f.github(t, map[string]any{"run_id": "78"})); err != nil {
		t.Errorf("Exchange of another job's token: %v", err)
	}
}

func TestKeyLifetimeWithinTheInstanceLimit(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	limited := publisher.New(f.db, f.users, f.audit, publisher.Options{Audience: audience, HTTPClient: f.issuer.Client(),
		Now: func() time.Time { return f.now }, MaxKeyTTL: 30 * time.Minute})
	base := publisher.AddRequest{Issuer: f.issuer.URL, Repository: "acme/site", Handle: "ci", Slugs: []string{"site"}}
	long := base
	long.TTL = time.Hour
	if _, err := limited.Add(ctx, long); !errors.Is(err, publisher.ErrInvalid) || !strings.Contains(err.Error(), "no key of this instance lasts longer than 30m") {
		t.Errorf("Add with a lifetime over the instance's = %v, want it refused", err)
	}
	p, err := limited.Add(ctx, base)
	if err != nil {
		t.Fatalf("Add with the default lifetime: %v", err)
	}
	if p.TTL != 30*time.Minute {
		t.Errorf("the default lifetime under a limit of 30m = %s, want 30m", p.TTL)
	}

	// A limit lowered after the publisher was added holds at the exchange.
	lower := publisher.New(f.db, f.users, f.audit, publisher.Options{Audience: audience, HTTPClient: f.issuer.Client(),
		Now: func() time.Time { return f.now }, MaxKeyTTL: 10 * time.Minute})
	k, _, err := lower.Exchange(ctx, f.github(t, nil))
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if want := f.now.Add(10 * time.Minute); k.ExpiresAt == nil || !k.ExpiresAt.Equal(want) {
		t.Errorf("the key ends at %v, want %s", k.ExpiresAt, want)
	}
}

func TestRemove(t *testing.T) {
	f := newFixture(t)
	p := f.add(t)
	ctx := t.Context()
	_, key, err := f.svc.Exchange(ctx, f.github(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Remove(ctx, p.ID); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if ev := f.audit.Events[len(f.audit.Events)-1]; ev.Action != audit.PublisherDelete || ev.Details["repository"] != "acme/site" {
		t.Errorf("audit event = %+v, want publisher.delete for acme/site", ev)
	}
	if err := f.svc.Remove(ctx, p.ID); !errors.Is(err, publisher.ErrNotFound) {
		t.Errorf("Remove twice = %v, want ErrNotFound", err)
	}
	if _, _, err := f.svc.Exchange(ctx, f.github(t, map[string]any{"run_id": "78"})); !errors.Is(err, publisher.ErrRefused) {
		t.Errorf("Exchange after Remove = %v, want it refused", err)
	}
	if _, err := f.users.Authenticate(ctx, key); err != nil {
		t.Errorf("the key a job got before the Remove: %v, want it to last until it expires", err)
	}
}

func TestPick(t *testing.T) {
	all := []publisher.Publisher{
		{ID: 1},
		{ID: 2, Ref: "refs/heads/main"},
		{ID: 3, Ref: "refs/heads/release/*"},
		{ID: 4, Ref: "refs/heads/release/v2*"},
		{ID: 5, Environment: "production"},
		{ID: 6, Ref: "refs/heads/main", Environment: "production"},
		{ID: 7, Ref: "refs/tags/v*", Environment: "production"},
	}
	tests := []struct {
		name     string
		from     []publisher.Publisher
		ref, env string
		want     int64
	}{
		{"no conditions admit any job", all[:1], "refs/pull/7/merge", "", 1},
		{"no conditions admit a job in an environment", all[:1], "refs/heads/main", "preview", 1},
		{"an exact ref over none", all[:2], "refs/heads/main", "", 2},
		{"an exact ref admits no other", all[1:2], "refs/heads/main2", "", 0},
		{"an exact ref admits no prefix of it", all[1:2], "refs/heads/mai", "", 0},
		{"a pattern admits what starts with it", all[2:3], "refs/heads/release/v1", "", 3},
		{"a pattern admits no ref that only shares a stem", all[2:3], "refs/heads/release", "", 0},
		{"the longer pattern", all[:4], "refs/heads/release/v2.1", "", 4},
		{"the shorter pattern where the longer does not match", all[:4], "refs/heads/release/v1", "", 3},
		{"an environment over a ref", all[:5], "refs/heads/main", "production", 5},
		{"an environment admits no other", all[4:5], "refs/heads/main", "Production", 0},
		{"an environment admits no job without one", all[4:5], "refs/heads/main", "", 0},
		{"both conditions over one", all, "refs/heads/main", "production", 6},
		{"an environment with a pattern", all[6:], "refs/tags/v1.2.0", "production", 7},
		{"an environment with a pattern on another ref", all[6:], "refs/heads/v1", "production", 0},
		{"none for a job on no ref", all[1:2], "", "", 0},
		{"none of none", nil, "refs/heads/main", "", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got int64
			if p, ok := publisher.Pick(tt.from, tt.ref, tt.env); ok {
				got = p.ID
			}
			if got != tt.want {
				t.Errorf("Pick(%q, %q) = publisher %d, want %d", tt.ref, tt.env, got, tt.want)
			}
		})
	}
}

func TestAddConditions(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	f.add(t)
	p, err := f.svc.Add(ctx, publisher.AddRequest{Issuer: f.issuer.URL, Repository: "acme/site", Handle: "ci", Slugs: []string{"site"},
		Ref: " refs/heads/main ", Environment: " production "})
	if err != nil {
		t.Fatalf("Add with conditions beside a publisher without: %v", err)
	}
	if p.Ref != "refs/heads/main" || p.Environment != "production" {
		t.Errorf("Add with conditions = %q, %q; want them trimmed", p.Ref, p.Environment)
	}
	ev := f.audit.Events[len(f.audit.Events)-1]
	if ev.Details["ref"] != "refs/heads/main" || ev.Details["environment"] != "production" {
		t.Errorf("audit event = %+v, want the conditions", ev)
	}
	if _, err := f.svc.Add(ctx, publisher.AddRequest{Issuer: f.issuer.URL, Repository: "acme/site", Handle: "ci", Slugs: []string{"site"},
		Environment: "production"}); err != nil {
		t.Errorf("Add with one of the conditions of another: %v", err)
	}

	base := publisher.AddRequest{Issuer: f.issuer.URL, Repository: "acme/site", Handle: "ci", Slugs: []string{"site"}}
	tests := []struct {
		name     string
		ref, env string
		want     error
		text     string
	}{
		{"a branch name", "main", "", publisher.ErrInvalid, "must be a full ref, such as refs/heads/main"},
		{"a pattern inside", "refs/heads/*/main", "", publisher.ErrInvalid, "must be a full ref"},
		{"two stars", "refs/heads/**", "", publisher.ErrInvalid, "must be a full ref"},
		{"a space", "refs/heads/a b", "", publisher.ErrInvalid, "must be a full ref"},
		{"every ref", "refs/*", "", publisher.ErrInvalid, "matches every ref; leave it out"},
		{"a long ref", "refs/heads/" + strings.Repeat("a", 250), "", publisher.ErrInvalid, "must be a full ref"},
		{"an environment pattern", "", "prod*", publisher.ErrInvalid, "the name of one environment"},
		{"an environment with a newline", "", "prod\nuction", publisher.ErrInvalid, "the name of one environment"},
		{"the same conditions", "refs/heads/main", "production", publisher.ErrExists, "for jobs on refs/heads/main in the environment production"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := base
			req.Ref, req.Environment = tt.ref, tt.env
			_, err := f.svc.Add(t.Context(), req)
			if !errors.Is(err, tt.want) || !strings.Contains(err.Error(), tt.text) {
				t.Errorf("Add(ref %q, environment %q) = %v, want %v with %q", tt.ref, tt.env, err, tt.want, tt.text)
			}
		})
	}
}

func TestExchangeConditions(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	add := func(ref, env string, slugs ...string) *publisher.Publisher {
		t.Helper()
		p, err := f.svc.Add(ctx, publisher.AddRequest{Issuer: f.issuer.URL, Repository: "acme/site", Handle: "ci", Slugs: slugs, Ref: ref, Environment: env})
		if err != nil {
			t.Fatalf("Add(%q, %q): %v", ref, env, err)
		}
		return p
	}
	onMain := add("refs/heads/main", "", "site-main")
	inProduction := add("", "production", "site")
	tags := add("refs/tags/v*", "", "site-v*")

	gitlab := func(claims map[string]any) map[string]any {
		all := map[string]any{"repository": nil, "project_path": "acme/site", "project_id": 4242}
		maps.Copy(all, claims)
		return all
	}
	tests := []struct {
		name   string
		claims map[string]any
		want   *publisher.Publisher
		text   string
	}{
		{"the branch", map[string]any{"ref": "refs/heads/main"}, onMain, ""},
		{"another branch", map[string]any{"ref": "refs/heads/feature"}, nil,
			"no publisher of acme/site admits a job on refs/heads/feature without an environment"},
		{"a pull request", nil, nil, "on refs/pull/7/merge without an environment"},
		{"the environment", map[string]any{"ref": "refs/heads/feature", "environment": "production"}, inProduction, ""},
		{"another environment", map[string]any{"ref": "refs/heads/feature", "environment": "preview"}, nil,
			"admits a job on refs/heads/feature in the environment preview"},
		{"the environment in another case", map[string]any{"ref": "refs/heads/feature", "environment": "Production"}, nil,
			"in the environment Production"},
		{"the branch in the environment", map[string]any{"ref": "refs/heads/main", "environment": "production"}, inProduction, ""},
		{"a tag", map[string]any{"ref": "refs/tags/v1.0.0"}, tags, ""},
		{"GitLab's branch", gitlab(map[string]any{"ref": "main", "ref_path": "refs/heads/main"}), onMain, ""},
		{"GitLab's ref_path over its ref", gitlab(map[string]any{"ref": "refs/heads/main", "ref_path": "refs/heads/feature"}), nil,
			"on refs/heads/feature"},
		{"GitLab's environment", gitlab(map[string]any{"ref": "feature", "ref_path": "refs/heads/feature", "environment": "production"}),
			inProduction, ""},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			claims := map[string]any{"run_id": strconv.Itoa(i)}
			maps.Copy(claims, tt.claims)
			k, key, err := f.svc.Exchange(t.Context(), f.github(t, claims))
			if tt.want == nil {
				if !errors.Is(err, publisher.ErrRefused) || !strings.Contains(err.Error(), tt.text) || key != "" {
					t.Errorf("Exchange = %q, %v; want no key, refused with %q", key, err, tt.text)
				}
				return
			}
			if err != nil {
				t.Fatalf("Exchange: %v", err)
			}
			if !cmp.Equal(k.Slugs, tt.want.Slugs) {
				t.Errorf("Exchange issued a key for %v, want publisher %d's %v", k.Slugs, tt.want.ID, tt.want.Slugs)
			}
			env, _ := tt.claims["environment"].(string)
			if ev := f.audit.Events[len(f.audit.Events)-1]; ev.Details["id"] != strconv.FormatInt(tt.want.ID, 10) || ev.Details["environment"] != env {
				t.Errorf("audit event = %+v, want publisher %d and the environment %q", ev, tt.want.ID, env)
			}
		})
	}
}
