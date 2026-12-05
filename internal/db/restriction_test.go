package db_test

import (
	"context"
	"database/sql"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/db"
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
	sub, err := fs.Sub(db.MigrationFS, "migrations")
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
	if err := db.MigrateFS(ctx, raw, older); err != nil {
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

	if err := db.MigrateFS(ctx, raw, sub); err != nil {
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

func queryStrings(ctx context.Context, conn *sql.DB, query string) ([]string, error) {
	rows, err := conn.QueryContext(ctx, query)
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
