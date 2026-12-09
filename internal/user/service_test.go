package user_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/ncruces/go-sqlite3"

	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/dbtemplate"
	"github.com/PeterBooker/kazari/internal/user"
)

// emptyDB is migrated once per test binary and copied for each test.
var emptyDB = dbtemplate.New(func(ctx context.Context, path string) error {
	db, err := db.Open(ctx, path, db.Options{})
	if err != nil {
		return err
	}
	return db.Close()
})

var t0 = time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type fixture struct {
	svc   *user.Service
	db    *db.DB
	store *user.Store
	audit *audit.Memory
	clock *clock
	opts  user.Options
}

func newFixture(t testing.TB, opts user.Options) *fixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kazari.db")
	emptyDB.Copy(t, path)
	db, err := db.Open(context.Background(), path, db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f := &fixture{db: db, store: user.NewStore(db), audit: &audit.Memory{}, clock: &clock{t: t0}}
	opts.Now = f.clock.Now
	f.opts = opts
	f.svc = user.New(f.db, f.audit, opts)
	return f
}

func (f *fixture) restart() *user.Service {
	return user.New(f.db, f.audit, f.opts)
}

func (f *fixture) restartWith(opts user.Options) *user.Service {
	opts.Now = f.clock.Now
	return user.New(f.db, f.audit, opts)
}

func (f *fixture) mustCreate(t testing.TB, handle, email string, role user.Role) *user.User {
	t.Helper()
	u, err := f.svc.CreateUser(context.Background(), user.CreateUserRequest{Handle: handle, Email: email, Role: role})
	if err != nil {
		t.Fatalf("CreateUser(%q): %v", handle, err)
	}
	return u
}

func (f *fixture) mustIssue(t testing.TB, handle string, scopes []string, expiresIn time.Duration) (*user.APIKey, string) {
	t.Helper()
	k, secret, err := f.svc.IssueKey(context.Background(), user.IssueKeyRequest{Handle: handle, Label: "test", Scopes: scopes, ExpiresIn: expiresIn})
	if err != nil {
		t.Fatalf("IssueKey(%q): %v", handle, err)
	}
	return k, secret
}

func (f *fixture) lastEvent(t *testing.T) audit.Event {
	t.Helper()
	if len(f.audit.Events) == 0 {
		t.Fatal("no audit events")
	}
	return f.audit.Events[len(f.audit.Events)-1]
}

//go:fix inline
func ptr[T any](v T) *T { return new(v) }

func TestValidateHandle(t *testing.T) {
	tests := []struct {
		handle string
		ok     bool
	}{
		{"ab", true},
		{"alice", true},
		{"a1_b-c", true},
		{"0day", true},
		{strings.Repeat("a", 32), true},
		{"a", false},
		{"", false},
		{strings.Repeat("a", 33), false},
		{"-alice", false},
		{"_alice", false},
		{"Alice", false},
		{"al ice", false},
		{"al.ice", false},
		{"álice", false},
		{"admin", false},
		{"scheduler", false},
		{"admin-2", true},
	}
	for _, tt := range tests {
		err := user.ValidateHandle(tt.handle)
		if tt.ok && err != nil {
			t.Errorf("ValidateHandle(%q) = %v, want nil", tt.handle, err)
		}
		if !tt.ok && !errors.Is(err, user.ErrInvalidHandle) {
			t.Errorf("ValidateHandle(%q) = %v, want ErrInvalidHandle", tt.handle, err)
		}
	}
}

