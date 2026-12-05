package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/user"
)

// The 0009 migration splits artifacts:share out of artifacts:write: every
// stored credential must keep each right it had, and gain nothing else.
func TestMigrationShareScopeKeepsRights(t *testing.T) {
	ctx := context.Background()
	raw, err := sql.Open("sqlite3", "file:"+filepath.Join(t.TempDir(), "kazari.db")+"?_pragma=foreign_keys(1)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	sub, err := fs.Sub(migrationFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	older := fstest.MapFS{}
	entries, err := fs.ReadDir(sub, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() >= "0009" {
			continue
		}
		b, err := fs.ReadFile(sub, e.Name())
		if err != nil {
			t.Fatal(err)
		}
		older[e.Name()] = &fstest.MapFile{Data: b}
	}
	if err := migrate(ctx, raw, older); err != nil {
		t.Fatal(err)
	}

	before := []string{
		"artifacts:read artifacts:write artifacts:delete",
		"artifacts:read artifacts:write artifacts:delete admin",
		"artifacts:read artifacts:write",
		"artifacts:write",
		"artifacts:write artifacts:delete",
		"artifacts:read",
		"artifacts:read artifacts:delete",
		"admin",
		"",
	}
	for _, q := range []string{
		`INSERT INTO user (id, handle, role, created_at) VALUES (1, 'alice', 'admin', 1)`,
		`INSERT INTO oauth_client (id, created_at) VALUES ('c', 1)`,
	} {
		if _, err := raw.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for i, scopes := range before {
		for _, q := range []string{
			`INSERT INTO api_key (user_id, prefix, hash, scopes, created_at) VALUES (1, 'k' || ?1, 'h', ?2, 1)`,
			`INSERT INTO oauth_request (id, client_id, redirect_uri, scopes, code_challenge, expires_at) VALUES ('r' || ?1, 'c', 'u', ?2, 'x', 1)`,
			`INSERT INTO oauth_code (code_hash, client_id, user_id, scopes, redirect_uri, code_challenge, expires_at) VALUES ('c' || ?1, 'c', 1, ?2, 'u', 'x', 1)`,
			`INSERT INTO oauth_token (token_hash, kind, client_id, user_id, scopes, created_at, expires_at) VALUES ('t' || ?1, 'refresh', 'c', 1, ?2, 1, 1)`,
		} {
			if _, err := raw.ExecContext(ctx, q, i, scopes); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
	}

	if err := migrate(ctx, raw, sub); err != nil {
		t.Fatal(err)
	}
	for table, key := range map[string]string{"api_key": "prefix", "oauth_request": "id", "oauth_code": "code_hash", "oauth_token": "token_hash"} {
		after, err := queryStrings(ctx, raw, `SELECT scopes FROM `+table+` ORDER BY `+key)
		if err != nil {
			t.Fatal(err)
		}
		if len(after) != len(before) {
			t.Fatalf("%s: %d rows, want %d", table, len(after), len(before))
		}
		for i, was := range before {
			had, has := strings.Fields(was), strings.Fields(after[i])
			want := slices.Clone(had)
			if slices.Contains(had, "artifacts:write") {
				want = append(want, "artifacts:share")
			}
			slices.Sort(want)
			got := slices.Clone(has)
			slices.Sort(got)
			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("%s: scopes %q became %q (-want +got):\n%s", table, was, after[i], diff)
			}
		}
	}

	var slugs string
	var issuedBy sql.NullInt64
	if err := raw.QueryRowContext(ctx, `SELECT slugs, issued_by FROM api_key WHERE prefix = 'k0'`).Scan(&slugs, &issuedBy); err != nil {
		t.Fatal(err)
	}
	if slugs != "" || issuedBy.Valid {
		t.Errorf("an existing key got slugs %q and issuer %v, want neither", slugs, issuedBy)
	}
	// In the order every new key is stored with.
	var first string
	if err := raw.QueryRowContext(ctx, `SELECT scopes FROM api_key WHERE prefix = 'k1'`).Scan(&first); err != nil {
		t.Fatal(err)
	}
	if want := "artifacts:read artifacts:write artifacts:share artifacts:delete admin"; first != want {
		t.Errorf("scopes = %q, want %q", first, want)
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

	for name, k := range map[string]struct{ prefix, handle string }{
		"an unknown key":     {"zzzzzzzz", "alice"},
		"another user's key": {"foreverk", "bob"},
	} {
		orphan := &user.APIKey{UserHandle: k.handle, Prefix: "orphanok", CreatedAt: userT0}
		if err := s.RotateKey(ctx, k.prefix, orphan, userT0, 0); !errors.Is(err, user.ErrKeyNotFound) {
			t.Errorf("RotateKey of %s: err = %v, want ErrKeyNotFound", name, err)
		}
		if _, _, err := s.GetKey(ctx, "orphanok"); !errors.Is(err, user.ErrKeyNotFound) {
			t.Errorf("RotateKey of %s stored the new key", name)
		}
	}
	if got := expiry("foreverk"); !got.Equal(ends) {
		t.Errorf("a refused rotation moved the expiry to %v", got)
	}
}

func queryStrings(ctx context.Context, db *sql.DB, query string) ([]string, error) {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
