package user_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/user"
)

var userT0 = time.Date(2026, 10, 24, 12, 0, 0, 123456789, time.UTC)

func openUserDB(t *testing.T) *db.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kazari.db")
	emptyDB.Copy(t, path)
	db, err := db.Open(context.Background(), path, db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func userTestStore(t *testing.T) *user.Store {
	t.Helper()
	return user.NewStore(openUserDB(t))
}

func userMustCreate(t *testing.T, s *user.Store, handle, email string, role user.Role) *user.User {
	t.Helper()
	u := &user.User{Handle: handle, Email: email, DisplayName: "Name " + handle, Role: role,
		QuotaBytes: 1 << 20, CreatedAt: userT0}
	if err := s.CreateUser(context.Background(), u); err != nil {
		t.Fatalf("CreateUser(%q): %v", handle, err)
	}
	return u
}

func userMustKey(t *testing.T, s *user.Store, handle, prefix string, created time.Time) *user.APIKey {
	t.Helper()
	k := &user.APIKey{UserHandle: handle, Prefix: prefix, Hash: "hash-" + prefix, Label: "label " + prefix,
		Scopes: []string{"artifacts:read", "artifacts:write"}, CreatedAt: created}
	if err := s.CreateKey(context.Background(), k, 0); err != nil {
		t.Fatalf("CreateKey(%q): %v", prefix, err)
	}
	return k
}

func TestUserStoreCreateGet(t *testing.T) {
	ctx := context.Background()
	s := userTestStore(t)
	disabled := userT0.Add(time.Hour)
	want := &user.User{Handle: "alice", Email: "alice@example.com", DisplayName: "Alice",
		Role: user.RoleAdmin, QuotaBytes: 42, DisabledAt: &disabled, CreatedAt: userT0}
	if err := s.CreateUser(ctx, want); err != nil {
		t.Fatal(err)
	}
	if want.ID == 0 {
		t.Fatal("CreateUser did not set ID")
	}
	got, err := s.GetUser(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("GetUser (-want +got):\n%s", diff)
	}

	// Users without an email do not collide on UNIQUE email.
	userMustCreate(t, s, "bob", "", user.RoleMember)
	userMustCreate(t, s, "carol", "", user.RoleMember)
	bob, err := s.GetUser(ctx, "bob")
	if err != nil {
		t.Fatal(err)
	}
	if bob.Email != "" || bob.DisabledAt != nil {
		t.Errorf("bob = %+v, want empty email and not disabled", bob)
	}
}

func TestUserStoreCreateConflicts(t *testing.T) {
	ctx := context.Background()
	s := userTestStore(t)
	userMustCreate(t, s, "alice", "alice@example.com", user.RoleMember)
	tests := []struct {
		name   string
		handle string
		email  string
		want   error
	}{
		{"handle", "alice", "other@example.com", user.ErrHandleTaken},
		{"email", "alice2", "alice@example.com", user.ErrEmailTaken},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := s.CreateUser(ctx, &user.User{Handle: tt.handle, Email: tt.email, Role: user.RoleMember, CreatedAt: userT0})
			if !errors.Is(err, tt.want) {
				t.Fatalf("CreateUser = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestUserStoreNotFound(t *testing.T) {
	ctx := context.Background()
	s := userTestStore(t)
	userMustCreate(t, s, "alice", "alice@example.com", user.RoleMember)
	tests := []struct {
		name string
		call func() error
		want error
	}{
		{"GetUser", func() error { _, err := s.GetUser(ctx, "nobody"); return err }, user.ErrNotFound},
		{"GetUserByEmail", func() error { _, err := s.GetUserByEmail(ctx, "x@example.com"); return err }, user.ErrNotFound},
		{"UpdateUser", func() error {
			return userSet(s, ctx, &user.User{Handle: "nobody", Role: user.RoleMember})
		}, user.ErrNotFound},
		{"CreateKey", func() error {
			return s.CreateKey(ctx, &user.APIKey{UserHandle: "nobody", Prefix: "aaaaaaaa", CreatedAt: userT0}, 0)
		}, user.ErrNotFound},
		{"GetKey", func() error { _, _, err := s.GetKey(ctx, "aaaaaaaa"); return err }, user.ErrKeyNotFound},
		{"ListKeys", func() error { _, err := s.ListKeys(ctx, "nobody"); return err }, user.ErrNotFound},
		{"RevokeKey", func() error { _, err := s.RevokeKey(ctx, "alice", "aaaaaaaa", userT0); return err }, user.ErrKeyNotFound},
		{"RevokeAllKeys", func() error { return s.RevokeAllKeys(ctx, "nobody", userT0) }, user.ErrNotFound},
		{"TouchKey", func() error { return s.TouchKey(ctx, "aaaaaaaa", userT0) }, user.ErrKeyNotFound},
		{"GetIdentity", func() error { _, err := s.GetIdentity(ctx, "iss", "sub"); return err }, user.ErrNotFound},
		{"LinkIdentity", func() error {
			return s.LinkIdentity(ctx, "nobody", user.Identity{Issuer: "iss", Subject: "sub", LastLoginAt: userT0})
		}, user.ErrNotFound},
		{"UnlinkIdentity", func() error { return s.UnlinkIdentity(ctx, "alice", "iss", "sub") }, user.ErrNotFound},
		{"ListIdentities", func() error { _, err := s.ListIdentities(ctx, "nobody"); return err }, user.ErrNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.call(); !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestUserStoreGetUserByEmailCaseInsensitive(t *testing.T) {
	ctx := context.Background()
	s := userTestStore(t)
	userMustCreate(t, s, "alice", "Alice@Example.com", user.RoleMember)
	got, err := s.GetUserByEmail(ctx, "aLICE@example.COM")
	if err != nil {
		t.Fatal(err)
	}
	if got.Handle != "alice" {
		t.Fatalf("handle = %q, want alice", got.Handle)
	}
}

func TestUserStoreListUsers(t *testing.T) {
	ctx := context.Background()
	s := userTestStore(t)
	got, err := s.ListUsers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("empty store listed %d users", len(got))
	}
	for _, h := range []string{"carol", "alice", "bob"} {
		userMustCreate(t, s, h, "", user.RoleMember)
	}
	got, err = s.ListUsers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var handles []string
	for _, u := range got {
		handles = append(handles, u.Handle)
	}
	if diff := cmp.Diff([]string{"alice", "bob", "carol"}, handles); diff != "" {
		t.Errorf("ListUsers handles (-want +got):\n%s", diff)
	}
}

func TestUserStoreUpdateUser(t *testing.T) {
	ctx := context.Background()
	s := userTestStore(t)
	u := userMustCreate(t, s, "alice", "alice@example.com", user.RoleMember)
	userMustCreate(t, s, "bob", "bob@example.com", user.RoleMember)

	disabled := userT0.Add(time.Minute)
	u.Email = "new@example.com"
	u.DisplayName = "New Name"
	u.Role = user.RoleAdmin
	u.QuotaBytes = 7
	u.DisabledAt = &disabled
	if err := userSet(s, ctx, u); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetUser(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(u, got); diff != "" {
		t.Errorf("after update (-want +got):\n%s", diff)
	}

	u.Email = ""
	u.DisabledAt = nil
	if err := userSet(s, ctx, u); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.GetUser(ctx, "alice"); got.Email != "" || got.DisabledAt != nil {
		t.Errorf("after clear = %+v", got)
	}

	u.Email = "bob@example.com"
	if err := userSet(s, ctx, u); !errors.Is(err, user.ErrEmailTaken) {
		t.Errorf("UpdateUser to taken email = %v, want ErrEmailTaken", err)
	}
}

func TestUserStoreKeys(t *testing.T) {
	ctx := context.Background()
	s := userTestStore(t)
	alice := userMustCreate(t, s, "alice", "alice@example.com", user.RoleAdmin)
	userMustCreate(t, s, "bob", "", user.RoleMember)

	exp := userT0.Add(24 * time.Hour)
	k1 := &user.APIKey{UserHandle: "alice", Prefix: "aaaaaaaa", Hash: "h1", Label: "laptop",
		Scopes: []string{"artifacts:read", "admin"}, ExpiresAt: &exp, CreatedAt: userT0}
	if err := s.CreateKey(ctx, k1, 0); err != nil {
		t.Fatal(err)
	}
	if k1.ID == 0 {
		t.Fatal("CreateKey did not set ID")
	}
	k2 := userMustKey(t, s, "alice", "bbbbbbbb", userT0.Add(time.Second))
	userMustKey(t, s, "bob", "cccccccc", userT0)
	noScopes := &user.APIKey{UserHandle: "bob", Prefix: "dddddddd", Hash: "h4", CreatedAt: userT0}
	if err := s.CreateKey(ctx, noScopes, 0); err != nil {
		t.Fatal(err)
	}

	if err := s.CreateKey(ctx, &user.APIKey{UserHandle: "bob", Prefix: "aaaaaaaa", CreatedAt: userT0}, 0); err == nil {
		t.Error("CreateKey with a duplicate prefix succeeded")
	}

	gotK, gotU, err := s.GetKey(ctx, "aaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(k1, gotK); diff != "" {
		t.Errorf("GetKey key (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(alice, gotU); diff != "" {
		t.Errorf("GetKey user (-want +got):\n%s", diff)
	}
	if gotK, _, _ = s.GetKey(ctx, "dddddddd"); len(gotK.Scopes) != 0 {
		t.Errorf("empty scopes round-tripped as %q", gotK.Scopes)
	}

	keys, err := s.ListKeys(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]user.APIKey{*k2, *k1}, keys); diff != "" {
		t.Errorf("ListKeys newest first (-want +got):\n%s", diff)
	}

	if _, err := s.RevokeKey(ctx, "bob", "aaaaaaaa", userT0); !errors.Is(err, user.ErrKeyNotFound) {
		t.Errorf("RevokeKey by another user = %v, want ErrKeyNotFound", err)
	}
	r1 := userT0.Add(time.Hour)
	if _, err := s.RevokeKey(ctx, "alice", "aaaaaaaa", r1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RevokeKey(ctx, "alice", "aaaaaaaa", r1.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if gotK, _, _ = s.GetKey(ctx, "aaaaaaaa"); gotK.RevokedAt == nil || !gotK.RevokedAt.Equal(r1) {
		t.Errorf("RevokedAt = %v, want %v", gotK.RevokedAt, r1)
	}

	r2 := userT0.Add(2 * time.Hour)
	if err := s.RevokeAllKeys(ctx, "alice", r2); err != nil {
		t.Fatal(err)
	}
	want := map[string]time.Time{"aaaaaaaa": r1, "bbbbbbbb": r2}
	for prefix, at := range want {
		k, _, _ := s.GetKey(ctx, prefix)
		if k.RevokedAt == nil || !k.RevokedAt.Equal(at) {
			t.Errorf("%s RevokedAt = %v, want %v", prefix, k.RevokedAt, at)
		}
	}
	if k, _, _ := s.GetKey(ctx, "cccccccc"); k.RevokedAt != nil {
		t.Errorf("bob's key revoked by RevokeAllKeys(alice)")
	}

	used := userT0.Add(3 * time.Hour)
	if err := s.TouchKey(ctx, "cccccccc", used); err != nil {
		t.Fatal(err)
	}
	if k, _, _ := s.GetKey(ctx, "cccccccc"); k.LastUsedAt == nil || !k.LastUsedAt.Equal(used) {
		t.Errorf("LastUsedAt = %v, want %v", k.LastUsedAt, used)
	}

	if keys, err := s.ListKeys(ctx, "carol"); !errors.Is(err, user.ErrNotFound) || keys != nil {
		t.Errorf("ListKeys(unknown) = %v, %v", keys, err)
	}
}

func TestUserStoreIdentities(t *testing.T) {
	ctx := context.Background()
	s := userTestStore(t)
	alice := userMustCreate(t, s, "alice", "alice@example.com", user.RoleMember)
	bob := userMustCreate(t, s, "bob", "", user.RoleMember)

	ids, err := s.ListIdentities(ctx, "alice")
	if err != nil || len(ids) != 0 {
		t.Fatalf("ListIdentities before link = %v, %v", ids, err)
	}

	first := user.Identity{Issuer: "https://idp", Subject: "s1", EmailAtLogin: "alice@example.com", LastLoginAt: userT0}
	if err := s.LinkIdentity(ctx, "alice", first); err != nil {
		t.Fatal(err)
	}
	other := user.Identity{Issuer: "https://another", Subject: "s9", EmailAtLogin: "a@x", LastLoginAt: userT0}
	if err := s.LinkIdentity(ctx, "alice", other); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetIdentity(ctx, "https://idp", "s1")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(alice, got); diff != "" {
		t.Errorf("GetIdentity (-want +got):\n%s", diff)
	}

	again := first
	again.EmailAtLogin = "Alice@Example.com"
	again.LastLoginAt = userT0.Add(time.Hour)
	if err := s.LinkIdentity(ctx, "alice", again); err != nil {
		t.Fatal(err)
	}
	ids, err = s.ListIdentities(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]user.Identity{other, again}, ids); diff != "" {
		t.Errorf("ListIdentities (-want +got):\n%s", diff)
	}

	if err := s.LinkIdentity(ctx, "bob", other); err != nil {
		t.Fatal(err)
	}
	if got, err = s.GetIdentity(ctx, other.Issuer, other.Subject); err != nil || got.Handle != bob.Handle {
		t.Errorf("moved identity resolves to %v, %v; want bob", got, err)
	}

	if err := s.UnlinkIdentity(ctx, "bob", first.Issuer, first.Subject); !errors.Is(err, user.ErrNotFound) {
		t.Errorf("UnlinkIdentity of another user's identity = %v, want ErrNotFound", err)
	}
	if err := s.UnlinkIdentity(ctx, "alice", first.Issuer, first.Subject); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetIdentity(ctx, first.Issuer, first.Subject); !errors.Is(err, user.ErrNotFound) {
		t.Errorf("GetIdentity after unlink = %v, want ErrNotFound", err)
	}
}

// The identity check's view of the identities: who is due to be asked
// about, the token to ask with, and a refusal that stands until the next
// sign-in.
func TestUserStoreIdentityTokens(t *testing.T) {
	ctx := t.Context()
	s := userTestStore(t)
	for _, h := range []string{"alice", "bob", "carol", "dave", "erin"} {
		userMustCreate(t, s, h, "", user.RoleMember)
	}
	const iss = "https://idp"
	hour := func(n int) time.Time { return userT0.Add(time.Duration(n) * time.Hour) }
	linkAt := func(t *testing.T, issuer, handle, subject, token string, at time.Time) {
		t.Helper()
		if err := s.LinkIdentity(ctx, handle, user.Identity{Issuer: issuer, Subject: subject, LastLoginAt: at, RefreshToken: token}); err != nil {
			t.Fatal(err)
		}
	}
	link := func(t *testing.T, handle, subject, token string, at time.Time) {
		t.Helper()
		linkAt(t, iss, handle, subject, token, at)
	}
	tokens := func(t *testing.T, due time.Time) []user.IdentityToken {
		t.Helper()
		got, err := s.ListIdentityTokens(ctx, iss, due)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	refusedAt := func(t *testing.T, handle string) *time.Time {
		t.Helper()
		u, err := s.GetUser(ctx, handle)
		if err != nil {
			t.Fatal(err)
		}
		return u.IdentityRefusedAt
	}

	link(t, "alice", "a1", "token-a1", hour(0))
	link(t, "alice", "a2", "", hour(0))                             // the provider sent no token
	link(t, "bob", "b1", "token-b1", hour(0))                       // disabled below
	link(t, "carol", "c1", "", time.Time{})                         // linked by hand: nobody signed in
	link(t, "dave", "d1", "token-d1", hour(0))                      // a later sign-in brings no token
	link(t, "dave", "d1", "", hour(1))                              //
	link(t, "erin", "e1", "token-e1", hour(2))                      // signed in after the others
	linkAt(t, "https://another", "erin", "e9", "token-e9", hour(0)) // another provider's
	bob, err := s.GetUser(ctx, "bob")
	if err != nil {
		t.Fatal(err)
	}
	bob.DisabledAt = new(userT0)
	if err := userSet(s, ctx, bob); err != nil {
		t.Fatal(err)
	}

	// Due are the tokens nobody signed in with or renewed since; an
	// identity without one is listed whenever someone has signed in with it.
	a1 := user.IdentityToken{Handle: "alice", Issuer: iss, Subject: "a1", RefreshToken: "token-a1"}
	a2 := user.IdentityToken{Handle: "alice", Issuer: iss, Subject: "a2"}
	d1 := user.IdentityToken{Handle: "dave", Issuer: iss, Subject: "d1"}
	e1 := user.IdentityToken{Handle: "erin", Issuer: iss, Subject: "e1", RefreshToken: "token-e1"}
	for _, tt := range []struct {
		name string
		due  time.Time
		want []user.IdentityToken
	}{
		{"before any sign-in", hour(-1), []user.IdentityToken{a2, d1}},
		{"after the first sign-ins", hour(0), []user.IdentityToken{a1, a2, d1}},
		{"after every sign-in", hour(2), []user.IdentityToken{a1, a2, d1, e1}},
	} {
		if diff := cmp.Diff(tt.want, tokens(t, tt.due)); diff != "" {
			t.Errorf("ListIdentityTokens due %s (-want +got):\n%s", tt.name, diff)
		}
	}
	ids, err := s.ListIdentities(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if id.RefreshToken != "" {
			t.Errorf("ListIdentities returned the refresh token of %q", id.Subject)
		}
	}

	// A token is renewed or refused only while it is the one stored, and a
	// renewal puts off when it is due again.
	if ok, err := s.RenewIdentityToken(ctx, iss, "a1", "stale", "token-x", hour(3)); ok || err != nil {
		t.Errorf("RenewIdentityToken with another token = %v, %v; want false", ok, err)
	}
	if ok, err := s.RenewIdentityToken(ctx, iss, "a1", "token-a1", "token-a1b", hour(3)); !ok || err != nil {
		t.Errorf("RenewIdentityToken = %v, %v; want true", ok, err)
	}
	if ok, err := s.RefuseIdentity(ctx, iss, "a1", "token-a1", hour(3)); ok || err != nil {
		t.Errorf("RefuseIdentity with a replaced token = %v, %v; want false", ok, err)
	}
	if at := refusedAt(t, "alice"); at != nil {
		t.Errorf("alice refused at %v after a refusal that did not apply, want not refused", at)
	}
	a1.RefreshToken = "token-a1b"
	if diff := cmp.Diff([]user.IdentityToken{a2, d1, e1}, tokens(t, hour(2))); diff != "" {
		t.Errorf("ListIdentityTokens due before the renewal (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]user.IdentityToken{a1, a2, d1, e1}, tokens(t, hour(3))); diff != "" {
		t.Errorf("ListIdentityTokens due at the renewal (-want +got):\n%s", diff)
	}

	// A refusal drops the token and stamps the user, for GetKey too, and
	// nobody is asked about a refused person until they sign in again.
	userMustKey(t, s, "alice", "aaaaaaaa", userT0)
	at := hour(4)
	if ok, err := s.RefuseIdentity(ctx, iss, "a1", "token-a1b", at); !ok || err != nil {
		t.Fatalf("RefuseIdentity = %v, %v; want true", ok, err)
	}
	if got := refusedAt(t, "alice"); got == nil || !got.Equal(at) {
		t.Errorf("alice refused at %v, want %v", got, at)
	}
	_, owner, err := s.GetKey(ctx, "aaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	if owner.IdentityRefusedAt == nil || !owner.IdentityRefusedAt.Equal(at) {
		t.Errorf("GetKey: the owner is refused at %v, want %v", owner.IdentityRefusedAt, at)
	}
	if diff := cmp.Diff([]user.IdentityToken{d1, e1}, tokens(t, hour(4))); diff != "" {
		t.Errorf("ListIdentityTokens after the refusal (-want +got):\n%s", diff)
	}

	// A link made by hand leaves the refusal; a sign-in ends it, and the
	// identity then holds that sign-in's token.
	link(t, "alice", "a3", "", time.Time{})
	if refusedAt(t, "alice") == nil {
		t.Error("a link made by hand ended the refusal")
	}
	link(t, "alice", "a2", "token-a2", hour(5))
	if got := refusedAt(t, "alice"); got != nil {
		t.Errorf("alice refused at %v after signing in again, want not refused", got)
	}
	a1.RefreshToken, a2.RefreshToken = "", "token-a2"
	if diff := cmp.Diff([]user.IdentityToken{a1, a2, d1, e1}, tokens(t, hour(5))); diff != "" {
		t.Errorf("ListIdentityTokens after signing in again (-want +got):\n%s", diff)
	}

	// An identity moved by hand keeps its token, and is asked about.
	link(t, "carol", "e1", "", time.Time{})
	e1.Handle = "carol"
	if diff := cmp.Diff([]user.IdentityToken{a1, a2, e1, d1}, tokens(t, hour(5))); diff != "" {
		t.Errorf("ListIdentityTokens after moving an identity (-want +got):\n%s", diff)
	}
}

// The log export hides quoted text, so a store error quotes what names a user
// or a credential.
func TestStoreErrorsQuoteIdentities(t *testing.T) {
	ctx := context.Background()
	d := openUserDB(t)
	s := user.NewStore(d)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	const quoted = `"https://idp.example" "sub-1234"`
	_, get := s.GetIdentity(ctx, "https://idp.example", "sub-1234")
	for _, err := range []error{
		get,
		s.LinkIdentity(ctx, "ann", user.Identity{Issuer: "https://idp.example", Subject: "sub-1234", LastLoginAt: userT0}),
		s.UnlinkIdentity(ctx, "ann", "https://idp.example", "sub-1234"),
	} {
		if err == nil || !strings.Contains(err.Error(), quoted) {
			t.Errorf("err = %v, want %s", err, quoted)
		}
	}
}

func TestUserStoreCountUsers(t *testing.T) {
	s := userTestStore(t)
	ctx := context.Background()
	userMustCreate(t, s, "ann", "", user.RoleAdmin)
	userMustCreate(t, s, "bob", "", user.RoleMember)
	carol := userMustCreate(t, s, "carol", "", user.RoleMember)
	disabled := userT0
	carol.DisabledAt = &disabled
	if err := userSet(s, ctx, carol); err != nil {
		t.Fatal(err)
	}
	counts, err := s.CountUsers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, c := range counts {
		got[fmt.Sprintf("%s/%v", c.Role, c.Disabled)] = c.Count
	}
	if want := map[string]int64{"admin/false": 1, "member/false": 1, "member/true": 1}; !maps.Equal(got, want) {
		t.Errorf("CountUsers = %v, want %v", got, want)
	}
}

// userSet writes u's mutable fields over the stored row, as a caller that
// made its change inside the store's transaction would.
func userSet(s *user.Store, ctx context.Context, u *user.User) error {
	_, err := s.UpdateUser(ctx, u.Handle, func(cur *user.User) error {
		cur.Email, cur.DisplayName, cur.Role, cur.QuotaBytes, cur.DisabledAt = u.Email, u.DisplayName, u.Role, u.QuotaBytes, u.DisabledAt
		return nil
	})
	return err
}

func TestUserStoreLastAdmin(t *testing.T) {
	ctx := context.Background()
	s := userTestStore(t)
	boss := userMustCreate(t, s, "boss", "", user.RoleAdmin)
	userMustCreate(t, s, "ana", "", user.RoleMember)

	demoted := *boss
	demoted.Role = user.RoleMember
	if err := userSet(s, ctx, &demoted); !errors.Is(err, user.ErrLastAdmin) {
		t.Fatalf("demoting the last admin: err = %v, want ErrLastAdmin", err)
	}
	disabled := *boss
	disabled.DisabledAt = &userT0
	if err := userSet(s, ctx, &disabled); !errors.Is(err, user.ErrLastAdmin) {
		t.Fatalf("disabling the last admin: err = %v, want ErrLastAdmin", err)
	}
	if got, _ := s.GetUser(ctx, "boss"); got.Role != user.RoleAdmin || got.DisabledAt != nil {
		t.Fatalf("the last admin after refused updates = %+v", got)
	}
	renamed := *boss
	renamed.DisplayName = "The Boss"
	if err := userSet(s, ctx, &renamed); err != nil {
		t.Errorf("an update that keeps the last admin an admin: %v", err)
	}
	if err := userSet(s, ctx, &user.User{Handle: "nobody", Role: user.RoleMember}); !errors.Is(err, user.ErrNotFound) {
		t.Errorf("updating an unknown user: err = %v, want ErrNotFound", err)
	}
}

// Two admins demoting each other at once must not both succeed.
func TestUserStoreLastAdminConcurrent(t *testing.T) {
	ctx := context.Background()
	s := userTestStore(t)
	a := userMustCreate(t, s, "ana", "", user.RoleAdmin)
	b := userMustCreate(t, s, "ben", "", user.RoleAdmin)
	var (
		wg   sync.WaitGroup
		errs [2]error
	)
	for i, u := range []*user.User{a, b} {
		wg.Go(func() {
			demoted := *u
			demoted.Role = user.RoleMember
			errs[i] = userSet(s, ctx, &demoted)
		})
	}
	wg.Wait()
	refused := 0
	for _, err := range errs {
		if errors.Is(err, user.ErrLastAdmin) {
			refused++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	counts, err := s.CountUsers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	admins := int64(0)
	for _, c := range counts {
		if c.Role == user.RoleAdmin && !c.Disabled {
			admins += c.Count
		}
	}
	if refused != 1 || admins != 1 {
		t.Errorf("%d demotions refused and %d admins left, want one of each", refused, admins)
	}
}

func TestUserStoreKeyCap(t *testing.T) {
	ctx := context.Background()
	s := userTestStore(t)
	userMustCreate(t, s, "ana", "", user.RoleMember)
	key := func(prefix string, expires *time.Time) *user.APIKey {
		return &user.APIKey{UserHandle: "ana", Prefix: prefix, Hash: "hash-" + prefix, CreatedAt: userT0, ExpiresAt: expires}
	}
	past, future := userT0.Add(-time.Hour), userT0.Add(time.Hour)
	for _, k := range []*user.APIKey{key("aaaaaaaa", nil), key("bbbbbbbb", &future), key("expired1", &past), key("expired2", &userT0)} {
		if err := s.CreateKey(ctx, k, 2); err != nil && k.ExpiresAt != nil && k.ExpiresAt.After(userT0) {
			t.Fatalf("CreateKey(%s) under the cap: %v", k.Prefix, err)
		}
	}
	if err := s.CreateKey(ctx, key("cccccccc", nil), 2); !errors.Is(err, user.ErrTooManyKeys) {
		t.Fatalf("a third live key at a cap of 2: err = %v, want ErrTooManyKeys", err)
	}
	if _, _, err := s.GetKey(ctx, "cccccccc"); !errors.Is(err, user.ErrKeyNotFound) {
		t.Error("a refused key was stored")
	}
	if err := s.CreateKey(ctx, key("cccccccc", nil), 0); err != nil {
		t.Errorf("no cap: %v", err)
	}
	if _, err := s.RevokeKey(ctx, "ana", "aaaaaaaa", userT0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RevokeKey(ctx, "ana", "bbbbbbbb", userT0); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateKey(ctx, key("dddddddd", nil), 2); err != nil {
		t.Errorf("after revoking two: %v", err)
	}
}

func TestUserStorePassword(t *testing.T) {
	ctx := context.Background()
	s := userTestStore(t)
	userMustCreate(t, s, "ana", "", user.RoleMember)
	if h, err := s.PasswordHash(ctx, "ana"); h != "" || err != nil {
		t.Fatalf("PasswordHash before one is set = %q, %v", h, err)
	}
	if h, err := s.PasswordHash(ctx, "nobody"); h != "" || err != nil {
		t.Fatalf("PasswordHash of an unknown user = %q, %v", h, err)
	}
	if err := s.SetPassword(ctx, "nobody", "hash", userT0); !errors.Is(err, user.ErrNotFound) {
		t.Errorf("SetPassword for an unknown user: err = %v, want ErrNotFound", err)
	}
	for _, hash := range []string{"first", "second"} {
		if err := s.SetPassword(ctx, "ana", hash, userT0); err != nil {
			t.Fatal(err)
		}
		if h, _ := s.PasswordHash(ctx, "ana"); h != hash {
			t.Errorf("PasswordHash = %q, want %q", h, hash)
		}
	}
	if err := s.TouchPassword(ctx, "nobody", userT0); err != nil {
		t.Errorf("TouchPassword for an unknown user: %v", err)
	}
	later := userT0.Add(time.Hour)
	if err := s.TouchPassword(ctx, "ana", later); err != nil {
		t.Fatal(err)
	}
	accounts, err := s.ListAccounts(ctx, later)
	if err != nil {
		t.Fatal(err)
	}
	want := []user.Account{{Handle: "ana", HasPassword: true, PasswordLoginAt: new(later.UTC())}}
	if diff := cmp.Diff(want, accounts); diff != "" {
		t.Errorf("ListAccounts (-want +got):\n%s", diff)
	}
}

func TestUserStoreLinks(t *testing.T) {
	ctx := context.Background()
	s := userTestStore(t)
	userMustCreate(t, s, "ana", "", user.RoleMember)
	link := func(handle string, purpose user.Purpose, hash string, at time.Time) *user.Link {
		return &user.Link{UserHandle: handle, Purpose: purpose, Hash: hash, CreatedBy: "boss", CreatedAt: at, ExpiresAt: at.Add(time.Hour)}
	}
	if err := s.CreateLink(ctx, link("nobody", user.PurposeInvite, "h0", userT0)); !errors.Is(err, user.ErrNotFound) {
		t.Fatalf("a link for an unknown user: err = %v, want ErrNotFound", err)
	}
	if err := s.CreateLink(ctx, link("", user.PurposeSetup, "h-setup", userT0)); !errors.Is(err, user.ErrSetupDone) {
		t.Fatalf("a setup link with a user: err = %v, want ErrSetupDone", err)
	}
	first := link("ana", user.PurposeInvite, "h1", userT0)
	if err := s.CreateLink(ctx, first); err != nil || first.ID == 0 {
		t.Fatalf("CreateLink = %v, id %d", err, first.ID)
	}
	reset := link("ana", user.PurposeReset, "h2", userT0)
	reset.RevokeAll = true
	if err := s.CreateLink(ctx, reset); err != nil {
		t.Fatal(err)
	}
	second := link("ana", user.PurposeInvite, "h3", userT0.Add(time.Minute))
	if err := s.CreateLink(ctx, second); err != nil {
		t.Fatal(err)
	}

	got, u, err := s.GetLink(ctx, "h1")
	if err != nil || u.Handle != "ana" || got.RevokedAt == nil || !got.RevokedAt.Equal(second.CreatedAt) {
		t.Fatalf("the replaced invite = %+v, %+v, %v; want it revoked when the next was made", got, u, err)
	}
	if got, _, _ := s.GetLink(ctx, "h2"); got.RevokedAt != nil || !got.RevokeAll {
		t.Errorf("the reset link = %+v, want it live: another purpose replaces nothing", got)
	}
	if _, _, err := s.GetLink(ctx, "nope"); !errors.Is(err, user.ErrLinkNotFound) {
		t.Errorf("GetLink of an unknown hash: err = %v", err)
	}
	live, err := s.ListLinks(ctx, userT0.Add(2*time.Minute))
	if err != nil || len(live) != 2 || live[0].ID != second.ID || live[1].ID != reset.ID {
		t.Fatalf("ListLinks = %+v, %v; want the second invite, then the reset", live, err)
	}
	if live, _ := s.ListLinks(ctx, userT0.Add(time.Hour)); len(live) != 1 || live[0].ID != second.ID {
		t.Errorf("ListLinks at the reset's expiry = %+v, want the invite alone", live)
	}

	// Using a link sets the password and nothing uses it twice.
	if _, _, err := s.UseLink(ctx, "h1", userT0.Add(2*time.Minute), "pw", nil); !errors.Is(err, user.ErrLinkNotFound) {
		t.Errorf("using a replaced link: err = %v", err)
	}
	if _, _, err := s.UseLink(ctx, "h3", second.ExpiresAt, "pw", nil); !errors.Is(err, user.ErrLinkNotFound) {
		t.Errorf("using a link at its expiry: err = %v", err)
	}
	used, who, err := s.UseLink(ctx, "h3", userT0.Add(2*time.Minute), "pw", nil)
	if err != nil || who.Handle != "ana" || used.UsedAt == nil {
		t.Fatalf("UseLink = %+v, %+v, %v", used, who, err)
	}
	if h, _ := s.PasswordHash(ctx, "ana"); h != "pw" {
		t.Errorf("PasswordHash after UseLink = %q", h)
	}
	if _, _, err := s.UseLink(ctx, "h3", userT0.Add(3*time.Minute), "pw2", nil); !errors.Is(err, user.ErrLinkNotFound) {
		t.Errorf("using a link twice: err = %v", err)
	}
	if _, err := s.RevokeLink(ctx, second.ID, userT0.Add(3*time.Minute)); !errors.Is(err, user.ErrLinkNotFound) {
		t.Errorf("revoking a used link: err = %v", err)
	}
	// Using one link ends the person's others: the reset link that was
	// passed over must not set the password again later.
	if got, _, _ := s.GetLink(ctx, "h2"); got.RevokedAt == nil {
		t.Error("the reset link outlived the use of the invite")
	}
	if _, _, err := s.UseLink(ctx, "h2", userT0.Add(3*time.Minute), "pw2", nil); !errors.Is(err, user.ErrLinkNotFound) {
		t.Errorf("using a link passed over: err = %v", err)
	}
	fourth := link("ana", user.PurposeReset, "h5", userT0.Add(3*time.Minute))
	if err := s.CreateLink(ctx, fourth); err != nil {
		t.Fatal(err)
	}
	revoked, err := s.RevokeLink(ctx, fourth.ID, userT0.Add(3*time.Minute))
	if err != nil || revoked.UserHandle != "ana" || revoked.RevokedAt == nil {
		t.Fatalf("RevokeLink = %+v, %v", revoked, err)
	}

	// A disabled person's link sets nothing, and stays unused.
	third := link("ana", user.PurposeReset, "h4", userT0.Add(4*time.Minute))
	if err := s.CreateLink(ctx, third); err != nil {
		t.Fatal(err)
	}
	ana, _ := s.GetUser(ctx, "ana")
	ana.DisabledAt = &userT0
	if err := userSet(s, ctx, ana); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.UseLink(ctx, "h4", userT0.Add(5*time.Minute), "pw3", nil); !errors.Is(err, user.ErrLinkNotFound) {
		t.Errorf("using a disabled person's link: err = %v", err)
	}
	if got, _, _ := s.GetLink(ctx, "h4"); got.UsedAt != nil {
		t.Error("a refused use marked the link used")
	}
	if h, _ := s.PasswordHash(ctx, "ana"); h != "pw" {
		t.Errorf("PasswordHash after a refused use = %q", h)
	}
}

func TestUserStoreSetup(t *testing.T) {
	ctx := context.Background()
	d := openUserDB(t)
	s := user.NewStore(d)
	setup := &user.Link{Purpose: user.PurposeSetup, Hash: "s1", CreatedAt: userT0, ExpiresAt: userT0.Add(time.Hour)}
	if err := s.CreateLink(ctx, setup); err != nil {
		t.Fatal(err)
	}
	got, u, err := s.GetLink(ctx, "s1")
	if err != nil || u != nil || got.UserHandle != "" {
		t.Fatalf("GetLink of a setup link = %+v, %+v, %v", got, u, err)
	}
	if _, _, err := s.UseLink(ctx, "s1", userT0, "pw", nil); err == nil {
		t.Fatal("a setup link was used without a first user")
	}
	if got, _, _ := s.GetLink(ctx, "s1"); got.UsedAt != nil {
		t.Fatal("a failed use marked the setup link used")
	}
	first := &user.User{Handle: "peter", Email: "peter@example.com", Role: user.RoleAdmin, CreatedAt: userT0}
	_, who, err := s.UseLink(ctx, "s1", userT0, "pw", first)
	if err != nil || who.Handle != "peter" || who.ID == 0 {
		t.Fatalf("UseLink = %+v, %v", who, err)
	}
	stored, err := s.GetUser(ctx, "peter")
	if err != nil || stored.Role != user.RoleAdmin || stored.Email != "peter@example.com" {
		t.Fatalf("the first user = %+v, %v", stored, err)
	}
	if h, _ := s.PasswordHash(ctx, "peter"); h != "pw" {
		t.Errorf("PasswordHash of the first user = %q", h)
	}

	// A later setup link, however it came to exist, creates nobody.
	if _, err := d.ExecContext(ctx, `INSERT INTO invite (purpose, token_hash, created_at, expires_at) VALUES ('setup', 's2', ?, ?)`,
		db.Nanos(userT0), db.Nanos(userT0.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	second := &user.User{Handle: "eve", Role: user.RoleAdmin, CreatedAt: userT0}
	if _, _, err := s.UseLink(ctx, "s2", userT0, "pw", second); !errors.Is(err, user.ErrSetupDone) {
		t.Fatalf("a setup link once a user exists: err = %v, want ErrSetupDone", err)
	}
	if _, err := s.GetUser(ctx, "eve"); !errors.Is(err, user.ErrNotFound) {
		t.Errorf("eve exists: %v", err)
	}
}

// What a new key depends on is read inside its own transaction: a key
// revoked, expired or whose owner was disabled a moment ago issues nothing.
func TestUserStoreKeyLiveness(t *testing.T) {
	ctx := context.Background()
	s := userTestStore(t)
	userMustCreate(t, s, "boss", "", user.RoleAdmin)
	userMustCreate(t, s, "ana", "", user.RoleMember)
	userMustKey(t, s, "ana", "revokedk", userT0)
	userMustKey(t, s, "ana", "livekeyy", userT0)
	if _, err := s.RevokeKey(ctx, "ana", "revokedk", userT0); err != nil {
		t.Fatal(err)
	}
	past := userT0.Add(-time.Minute)
	expired := &user.APIKey{UserHandle: "ana", Prefix: "expiredk", Hash: "h", CreatedAt: userT0.Add(-time.Hour), ExpiresAt: &past}
	if err := s.CreateKey(ctx, expired, 0); err != nil {
		t.Fatal(err)
	}
	next := func(prefix string) *user.APIKey {
		return &user.APIKey{UserHandle: "ana", Prefix: prefix, Hash: "hash-" + prefix, CreatedAt: userT0}
	}

	for _, old := range []string{"revokedk", "expiredk"} {
		if err := s.RotateKey(ctx, old, next("rot"+old[:5]), userT0.Add(time.Hour), 0); !errors.Is(err, user.ErrKeyNotFound) {
			t.Errorf("rotating %s: err = %v, want ErrKeyNotFound", old, err)
		}
		child := next("ch" + old[:6])
		child.IssuedBy = old
		if err := s.CreateKey(ctx, child, 0); !errors.Is(err, user.ErrKeyNotFound) {
			t.Errorf("issuing with %s: err = %v, want ErrKeyNotFound", old, err)
		}
	}
	keys, err := s.ListKeys(ctx, "ana")
	if err != nil || len(keys) != 3 {
		t.Fatalf("keys after refused rotations and issues = %d, %v; want the 3 there were", len(keys), err)
	}

	if _, err := s.UpdateUser(ctx, "ana", func(u *user.User) error { u.DisabledAt = &userT0; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateKey(ctx, next("disabled"), 0); !errors.Is(err, user.ErrDisabled) {
		t.Errorf("a key for a disabled user: err = %v, want ErrDisabled", err)
	}
	if err := s.RotateKey(ctx, "livekeyy", next("rotlivek"), userT0.Add(time.Hour), 0); !errors.Is(err, user.ErrDisabled) {
		t.Errorf("rotating a disabled user's key: err = %v, want ErrDisabled", err)
	}
	if k, _, _ := s.GetKey(ctx, "livekeyy"); k.ExpiresAt != nil {
		t.Error("a refused rotation shortened the key it would have replaced")
	}
}

// A change is made on the row as it is now, so one admin's edit cannot
// write back what another has changed since both looked.
func TestUserStoreUpdateOnCurrentRow(t *testing.T) {
	ctx := context.Background()
	s := userTestStore(t)
	userMustCreate(t, s, "boss", "", user.RoleAdmin)
	userMustCreate(t, s, "ana", "ana@example.com", user.RoleMember)

	// One admin disables ana; another, who loaded her page before that,
	// saves a new quota.
	if _, err := s.UpdateUser(ctx, "ana", func(u *user.User) error { u.DisabledAt = &userT0; return nil }); err != nil {
		t.Fatal(err)
	}
	got, err := s.UpdateUser(ctx, "ana", func(u *user.User) error {
		if u.DisabledAt == nil {
			t.Error("the change was offered a row from before the disable")
		}
		u.QuotaBytes = 42
		return nil
	})
	if err != nil || got.QuotaBytes != 42 || got.DisabledAt == nil || got.Email != "ana@example.com" {
		t.Fatalf("UpdateUser = %+v, %v; want the quota changed and the disable kept", got, err)
	}
	stored, _ := s.GetUser(ctx, "ana")
	if stored.DisabledAt == nil || stored.QuotaBytes != 42 {
		t.Errorf("stored = %+v", stored)
	}

	refusal := errors.New("refused")
	if _, err := s.UpdateUser(ctx, "ana", func(u *user.User) error { u.QuotaBytes = 7; return refusal }); !errors.Is(err, refusal) {
		t.Errorf("an error from the change: err = %v, want it back as it is", err)
	}
	if stored, _ := s.GetUser(ctx, "ana"); stored.QuotaBytes != 42 {
		t.Errorf("a refused change wrote the quota %d", stored.QuotaBytes)
	}
	if _, err := s.UpdateUser(ctx, "nobody", func(*user.User) error { return nil }); !errors.Is(err, user.ErrNotFound) {
		t.Errorf("updating an unknown user: err = %v", err)
	}
}

func TestUserStoreCreateInvited(t *testing.T) {
	ctx := context.Background()
	s := userTestStore(t)
	userMustCreate(t, s, "ana", "ana@example.com", user.RoleMember)
	invite := func(handle, email, hash string) error {
		u := &user.User{Handle: handle, Email: email, Role: user.RoleMember, CreatedAt: userT0}
		l := &user.Link{UserHandle: handle, Purpose: user.PurposeInvite, Hash: hash, CreatedAt: userT0, ExpiresAt: userT0.Add(time.Hour)}
		return s.CreateInvited(ctx, u, l)
	}
	if err := invite("ben", "ana@example.com", "h1"); !errors.Is(err, user.ErrEmailTaken) {
		t.Fatalf("an invite with a taken email: err = %v", err)
	}
	if err := invite("ana", "", "h2"); !errors.Is(err, user.ErrHandleTaken) {
		t.Fatalf("an invite with a taken handle: err = %v", err)
	}
	if _, err := s.GetUser(ctx, "ben"); !errors.Is(err, user.ErrNotFound) {
		t.Error("a refused invite left the user")
	}
	if live, _ := s.ListLinks(ctx, userT0); len(live) != 0 {
		t.Errorf("refused invites left links: %+v", live)
	}
	if err := invite("ben", "ben@example.com", "h3"); err != nil {
		t.Fatal(err)
	}
	l, u, err := s.GetLink(ctx, "h3")
	if err != nil || u.Handle != "ben" || l.ID == 0 {
		t.Errorf("the invite = %+v, %+v, %v", l, u, err)
	}
}

// The list holds the links that would work: not a disabled person's, and
// not a setup link once anyone exists.
func TestUserStoreListLinksUsable(t *testing.T) {
	ctx := context.Background()
	s := userTestStore(t)
	setup := &user.Link{Purpose: user.PurposeSetup, Hash: "s1", CreatedAt: userT0, ExpiresAt: userT0.Add(time.Hour)}
	if err := s.CreateLink(ctx, setup); err != nil {
		t.Fatal(err)
	}
	if live, _ := s.ListLinks(ctx, userT0); len(live) != 1 {
		t.Fatalf("on a fresh instance the setup link is not listed: %+v", live)
	}
	userMustCreate(t, s, "boss", "", user.RoleAdmin)
	userMustCreate(t, s, "ana", "", user.RoleMember)
	for i, handle := range []string{"ana", "boss"} {
		l := &user.Link{UserHandle: handle, Purpose: user.PurposeReset, Hash: "r" + string(rune('1'+i)), CreatedAt: userT0, ExpiresAt: userT0.Add(time.Hour)}
		if err := s.CreateLink(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	live, err := s.ListLinks(ctx, userT0)
	if err != nil || len(live) != 2 {
		t.Fatalf("ListLinks with users = %+v, %v; want the two reset links and no setup link", live, err)
	}
	if err := s.RevokeUserLinks(ctx, "ana", userT0); err != nil {
		t.Fatal(err)
	}
	if live, _ := s.ListLinks(ctx, userT0); len(live) != 1 || live[0].UserHandle != "boss" {
		t.Errorf("after revoking ana's links: %+v", live)
	}
	if err := s.RevokeUserLinks(ctx, "nobody", userT0); !errors.Is(err, user.ErrNotFound) {
		t.Errorf("RevokeUserLinks of an unknown user: err = %v", err)
	}
}

// A sign-in method an admin linked by hand is not a sign-in.
func TestUserStoreAccountOfOne(t *testing.T) {
	ctx := context.Background()
	s := userTestStore(t)
	userMustCreate(t, s, "ana", "", user.RoleMember)
	userMustCreate(t, s, "ben", "", user.RoleMember)
	if err := s.LinkIdentity(ctx, "ana", user.Identity{Issuer: "https://idp", Subject: "a"}); err != nil {
		t.Fatal(err)
	}
	a, err := s.GetAccount(ctx, "ana", userT0)
	if err != nil || a.Handle != "ana" || a.Identities != 1 || a.IdentityLoginAt != nil || a.LastActive() != nil {
		t.Fatalf("GetAccount = %+v, %v; want one sign-in method and no activity", a, err)
	}
	ids, _ := s.ListIdentities(ctx, "ana")
	if len(ids) != 1 || !ids[0].LastLoginAt.IsZero() {
		t.Errorf("identities = %+v, want no sign-in time", ids)
	}
	if err := s.LinkIdentity(ctx, "ana", user.Identity{Issuer: "https://idp", Subject: "a", LastLoginAt: userT0}); err != nil {
		t.Fatal(err)
	}
	if a, _ := s.GetAccount(ctx, "ana", userT0); a.IdentityLoginAt == nil || !a.IdentityLoginAt.Equal(userT0) {
		t.Errorf("after a sign-in: %+v", a)
	}
	if _, err := s.GetAccount(ctx, "nobody", userT0); !errors.Is(err, user.ErrNotFound) {
		t.Errorf("GetAccount of an unknown user: err = %v", err)
	}
	all, _ := s.ListAccounts(ctx, userT0)
	one, _ := s.GetAccount(ctx, "ben", userT0)
	if diff := cmp.Diff(all[1], one); diff != "" {
		t.Errorf("GetAccount differs from the list's row (-list +one):\n%s", diff)
	}
}

func TestUserStoreKeyLineage(t *testing.T) {
	ctx := context.Background()
	s := userTestStore(t)
	userMustCreate(t, s, "alice", "", user.RoleMember)
	userMustCreate(t, s, "bob", "", user.RoleMember)
	mk := func(handle, prefix, issuedBy string, slugs ...string) *user.APIKey {
		t.Helper()
		k := &user.APIKey{UserHandle: handle, Prefix: prefix, Hash: "h-" + prefix, Scopes: []string{"artifacts:read"},
			Slugs: slugs, IssuedBy: issuedBy, CreatedAt: userT0}
		if err := s.CreateKey(ctx, k, 0); err != nil {
			t.Fatalf("CreateKey(%s): %v", prefix, err)
		}
		return k
	}
	root := mk("alice", "rootroot", "")
	child := mk("alice", "childchi", "rootroot", "weekly-*", "report")
	mk("alice", "grandchi", "childchi")
	mk("alice", "sibling1", "rootroot")
	mk("alice", "unrelate", "")
	mk("bob", "bobsbobs", "")

	got, _, err := s.GetKey(ctx, "childchi")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(child, got); diff != "" {
		t.Errorf("GetKey (-want +got):\n%s", diff)
	}
	keys, err := s.ListKeys(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	issuers := map[string]string{}
	for _, k := range keys {
		issuers[k.Prefix] = k.IssuedBy
	}
	wantIssuers := map[string]string{"rootroot": "", "childchi": "rootroot", "grandchi": "childchi", "sibling1": "rootroot", "unrelate": ""}
	if diff := cmp.Diff(wantIssuers, issuers); diff != "" {
		t.Errorf("issuers (-want +got):\n%s", diff)
	}

	for name, k := range map[string]*user.APIKey{
		"an unknown issuer":      {UserHandle: "alice", Prefix: "orphan01", IssuedBy: "zzzzzzzz", CreatedAt: userT0},
		"another user's key":     {UserHandle: "alice", Prefix: "orphan02", IssuedBy: "bobsbobs", CreatedAt: userT0},
		"a key for another user": {UserHandle: "bob", Prefix: "orphan03", IssuedBy: "rootroot", CreatedAt: userT0},
	} {
		if err := s.CreateKey(ctx, k, 0); !errors.Is(err, user.ErrKeyNotFound) {
			t.Errorf("CreateKey issued by %s: err = %v, want ErrKeyNotFound", name, err)
		}
		if _, _, err := s.GetKey(ctx, k.Prefix); !errors.Is(err, user.ErrKeyNotFound) {
			t.Errorf("CreateKey issued by %s left a key behind", name)
		}
	}

	early := userT0.Add(time.Hour)
	if issued, err := s.RevokeKey(ctx, "alice", "sibling1", early); err != nil || len(issued) != 0 {
		t.Fatalf("RevokeKey of a key that issued none = %v, %v", issued, err)
	}
	at := userT0.Add(2 * time.Hour)
	issued, err := s.RevokeKey(ctx, "alice", "rootroot", at)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"childchi", "grandchi"}, issued); diff != "" {
		t.Errorf("issued keys revoked (-want +got):\n%s", diff)
	}
	wantRevoked := map[string]*time.Time{"rootroot": &at, "childchi": &at, "grandchi": &at, "sibling1": &early, "unrelate": nil, "bobsbobs": nil}
	for prefix, want := range wantRevoked {
		k, _, err := s.GetKey(ctx, prefix)
		if err != nil {
			t.Fatal(err)
		}
		if (k.RevokedAt == nil) != (want == nil) || want != nil && !k.RevokedAt.Equal(*want) {
			t.Errorf("%s RevokedAt = %v, want %v", prefix, k.RevokedAt, want)
		}
	}
	if issued, err := s.RevokeKey(ctx, "alice", "rootroot", at.Add(time.Hour)); err != nil || len(issued) != 0 {
		t.Errorf("a second RevokeKey = %v, %v; want nothing more revoked", issued, err)
	}
	if k, _, _ := s.GetKey(ctx, "rootroot"); !k.RevokedAt.Equal(at) || k.ID != root.ID {
		t.Errorf("a second RevokeKey moved the time to %v", k.RevokedAt)
	}
}

func TestUserStoreRotateKey(t *testing.T) {
	ctx := context.Background()
	s := userTestStore(t)
	userMustCreate(t, s, "alice", "", user.RoleMember)
	userMustCreate(t, s, "bob", "", user.RoleMember)
	soon := userT0.Add(time.Hour)
	for _, k := range []*user.APIKey{
		{UserHandle: "alice", Prefix: "foreverk", CreatedAt: userT0},
		{UserHandle: "alice", Prefix: "soonsoon", ExpiresAt: &soon, CreatedAt: userT0},
	} {
		if err := s.CreateKey(ctx, k, 0); err != nil {
			t.Fatal(err)
		}
	}
	expiry := func(prefix string) *time.Time {
		t.Helper()
		k, _, err := s.GetKey(ctx, prefix)
		if err != nil {
			t.Fatal(err)
		}
		return k.ExpiresAt
	}

	ends := userT0.Add(24 * time.Hour)
	next := &user.APIKey{UserHandle: "alice", Prefix: "nextnext", Slugs: []string{"weekly-*"}, CreatedAt: userT0}
	if err := s.RotateKey(ctx, "foreverk", next, ends, 0); err != nil {
		t.Fatal(err)
	}
	if got := expiry("foreverk"); got == nil || !got.Equal(ends) {
		t.Errorf("old key expires at %v, want %v", got, ends)
	}
	if got, _, err := s.GetKey(ctx, "nextnext"); err != nil || got.ID != next.ID || next.ID == 0 || !cmp.Equal(got.Slugs, next.Slugs) {
		t.Errorf("new key = %+v, %v", got, err)
	}

	if err := s.RotateKey(ctx, "soonsoon", &user.APIKey{UserHandle: "alice", Prefix: "aftersoo", CreatedAt: userT0}, ends, 0); err != nil {
		t.Fatal(err)
	}
	if got := expiry("soonsoon"); !got.Equal(soon) {
		t.Errorf("a key that ends sooner now expires at %v, want %v kept", got, soon)
	}

	for name, k := range map[string]struct {
		prefix, handle string
		want           error
	}{
		"an unknown key":        {"zzzzzzzz", "alice", user.ErrKeyNotFound},
		"another user's key":    {"foreverk", "bob", user.ErrKeyNotFound},
		"a key rotated already": {"foreverk", "alice", user.ErrKeyRotated},
	} {
		orphan := &user.APIKey{UserHandle: k.handle, Prefix: "orphanok", CreatedAt: userT0}
		if err := s.RotateKey(ctx, k.prefix, orphan, userT0, 0); !errors.Is(err, k.want) {
			t.Errorf("RotateKey of %s: err = %v, want %v", name, err, k.want)
		}
		if _, _, err := s.GetKey(ctx, "orphanok"); !errors.Is(err, user.ErrKeyNotFound) {
			t.Errorf("RotateKey of %s stored the new key", name)
		}
	}
	if got := expiry("foreverk"); !got.Equal(ends) {
		t.Errorf("a refused rotation moved the expiry to %v", got)
	}

	// The issuer comes from the row being replaced, so it need not be live:
	// a rotation ends a key before the keys issued with it.
	if err := s.CreateKey(ctx, &user.APIKey{UserHandle: "alice", Prefix: "issuedkk", IssuedBy: "nextnext", CreatedAt: userT0}, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.RotateKey(ctx, "nextnext", &user.APIKey{UserHandle: "alice", Prefix: "afternex", CreatedAt: userT0}, userT0, 0); err != nil {
		t.Fatal(err)
	}
	successor := &user.APIKey{UserHandle: "alice", Prefix: "afteriss", CreatedAt: userT0}
	if err := s.RotateKey(ctx, "issuedkk", successor, ends, 0); err != nil {
		t.Errorf("RotateKey of a key whose issuer has ended: %v", err)
	} else if got, _, err := s.GetKey(ctx, "afteriss"); err != nil || got.IssuedBy != "nextnext" || successor.IssuedBy != "nextnext" {
		t.Errorf("successor of a key whose issuer has ended: issued by %q, stored %+v, %v; want nextnext", successor.IssuedBy, got, err)
	}

	keys, err := s.ListKeys(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	rotated := map[string]*time.Time{}
	for _, k := range keys {
		rotated[k.Prefix] = k.RotatedAt
	}
	wantRotated := map[string]*time.Time{"foreverk": &userT0, "soonsoon": &userT0, "nextnext": &userT0, "issuedkk": &userT0,
		"aftersoo": nil, "afternex": nil, "afteriss": nil}
	if diff := cmp.Diff(wantRotated, rotated); diff != "" {
		t.Errorf("RotatedAt of the listed keys (-want +got):\n%s", diff)
	}
}