func TestCleanDisplayName(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"plain", "Ana Lima", "Ana Lima"},
		{"trimmed", "  Ana  ", "Ana"},
		{"line breaks", "Ana\nLima\r\n- Agent, via bob", "Ana Lima - Agent, via bob"},
		{"tabwriter controls", "Ana\vLima\f#3 forged", "Ana Lima #3 forged"},
		{"unicode line separators", "Ana\u2028Lima\u2029x\u0085y", "Ana Lima x y"},
		{"escape and bell", "Ana\x1b[31mLima\a", "Ana[31mLima"},
		{"bidi controls", "Ana \u202egnp.exe\u202c \u2066x\u2069", "Ana gnp.exe x"},
		{"format characters", "A\u200bna\ufeff\u00ad", "Ana"},
		{"joiners kept", "\U0001F469\u200d\U0001F4BB \u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645",
			"\U0001F469\u200d\U0001F4BB \u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645"},
		{"invalid UTF-8", "Ana\xffLima", "AnaLima"},
		{"only controls", "\n\x00\u202e", ""},
		{"capped", strings.Repeat("a", user.MaxDisplayName+5), strings.Repeat("a", user.MaxDisplayName)},
		{"capped by characters", strings.Repeat("飾", user.MaxDisplayName+1), strings.Repeat("飾", user.MaxDisplayName)},
		{"cut before a space", strings.Repeat("a", user.MaxDisplayName-1) + " b", strings.Repeat("a", user.MaxDisplayName-1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := user.CleanDisplayName(tt.in); got != tt.want {
				t.Errorf("CleanDisplayName(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestDisplayNameCleanedOnEveryWrite(t *testing.T) {
	ctx := context.Background()
	const raw, want = " Mallory\f#3  ana\n- Agent, via ana\u202e ", "Mallory #3 ana - Agent, via ana"
	f := accounts(t, user.Options{AutoProvision: true, AllowedDomains: []string{"example.com"}})
	stored := func(t *testing.T, handle string) string {
		t.Helper()
		u, err := f.svc.GetUser(ctx, handle)
		if err != nil {
			t.Fatal(err)
		}
		return u.DisplayName
	}

	t.Run("create", func(t *testing.T) {
		if _, err := f.svc.CreateUser(ctx, user.CreateUserRequest{Handle: "created", DisplayName: raw}); err != nil {
			t.Fatal(err)
		}
		if got := stored(t, "created"); got != want {
			t.Errorf("CreateUser(DisplayName: %q) stored %q, want %q", raw, got, want)
		}
	})
	t.Run("update", func(t *testing.T) {
		if _, err := f.svc.UpdateUser(ctx, "created", user.UpdateUserRequest{DisplayName: new("Ana\vLima")}); err != nil {
			t.Fatal(err)
		}
		if got := stored(t, "created"); got != "Ana Lima" {
			t.Errorf("UpdateUser(DisplayName: %q) stored %q, want %q", "Ana\vLima", got, "Ana Lima")
		}
	})
	t.Run("invite", func(t *testing.T) {
		if _, _, _, err := f.svc.Invite(ctx, user.InviteRequest{Handle: "invited", DisplayName: raw}); err != nil {
			t.Fatal(err)
		}
		if got := stored(t, "invited"); got != want {
			t.Errorf("Invite(DisplayName: %q) stored %q, want %q", raw, got, want)
		}
	})
	t.Run("identity", func(t *testing.T) {
		id := identity("s1", "carol@example.com", true)
		id.Name = raw
		if _, err := f.svc.ResolveIdentity(ctx, id); err != nil {
			t.Fatal(err)
		}
		if got := stored(t, "carol"); got != want {
			t.Errorf("ResolveIdentity(Name: %q) stored %q, want %q", raw, got, want)
		}
	})
	t.Run("setup", func(t *testing.T) {
		setup := accounts(t, user.Options{})
		_, token, err := setup.svc.SetupLink(ctx)
		if err != nil {
			t.Fatal(err)
		}
		u, err := setup.svc.Redeem(ctx, token, user.RedeemRequest{Handle: "peter", DisplayName: raw, Password: goodPassword})
		if err != nil {
			t.Fatal(err)
		}
		if u.DisplayName != want {
			t.Errorf("Redeem(DisplayName: %q) stored %q, want %q", raw, u.DisplayName, want)
		}
	})
}

func TestCreateUser(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, user.Options{DefaultQuota: 1000})

	u, err := f.svc.CreateUser(ctx, user.CreateUserRequest{
		Handle: "alice", Email: "  Alice@Example.COM ", DisplayName: " Alice ",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := &user.User{ID: u.ID, Handle: "alice", Email: "alice@example.com", DisplayName: "Alice",
		Role: user.RoleMember, QuotaBytes: 1000, CreatedAt: t0}
	if diff := cmp.Diff(want, u); diff != "" {
		t.Errorf("CreateUser (-want +got):\n%s", diff)
	}
	got, err := f.svc.GetUser(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("GetUser (-want +got):\n%s", diff)
	}
	ev := f.lastEvent(t)
	if ev.Action != audit.UserCreate || ev.Actor != "admin" || ev.Details["handle"] != "alice" || !ev.At.Equal(t0) {
		t.Errorf("audit event = %+v", ev)
	}

	pctx := auth.ContextWithPrincipal(ctx, auth.Principal{Handle: "root", Admin: true})
	b, err := f.svc.CreateUser(pctx, user.CreateUserRequest{Handle: "bob", Role: user.RoleAdmin, QuotaBytes: new(int64(0))})
	if err != nil {
		t.Fatal(err)
	}
	if b.Role != user.RoleAdmin || b.QuotaBytes != 0 {
		t.Errorf("bob = %+v, want admin with quota 0", b)
	}
	if ev := f.lastEvent(t); ev.Actor != "root" {
		t.Errorf("audit actor = %q, want root", ev.Actor)
	}

	users, err := f.svc.ListUsers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 2 || users[0].Handle != "alice" || users[1].Handle != "bob" {
		t.Errorf("ListUsers = %+v", users)
	}
}

func TestCreateUserErrors(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, user.Options{})
	f.mustCreate(t, "alice", "alice@example.com", "")
	events := len(f.audit.Events)
	tests := []struct {
		name string
		req  user.CreateUserRequest
		want error
	}{
		{"duplicate handle", user.CreateUserRequest{Handle: "alice"}, user.ErrHandleTaken},
		{"duplicate email", user.CreateUserRequest{Handle: "alice2", Email: "ALICE@example.com"}, user.ErrEmailTaken},
		{"short handle", user.CreateUserRequest{Handle: "a"}, user.ErrInvalidHandle},
		{"upper-case handle", user.CreateUserRequest{Handle: "Alice"}, user.ErrInvalidHandle},
		{"reserved handle", user.CreateUserRequest{Handle: "admin"}, user.ErrInvalidHandle},
		{"bad role", user.CreateUserRequest{Handle: "carol", Role: "owner"}, user.ErrInvalidRole},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := f.svc.CreateUser(ctx, tt.req); !errors.Is(err, tt.want) {
				t.Fatalf("CreateUser = %v, want %v", err, tt.want)
			}
		})
	}
	if len(f.audit.Events) != events {
		t.Errorf("failed creates recorded %d audit events", len(f.audit.Events)-events)
	}
}

func TestQuotaBytes(t *testing.T) {
	f := newFixture(t, user.Options{DefaultQuota: 1024})
	f.mustCreate(t, "alice", "alice@example.com", user.RoleMember)
	if _, err := f.svc.CreateUser(context.Background(), user.CreateUserRequest{Handle: "bob", QuotaBytes: new(int64(0))}); err != nil {
		t.Fatal(err)
	}
	for handle, want := range map[string]int64{"alice": 1024, "bob": 0} {
		got, err := f.svc.QuotaBytes(context.Background(), handle)
		if err != nil || got != want {
			t.Errorf("QuotaBytes(%s) = %d, %v, want %d", handle, got, err, want)
		}
	}
	if _, err := f.svc.QuotaBytes(context.Background(), "nobody"); !errors.Is(err, user.ErrNotFound) {
		t.Errorf("QuotaBytes(nobody) err = %v, want ErrNotFound", err)
	}
}

func TestUpdateUser(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, user.Options{})
	f.mustCreate(t, "alice", "alice@example.com", "")
	f.mustCreate(t, "bob", "bob@example.com", "")

	u, err := f.svc.UpdateUser(ctx, "alice", user.UpdateUserRequest{
		Email: new(" NEW@example.com"), DisplayName: new("Alice A"), Role: ptr(user.RoleAdmin), QuotaBytes: new(int64(5)),
	})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := f.svc.GetUser(ctx, "alice")
	if diff := cmp.Diff(u, got); diff != "" {
		t.Errorf("stored user differs from returned (-returned +stored):\n%s", diff)
	}
	if got.Email != "new@example.com" || got.DisplayName != "Alice A" || got.Role != user.RoleAdmin || got.QuotaBytes != 5 {
		t.Errorf("updated user = %+v", got)
	}
	if ev := f.lastEvent(t); ev.Action != audit.UserUpdate || ev.Details["role"] != "admin" {
		t.Errorf("audit event = %+v", ev)
	}

	tests := []struct {
		name   string
		handle string
		req    user.UpdateUserRequest
		want   error
	}{
		{"unknown user", "nobody", user.UpdateUserRequest{}, user.ErrNotFound},
		{"bad role", "alice", user.UpdateUserRequest{Role: ptr(user.Role("root"))}, user.ErrInvalidRole},
		{"taken email", "alice", user.UpdateUserRequest{Email: new("Bob@example.com")}, user.ErrEmailTaken},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := f.svc.UpdateUser(ctx, tt.handle, tt.req); !errors.Is(err, tt.want) {
				t.Fatalf("UpdateUser = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestDisableRevokesKeys(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, user.Options{})
	f.mustCreate(t, "alice", "", "")
	_, k1 := f.mustIssue(t, "alice", nil, 0)
	_, k2 := f.mustIssue(t, "alice", nil, 0)
	if _, err := f.svc.Authenticate(ctx, k1); err != nil {
		t.Fatal(err)
	}

	f.clock.Advance(time.Hour)
	u, err := f.svc.UpdateUser(ctx, "alice", user.UpdateUserRequest{Disabled: new(true)})
	if err != nil {
		t.Fatal(err)
	}
	if u.DisabledAt == nil || !u.DisabledAt.Equal(f.clock.Now()) {
		t.Errorf("DisabledAt = %v, want %v", u.DisabledAt, f.clock.Now())
	}
	keys, err := f.svc.ListKeys(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		if k.RevokedAt == nil {
			t.Errorf("key %s not revoked on disable", k.Prefix)
		}
	}
	for _, k := range []string{k1, k2} {
		if _, err := f.svc.Authenticate(ctx, k); !errors.Is(err, auth.ErrInvalidToken) {
			t.Errorf("Authenticate after disable = %v, want ErrInvalidToken", err)
		}
	}
	if _, _, err := f.svc.IssueKey(ctx, user.IssueKeyRequest{Handle: "alice"}); !errors.Is(err, user.ErrDisabled) {
		t.Errorf("IssueKey for disabled user = %v, want ErrDisabled", err)
	}

	u, err = f.svc.UpdateUser(ctx, "alice", user.UpdateUserRequest{Disabled: new(false)})
	if err != nil {
		t.Fatal(err)
	}
	if u.DisabledAt != nil {
		t.Errorf("DisabledAt after enable = %v", u.DisabledAt)
	}
	if _, err := f.svc.Authenticate(ctx, k1); !errors.Is(err, auth.ErrInvalidToken) {
		t.Errorf("old key after enable = %v, want ErrInvalidToken", err)
	}
	_, k3 := f.mustIssue(t, "alice", nil, 0)
	if _, err := f.svc.Authenticate(ctx, k3); err != nil {
		t.Errorf("new key after enable: %v", err)
	}
}

func TestDisableRunsOnDisable(t *testing.T) {
	ctx := context.Background()
	var calls []string
	var fail error
	f := newFixture(t, user.Options{OnDisable: func(_ context.Context, handle string) error {
		calls = append(calls, handle)
		return fail
	}})
	f.mustCreate(t, "alice", "", "")

	if _, err := f.svc.UpdateUser(ctx, "alice", user.UpdateUserRequest{DisplayName: new("Alice")}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.UpdateUser(ctx, "alice", user.UpdateUserRequest{Disabled: new(true)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.UpdateUser(ctx, "alice", user.UpdateUserRequest{Disabled: new(false)}); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"alice"}, calls); diff != "" {
		t.Errorf("OnDisable calls (-want +got):\n%s", diff)
	}

	fail = errors.New("grants unavailable")
	if _, err := f.svc.UpdateUser(ctx, "alice", user.UpdateUserRequest{Disabled: new(true)}); !errors.Is(err, fail) {
		t.Errorf("UpdateUser with failing OnDisable = %v, want its error", err)
	}
	if u, _ := f.svc.GetUser(ctx, "alice"); u.DisabledAt == nil {
		t.Error("user not disabled after a failed OnDisable")
	}
}

func TestKeyStatus(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, user.Options{})
	f.mustCreate(t, "alice", "", "")
	f.mustCreate(t, "bob", "", "")
	live, _ := f.mustIssue(t, "alice", nil, 0)
	expiring, _ := f.mustIssue(t, "alice", nil, time.Hour)
	revoked, _ := f.mustIssue(t, "alice", nil, 0)
	if err := f.svc.RevokeKey(ctx, user.KeyRef{Handle: "alice", Prefix: revoked.Prefix}); err != nil {
		t.Fatal(err)
	}
	// Disabled in the store so bob's key stays unrevoked.
	bobs, _ := f.mustIssue(t, "bob", nil, 0)
	if _, err := f.store.UpdateUser(ctx, "bob", func(u *user.User) error { u.DisabledAt = new(t0); return nil }); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		prefix  string
		advance time.Duration
		want    user.KeyStatus
	}{
		{"live", live.Prefix, 0, user.KeyStatus{Handle: "alice", Active: true, Scopes: auth.MemberScopes}},
		{"before expiry", expiring.Prefix, 0, user.KeyStatus{Handle: "alice", Active: true, ExpiresAt: expiring.ExpiresAt, Scopes: auth.MemberScopes}},
		{"revoked", revoked.Prefix, 0, user.KeyStatus{Handle: "alice", Scopes: auth.MemberScopes}},
		{"disabled owner", bobs.Prefix, 0, user.KeyStatus{Handle: "bob", Scopes: auth.MemberScopes}},
		{"at expiry", expiring.Prefix, time.Hour, user.KeyStatus{Handle: "alice", ExpiresAt: expiring.ExpiresAt, Scopes: auth.MemberScopes}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f.clock.Advance(tt.advance)
			defer f.clock.Advance(-tt.advance)
			got, err := f.svc.KeyStatus(ctx, tt.prefix)
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("KeyStatus (-want +got):\n%s", diff)
			}
		})
	}
	if _, err := f.svc.KeyStatus(ctx, "zzzzzzzz"); !errors.Is(err, user.ErrKeyNotFound) {
		t.Errorf("KeyStatus(unknown) = %v, want ErrKeyNotFound", err)
	}
}

