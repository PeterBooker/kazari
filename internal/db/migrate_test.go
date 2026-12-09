package db_test

import (
	"context"
	"database/sql"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/PeterBooker/kazari/internal/db"
)

func TestOpenMigratesIdempotently(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kazari.db")
	ctx := context.Background()
	d, err := db.Open(ctx, path, db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM schema_migration`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n < 1 {
		t.Fatalf("no migrations recorded")
	}
	var fk int
	if err := d.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk); err != nil {
		t.Fatal(err)
	}
	if fk != 1 {
		t.Fatalf("foreign_keys = %d, want 1", fk)
	}
	var mode string
	if err := d.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "wal" {
		t.Fatalf("journal_mode = %q, want wal", mode)
	}
	d.Close()

	d, err = db.Open(ctx, path, db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var m int
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM schema_migration`).Scan(&m); err != nil {
		t.Fatal(err)
	}
	if m != n {
		t.Fatalf("migrations after reopen = %d, want %d", m, n)
	}
}

func TestReadTxDoesNotWaitForWriter(t *testing.T) {
	ctx := t.Context()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "kazari.db"), db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if _, err := d.ExecContext(ctx, `CREATE TABLE t (n INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO t VALUES (1)`); err != nil {
		t.Fatal(err)
	}

	held, release := make(chan struct{}), make(chan struct{})
	wrote := make(chan error, 1)
	go func() {
		wrote <- db.InTx(ctx, d, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO t VALUES (2)`); err != nil {
				return err
			}
			close(held)
			<-release
			return nil
		})
	}()
	select {
	case <-held:
	case err := <-wrote:
		t.Fatalf("write transaction: %v", err)
	}

	// Well inside busy_timeout, so a read that queued for the write lock
	// runs out of time instead of getting it when the writer is released.
	readCtx, cancel := context.WithTimeout(ctx, time.Second)
	var n int
	readErr := db.ReadTx(readCtx, d, func(tx *sql.Tx) error {
		return tx.QueryRowContext(readCtx, `SELECT count(*) FROM t`).Scan(&n)
	})
	cancel()
	close(release)
	if err := <-wrote; err != nil {
		t.Fatalf("write transaction: %v", err)
	}
	if readErr != nil {
		t.Fatalf("readTx during a write transaction: %v", readErr)
	}
	if n != 1 {
		t.Errorf("readTx during a write transaction counted %d rows, want the 1 committed", n)
	}

	// One connection, so the write below runs where query_only was set.
	conn, err := d.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	err = db.ReadTx(ctx, conn, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO t VALUES (3)`)
		return err
	})
	if err == nil {
		t.Error("readTx ran an INSERT, want it refused")
	}
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM t`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("rows after the refused INSERT = %d, want 2", n)
	}
	if err := db.InTx(ctx, conn, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO t VALUES (4)`)
		return err
	}); err != nil {
		t.Errorf("inTx after a readTx on the same pool: %v", err)
	}
}

