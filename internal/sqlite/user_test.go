package sqlite

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/user"
)

var userT0 = time.Date(2026, 10, 24, 12, 0, 0, 123456789, time.UTC)

func userTestStore(t *testing.T) *UserStore {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kazari.db")
	EmptyDB.Copy(t, path)
	db, err := Open(context.Background(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return NewUserStore(db)
}

func userMustCreate(t *testing.T, s *UserStore, handle, email string, role user.Role) *user.User {
	t.Helper()
	u := &user.User{Handle: handle, Email: email, DisplayName: "Name " + handle, Role: role,
		QuotaBytes: 1 << 20, CreatedAt: userT0}
	if err := s.CreateUser(context.Background(), u); err != nil {
		t.Fatalf("CreateUser(%q): %v", handle, err)
	}
	return u
}

func userMustKey(t *testing.T, s *UserStore, handle, prefix string, created time.Time) *user.APIKey {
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
// or a credential, and leaves out what it cannot quote.
func TestStoreErrorsQuoteIdentities(t *testing.T) {
	ctx := context.Background()
	s := userTestStore(t)
	o := NewOAuthStore(s.db)
	if err := s.db.Close(); err != nil {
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
	_, revokeErr := o.RevokeGrant(ctx, 4242, userT0)
	for _, err := range []error{revokeErr, o.RevokeFamily(ctx, 4242, userT0)} {
		if err == nil || strings.Contains(err.Error(), "4242") {
			t.Errorf("err = %v, want one without the id", err)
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
func userSet(s *UserStore, ctx context.Context, u *user.User) error {
	_, err := s.UpdateUser(ctx, u.Handle, func(cur *user.User) error {
		cur.Email, cur.DisplayName, cur.Role, cur.QuotaBytes, cur.DisabledAt = u.Email, u.DisplayName, u.Role, u.QuotaBytes, u.DisabledAt
		return nil
	})
	return err
}