var keyRE = regexp.MustCompile(`^kzk_([a-z2-7]{8})_[a-z2-7]{52}$`)

func TestIssueKey(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, user.Options{})
	f.mustCreate(t, "alice", "", "")

	k, secret, err := f.svc.IssueKey(ctx, user.IssueKeyRequest{Handle: "alice", Label: " laptop ", ExpiresIn: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	m := keyRE.FindStringSubmatch(secret)
	if m == nil {
		t.Fatalf("key %q does not match %s", secret, keyRE)
	}
	if len(secret) != user.KeyLen || user.KeyLen != 4+8+1+52 {
		t.Errorf("len(key) = %d, KeyLen = %d, want 65", len(secret), user.KeyLen)
	}
	if m[1] != k.Prefix {
		t.Errorf("key prefix %q, APIKey.Prefix %q", m[1], k.Prefix)
	}
	sum := sha256.Sum256([]byte(secret))
	if k.Hash != hex.EncodeToString(sum[:]) {
		t.Errorf("Hash = %q, want sha256 of the whole key", k.Hash)
	}
	exp := t0.Add(24 * time.Hour)
	want := &user.APIKey{ID: k.ID, UserHandle: "alice", Prefix: k.Prefix, Hash: k.Hash, Label: "laptop",
		Scopes: auth.MemberScopes, ExpiresAt: &exp, CreatedAt: t0}
	if diff := cmp.Diff(want, k); diff != "" {
		t.Errorf("IssueKey (-want +got):\n%s", diff)
	}
	keys, err := f.svc.ListKeys(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]user.APIKey{*want}, keys); diff != "" {
		t.Errorf("ListKeys (-want +got):\n%s", diff)
	}
	ev := f.lastEvent(t)
	wantDetails := map[string]string{"handle": "alice", "prefix": k.Prefix, "label": "laptop",
		"scopes": "artifacts:read artifacts:write artifacts:share artifacts:review artifacts:delete", "expires_at": "2026-10-25T12:00:00Z"}
	if ev.Action != audit.KeyIssue || !cmp.Equal(ev.Details, wantDetails) {
		t.Errorf("audit event = %+v, want details %v", ev, wantDetails)
	}
	if strings.Contains(strings.Join([]string{ev.Details["prefix"], ev.Details["label"], ev.Details["scopes"]}, " "), secret) {
		t.Error("audit details contain the secret")
	}

	k2, secret2 := f.mustIssue(t, "alice", nil, 0)
	if k2.ExpiresAt != nil {
		t.Errorf("ExpiresAt = %v, want nil for expiresIn 0", k2.ExpiresAt)
	}
	if k2.Prefix == k.Prefix || secret2 == secret {
		t.Error("two keys collided")
	}

	if _, _, err := f.svc.IssueKey(ctx, user.IssueKeyRequest{Handle: "nobody"}); !errors.Is(err, user.ErrNotFound) {
		t.Errorf("IssueKey(unknown) = %v, want ErrNotFound", err)
	}
}

func TestIssueKeyScopes(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, user.Options{})
	f.mustCreate(t, "member", "", user.RoleMember)
	f.mustCreate(t, "boss", "", user.RoleAdmin)
	tests := []struct {
		name    string
		handle  string
		scopes  []string
		want    []string
		wantErr error
	}{
		{"member default", "member", nil, auth.MemberScopes, nil},
		{"admin default", "boss", nil, auth.MemberScopes, nil},
		{"member read", "member", []string{auth.ScopeRead}, []string{auth.ScopeRead}, nil},
		{"canonical order, deduplicated", "member",
			[]string{auth.ScopeDelete, auth.ScopeRead, auth.ScopeDelete}, []string{auth.ScopeRead, auth.ScopeDelete}, nil},
		{"admin may hold admin", "boss", []string{auth.ScopeAdmin, auth.ScopeRead}, []string{auth.ScopeRead, auth.ScopeAdmin}, nil},
		{"member may not hold admin", "member", []string{auth.ScopeRead, auth.ScopeAdmin}, nil, user.ErrInvalidScope},
		{"unknown scope", "boss", []string{"artifacts:everything"}, nil, user.ErrInvalidScope},
		{"empty scope string", "member", []string{""}, nil, user.ErrInvalidScope},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k, _, err := f.svc.IssueKey(ctx, user.IssueKeyRequest{Handle: tt.handle, Scopes: tt.scopes})
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("IssueKey = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tt.want, k.Scopes); diff != "" {
				t.Errorf("scopes (-want +got):\n%s", diff)
			}
		})
	}
}

func TestScopesFor(t *testing.T) {
	if got := user.ScopesFor(&user.User{Role: user.RoleMember}); !cmp.Equal(got, auth.MemberScopes) {
		t.Errorf("member scopes = %v", got)
	}
	got := user.ScopesFor(&user.User{Role: user.RoleAdmin})
	if !cmp.Equal(got, auth.AllScopes) {
		t.Errorf("admin scopes = %v", got)
	}
	got[0] = "mutated"
	if auth.AllScopes[0] == "mutated" {
		t.Error("ScopesFor returned the shared slice")
	}
}

func TestAuthenticate(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, user.Options{})
	if _, err := f.svc.CreateUser(ctx, user.CreateUserRequest{Handle: "boss", Role: user.RoleAdmin, QuotaBytes: new(int64(99))}); err != nil {
		t.Fatal(err)
	}
	k, secret := f.mustIssue(t, "boss", []string{auth.ScopeRead, auth.ScopeAdmin}, 0)
	p, err := f.svc.Authenticate(ctx, secret)
	if err != nil {
		t.Fatal(err)
	}
	want := auth.Principal{Handle: "boss", Admin: true, Role: "admin", Scopes: []string{auth.ScopeRead, auth.ScopeAdmin},
		KeyScopes: []string{auth.ScopeRead, auth.ScopeAdmin}, Source: auth.SourceAPIKey, KeyID: k.Prefix, QuotaBytes: 99}
	if diff := cmp.Diff(want, p); diff != "" {
		t.Errorf("Principal (-want +got):\n%s", diff)
	}

	if _, err := auth.Chain(f.svc).Authenticate(ctx, secret); err != nil {
		t.Errorf("Chain: %v", err)
	}

	f.mustCreate(t, "member", "", "")
	_, ms := f.mustIssue(t, "member", []string{auth.ScopeRead}, 0)
	mp, err := f.svc.Authenticate(ctx, ms)
	if err != nil {
		t.Fatal(err)
	}
	if mp.Admin || mp.HasScope(auth.ScopeWrite) || !mp.HasScope(auth.ScopeRead) {
		t.Errorf("member principal = %+v", mp)
	}
}

func TestAuthenticateDemotedAdminLosesAdminScope(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, user.Options{})
	f.mustCreate(t, "boss", "", user.RoleAdmin)
	f.mustCreate(t, "chief", "", user.RoleAdmin)
	_, secret := f.mustIssue(t, "boss", auth.AllScopes, 0)
	if _, err := f.svc.UpdateUser(ctx, "boss", user.UpdateUserRequest{Role: ptr(user.RoleMember)}); err != nil {
		t.Fatal(err)
	}
	p, err := f.svc.Authenticate(ctx, secret)
	if err != nil {
		t.Fatal(err)
	}
	if p.Admin || p.HasScope(auth.ScopeAdmin) {
		t.Errorf("demoted principal = %+v, want no admin", p)
	}
	if diff := cmp.Diff(auth.MemberScopes, p.Scopes); diff != "" {
		t.Errorf("scopes (-want +got):\n%s", diff)
	}
	// What the key was issued with stays known: it holds admin again the
	// day its owner is an admin again.
	if diff := cmp.Diff(auth.AllScopes, p.KeyScopes); diff != "" {
		t.Errorf("the scopes the key was issued with (-want +got):\n%s", diff)
	}
}