// The 0004 migration rebuilds artifact with foreign keys off: the rows
// that reference it (versions, files, actor rows) must survive, and the
// pool must get its foreign keys back.
func TestMigrationRebuildKeepsReferences(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "kazari.db")
	raw, err := sql.Open("sqlite3", "file:"+path+"?_pragma=foreign_keys(1)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	sub, err := fs.Sub(db.MigrationFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	older := fstest.MapFS{}
	for _, name := range []string{"0001_init.sql", "0002_oauth.sql", "0003_oauth_key.sql"} {
		b, err := fs.ReadFile(sub, name)
		if err != nil {
			t.Fatal(err)
		}
		older[name] = &fstest.MapFile{Data: b}
	}
	if err := db.MigrateFS(ctx, raw, older); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO user (id, handle, role, created_at) VALUES (1, 'alice', 'member', 1)`,
		`INSERT INTO artifact (id, slug, owner_id, visibility, created_at, updated_at) VALUES (1, 'demo', 1, 'unlisted', 1, 1)`,
		`INSERT INTO version (id, artifact_id, number, created_at) VALUES (1, 1, 1, 1)`,
		`INSERT INTO blob (hash, size, created_at) VALUES ('h', 1, 1)`,
		`INSERT INTO version_file (version_id, path, blob_hash, size) VALUES (1, 'index.html', 'h', 1)`,
		`UPDATE artifact SET published_version_id = 1 WHERE id = 1`,
		`INSERT INTO artifact_actor (artifact_id, user_id, created, last_at) VALUES (1, 1, 1, 1)`,
	} {
		if _, err := raw.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := db.MigrateFS(ctx, raw, sub); err != nil {
		t.Fatal(err)
	}

	var versions, files, actors int
	var vis string
	var published sql.NullInt64
	err = raw.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM version), (SELECT count(*) FROM version_file), (SELECT count(*) FROM artifact_actor),
		visibility, published_version_id FROM artifact WHERE slug = 'demo'`).Scan(&versions, &files, &actors, &vis, &published)
	if err != nil {
		t.Fatal(err)
	}
	if versions != 1 || files != 1 || actors != 1 || vis != "unlisted" || published.Int64 != 1 {
		t.Fatalf("after rebuild: versions %d, files %d, actors %d, visibility %q, published %v",
			versions, files, actors, vis, published)
	}
	if _, err := raw.ExecContext(ctx, `UPDATE artifact SET visibility = 'members' WHERE id = 1`); err != nil {
		t.Fatalf("members refused: %v", err)
	}
	if _, err := raw.ExecContext(ctx, `UPDATE artifact SET visibility = 'secret' WHERE id = 1`); err == nil {
		t.Fatal("an unknown visibility was stored")
	}
	// Every pooled connection, the migration's among them, has foreign
	// keys on again, so deleting the artifact still cascades.
	var conns []*sql.Conn
	for range 3 {
		c, err := raw.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
		var fk int
		if err := c.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk); err != nil {
			t.Fatal(err)
		}
		if fk != 1 {
			t.Fatalf("foreign_keys = %d after the migration", fk)
		}
	}
	for _, c := range conns {
		c.Close()
	}
	if _, err := raw.ExecContext(ctx, `DELETE FROM artifact WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if err := raw.QueryRowContext(ctx, `SELECT count(*) FROM version`).Scan(&versions); err != nil {
		t.Fatal(err)
	}
	if versions != 0 {
		t.Fatalf("versions = %d after deleting the artifact, want the cascade", versions)
	}
	raw.Close()
}

// A database from before admin and scheduler were reserved can hold users
// with those handles. The handles must go, and with them the actor rows that
// only the operator's own events explain.
func TestMigrationFreesReservedHandles(t *testing.T) {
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
	for _, name := range []string{
		"0001_init.sql", "0002_oauth.sql", "0003_oauth_key.sql", "0004_gated.sql",
		"0005_oauth_client_grant.sql", "0006_oauth_code_family.sql", "0007_upload_archive.sql",
	} {
		b, err := fs.ReadFile(sub, name)
		if err != nil {
			t.Fatal(err)
		}
		older[name] = &fstest.MapFile{Data: b}
	}
	if err := db.MigrateFS(ctx, raw, older); err != nil {
		t.Fatal(err)
	}
	const (
		byLocal = `{"credential":"local"}`
		byToken = `{"credential":"admin_token"}`
		byKey   = `{"credential":"api_key:kzk_dummy"}`
	)
	for _, q := range []string{
		`INSERT INTO user (id, handle, role, created_at) VALUES
			(1, 'admin', 'member', 1), (2, 'admin-2', 'member', 1), (3, 'scheduler', 'member', 1), (4, 'alice', 'member', 1)`,
		`INSERT INTO artifact (id, slug, owner_id, visibility, created_at, updated_at) VALUES
			(1, 'hidden', 4, 'public', 1, 1), (2, 'moved', 4, 'public', 1, 1), (3, 'edited', 4, 'public', 1, 1),
			(4, 'their-own', 1, 'public', 1, 1), (5, 'unknown', 4, 'public', 1, 1)`,
		`INSERT INTO artifact_actor (artifact_id, user_id, created, updated, last_at) VALUES
			(1, 1, 0, 1, 1), (1, 4, 1, 0, 1), (2, 1, 0, 1, 1), (3, 1, 0, 1, 1), (4, 1, 1, 1, 1), (5, 1, 0, 1, 1)`,
		`INSERT INTO audit_event (at, actor, action, slug, details) VALUES
			(1, 'admin', 'artifact.visibility', 'hidden', '` + byLocal + `'),
			(1, 'admin', 'artifact.transfer', 'moved', '` + byToken + `'),
			(1, 'admin', 'artifact.visibility', 'edited', '` + byLocal + `'),
			(1, 'admin', 'artifact.update', 'edited', '` + byKey + `'),
			(1, 'admin', 'artifact.visibility', 'their-own', '` + byLocal + `'),
			(1, 'admin', 'artifact.update', 'unknown', '{}')`,
		`INSERT INTO version (id, artifact_id, number, created_by, created_at) VALUES (1, 3, 1, 'admin', 1), (2, 1, 1, 'alice', 1)`,
		`INSERT INTO share_link (artifact_id, prefix, token_hash, created_by, created_at, expires_at) VALUES (3, 'aaaa', 'h', 'admin', 1, 2)`,
	} {
		if _, err := raw.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := db.MigrateFS(ctx, raw, sub); err != nil {
		t.Fatal(err)
	}

	handles := map[int]string{}
	rows, err := raw.QueryContext(ctx, `SELECT id, handle FROM user`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int
		var h string
		if err := rows.Scan(&id, &h); err != nil {
			t.Fatal(err)
		}
		handles[id] = h
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := map[int]string{1: "admin-3", 2: "admin-2", 3: "scheduler-2", 4: "alice"}
	for id, h := range want {
		if handles[id] != h {
			t.Errorf("user %d = %q, want %q", id, handles[id], h)
		}
	}

	involved := func(slug string, id int) bool {
		t.Helper()
		var ok bool
		err := raw.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM artifact_actor aa
			JOIN artifact a ON a.id = aa.artifact_id WHERE a.slug = ? AND aa.user_id = ?)`, slug, id).Scan(&ok)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	for slug, keep := range map[string]bool{
		"hidden": false, "moved": false, // the operator's events alone
		"edited": true, "their-own": true, "unknown": true, // their own, or no proof otherwise
	} {
		if got := involved(slug, 1); got != keep {
			t.Errorf("user 1 involved in %s = %v, want %v", slug, got, keep)
		}
	}
	if !involved("hidden", 4) {
		t.Error("the owner's actor row went too")
	}

	var version, link, other string
	err = raw.QueryRowContext(ctx, `SELECT
		(SELECT created_by FROM version WHERE id = 1), (SELECT created_by FROM share_link),
		(SELECT created_by FROM version WHERE id = 2)`).Scan(&version, &link, &other)
	if err != nil {
		t.Fatal(err)
	}
	if version != "admin-3" || link != "admin-3" || other != "alice" {
		t.Errorf("created_by: version %q, share link %q, other version %q", version, link, other)
	}

	var history, renames int
	err = raw.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM audit_event WHERE actor = 'admin' AND action LIKE 'artifact.%'),
		(SELECT count(*) FROM audit_event WHERE action = 'user.update'
			AND json_extract(details, '$.handle') IN ('admin-3', 'scheduler-2')
			AND json_extract(details, '$.renamed_from') IN ('admin', 'scheduler'))`).Scan(&history, &renames)
	if err != nil {
		t.Fatal(err)
	}
	if history != 6 || renames != 2 {
		t.Errorf("audit: %d events left under admin, %d renames, want 6 and 2", history, renames)
	}
}

func TestMigrationFillsAuditSubject(t *testing.T) {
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
	names, err := fs.Glob(sub, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	older := fstest.MapFS{}
	for _, name := range names {
		if name >= "0013" {
			continue
		}
		b, err := fs.ReadFile(sub, name)
		if err != nil {
			t.Fatal(err)
		}
		older[name] = &fstest.MapFile{Data: b}
	}
	if err := db.MigrateFS(ctx, raw, older); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO user (id, handle, role, created_at) VALUES (1, 'ann', 'admin', 1), (2, 'bob', 'member', 1)`,
		`INSERT INTO oauth_client (id, name, redirect_uris, created_at) VALUES ('c1', 'App', '[]', 1)`,
		`INSERT INTO oauth_token (id, token_hash, kind, client_id, user_id, family_id, created_at, expires_at) VALUES
			(7, 'h7', 'refresh', 'c1', 2, 7, 1, 2)`,
		`INSERT INTO audit_event (id, at, actor, action, slug, details) VALUES
			(1, 1, 'ann', 'invite.create', '', '{"purpose":"reset","handle":"bob"}'),
			(2, 1, 'ann', 'key.issue', '', '{"handle":"bob","prefix":"p1"}'),
			(3, 1, 'bob', 'oauth.signin', '', '{"via":"password"}'),
			(4, 1, 'ann', 'session.revoke', '', '{"user":"bob","sessions":"2"}'),
			(5, 1, 'ann', 'oauth.revoke', '', '{"grant":"7"}'),
			(6, 1, 'ann', 'oauth.revoke', '', '{"grant":"99"}'),
			(7, 1, 'bob', 'invite.use', '', '{"purpose":"invite","handle":"bob"}'),
			(8, 1, 'bob', 'artifact.create', 'demo', '{"version":"1"}'),
			(9, 1, 'ann', 'invite.create', '', '{"purpose":"setup"}')`,
	} {
		if _, err := raw.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := db.MigrateFS(ctx, raw, sub); err != nil {
		t.Fatal(err)
	}
	want := map[int]string{1: "bob", 2: "bob", 3: "bob", 4: "bob", 5: "bob", 6: "", 7: "bob", 8: "", 9: ""}
	for id, subject := range want {
		var got string
		if err := raw.QueryRowContext(ctx, `SELECT subject FROM audit_event WHERE id = ?`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != subject {
			t.Errorf("event %d subject = %q, want %q", id, got, subject)
		}
	}
}

// Existing files take the uploader the earliest version with the same
// content at the path gave them, as FileOrigin found it before 0019.
func TestMigrationFillsFileUploader(t *testing.T) {
	ctx := t.Context()
	raw, err := sql.Open("sqlite3", "file:"+filepath.Join(t.TempDir(), "kazari.db")+"?_pragma=foreign_keys(1)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	sub, err := fs.Sub(db.MigrationFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	names, err := fs.Glob(sub, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	older := fstest.MapFS{}
	for _, name := range names {
		if name >= "0019" {
			continue
		}
		b, err := fs.ReadFile(sub, name)
		if err != nil {
			t.Fatal(err)
		}
		older[name] = &fstest.MapFile{Data: b}
	}
	if err := db.MigrateFS(ctx, raw, older); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO user (id, handle, role, created_at) VALUES (1, 'ann', 'member', 1)`,
		`INSERT INTO artifact (id, slug, owner_id, visibility, created_at, updated_at) VALUES (1, 'demo', 1, 'public', 1, 1)`,
		`INSERT INTO version (id, artifact_id, number, created_by, created_at) VALUES
			(1, 1, 1, 'ann', 1), (2, 1, 2, 'bob', 2), (3, 1, 3, 'bob', 3), (4, 1, 4, 'carol', 4)`,
		`INSERT INTO version_file (version_id, path, blob_hash, size) VALUES
			(1, 'sw.js', 'h1', 1), (1, 'index.html', 'h2', 1),
			(2, 'sw.js', 'h1', 1), (2, 'index.html', 'h3', 1),
			(3, 'sw.js', 'h4', 1), (3, 'index.html', 'h3', 1),
			(4, 'sw.js', 'h1', 1), (4, 'index.html', 'h3', 1)`,
	} {
		if _, err := raw.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := db.MigrateFS(ctx, raw, sub); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		version int
		path    string
		want    string
	}{
		{1, "sw.js", "ann"},
		{1, "index.html", "ann"},
		{2, "sw.js", "ann"},
		{2, "index.html", "bob"},
		{3, "sw.js", "bob"},
		{3, "index.html", "bob"},
		{4, "sw.js", "ann"},
		{4, "index.html", "bob"},
	} {
		var got string
		if err := raw.QueryRowContext(ctx, `SELECT uploaded_by FROM version_file WHERE version_id = ? AND path = ?`,
			tt.version, tt.path).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != tt.want {
			t.Errorf("version %d %s uploaded_by = %q, want %q", tt.version, tt.path, got, tt.want)
		}
	}
}

// The 0026 migration rebuilds review_guest so that a guest belongs to an
// artifact and need not have a share link: the guests of a link take the
// artifact of their link, and the comments they wrote stay theirs.
func TestMigrationGivesGuestsTheirArtifact(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "kazari.db")
	raw, err := sql.Open("sqlite3", "file:"+path+"?_pragma=foreign_keys(1)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	sub, err := fs.Sub(db.MigrationFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	names, err := fs.Glob(sub, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	older := fstest.MapFS{}
	for _, name := range names {
		if name >= "0026" {
			continue
		}
		b, err := fs.ReadFile(sub, name)
		if err != nil {
			t.Fatal(err)
		}
		older[name] = &fstest.MapFile{Data: b}
	}
	if err := db.MigrateFS(ctx, raw, older); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO user (id, handle, role, created_at) VALUES (1, 'alice', 'member', 1)`,
		`INSERT INTO artifact (id, slug, owner_id, visibility, created_at, updated_at) VALUES
			(1, 'demo', 1, 'members', 1, 1), (2, 'other', 1, 'public', 1, 1), (3, 'quiet', 1, 'public', 1, 1)`,
		`INSERT INTO share_link (id, artifact_id, prefix, token_hash, label, created_at, expires_at, may_comment) VALUES
			(10, 1, 'aaaaaaaa', 'token-a', 'Acme', 1, 2, 1), (11, 2, 'bbbbbbbb', 'token-b', '', 1, 2, 1), (12, 1, 'cccccccc', 'token-c', '', 1, 2, 0)`,
		`INSERT INTO review_guest (id, share_link_id, name, cookie_hash, created_at) VALUES
			(5, 10, 'Ana', 'cookie-ana', 100), (7, 10, 'Ben', 'cookie-ben', 200), (9, 11, 'Cy', 'cookie-cy', 300)`,
		`INSERT INTO thread (id, artifact_id, number, version, path, created_at) VALUES (1, 1, 1, 1, 'index.html', 400), (2, 2, 1, 1, 'index.html', 400)`,
		`INSERT INTO comment (id, thread_id, artifact_id, kind, author_kind, user_id, guest_id, body, created_at) VALUES
			(1, 1, 1, 'comment', 'guest', NULL, 5, 'from Ana', 400),
			(2, 1, 1, 'comment', 'member', 1, NULL, 'from Alice', 500),
			(3, 2, 2, 'comment', 'guest', NULL, 9, 'from Cy', 400)`,
	} {
		if _, err := raw.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := db.MigrateFS(ctx, raw, sub); err != nil {
		t.Fatalf("migrate from 0025: %v", err)
	}

	type guest struct {
		ID, Artifact int64
		Link         sql.NullInt64
		Name, Cookie string
		Created      int64
	}
	rows, err := raw.QueryContext(ctx, `SELECT id, artifact_id, share_link_id, name, cookie_hash, created_at FROM review_guest ORDER BY id`)
	guests, err := db.Collect(rows, err, func(row db.Scanner) (guest, error) {
		var g guest
		err := row.Scan(&g.ID, &g.Artifact, &g.Link, &g.Name, &g.Cookie, &g.Created)
		return g, err
	})
	if err != nil {
		t.Fatalf("reading review_guest: %v", err)
	}
	link := func(id int64) sql.NullInt64 { return sql.NullInt64{Int64: id, Valid: true} }
	wantGuests := []guest{
		{5, 1, link(10), "Ana", "cookie-ana", 100},
		{7, 1, link(10), "Ben", "cookie-ben", 200},
		{9, 2, link(11), "Cy", "cookie-cy", 300},
	}
	if !slices.Equal(guests, wantGuests) {
		t.Errorf("review_guest after 0026 = %+v, want %+v", guests, wantGuests)
	}

	rows, err = raw.QueryContext(ctx, `SELECT COALESCE(guest_id, 0) FROM comment ORDER BY id`)
	authors, err := db.Collect(rows, err, db.Scalar[int64])
	if err != nil {
		t.Fatalf("reading comment: %v", err)
	}
	if want := []int64{5, 0, 9}; !slices.Equal(authors, want) {
		t.Errorf("comment.guest_id after 0026 = %v, want %v: a guest's comments stay theirs", authors, want)
	}
	var on int
	if err := raw.QueryRowContext(ctx, `SELECT COUNT(*) FROM artifact WHERE review <> 0`).Scan(&on); err != nil || on != 0 {
		t.Errorf("artifacts with review on after 0026 = %d, %v; want none", on, err)
	}

	// The rebuilt table is referenced as the old one was: a comment loses
	// its guest when the guest goes, and a guest goes with their link or
	// their artifact.
	insert := `INSERT INTO review_guest (artifact_id, share_link_id, name, cookie_hash, created_at) VALUES (?, ?, ?, ?, ?)`
	for _, tt := range []struct {
		name     string
		artifact int64
		link     any
		cookie   string
		ok       bool
	}{
		{"without a link", 1, nil, "cookie-dee", true},
		{"without a link, on an artifact that had no guest", 3, nil, "cookie-eli", true},
		{"with a link", 1, 12, "cookie-far", true},
		{"with the cookie of another", 1, nil, "cookie-ana", false},
		{"of an artifact that is not there", 99, nil, "cookie-gus", false},
		{"of a link that is not there", 1, 99, "cookie-hal", false},
	} {
		if _, err := raw.ExecContext(ctx, insert, tt.artifact, tt.link, "New", tt.cookie, 600); (err == nil) != tt.ok {
			t.Errorf("inserting a guest %s after 0026: err = %v, want stored %t", tt.name, err, tt.ok)
		}
	}
	if _, err := raw.ExecContext(ctx, `INSERT INTO review_guest (share_link_id, name, cookie_hash, created_at) VALUES (12, 'New', 'cookie-ida', 600)`); err == nil {
		t.Error("a guest without an artifact was stored after 0026")
	}
	for _, q := range []string{`DELETE FROM share_link WHERE id = 10`, `DELETE FROM artifact WHERE id = 3`} {
		if _, err := raw.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	rows, err = raw.QueryContext(ctx, `SELECT cookie_hash FROM review_guest ORDER BY cookie_hash`)
	left, err := db.Collect(rows, err, db.Scalar[string])
	if err != nil {
		t.Fatalf("reading review_guest: %v", err)
	}
	if want := []string{"cookie-cy", "cookie-dee", "cookie-far"}; !slices.Equal(left, want) {
		t.Errorf("guests after deleting a link and an artifact = %v, want %v", left, want)
	}
	rows, err = raw.QueryContext(ctx, `SELECT COALESCE(guest_id, 0) FROM comment ORDER BY id`)
	if authors, err = db.Collect(rows, err, db.Scalar[int64]); err != nil {
		t.Fatalf("reading comment: %v", err)
	}
	if want := []int64{0, 0, 9}; !slices.Equal(authors, want) {
		t.Errorf("comment.guest_id after deleting a link = %v, want %v: the comment stays, without its guest", authors, want)
	}
}

// The 0027 migration adds a publisher's conditions to its unique key: the
// publishers there keep every column and have none, and one repository can
// then have a publisher for each set of conditions.
func TestMigrationGivesPublishersConditions(t *testing.T) {
	ctx := t.Context()
	raw, err := sql.Open("sqlite3", "file:"+filepath.Join(t.TempDir(), "kazari.db")+"?_pragma=foreign_keys(1)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	sub, err := fs.Sub(db.MigrationFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	names, err := fs.Glob(sub, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	older := fstest.MapFS{}
	for _, name := range names {
		if name >= "0027" {
			continue
		}
		b, err := fs.ReadFile(sub, name)
		if err != nil {
			t.Fatal(err)
		}
		older[name] = &fstest.MapFile{Data: b}
	}
	if err := db.MigrateFS(ctx, raw, older); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO user (id, handle, role, created_at) VALUES (1, 'ci', 'member', 1), (2, 'docs', 'member', 1)`,
		`INSERT INTO publisher (id, issuer, repository, repository_id, user_id, slugs, scopes, ttl, created_by, created_at, last_used_at) VALUES
			(3, 'https://token.actions.githubusercontent.com', 'acme/site', '4242', 1, 'site-pr-* site', 'artifacts:read', 1800, 'boss', 10, 20),
			(5, 'https://gitlab.com', 'group/docs', '', 2, 'docs', 'artifacts:read artifacts:write', 3600, '', 30, NULL)`,
	} {
		if _, err := raw.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := db.MigrateFS(ctx, raw, sub); err != nil {
		t.Fatalf("migrate from 0026: %v", err)
	}

	type row struct {
		ID                                   int64
		Issuer, Repository, Ref, Env, RepoID string
		User                                 int64
		Slugs, Scopes                        string
		TTL                                  int64
		CreatedBy                            string
		Created                              int64
		Used                                 sql.NullInt64
	}
	rows, err := raw.QueryContext(ctx, `SELECT id, issuer, repository, ref, environment, repository_id, user_id, slugs, scopes, ttl,
		created_by, created_at, last_used_at FROM publisher ORDER BY id`)
	got, err := db.Collect(rows, err, func(s db.Scanner) (row, error) {
		var r row
		err := s.Scan(&r.ID, &r.Issuer, &r.Repository, &r.Ref, &r.Env, &r.RepoID, &r.User, &r.Slugs, &r.Scopes, &r.TTL, &r.CreatedBy, &r.Created, &r.Used)
		return r, err
	})
	if err != nil {
		t.Fatalf("reading publisher: %v", err)
	}
	want := []row{
		{3, "https://token.actions.githubusercontent.com", "acme/site", "", "", "4242", 1, "site-pr-* site", "artifacts:read", 1800, "boss", 10,
			sql.NullInt64{Int64: 20, Valid: true}},
		{5, "https://gitlab.com", "group/docs", "", "", "", 2, "docs", "artifacts:read artifacts:write", 3600, "", 30, sql.NullInt64{}},
	}
	if !slices.Equal(got, want) {
		t.Errorf("publisher after 0027 = %+v, want %+v", got, want)
	}

	insert := `INSERT INTO publisher (issuer, repository, ref, environment, user_id, slugs, scopes, ttl, created_at)
		VALUES ('https://token.actions.githubusercontent.com', ?, ?, ?, 1, 'site', 'artifacts:read', 1800, 40)`
	for _, tt := range []struct {
		name, repository, ref, env string
		ok                         bool
	}{
		{"with a ref", "acme/site", "refs/heads/main", "", true},
		{"with an environment", "acme/site", "", "production", true},
		{"with both", "acme/site", "refs/heads/main", "production", true},
		{"without conditions, again", "ACME/site", "", "", false},
		{"with a ref, again", "acme/Site", "refs/heads/main", "", false},
		{"with a ref in another case", "acme/site", "refs/heads/Main", "", true},
	} {
		if _, err := raw.ExecContext(ctx, insert, tt.repository, tt.ref, tt.env); (err == nil) != tt.ok {
			t.Errorf("inserting a publisher %s after 0027: err = %v, want stored %t", tt.name, err, tt.ok)
		}
	}
	if _, err := raw.ExecContext(ctx, `INSERT INTO publisher (issuer, repository, user_id, slugs, scopes, ttl, created_at)
		VALUES ('https://gitlab.com', 'group/new', 1, 'x', 'artifacts:read', 1, 1)`); err != nil {
		t.Errorf("inserting a publisher without conditions after 0027: %v", err)
	}
	if _, err := raw.ExecContext(ctx, `DELETE FROM user WHERE id = 2`); err != nil {
		t.Fatal(err)
	}
	var docs int
	if err := raw.QueryRowContext(ctx, `SELECT COUNT(*) FROM publisher WHERE user_id = 2`).Scan(&docs); err != nil || docs != 0 {
		t.Errorf("publishers of a deleted user after 0027 = %d, %v; want them gone with the user", docs, err)
	}
	var last int64
	if err := raw.QueryRowContext(ctx, `SELECT seq FROM sqlite_sequence WHERE name = 'publisher'`).Scan(&last); err != nil || last != 10 {
		t.Errorf("the last publisher id given after 0027 = %d, %v; want 10, the sequence kept under the table's name", last, err)
	}
}

// A delete of a parent row finds its children through an index: a scan of the child
// table, once per row deleted and inside the write transaction, is what 0030 removed.
func TestParentDeletesUseAnIndex(t *testing.T) {
	d := openDB(t, filepath.Join(t.TempDir(), "kazari.db"))
	tests := []struct {
		name, query, child string
	}{
		{"an expired token", `DELETE FROM oauth_token WHERE expires_at <= 1`, "oauth_token"},
		{"a version", `DELETE FROM version WHERE artifact_id = 1`, "artifact"},
		{"a share link", `DELETE FROM share_link WHERE id = 1`, "view_link_day"},
		{"a client", `DELETE FROM oauth_client WHERE id = 'c'`, "oauth_token"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rows, err := d.QueryContext(t.Context(), `EXPLAIN QUERY PLAN `+tt.query)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			for rows.Next() {
				var (
					id, parent, unused int
					detail             string
				)
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					t.Fatal(err)
				}
				if strings.HasPrefix(detail, "SCAN "+tt.child) {
					t.Errorf("plan of %q has %q, want %s searched by an index", tt.query, detail, tt.child)
				}
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// 0030 adds up the days counted before it, and the triggers carry on from there.
func TestMigrationAddsUpViewTotals(t *testing.T) {
	ctx := t.Context()
	raw, err := sql.Open("sqlite3", "file:"+filepath.Join(t.TempDir(), "kazari.db")+"?_pragma=foreign_keys(1)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	sub, err := fs.Sub(db.MigrationFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	names, err := fs.Glob(sub, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	older := fstest.MapFS{}
	for _, name := range names {
		if name >= "0030" {
			continue
		}
		b, err := fs.ReadFile(sub, name)
		if err != nil {
			t.Fatal(err)
		}
		older[name] = &fstest.MapFile{Data: b}
	}
	if err := db.MigrateFS(ctx, raw, older); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO user (id, handle, role, created_at) VALUES (1, 'ann', 'member', 1)`,
		`INSERT INTO artifact (id, slug, owner_id, visibility, created_at, updated_at) VALUES
			(1, 'demo', 1, 'public', 1, 1), (2, 'other', 1, 'public', 1, 1)`,
		`INSERT INTO view_day (artifact_id, day, views, visitors, member_views, link_views) VALUES
			(1, 100, 3, 2, 1, 0), (2, 100, 5, 4, 0, 2), (1, 200, 1, 1, 0, 0)`,
	} {
		if _, err := raw.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := db.Migrate(ctx, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `UPDATE view_day SET views = views + 10 WHERE artifact_id = 1 AND day = 200`); err != nil {
		t.Fatal(err)
	}

	type total struct{ Day, Views, Visitors, Member, Link int64 }
	rows, err := raw.QueryContext(ctx, `SELECT day, views, visitors, member_views, link_views FROM view_total_day ORDER BY day`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []total
	for rows.Next() {
		var r total
		if err := rows.Scan(&r.Day, &r.Views, &r.Visitors, &r.Member, &r.Link); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []total{{100, 8, 6, 1, 2}, {200, 11, 1, 0, 0}}
	if !slices.Equal(got, want) {
		t.Errorf("view_total_day after the migration and an update = %v, want %v", got, want)
	}
}

// 0034 marks the keys rotated before it from the audit log, so a key in its
// overlap at the upgrade is not rotated a second time. A log that no longer
// holds the event leaves the key as it was.
func TestMigrationMarksRotatedKeys(t *testing.T) {
	ctx := t.Context()
	raw, err := sql.Open("sqlite3", "file:"+filepath.Join(t.TempDir(), "kazari.db")+"?_pragma=foreign_keys(1)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	sub, err := fs.Sub(db.MigrationFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	names, err := fs.Glob(sub, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	older := fstest.MapFS{}
	for _, name := range names {
		if name >= "0034" {
			continue
		}
		b, err := fs.ReadFile(sub, name)
		if err != nil {
			t.Fatal(err)
		}
		older[name] = &fstest.MapFile{Data: b}
	}
	if err := db.MigrateFS(ctx, raw, older); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO user (id, handle, role, created_at) VALUES (1, 'ann', 'member', 1), (2, 'bob', 'member', 1)`,
		`INSERT INTO api_key (user_id, prefix, hash, expires_at, revoked_at, created_at) VALUES
			(1, 'overlap1', 'h', 900, NULL, 10), (1, 'next0001', 'h', NULL, NULL, 100),
			(1, 'twice001', 'h', 900, NULL, 10), (1, 'first002', 'h', NULL, NULL, 200), (1, 'second02', 'h', NULL, NULL, 300),
			(1, 'orphan01', 'h', 900, NULL, 10),
			(1, 'revoked1', 'h', 900, 450, 10), (1, 'next0004', 'h', NULL, NULL, 400),
			(1, 'pruned01', 'h', 900, NULL, 10), (1, 'next0005', 'h', NULL, NULL, 500),
			(1, 'plain001', 'h', NULL, NULL, 10),
			(2, 'bobs0001', 'h', 900, NULL, 10), (2, 'bobsnext', 'h', NULL, NULL, 600)`,
		`INSERT INTO audit_event (at, actor, action, subject, details) VALUES
			(101, 'ann', 'key.rotate', 'ann', '{"handle":"ann","prefix":"overlap1","new_prefix":"next0001"}'),
			(201, 'ann', 'key.rotate', 'ann', '{"handle":"ann","prefix":"twice001","new_prefix":"first002"}'),
			(301, 'ann', 'key.rotate', 'ann', '{"handle":"ann","prefix":"twice001","new_prefix":"second02"}'),
			(351, 'ann', 'key.rotate', 'ann', '{"handle":"ann","prefix":"orphan01","new_prefix":"gone0001"}'),
			(401, 'admin', 'key.rotate', 'ann', '{"handle":"ann","prefix":"revoked1","new_prefix":"next0004"}'),
			(601, 'bob', 'key.rotate', 'bob', '{"handle":"bob","prefix":"bobs0001","new_prefix":"bobsnext"}'),
			(701, 'cy', 'key.rotate', 'cy', '{"handle":"cy","prefix":"plain001","new_prefix":"next0001"}'),
			(801, 'ann', 'key.issue', 'ann', '{"handle":"ann","prefix":"plain001"}'),
			(802, 'ann', 'key.revoke', 'ann', '{"handle":"ann","prefix":"revoked1"}')`,
	} {
		if _, err := raw.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := db.MigrateFS(ctx, raw, sub); err != nil {
		t.Fatal(err)
	}

	rows, err := raw.QueryContext(ctx, `SELECT prefix, rotated_at FROM api_key`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]int64{}
	for rows.Next() {
		var (
			prefix  string
			rotated sql.NullInt64
		)
		if err := rows.Scan(&prefix, &rotated); err != nil {
			t.Fatal(err)
		}
		if rotated.Valid {
			got[prefix] = rotated.Int64
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	// The successor's creation; of the latest rotation where the key was
	// rotated more than once; the event's own time once the successor is gone.
	want := map[string]int64{"overlap1": 100, "twice001": 300, "orphan01": 351, "revoked1": 400, "bobs0001": 600}
	if !maps.Equal(got, want) {
		t.Errorf("rotated_at after the migration = %v, want %v", got, want)
	}
}