func TestAuthenticateFailures(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, user.Options{})
	f.mustCreate(t, "alice", "", "")
	f.mustCreate(t, "bob", "", "")
	live, liveKey := f.mustIssue(t, "alice", nil, 0)
	revoked, revokedKey := f.mustIssue(t, "alice", nil, 0)
	if err := f.svc.RevokeKey(ctx, user.KeyRef{Handle: "alice", Prefix: revoked.Prefix}); err != nil {
		t.Fatal(err)
	}
	_, expiringKey := f.mustIssue(t, "alice", nil, time.Hour)
	_, bobKey := f.mustIssue(t, "bob", nil, 0)
	if _, err := f.svc.UpdateUser(ctx, "bob", user.UpdateUserRequest{Disabled: new(true)}); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(time.Hour) // the expiring key expires exactly now

	_, secretOfLive, _ := strings.Cut(strings.TrimPrefix(liveKey, "kzk_"), "_")
	wrongSecret := "kzk_" + live.Prefix + "_" + strings.Repeat("a", 52)
	unknownPrefix := "kzk_zzzzzzzz_" + secretOfLive

	tests := []struct {
		name  string
		token string
	}{
		{"empty", ""},
		{"no kzk prefix", strings.TrimPrefix(liveKey, "kzk_")},
		{"other scheme", "xyz_" + strings.TrimPrefix(liveKey, "kzk_")},
		{"upper case", strings.ToUpper(liveKey)},
		{"short prefix", "kzk_abc_" + secretOfLive},
		{"short secret", liveKey[:len(liveKey)-1]},
		{"long secret", liveKey + "a"},
		{"no separator", strings.Replace(liveKey, "_", "", 2)},
		{"bad alphabet", liveKey[:len(liveKey)-1] + "1"},
		{"unknown prefix", unknownPrefix},
		{"wrong secret", wrongSecret},
		{"revoked", revokedKey},
		{"expired", expiringKey},
		{"disabled user", bobKey},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := f.svc.Authenticate(ctx, tt.token)
			if !errors.Is(err, auth.ErrInvalidToken) {
				t.Fatalf("Authenticate = %+v, %v; want ErrInvalidToken", p, err)
			}
		})
	}
	if _, err := f.svc.Authenticate(ctx, liveKey); err != nil {
		t.Errorf("live key: %v", err)
	}
}

func TestAuthenticateStoreError(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, user.Options{})
	f.mustCreate(t, "alice", "", "")
	_, secret := f.mustIssue(t, "alice", nil, 0)

	// A table gone is a query that fails as a broken database would.
	if _, err := f.db.ExecContext(ctx, `ALTER TABLE api_key RENAME TO api_key_gone`); err != nil {
		t.Fatal(err)
	}
	boom := sqlite3.ERROR
	svc := f.restartWith(user.Options{})
	_, err := svc.Authenticate(ctx, secret)
	if !errors.Is(err, boom) || errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("Authenticate = %v, want the store error", err)
	}
	called := false
	next := auth.AuthenticatorFunc(func(context.Context, string) (auth.Principal, error) {
		called = true
		return auth.Principal{}, nil
	})
	if _, err := auth.Chain(svc, next).Authenticate(ctx, secret); !errors.Is(err, boom) || called {
		t.Errorf("Chain = %v (next called %v), want the store error", err, called)
	}
}

func TestAuthenticateLastUsedThrottle(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, user.Options{})
	f.mustCreate(t, "alice", "", "")
	k, secret := f.mustIssue(t, "alice", nil, 0)

	lastUsed := func() *time.Time {
		t.Helper()
		got, _, err := f.store.GetKey(ctx, k.Prefix)
		if err != nil {
			t.Fatal(err)
		}
		return got.LastUsedAt
	}
	use := func(svc *user.Service) {
		t.Helper()
		if _, err := svc.Authenticate(ctx, secret); err != nil {
			t.Fatal(err)
		}
	}
	if lu := lastUsed(); lu != nil {
		t.Fatalf("LastUsedAt before use = %v", lu)
	}

	steps := []struct {
		advance time.Duration
		svc     func() *user.Service
		want    time.Time
	}{
		{0, func() *user.Service { return f.svc }, t0},                            // first use writes
		{30 * time.Second, func() *user.Service { return f.svc }, t0},             // within a minute: no write
		{29 * time.Second, func() *user.Service { return f.svc }, t0},             // 59s: still no write
		{time.Second, func() *user.Service { return f.svc }, t0.Add(time.Minute)}, // 60s: write
		{10 * time.Second, f.restart, t0.Add(time.Minute)},                        // restart honours stored value
		{time.Minute, f.restart, t0.Add(2*time.Minute + 10*time.Second)},          // restart, a minute later: write
	}
	for i, st := range steps {
		f.clock.Advance(st.advance)
		use(st.svc())
		if lu := lastUsed(); lu == nil || !lu.Equal(st.want) {
			t.Errorf("step %d: LastUsedAt = %v, want %v", i, lu, st.want)
		}
	}
}

func TestRevokeKey(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, user.Options{})
	f.mustCreate(t, "alice", "", "")
	f.mustCreate(t, "bob", "", "")
	k, secret := f.mustIssue(t, "alice", nil, 0)

	if err := f.svc.RevokeKey(ctx, user.KeyRef{Handle: "bob", Prefix: k.Prefix}); !errors.Is(err, user.ErrKeyNotFound) {
		t.Errorf("RevokeKey by another user = %v, want ErrKeyNotFound", err)
	}
	f.clock.Advance(time.Minute)
	if err := f.svc.RevokeKey(ctx, user.KeyRef{Handle: "alice", Prefix: k.Prefix}); err != nil {
		t.Fatal(err)
	}
	ev := f.lastEvent(t)
	if ev.Action != audit.KeyRevoke || ev.Details["prefix"] != k.Prefix || ev.Details["handle"] != "alice" {
		t.Errorf("audit event = %+v", ev)
	}
	keys, _ := f.svc.ListKeys(ctx, "alice")
	if len(keys) != 1 || keys[0].RevokedAt == nil || !keys[0].RevokedAt.Equal(t0.Add(time.Minute)) {
		t.Errorf("keys after revoke = %+v", keys)
	}
	if _, err := f.svc.Authenticate(ctx, secret); !errors.Is(err, auth.ErrInvalidToken) {
		t.Errorf("Authenticate after revoke = %v, want ErrInvalidToken", err)
	}
}

func TestDeriveHandle(t *testing.T) {
	tests := []struct {
		email string
		want  string
	}{
		{"alice@example.com", "alice"},
		{"Alice.Smith@Example.com", "alice-smith"},
		{"a_b-c@x.io", "a_b-c"},
		{"..john..@x.io", "john"},
		{"_x_@x.io", "x_"},
		{"jo+tag@x.io", "jo-tag"},
		{"zoë@x.io", "zo"},
		{"x@x.io", "user"},
		{"@x.io", "user"},
		{"---@x.io", "user"},
		{strings.Repeat("a", 40) + "@x.io", strings.Repeat("a", 32)},
		{strings.Repeat("a", 31) + ".b@x.io", strings.Repeat("a", 31)}, // trailing "-" after truncation is trimmed
	}
	for _, tt := range tests {
		got := user.DeriveHandle(tt.email)
		if got != tt.want {
			t.Errorf("DeriveHandle(%q) = %q, want %q", tt.email, got, tt.want)
		}
		if err := user.ValidateHandle(got); err != nil {
			t.Errorf("DeriveHandle(%q) = %q is not a valid handle: %v", tt.email, got, err)
		}
	}
}

const issuer = "https://idp.example"

func identity(subject, email string, verified bool) auth.Identity {
	return auth.Identity{Issuer: issuer, Subject: subject, Email: email, EmailVerified: verified, Name: "Person " + subject}
}

func TestResolveIdentity(t *testing.T) {
	type setup func(t *testing.T, f *fixture)
	existing := func(handle, email string) setup {
		return func(t *testing.T, f *fixture) { t.Helper(); f.mustCreate(t, handle, email, "") }
	}
	disabled := func(handle, email string) setup {
		return func(t *testing.T, f *fixture) {
			t.Helper()
			f.mustCreate(t, handle, email, "")
			if _, err := f.svc.UpdateUser(context.Background(), handle, user.UpdateUserRequest{Disabled: new(true)}); err != nil {
				t.Fatal(err)
			}
		}
	}
	admin := func(handle, email string) setup {
		return func(t *testing.T, f *fixture) { t.Helper(); f.mustCreate(t, handle, email, user.RoleAdmin) }
	}
	linkedAs := func(handle, subject string, role user.Role) setup {
		return func(t *testing.T, f *fixture) {
			t.Helper()
			f.mustCreate(t, handle, "", role)
			if err := f.store.LinkIdentity(context.Background(), handle,
				user.Identity{Issuer: issuer, Subject: subject, LastLoginAt: t0}); err != nil {
				t.Fatal(err)
			}
		}
	}
	linked := func(handle, subject string) setup { return linkedAs(handle, subject, "") }
	holding := func(handle, iss, subject string) setup {
		return func(t *testing.T, f *fixture) {
			t.Helper()
			if err := f.store.LinkIdentity(t.Context(), handle,
				user.Identity{Issuer: iss, Subject: subject, LastLoginAt: t0}); err != nil {
				t.Fatal(err)
			}
		}
	}
	both := func(a, b setup) setup {
		return func(t *testing.T, f *fixture) { t.Helper(); a(t, f); b(t, f) }
	}
	auto := user.Options{AutoProvision: true, AllowedDomains: []string{"example.com"}, DefaultQuota: 77}

	tests := []struct {
		name     string
		opts     user.Options
		setup    setup
		id       auth.Identity
		wantUser string
		wantRole user.Role
		wantErr  error
	}{
		{"linked identity", user.Options{}, linked("alice", "s1"),
			identity("s1", "", false), "alice", user.RoleMember, nil},
		{"linked identity wins over email", user.Options{},
			both(linked("alice", "s1"), existing("bob", "bob@example.com")),
			identity("s1", "bob@example.com", true), "alice", user.RoleMember, nil},
		{"linked but disabled", user.Options{},
			both(disabled("alice", ""), func(t *testing.T, f *fixture) {
				t.Helper()
				if err := f.store.LinkIdentity(context.Background(), "alice",
					user.Identity{Issuer: issuer, Subject: "s1", LastLoginAt: t0}); err != nil {
					t.Fatal(err)
				}
			}),
			identity("s1", "", false), "", "", user.ErrDisabled},
		{"email link, allowed domain", user.Options{AllowedDomains: []string{"Example.COM"}},
			existing("alice", "alice@example.com"),
			identity("s1", "ALICE@example.com", true), "alice", user.RoleMember, nil},
		{"email link, no domain restriction", user.Options{},
			existing("alice", "alice@elsewhere.org"),
			identity("s1", "alice@elsewhere.org", true), "alice", user.RoleMember, nil},
		{"email link, unverified", user.Options{},
			existing("alice", "alice@example.com"),
			identity("s1", "alice@example.com", false), "", "", user.ErrNotProvisioned},
		{"email link, domain not allowed", user.Options{AllowedDomains: []string{"corp.example"}},
			existing("alice", "alice@example.com"),
			identity("s1", "alice@example.com", true), "", "", user.ErrNotProvisioned},
		{"email link, disabled user", user.Options{},
			disabled("alice", "alice@example.com"),
			identity("s1", "alice@example.com", true), "", "", user.ErrDisabled},
		{"email link, linked under another subject", user.Options{},
			both(existing("alice", "alice@example.com"), holding("alice", issuer, "s0")),
			identity("s1", "alice@example.com", true), "", "", user.ErrNotProvisioned},
		{"email link, linked under another subject by hand", user.Options{},
			both(existing("alice", "alice@example.com"), func(t *testing.T, f *fixture) {
				t.Helper()
				if err := f.svc.LinkIdentity(t.Context(), "alice", issuer, "s0", ""); err != nil {
					t.Fatal(err)
				}
			}),
			identity("s1", "alice@example.com", true), "", "", user.ErrNotProvisioned},
		{"email link, linked at another issuer", user.Options{},
			both(existing("alice", "alice@example.com"), holding("alice", "https://old-idp.example", "s1")),
			identity("s1", "alice@example.com", true), "alice", user.RoleMember, nil},
		{"email link, disabled user linked under another subject", user.Options{},
			both(disabled("alice", "alice@example.com"), holding("alice", issuer, "s0")),
			identity("s1", "alice@example.com", true), "", "", user.ErrDisabled},
		{"email link, admin in admin_emails linked under another subject", user.Options{AdminEmails: []string{"root@example.com"}},
			both(admin("root", "root@example.com"), holding("root", issuer, "s0")),
			identity("s1", "root@example.com", true), "", "", user.ErrNotProvisioned},
		{"email link, admin not in admin_emails", user.Options{AllowedDomains: []string{"example.com"}},
			admin("root", "root@example.com"),
			identity("s1", "root@example.com", true), "", "", user.ErrNotProvisioned},
		{"email link, admin in admin_emails", user.Options{AdminEmails: []string{" Root@EXAMPLE.com"}},
			admin("root", "root@example.com"),
			identity("s1", "root@example.com", true), "root", user.RoleAdmin, nil},
		{"linked admin identity", user.Options{}, linkedAs("root", "s1", user.RoleAdmin),
			identity("s1", "root@example.com", true), "root", user.RoleAdmin, nil},
		{"email link preferred over provisioning", auto,
			existing("alice", "alice@example.com"),
			identity("s1", "alice@example.com", true), "alice", user.RoleMember, nil},
		{"provision member", auto, nil,
			identity("s1", "New.Person@Example.com", true), "new-person", user.RoleMember, nil},
		{"provision admin email, case-insensitive",
			user.Options{AutoProvision: true, AllowedDomains: []string{"example.com"}, AdminEmails: []string{" Boss@EXAMPLE.com"}},
			nil, identity("s1", "boss@example.com", true), "boss", user.RoleAdmin, nil},
		{"provision admin email alone", user.Options{AutoProvision: true, AdminEmails: []string{"boss@example.com"}},
			nil, identity("s1", "boss@example.com", true), "boss", user.RoleAdmin, nil},
		{"provision admin email, domain not allowed",
			user.Options{AutoProvision: true, AllowedDomains: []string{"corp.example"}, AdminEmails: []string{"boss@example.com"}},
			nil, identity("s1", "boss@example.com", true), "boss", user.RoleAdmin, nil},
		{"provision admin email, auto_provision off", user.Options{AdminEmails: []string{"boss@example.com"}},
			nil, identity("s1", "boss@example.com", true), "boss", user.RoleAdmin, nil},
		{"admin email, unverified", user.Options{AdminEmails: []string{"boss@example.com"}},
			nil, identity("s1", "boss@example.com", false), "", "", user.ErrNotProvisioned},
		{"email link, admin email outside allowed domains",
			user.Options{AllowedDomains: []string{"corp.example"}, AdminEmails: []string{"root@example.com"}},
			admin("root", "root@example.com"),
			identity("s1", "root@example.com", true), "root", user.RoleAdmin, nil},
		{"provision off", user.Options{AllowedDomains: []string{"example.com"}}, nil,
			identity("s1", "new@example.com", true), "", "", user.ErrNotProvisioned},
		{"provision, no allowed domains", user.Options{AutoProvision: true}, nil,
			identity("s1", "new@example.com", true), "", "", user.ErrNotProvisioned},
		{"provision, domain not allowed", auto, nil,
			identity("s1", "new@evil.example", true), "", "", user.ErrNotProvisioned},
		{"provision, subdomain not allowed", auto, nil,
			identity("s1", "new@sub.example.com", true), "", "", user.ErrNotProvisioned},
		{"provision, unverified", auto, nil,
			identity("s1", "new@example.com", false), "", "", user.ErrNotProvisioned},
		{"provision, no email", auto, nil,
			identity("s1", "", true), "", "", user.ErrNotProvisioned},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			f := newFixture(t, tt.opts)
			if tt.setup != nil {
				tt.setup(t, f)
			}
			f.clock.Advance(time.Hour)
			users, _ := f.svc.ListUsers(ctx)
			before := len(users)

			u, err := f.svc.ResolveIdentity(ctx, tt.id)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("ResolveIdentity = %+v, %v; want %v", u, err, tt.wantErr)
				}
				if _, err := f.store.GetIdentity(ctx, tt.id.Issuer, tt.id.Subject); tt.setup == nil && !errors.Is(err, user.ErrNotFound) {
					t.Errorf("refused identity was linked (GetIdentity err = %v)", err)
				}
				if users, _ := f.svc.ListUsers(ctx); len(users) != before {
					t.Errorf("refused identity created a user")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if u.Handle != tt.wantUser || u.Role != tt.wantRole {
				t.Errorf("user = %s (%s), want %s (%s)", u.Handle, u.Role, tt.wantUser, tt.wantRole)
			}
			ids, err := f.store.ListIdentities(ctx, u.Handle)
			if err != nil {
				t.Fatal(err)
			}
			var found bool
			for _, id := range ids {
				if id.Issuer == tt.id.Issuer && id.Subject == tt.id.Subject {
					found = true
					if !id.LastLoginAt.Equal(f.clock.Now()) || id.EmailAtLogin != tt.id.Email {
						t.Errorf("identity link = %+v, want last login %v and email %q", id, f.clock.Now(), tt.id.Email)
					}
				}
			}
			if !found {
				t.Errorf("identity not linked to %s: %+v", u.Handle, ids)
			}
		})
	}
}

func TestResolveIdentityProvisioned(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, user.Options{AutoProvision: true, AllowedDomains: []string{"example.com"}, DefaultQuota: 77})
	id := identity("s1", " Carol@Example.com", true)
	u, err := f.svc.ResolveIdentity(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	want := &user.User{ID: u.ID, Handle: "carol", Email: "carol@example.com", DisplayName: "Person s1",
		Role: user.RoleMember, QuotaBytes: 77, CreatedAt: t0}
	if diff := cmp.Diff(want, u); diff != "" {
		t.Errorf("provisioned user (-want +got):\n%s", diff)
	}
	ev := f.lastEvent(t)
	if ev.Action != audit.UserCreate || ev.Actor != "carol" || ev.Details["via"] != "identity" {
		t.Errorf("audit event = %+v", ev)
	}

	f.clock.Advance(time.Hour)
	again, err := f.svc.ResolveIdentity(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != u.ID {
		t.Errorf("second sign-in resolved to %s, want %s", again.Handle, u.Handle)
	}
	users, _ := f.svc.ListUsers(ctx)
	if len(users) != 1 {
		t.Errorf("%d users after second sign-in, want 1", len(users))
	}
	ids, _ := f.store.ListIdentities(ctx, "carol")
	if len(ids) != 1 || !ids[0].LastLoginAt.Equal(t0.Add(time.Hour)) {
		t.Errorf("identities = %+v, want last login moved to %v", ids, t0.Add(time.Hour))
	}
}

func TestResolveIdentityHandleSuffix(t *testing.T) {
	long := strings.Repeat("x", 31) + "y" // exactly 32 characters
	tests := []struct {
		name     string
		existing []string
		email    string
		want     string
	}{
		{"free", nil, "alice@example.com", "alice"},
		{"first collision", []string{"alice"}, "alice@example.com", "alice-2"},
		{"several collisions", []string{"alice", "alice-2", "alice-3"}, "Alice@example.com", "alice-4"},
		{"truncated for suffix", []string{long}, long + "zz@example.com", strings.Repeat("x", 30) + "-2"},
		{"short local part", []string{"user"}, "x@example.com", "user-2"},
		{"reserved local part", nil, "admin@example.com", "admin-2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			f := newFixture(t, user.Options{AutoProvision: true, AllowedDomains: []string{"example.com"}})
			for _, h := range tt.existing {
				f.mustCreate(t, h, "", "")
			}
			u, err := f.svc.ResolveIdentity(ctx, identity("s1", tt.email, true))
			if err != nil {
				t.Fatal(err)
			}
			if u.Handle != tt.want {
				t.Errorf("handle = %q, want %q", u.Handle, tt.want)
			}
			if err := user.ValidateHandle(u.Handle); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestIdentityLinks(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, user.Options{})
	f.mustCreate(t, "alice", "alice@example.com", "")
	f.mustCreate(t, "bob", "", "")

	if err := f.svc.LinkIdentity(ctx, "alice", " https://idp.example.com ", "sub-1", "Alice@Example.com"); err != nil {
		t.Fatalf("LinkIdentity: %v", err)
	}
	ev := f.lastEvent(t)
	if ev.Action != audit.UserUpdate || ev.Actor != "admin" || ev.Details["identity"] != "link" ||
		ev.Details["handle"] != "alice" || ev.Details["issuer"] != "https://idp.example.com" {
		t.Errorf("link audit event = %+v", ev)
	}
	ids, err := f.svc.ListIdentities(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	// Linked by hand: nobody has signed in with it yet.
	want := []user.Identity{{Issuer: "https://idp.example.com", Subject: "sub-1", EmailAtLogin: "alice@example.com"}}
	if diff := cmp.Diff(want, ids); diff != "" {
		t.Errorf("identities (-want +got):\n%s", diff)
	}

	u, err := f.svc.ResolveIdentity(ctx, auth.Identity{Issuer: "https://idp.example.com", Subject: "sub-1"})
	if err != nil || u.Handle != "alice" {
		t.Fatalf("ResolveIdentity = %v, %v; want alice", u, err)
	}

	errTests := []struct {
		name         string
		handle, i, s string
		wantError    error
	}{
		{name: "empty issuer", handle: "alice", i: "", s: "x", wantError: user.ErrInvalidIdentity},
		{name: "blank subject", handle: "alice", i: "iss", s: "  ", wantError: user.ErrInvalidIdentity},
		{name: "unknown user", handle: "nobody", i: "iss", s: "x", wantError: user.ErrNotFound},
	}
	for _, tt := range errTests {
		if err := f.svc.LinkIdentity(ctx, tt.handle, tt.i, tt.s, ""); !errors.Is(err, tt.wantError) {
			t.Errorf("LinkIdentity %s: err = %v, want %v", tt.name, err, tt.wantError)
		}
	}
	if _, err := f.svc.ListIdentities(ctx, "nobody"); !errors.Is(err, user.ErrNotFound) {
		t.Errorf("ListIdentities(nobody): err = %v, want ErrNotFound", err)
	}

	if err := f.svc.UnlinkIdentity(ctx, "bob", "https://idp.example.com", "sub-1"); !errors.Is(err, user.ErrNotFound) {
		t.Errorf("UnlinkIdentity(bob): err = %v, want ErrNotFound", err)
	}
	if err := f.svc.UnlinkIdentity(ctx, "alice", "", "sub-1"); !errors.Is(err, user.ErrInvalidIdentity) {
		t.Errorf("UnlinkIdentity(empty issuer): err = %v, want ErrInvalidIdentity", err)
	}
	if err := f.svc.UnlinkIdentity(ctx, "alice", "https://idp.example.com", "sub-1"); err != nil {
		t.Fatalf("UnlinkIdentity: %v", err)
	}
	if ev := f.lastEvent(t); ev.Details["identity"] != "unlink" {
		t.Errorf("unlink audit event = %+v", ev)
	}
	ids, err = f.svc.ListIdentities(ctx, "alice")
	if err != nil || len(ids) != 0 {
		t.Errorf("identities after unlink = %+v, %v", ids, err)
	}
}

func TestAuthenticateAdminKeyWithoutAdminScope(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, user.Options{})
	f.mustCreate(t, "boss", "", user.RoleAdmin)
	tests := []struct {
		name      string
		scopes    []string
		wantAdmin bool
	}{
		{"read only", []string{auth.ScopeRead}, false},
		{"default member scopes", nil, false},
		{"admin scope", []string{auth.ScopeRead, auth.ScopeAdmin}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, secret := f.mustIssue(t, "boss", tt.scopes, 0)
			p, err := f.svc.Authenticate(ctx, secret)
			if err != nil {
				t.Fatal(err)
			}
			if p.Admin != tt.wantAdmin {
				t.Errorf("Admin = %v, want %v", p.Admin, tt.wantAdmin)
			}
			if !tt.wantAdmin && (p.HasScope(auth.ScopeDelete) && !slices.Contains(p.Scopes, auth.ScopeDelete) || p.HasScope(auth.ScopeAdmin)) {
				t.Errorf("narrow key principal = %+v holds scopes it was not issued", p)
			}
		})
	}
}

// provider answers Renew from tables: a token maps to the one to keep,
// refused tokens to the provider's words, answered tokens to an error of
// that request alone, and any other token finds the provider down. before
// runs first for a token, and asked lists the tokens in order.
type provider struct {
	next     map[string]string
	refused  map[string]string
	answered map[string]error
	before   map[string]func()
	asked    []string
}

var errDown = fmt.Errorf("%w: connection refused", auth.ErrIdentityProviderDown)

func (p *provider) Issuer() string { return issuer }

func (p *provider) Renew(_ context.Context, token string) (string, error) {
	p.asked = append(p.asked, token)
	if f := p.before[token]; f != nil {
		f()
	}
	if words, ok := p.refused[token]; ok {
		return "", fmt.Errorf("%w: %s", auth.ErrIdentityRefused, words)
	}
	if err, ok := p.answered[token]; ok {
		return "", err
	}
	next, ok := p.next[token]
	if !ok {
		return "", errDown
	}
	return next, nil
}

const (
	// tokenKey seals the refresh tokens of the tests, for clientID.
	tokenKey = "a-token-key-of-thirty-two-chars!"
	clientID = "kazari"
	// checkEvery is how long an identity goes between two renewals.
	checkEvery = 24 * time.Hour
)

var sealer = user.NewTokenSealer(tokenKey, issuer, clientID)

func checked(revoke func(ctx context.Context, handle string) error) user.Options {
	return user.Options{IdentityCheckEvery: checkEvery, IdentityTokens: sealer, RevokeGrants: revoke}
}

// identities links a signed-in identity with a refresh token for each
// handle, creating the users, and returns a function that reads the tokens
// back by handle, opened: a token that does not open reads as it is stored.
func (f *fixture) identities(t *testing.T, tokens map[string]string) (held func(t *testing.T) map[string]string) {
	t.Helper()
	for _, handle := range slices.Sorted(maps.Keys(tokens)) {
		f.mustCreate(t, handle, "", "")
		f.link(t, handle, tokens[handle])
	}
	return func(t *testing.T) map[string]string {
		t.Helper()
		ids, err := f.store.ListIdentityTokens(t.Context(), issuer, f.clock.Now().Add(1000*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, id := range ids {
			got[id.Handle] = id.RefreshToken
			if token, ok := sealer.Open(id.RefreshToken); ok {
				got[id.Handle] = token
			}
		}
		return got
	}
}

func (f *fixture) link(t *testing.T, handle, token string) {
	t.Helper()
	f.linkSealed(t, issuer, handle, sealer.Seal(token))
}

func (f *fixture) linkSealed(t *testing.T, issuer, handle, sealed string) {
	t.Helper()
	err := f.store.LinkIdentity(t.Context(), handle, user.Identity{Issuer: issuer, Subject: handle, LastLoginAt: f.clock.Now(), RefreshToken: sealed})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCheckIdentities(t *testing.T) {
	ctx := t.Context()
	var revoked []string
	f := newFixture(t, checked(func(_ context.Context, handle string) error { revoked = append(revoked, handle); return nil }))
	held := f.identities(t, map[string]string{
		"ana": "t-gone", // deleted at the provider
		"ben": "t-rot",  // the provider replaces the token
		"cat": "t-err",  // the provider is down for this one
		"dan": "t-dis",  // disabled here: not asked about
		"eve": "t-race", // refused, but she signs in again while the provider answers
		"fay": "",       // signed in before the check was turned on
		"gus": "t-kept", // renewed with the same token
		"hal": "",       // sealed with a key since replaced, below
		"ivy": "t-odd",  // the provider answers this request with an error of its own
		"kim": "",       // sealed for the client id this instance had before, below
	})
	// Jon signed in at the provider this instance had before.
	f.mustCreate(t, "jon", "", "")
	oldKey := user.NewTokenSealer("the-token-key-before-this-one!!!", issuer, clientID).Seal("t-old-key")
	oldClient := user.NewTokenSealer(tokenKey, issuer, "the-client-before").Seal("t-old-client")
	f.linkSealed(t, issuer, "hal", oldKey)
	f.linkSealed(t, issuer, "kim", oldClient)
	f.linkSealed(t, "https://old-idp.example", "jon", sealer.Seal("t-old-idp"))
	if _, err := f.svc.UpdateUser(ctx, "dan", user.UpdateUserRequest{Disabled: new(true)}); err != nil {
		t.Fatal(err)
	}
	_, anaKey := f.mustIssue(t, "ana", nil, 0)
	_, eveKey := f.mustIssue(t, "eve", nil, 0)
	odd := errors.New("oidc: renew: the provider answered invalid_request")
	idp := &provider{
		next:     map[string]string{"t-rot": "t-rot-2", "t-kept": "t-kept"},
		refused:  map[string]string{"t-gone": "invalid_grant: AADSTS50057: The user account is disabled.", "t-dis": "invalid_grant", "t-race": "invalid_grant"},
		answered: map[string]error{"t-odd": odd},
		before:   map[string]func(){"t-race": func() { f.link(t, "eve", "t-new") }},
	}

	// Nobody is due before the interval has passed since they signed in.
	rep, err := f.svc.CheckIdentities(ctx, idp)
	if want := (user.CheckReport{Unchecked: 1}); err != nil || len(idp.asked) != 0 || rep != want {
		t.Errorf("CheckIdentities before anyone is due = %+v, %v, asked about %v; want %+v and nobody asked about", rep, err, idp.asked, want)
	}

	f.clock.Advance(checkEvery)
	rep, err = f.svc.CheckIdentities(ctx, idp)
	if !errors.Is(err, auth.ErrIdentityProviderDown) || !strings.Contains(err.Error(), `"cat"`) {
		t.Errorf("CheckIdentities err = %v, want the provider being down for cat", err)
	}
	if !errors.Is(err, odd) || !strings.Contains(err.Error(), `"ivy"`) {
		t.Errorf("CheckIdentities err = %v, want the provider's answer for ivy", err)
	}
	if !strings.Contains(err.Error(), `the refresh tokens of "hal", "kim" do not open`) {
		t.Errorf("CheckIdentities err = %v, want it to name hal and kim, whose tokens do not open", err)
	}
	if want := (user.CheckReport{Checked: 2, Refused: 1, Unchecked: 1, Unreadable: 2}); rep != want {
		t.Errorf("CheckIdentities report = %+v, want %+v", rep, want)
	}
	// Jon's token is another provider's: this one is never sent it.
	if diff := cmp.Diff([]string{"t-gone", "t-rot", "t-err", "t-race", "t-kept", "t-odd"}, idp.asked); diff != "" {
		t.Errorf("tokens the provider was asked about (-want +got):\n%s", diff)
	}
	// Eve's sessions go with the token the provider refused, and she is not
	// refused: she has signed in since.
	if diff := cmp.Diff([]string{"ana", "eve"}, revoked); diff != "" {
		t.Errorf("RevokeGrants calls (-want +got):\n%s", diff)
	}
	want := map[string]string{"ben": "t-rot-2", "cat": "t-err", "eve": "t-new", "fay": "", "gus": "t-kept", "hal": oldKey, "ivy": "t-odd", "kim": oldClient}
	if diff := cmp.Diff(want, held(t)); diff != "" {
		t.Errorf("tokens after the check (-want +got):\n%s", diff)
	}
	ev := f.lastEvent(t)
	if ev.Action != audit.UserUpdate || ev.Actor != "scheduler" || ev.Subject != "ana" || ev.Details["identity"] != "refused" ||
		!strings.Contains(ev.Details["reason"], "AADSTS50057") {
		t.Errorf("audit event = %+v, want user.update by scheduler for ana with identity refused and the provider's reason", ev)
	}

	// Nothing Ana holds works: her key, the credentials derived from it,
	// and whatever asks whether she is active. Eve's key works.
	if _, err := f.svc.Authenticate(ctx, anaKey); !errors.Is(err, auth.ErrInvalidToken) {
		t.Errorf("Authenticate with the key of a refused person: err = %v, want ErrInvalidToken", err)
	}
	prefix, _, _ := user.ParseKey(anaKey)
	if st, err := f.svc.KeyStatus(ctx, prefix); err != nil || st.Active {
		t.Errorf("KeyStatus of a refused person's key = %+v, %v; want not active", st, err)
	}
	if _, err := f.svc.ActiveUser(ctx, "ana"); !errors.Is(err, user.ErrNotFound) {
		t.Errorf("ActiveUser of a refused person: err = %v, want ErrNotFound", err)
	}
	if _, err := f.svc.Authenticate(ctx, eveKey); err != nil {
		t.Errorf("Authenticate with Eve's key: %v", err)
	}
	if u, err := f.svc.GetUser(ctx, "ana"); err != nil || u.IdentityRefusedAt == nil || !u.IdentityRefusedAt.Equal(f.clock.Now()) {
		t.Errorf("GetUser(ana) = %+v, %v; want IdentityRefusedAt %v", u, err, f.clock.Now())
	}
	// With the check off the refusal stops nothing, and an admin can
	// rotate her key either way.
	off := f.restartWith(user.Options{})
	if _, err := off.Authenticate(ctx, anaKey); err != nil {
		t.Errorf("Authenticate with the check off: %v", err)
	}
	if _, err := off.ActiveUser(ctx, "ana"); err != nil {
		t.Errorf("ActiveUser with the check off: %v", err)
	}
	// Nor is it shown to those who list people, where the check is off.
	refusedIn := func(t *testing.T, svc *user.Service) []string {
		t.Helper()
		var refused []string
		users, err := svc.ListUsers(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range users {
			if u.IdentityRefusedAt != nil {
				refused = append(refused, u.Handle)
			}
		}
		return refused
	}
	if diff := cmp.Diff([]string{"ana"}, refusedIn(t, f.svc)); diff != "" {
		t.Errorf("refused people in ListUsers (-want +got):\n%s", diff)
	}
	if got := refusedIn(t, off); got != nil {
		t.Errorf("refused people in ListUsers with the check off = %v, want none", got)
	}
	if u, err := off.GetUser(ctx, "ana"); err != nil || u.IdentityRefusedAt != nil {
		t.Errorf("GetUser(ana) with the check off = %+v, %v; want no refusal shown", u, err)
	}
	if u, err := off.UpdateUser(ctx, "ana", user.UpdateUserRequest{DisplayName: new("Ana")}); err != nil || u.IdentityRefusedAt != nil {
		t.Errorf("UpdateUser(ana) with the check off = %+v, %v; want no refusal shown", u, err)
	}
	if _, _, _, err := f.svc.RotateKey(ctx, user.KeyRef{Handle: "ana", Prefix: prefix}, time.Hour); err != nil {
		t.Errorf("RotateKey of a refused person's key: %v", err)
	}

	// The next run asks only about those the provider did not renew, and
	// about everyone again once the interval has passed.
	idp.asked = nil
	if _, err := f.svc.CheckIdentities(ctx, idp); err == nil {
		t.Error("CheckIdentities on the next run succeeded, want the errors for cat and ivy again")
	}
	if diff := cmp.Diff([]string{"t-err", "t-odd"}, idp.asked); diff != "" {
		t.Errorf("tokens asked about on the next run (-want +got):\n%s", diff)
	}

	// Signing in at the provider again undoes the refusal. The identity
	// holds the token of the latest sign-in, none when that brought none.
	if u, err := f.svc.ResolveIdentity(ctx, auth.Identity{Issuer: issuer, Subject: "ana", RefreshToken: "t-ana-2"}); err != nil || u.Handle != "ana" {
		t.Fatalf("ResolveIdentity(ana) after the check = %v, %v; want ana", u, err)
	}
	if _, err := f.svc.ResolveIdentity(ctx, auth.Identity{Issuer: issuer, Subject: "ben"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Authenticate(ctx, anaKey); err != nil {
		t.Errorf("Authenticate after signing in again: %v", err)
	}
	if _, err := f.svc.ActiveUser(ctx, "ana"); err != nil {
		t.Errorf("ActiveUser after signing in again: %v", err)
	}
	want["ana"], want["ben"] = "t-ana-2", ""
	if diff := cmp.Diff(want, held(t)); diff != "" {
		t.Errorf("tokens after signing in again (-want +got):\n%s", diff)
	}

	// The store never holds a token as the provider sent it, and without a
	// sealer a sign-in keeps none: with the check off, the one it held
	// would go stale.
	ids, err := f.store.ListIdentityTokens(ctx, issuer, f.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if id.RefreshToken == "" || id.Handle == "hal" || id.Handle == "kim" {
			continue
		}
		if _, ok := sealer.Open(id.RefreshToken); !ok {
			t.Errorf("the store holds the refresh token of %q as %q, want it sealed with the token key", id.Handle, id.RefreshToken)
		}
	}
	if _, err := off.ResolveIdentity(ctx, auth.Identity{Issuer: issuer, Subject: "gus", RefreshToken: "t-gus-2"}); err != nil {
		t.Fatal(err)
	}
	if got := held(t)["gus"]; got != "" {
		t.Errorf("a sign-in with the check off left the token %q, want none", got)
	}

	f.clock.Advance(checkEvery)
	idp.asked = nil
	idp.next["t-ana-2"], idp.next["t-new"] = "t-ana-2", "t-new"
	if _, err := f.svc.CheckIdentities(ctx, idp); err == nil {
		t.Error("CheckIdentities a day later succeeded, want the errors for cat and ivy again")
	}
	if diff := cmp.Diff([]string{"t-ana-2", "t-err", "t-new", "t-odd"}, idp.asked); diff != "" {
		t.Errorf("tokens asked about a day later (-want +got):\n%s", diff)
	}
}

// A person the provider refused is who their linked subject says: another
// account of the provider that holds their address neither signs in as them
// nor undoes the refusal, until an admin links it.
func TestCheckIdentitiesRefusedAnotherSubject(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t, checked(func(context.Context, string) error { return nil }))
	f.mustCreate(t, "alice", "alice@example.com", "")
	first := identity("sub-alice", "alice@example.com", true)
	first.RefreshToken = "t-alice"
	if u, err := f.svc.ResolveIdentity(ctx, first); err != nil || u.Handle != "alice" {
		t.Fatalf("ResolveIdentity(%q) = %v, %v; want alice", first.Subject, u, err)
	}
	_, key := f.mustIssue(t, "alice", nil, 0)

	f.clock.Advance(checkEvery + time.Hour)
	idp := &provider{refused: map[string]string{"t-alice": "invalid_grant: the account was deleted"}}
	if rep, err := f.svc.CheckIdentities(ctx, idp); err != nil || rep != (user.CheckReport{Refused: 1}) {
		t.Fatalf("CheckIdentities = %+v, %v; want one person refused", rep, err)
	}
	if _, err := f.svc.Authenticate(ctx, key); !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("Authenticate with the key of a refused person: err = %v, want ErrInvalidToken", err)
	}

	second := identity("sub-somebody-else", "alice@example.com", true)
	if u, err := f.svc.ResolveIdentity(ctx, second); !errors.Is(err, user.ErrNotProvisioned) {
		t.Errorf("ResolveIdentity(%q) with the address of a person linked as %q = %v, %v; want ErrNotProvisioned",
			second.Subject, first.Subject, u, err)
	}
	if u, err := f.store.GetIdentity(ctx, issuer, second.Subject); !errors.Is(err, user.ErrNotFound) {
		t.Errorf("GetIdentity(%q) after the refused sign-in = %v, %v; want ErrNotFound", second.Subject, u, err)
	}
	if u, err := f.svc.GetUser(ctx, "alice"); err != nil || u.IdentityRefusedAt == nil {
		t.Errorf("GetUser(alice) after the refused sign-in = %+v, %v; want her still refused", u, err)
	}
	if _, err := f.svc.Authenticate(ctx, key); !errors.Is(err, auth.ErrInvalidToken) {
		t.Errorf("Authenticate with the key of a refused person after the refused sign-in: err = %v, want ErrInvalidToken", err)
	}

	if err := f.svc.LinkIdentity(ctx, "alice", issuer, second.Subject, ""); err != nil {
		t.Fatalf("LinkIdentity(alice, %q): %v", second.Subject, err)
	}
	if u, err := f.svc.ResolveIdentity(ctx, second); err != nil || u.Handle != "alice" {
		t.Errorf("ResolveIdentity(%q) once an admin linked it = %v, %v; want alice", second.Subject, u, err)
	}
	if _, err := f.svc.Authenticate(ctx, key); err != nil {
		t.Errorf("Authenticate after signing in with the identity an admin linked: %v", err)
	}
}

// A provider that is down, or refuses the client secret, answers for
// nobody: the check stops instead of waiting on it for every person. One
// that answers some requests with errors of their own is there, and the
// check carries on past them.
func TestCheckIdentitiesErrors(t *testing.T) {
	odd := errors.New("oidc: renew: the provider answered invalid_request")
	tests := []struct {
		name      string
		people    int
		up        []int // the people the provider renews
		answered  []int // the people it answers with an error of that request
		wantAsked int
		wantErr   []string // parts of the error
		wantNot   string   // not a part of it
	}{
		{name: "down", people: 6, wantAsked: 3, wantErr: []string{"stopped with 3 identities left"}},
		{name: "down at the end", people: 3, wantAsked: 3, wantNot: "stopped"},
		{name: "failures apart", people: 6, up: []int{3, 6}, wantAsked: 6, wantNot: "stopped"},
		{name: "errors of single requests", people: 6, answered: []int{1, 2, 3, 4}, up: []int{5, 6}, wantAsked: 6, wantNot: "stopped"},
		{name: "many errors", people: 12, answered: []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}, wantAsked: 12,
			wantErr: []string{`"p10"`, "and 2 more identities with errors"}, wantNot: `"p12"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var revoked []string
			f := newFixture(t, checked(func(_ context.Context, handle string) error { revoked = append(revoked, handle); return nil }))
			tokens := map[string]string{}
			idp := &provider{next: map[string]string{}, answered: map[string]error{}}
			for i := range tt.people {
				h := fmt.Sprintf("p%02d", i+1)
				tokens[h] = "t-" + h
				switch {
				case slices.Contains(tt.up, i+1):
					idp.next["t-"+h] = "t-" + h
				case slices.Contains(tt.answered, i+1):
					idp.answered["t-"+h] = odd
				}
			}
			held := f.identities(t, tokens)
			f.clock.Advance(checkEvery)

			rep, err := f.svc.CheckIdentities(t.Context(), idp)
			if err == nil {
				t.Fatal("CheckIdentities succeeded, want the provider's errors")
			}
			for _, part := range tt.wantErr {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("CheckIdentities err = %v, want %q in it", err, part)
				}
			}
			if tt.wantNot != "" && strings.Contains(err.Error(), tt.wantNot) {
				t.Errorf("CheckIdentities err = %v, want no %q in it", err, tt.wantNot)
			}
			if len(idp.asked) != tt.wantAsked {
				t.Errorf("the provider was asked about %d identities (%v), want %d", len(idp.asked), idp.asked, tt.wantAsked)
			}
			if want := (user.CheckReport{Checked: len(tt.up)}); rep != want {
				t.Errorf("CheckIdentities report = %+v, want %+v", rep, want)
			}
			if len(revoked) != 0 {
				t.Errorf("RevokeGrants ran for %v, want nobody cut off without the provider's refusal", revoked)
			}
			if diff := cmp.Diff(tokens, held(t)); diff != "" {
				t.Errorf("tokens after the check (-want +got):\n%s", diff)
			}
		})
	}
}

// A run that is cancelled, as at shutdown, asks about nobody else.
func TestCheckIdentitiesCancelled(t *testing.T) {
	f := newFixture(t, checked(nil))
	f.identities(t, map[string]string{"ana": "t-ana", "ben": "t-ben"})
	f.clock.Advance(checkEvery)
	ctx, cancel := context.WithCancel(t.Context())
	idp := &provider{next: map[string]string{"t-ana": "t-ana", "t-ben": "t-ben"}}
	idp.before = map[string]func(){"t-ana": cancel}

	rep, err := f.svc.CheckIdentities(ctx, idp)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "stopped with 1 identities left") {
		t.Errorf("CheckIdentities err = %v, want context.Canceled with one identity left", err)
	}
	// Ana's renewal is recorded all the same: the provider may have
	// replaced her token.
	if want := (user.CheckReport{Checked: 1}); rep != want || len(idp.asked) != 1 {
		t.Errorf("CheckIdentities = %+v after asking about %v, want %+v after ana alone", rep, idp.asked, want)
	}
	if ids, err := f.store.ListIdentityTokens(t.Context(), issuer, f.clock.Now().Add(-checkEvery)); err != nil || len(ids) != 1 || ids[0].Handle != "ben" {
		t.Errorf("identities still due = %+v, %v; want ben alone", ids, err)
	}
}

// A refusal whose grants could not be revoked is not recorded as done: the
// token stays, so the next run asks again and cuts the person off then.
func TestCheckIdentitiesRevokeFails(t *testing.T) {
	ctx := t.Context()
	revokeErr := errors.New("database is locked")
	f := newFixture(t, checked(func(context.Context, string) error { return revokeErr }))
	held := f.identities(t, map[string]string{"ana": "t-gone"})
	idp := &provider{refused: map[string]string{"t-gone": "invalid_grant"}}
	f.clock.Advance(checkEvery)

	rep, err := f.svc.CheckIdentities(ctx, idp)
	if !errors.Is(err, revokeErr) || rep.Refused != 0 {
		t.Errorf("CheckIdentities = %+v, %v; want nobody refused and the revocation's error", rep, err)
	}
	if diff := cmp.Diff(map[string]string{"ana": "t-gone"}, held(t)); diff != "" {
		t.Errorf("tokens after the failed revocation (-want +got):\n%s", diff)
	}

	revokeErr = nil
	rep, err = f.svc.CheckIdentities(ctx, idp)
	if err != nil || rep.Refused != 1 {
		t.Errorf("CheckIdentities on the next run = %+v, %v; want ana refused", rep, err)
	}
	if u, err := f.svc.GetUser(ctx, "ana"); err != nil || u.IdentityRefusedAt == nil {
		t.Errorf("GetUser(ana) after the next run = %+v, %v; want her refused", u, err)
	}
}
