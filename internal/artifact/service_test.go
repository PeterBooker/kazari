package artifact_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/ncruces/go-sqlite3"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/blob"
	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/dbtemplate"
	"github.com/PeterBooker/kazari/internal/units"
)

var emptyDB = dbtemplate.New(func(ctx context.Context, path string) error {
	db, err := db.Open(ctx, path, db.Options{})
	if err != nil {
		return err
	}
	return db.Close()
})

var start = time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)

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

type env struct {
	ctx     context.Context
	svc     *artifact.Service
	shares  *artifact.ShareLinks
	db      *db.DB
	store   *artifact.Store
	blobs   *blob.FS
	blobDir string
	rec     *audit.Memory
	clock   *clock
}

func newEnv(t testing.TB, opts artifact.Options) *env {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "kazari.db")
	emptyDB.Copy(t, path)
	db, err := db.Open(ctx, path, db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	blobDir := filepath.Join(dir, "blobs")
	blobs, err := blob.NewFS(blobDir, blob.Options{})
	if err != nil {
		t.Fatal(err)
	}
	c := &clock{t: start}
	opts.Now = c.Now
	rec := &audit.Memory{}
	e := &env{ctx: ctx, db: db, blobs: blobs, blobDir: blobDir, rec: rec, clock: c}
	e.svc = e.service(t, blobs, artifact.NoQuotas{}, rec, opts)
	e.shares = artifact.NewShareLinks(e.svc)
	e.store = artifact.StoreOf(e.svc)
	return e
}

// service is another service on e's database, with a store of its own.
func (e *env) service(t testing.TB, blobs artifact.BlobStore, quotas artifact.QuotaSource, rec audit.Recorder,
	opts artifact.Options) *artifact.Service {
	t.Helper()
	svc, err := artifact.New(e.db, blobs, quotas, rec, opts)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func (e *env) storedBytes(t *testing.T) int64 {
	t.Helper()
	var total int64
	err := filepath.WalkDir(e.blobDir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return total
}

func (e *env) user(t testing.TB, handle string) artifact.Actor {
	t.Helper()
	_, err := e.db.ExecContext(e.ctx,
		`INSERT INTO user (handle, role, quota_bytes, created_at) VALUES (?, 'member', 0, ?)`,
		handle, start.UnixNano())
	if err != nil {
		t.Fatal(err)
	}
	return artifact.Actor{Handle: handle}
}

func files(pairs ...string) []artifact.FileInput {
	var out []artifact.FileInput
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, artifact.FileInput{Path: pairs[i], Content: strings.NewReader(pairs[i+1])})
	}
	return out
}

func del(p string) artifact.FileInput { return artifact.FileInput{Path: p, Delete: true} }

func sha(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

//go:fix inline
func ptr[T any](v T) *T { return new(v) }

func (e *env) create(t *testing.T, actor artifact.Actor, slug string, pairs ...string) *artifact.Artifact {
	t.Helper()
	if len(pairs) == 0 {
		pairs = []string{"index.html", "<h1>" + slug + "</h1>"}
	}
	a, _, err := e.svc.Create(e.ctx, actor, artifact.CreateRequest{Slug: slug, Files: files(pairs...)})
	if err != nil {
		t.Fatalf("Create(%s): %v", slug, err)
	}
	return a
}

func (e *env) read(t *testing.T, actor artifact.Actor, slug, p string, version int) string {
	t.Helper()
	_, rc, err := e.svc.OpenFile(e.ctx, actor, slug, p, version)
	if err != nil {
		t.Fatalf("OpenFile(%s, %s, %d): %v", slug, p, version, err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (e *env) actions() []string {
	var out []string
	for _, ev := range e.rec.Events {
		out = append(out, ev.Action)
	}
	return out
}

func wantErr(t *testing.T, what string, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("%s: err = %v, want %v", what, err, want)
	}
}

func TestCreateAndGet(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	a, v, err := e.svc.Create(e.ctx, alice, artifact.CreateRequest{
		Slug:        "demo",
		Name:        "Demo",
		Description: "A demo",
		Visibility:  artifact.Unlisted,
		Metadata:    map[string]string{"team": "core"},
		Label:       "first",
		Files:       files("index.html", "<h1>hi</h1>", "app.js", "go()"),
	})
	if err != nil {
		t.Fatal(err)
	}
	want := &artifact.Artifact{
		Slug: "demo", Name: "Demo", Description: "A demo", OwnerHandle: "alice",
		Visibility: artifact.Unlisted, Metadata: map[string]string{"team": "core"},
		PublishedVersion: 1, LatestVersion: 1, VersionCount: 1, SizeBytes: 15,
		CreatedAt: start, UpdatedAt: start,
	}
	if diff := cmp.Diff(want, a); diff != "" {
		t.Fatalf("created artifact (-want +got):\n%s", diff)
	}
	wantV := &artifact.Version{
		ID: v.ID, Number: 1, Label: "first", CreatedBy: "alice", CreatedAt: start, SizeBytes: 15,
		Files: []artifact.File{
			{Path: "app.js", Hash: sha("go()"), Size: 4, ContentType: "text/javascript; charset=utf-8", UploadedBy: "alice"},
			{Path: "index.html", Hash: sha("<h1>hi</h1>"), Size: 11, ContentType: "text/html; charset=utf-8", UploadedBy: "alice"},
		},
	}
	if diff := cmp.Diff(wantV, v); diff != "" {
		t.Fatalf("created version (-want +got):\n%s", diff)
	}

	got, versions, err := e.svc.Get(e.ctx, alice, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("Get (-want +got):\n%s", diff)
	}
	if len(versions) != 1 || versions[0].Number != 1 || versions[0].Label != "first" {
		t.Fatalf("Get versions = %+v", versions)
	}
	if body := e.read(t, alice, "demo", "index.html", 0); body != "<h1>hi</h1>" {
		t.Fatalf("published index.html = %q", body)
	}

	wantEvents := []audit.Event{{
		At: start, Actor: "alice", Action: audit.ArtifactCreate, Slug: "demo",
		Details: map[string]string{"version": "1", "size": "15"},
	}}
	if diff := cmp.Diff(wantEvents, e.rec.Events); diff != "" {
		t.Fatalf("audit (-want +got):\n%s", diff)
	}

	_, _, err = e.svc.Get(e.ctx, alice, "missing")
	wantErr(t, "Get missing", err, artifact.ErrNotFound)
}

func TestCreateValidation(t *testing.T) {
	tests := []struct {
		name  string
		actor artifact.Actor
		req   artifact.CreateRequest
		want  error
	}{
		{"bad slug", artifact.Actor{}, artifact.CreateRequest{Slug: "Bad_Slug", Files: files("a", "a")}, artifact.ErrInvalidSlug},
		{"reserved slug", artifact.Actor{}, artifact.CreateRequest{Slug: "admin", Files: files("a", "a")}, artifact.ErrInvalidSlug},
		{"version separator", artifact.Actor{}, artifact.CreateRequest{Slug: "demo--v2", Files: files("a", "a")}, artifact.ErrInvalidSlug},
		{"bad visibility", artifact.Actor{}, artifact.CreateRequest{Slug: "demo", Visibility: "secret", Files: files("a", "a")}, artifact.ErrInvalidArgument},
		{"bad metadata", artifact.Actor{}, artifact.CreateRequest{Slug: "demo", Metadata: map[string]string{"kazari.nope": "x"}, Files: files("a", "a")}, artifact.ErrInvalidMetadata},
		{"no files", artifact.Actor{}, artifact.CreateRequest{Slug: "demo"}, artifact.ErrInvalidArgument},
		{"bad path", artifact.Actor{}, artifact.CreateRequest{Slug: "demo", Files: files("../etc/passwd", "x")}, artifact.ErrInvalidPath},
		{"duplicate path", artifact.Actor{}, artifact.CreateRequest{Slug: "demo", Files: files("a/b", "1", "a//b", "2")}, artifact.ErrInvalidArgument},
		{"delete on create", artifact.Actor{}, artifact.CreateRequest{Slug: "demo", Files: []artifact.FileInput{del("a")}}, artifact.ErrInvalidArgument},
		{"nil content", artifact.Actor{}, artifact.CreateRequest{Slug: "demo", Files: []artifact.FileInput{{Path: "a"}}}, artifact.ErrInvalidArgument},
		{"too many files", artifact.Actor{}, artifact.CreateRequest{Slug: "demo", Files: files("a", "1", "b", "2", "c", "3")}, artifact.ErrTooManyFiles},
		{"anonymous", artifact.Actor{Handle: ""}, artifact.CreateRequest{Slug: "demo", Files: files("a", "a")}, artifact.ErrForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, artifact.Options{MaxFiles: 2, ReservedSlugs: []string{"admin"}})
			actor := e.user(t, "alice")
			if tt.name == "anonymous" {
				actor = tt.actor
			}
			_, _, err := e.svc.Create(e.ctx, actor, tt.req)
			wantErr(t, "Create", err, tt.want)
			if _, err := e.store.Get(e.ctx, tt.req.Slug); !errors.Is(err, artifact.ErrNotFound) {
				t.Fatalf("failed Create left a row: %v", err)
			}
			if len(e.rec.Events) != 0 {
				t.Fatalf("failed Create recorded %v", e.actions())
			}
		})
	}
}

func TestCreateDuplicateSlug(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice, bob := e.user(t, "alice"), e.user(t, "bob")
	e.create(t, alice, "demo")
	_, _, err := e.svc.Create(e.ctx, bob, artifact.CreateRequest{Slug: "demo", Files: files("a", "a")})
	wantErr(t, "duplicate Create", err, artifact.ErrSlugTaken)
}

// A taken slug says what frees it: a restore from the bin, for those who may
// see the deleted artifact, or the day its tombstone goes.
func TestCreateSlugTakenSaysWhy(t *testing.T) {
	e := newEnv(t, artifact.Options{Tombstone: units.Duration(10 * 24 * time.Hour)})
	alice, bob := e.user(t, "alice"), e.user(t, "bob")
	e.create(t, alice, "demo")
	if err := e.svc.Delete(e.ctx, alice, "demo", false); err != nil {
		t.Fatal(err)
	}
	create := func(actor artifact.Actor) string {
		t.Helper()
		_, _, err := e.svc.Create(e.ctx, actor, artifact.CreateRequest{Slug: "demo", Files: files("a", "a")})
		if !errors.Is(err, artifact.ErrSlugTaken) {
			t.Fatalf("Create(demo) by %s = %v, want slug_taken", actor.Handle, err)
		}
		return err.Error()
	}
	tests := []struct {
		name  string
		actor artifact.Actor
		purge bool
		want  string
	}{
		{"owner of a deleted artifact", alice, false, `slug "demo" is in the bin; restore it with kazari restore demo or update_artifact restore: true`},
		{"stranger to a deleted artifact", bob, false, `slug "demo" is already taken`},
		{"tombstone", bob, true, `slug "demo" was purged and is free again after 2026-05-16`},
	}
	for _, tt := range tests {
		if tt.purge {
			if err := e.svc.Delete(e.ctx, alice, "demo", true); err != nil {
				t.Fatal(err)
			}
		}
		if got := create(tt.actor); !strings.HasSuffix(got, tt.want) {
			t.Errorf("%s: Create(demo) = %q, want it to end %q", tt.name, got, tt.want)
		}
	}
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func TestSizeLimits(t *testing.T) {
	e := newEnv(t, artifact.Options{MaxFileBytes: 10, MaxVersionBytes: 25})
	alice := e.user(t, "alice")
	ten := strings.Repeat("x", 10)

	big := &countingReader{r: strings.NewReader(strings.Repeat("y", 1<<20))}
	_, _, err := e.svc.Create(e.ctx, alice, artifact.CreateRequest{
		Slug: "big", Files: []artifact.FileInput{{Path: "big.txt", Content: big}},
	})
	wantErr(t, "file over limit", err, artifact.ErrTooLarge)
	if big.n > 64<<10 {
		t.Fatalf("read %d bytes of an oversized file; the limit should fail fast", big.n)
	}
	_, _, err = e.svc.Create(e.ctx, alice, artifact.CreateRequest{Slug: "big", Files: files("noext", ten+"z")})
	wantErr(t, "sniffed file over limit", err, artifact.ErrTooLarge)
	if want := `file "noext" is 11 B, over the 10 B file limit`; !strings.Contains(err.Error(), want) {
		t.Errorf("inline file over limit: err = %v, want it to say %q", err, want)
	}

	_, _, err = e.svc.Create(e.ctx, alice, artifact.CreateRequest{
		Slug: "wide", Files: files("a.txt", ten, "b.txt", ten, "c.txt", ten),
	})
	wantErr(t, "version over limit", err, artifact.ErrTooLarge)
	for _, slug := range []string{"big", "wide"} {
		if _, err := e.store.Get(e.ctx, slug); !errors.Is(err, artifact.ErrNotFound) {
			t.Fatalf("failed Create of %s left a row: %v", slug, err)
		}
	}

	e.create(t, alice, "edge", "a.txt", ten, "b.txt", ten)

	_, _, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "edge", Files: files("c.txt", "123456")})
	wantErr(t, "update over version limit", err, artifact.ErrTooLarge)
	a, versions, err := e.svc.Get(e.ctx, alice, "edge")
	if err != nil {
		t.Fatal(err)
	}
	if a.LatestVersion != 1 || len(versions) != 1 {
		t.Fatalf("failed update wrote a version: latest %d, %d versions", a.LatestVersion, len(versions))
	}
	if _, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{
		Slug: "edge", Files: files("b.txt", "12345", "c.txt", "12345"),
	}); err != nil {
		t.Fatalf("update within limit: %v", err)
	}
}

func TestQuota(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	e.user(t, "alice")
	// Two versions of one file fit; a third file does not.
	alice := artifact.Actor{Handle: "alice", QuotaBytes: 20 + 2*artifact.FileChargeBytes}

	e.create(t, alice, "one", "a.txt", strings.Repeat("a", 15))
	_, _, err := e.svc.Create(e.ctx, alice, artifact.CreateRequest{Slug: "two", Files: files("b.txt", strings.Repeat("b", 6))})
	wantErr(t, "create over quota", err, artifact.ErrQuotaExceeded)

	if _, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "one", Files: files("a.txt", "abc")}); err != nil {
		t.Fatalf("update within quota: %v", err)
	}
	// 3 carried + 1 new byte would make usage 22, plus the two new rows.
	_, _, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "one", Files: files("b.txt", "b")})
	wantErr(t, "update over quota", err, artifact.ErrQuotaExceeded)

	unlimited := artifact.Actor{Handle: "alice"}
	e.create(t, unlimited, "three", "c.txt", strings.Repeat("c", 100))
}

// Empty files add no bytes, but every version stores a database row for each,
// so the quota has to count the rows.
func TestQuotaChargesFileRows(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	e.user(t, "alice")
	alice := artifact.Actor{Handle: "alice", QuotaBytes: 1 << 20}

	var rows []artifact.FileInput
	for i := range 200 {
		rows = append(rows, artifact.FileInput{Path: fmt.Sprintf("f%d.txt", i), Content: strings.NewReader("")})
	}
	if _, _, err := e.svc.Create(e.ctx, alice, artifact.CreateRequest{Slug: "rows", Files: rows}); err != nil {
		t.Fatalf("create within quota: %v", err)
	}
	used, err := e.svc.Usage(e.ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if used != 200*4096 {
		t.Errorf("Usage = %d, want %d for 200 empty files", used, 200*4096)
	}

	// The 200 carried rows do not fit a second time.
	_, _, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "rows", Files: files("v.txt", "")})
	wantErr(t, "version of carried rows over quota", err, artifact.ErrQuotaExceeded)
	if a, _, err := e.svc.Get(e.ctx, alice, "rows"); err != nil || a.LatestVersion != 1 {
		t.Fatalf("rows after refused version: %+v, %v", a, err)
	}
}

// quotas: a handle not in the map is unlimited.
type quotas map[string]int64

func (q quotas) QuotaBytes(_ context.Context, handle string) (int64, error) { return q[handle], nil }

func TestNewNeedsQuotas(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("New with a nil QuotaSource did not panic")
		}
	}()
	artifact.New(nil, nil, nil, nil, artifact.Options{})
}

func TestQuotaChargesOwner(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	e.svc = e.service(t, e.blobs, quotas{"alice": 20 + 2*artifact.FileChargeBytes}, e.rec, artifact.Options{Now: e.clock.Now})
	alice := e.user(t, "alice")
	bob := e.user(t, "bob")
	e.create(t, alice, "one", "a.txt", strings.Repeat("a", 15))

	// 15 carried + 6 new on top of the 15 stored would make alice's usage 36.
	_, _, err := e.svc.Update(e.ctx, bob, artifact.UpdateRequest{Slug: "one", Files: files("b.txt", strings.Repeat("b", 6))})
	wantErr(t, "bob's version over alice's quota", err, artifact.ErrQuotaExceeded)

	if _, _, err := e.svc.Update(e.ctx, bob, artifact.UpdateRequest{Slug: "one", Files: files("a.txt", "abc")}); err != nil {
		t.Fatalf("bob's version within alice's quota: %v", err)
	}
	for handle, want := range map[string]int64{"alice": 18 + 2*artifact.FileChargeBytes, "bob": 0} {
		used, err := e.svc.Usage(e.ctx, handle)
		if err != nil || used != want {
			t.Errorf("Usage(%s) = %d, %v, want %d", handle, used, err, want)
		}
	}
	_, _, err = e.svc.Update(e.ctx, bob, artifact.UpdateRequest{Slug: "one", Files: files("a.txt", "abcd")})
	wantErr(t, "bob's next version over alice's quota", err, artifact.ErrQuotaExceeded)
}

func TestContentType(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	png := "\x89PNG\r\n\x1a\n" + strings.Repeat("\x00", 600)
	html := "<!DOCTYPE html><html><body>" + strings.Repeat("long page ", 100) + "</body></html>"
	_, v, err := e.svc.Create(e.ctx, alice, artifact.CreateRequest{
		Slug: "types",
		Files: []artifact.FileInput{
			{Path: "data.css", Content: strings.NewReader("{}"), ContentType: "application/json"},
			{Path: "style.css", Content: strings.NewReader("body{}")},
			{Path: "README", Content: strings.NewReader(html)},
			{Path: "pic.unknownext", Content: strings.NewReader(png)},
			{Path: "short", Content: strings.NewReader("hi")},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"data.css":       "application/json",
		"style.css":      "text/css; charset=utf-8",
		"README":         "text/html; charset=utf-8",
		"pic.unknownext": "image/png",
		"short":          "text/plain; charset=utf-8",
	}
	got := map[string]string{}
	for _, f := range v.Files {
		got[f.Path] = f.ContentType
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("content types (-want +got):\n%s", diff)
	}
	if body := e.read(t, alice, "types", "README", 0); body != html {
		t.Fatalf("sniffed file stored %d bytes, want %d", len(body), len(html))
	}
	if body := e.read(t, alice, "types", "pic.unknownext", 0); body != png {
		t.Fatalf("sniffed binary stored %d bytes, want %d", len(body), len(png))
	}
}

func TestUpdateAddsVersion(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice, bob := e.user(t, "alice"), e.user(t, "bob")
	e.create(t, alice, "demo", "a.txt", "aaa", "b.txt", "bbb", "c.txt", "ccc")
	e.clock.Advance(time.Minute)

	a, v, err := e.svc.Update(e.ctx, bob, artifact.UpdateRequest{
		Slug:  "demo",
		Label: "second",
		// a.txt is sent again unchanged, which leaves it alice's.
		Files: append(files("a.txt", "aaa", "c.txt", "new c", "d/e.txt", "ddd"), del("b.txt")),
	})
	if err != nil {
		t.Fatal(err)
	}
	if v == nil || v.Number != 2 || v.Label != "second" || v.CreatedBy != "bob" || !v.CreatedAt.Equal(e.clock.Now()) {
		t.Fatalf("new version = %+v", v)
	}
	wantFiles := []artifact.File{
		{Path: "a.txt", Hash: sha("aaa"), Size: 3, ContentType: "text/plain; charset=utf-8", UploadedBy: "alice"},
		{Path: "c.txt", Hash: sha("new c"), Size: 5, ContentType: "text/plain; charset=utf-8", UploadedBy: "bob"},
		{Path: "d/e.txt", Hash: sha("ddd"), Size: 3, ContentType: "text/plain; charset=utf-8", UploadedBy: "bob"},
	}
	if diff := cmp.Diff(wantFiles, v.Files); diff != "" {
		t.Fatalf("version 2 files (-want +got):\n%s", diff)
	}
	if v.SizeBytes != 11 {
		t.Fatalf("version 2 size = %d, want 11", v.SizeBytes)
	}
	if a.PublishedVersion != 2 || a.LatestVersion != 2 || a.SizeBytes != 9+11 {
		t.Fatalf("artifact after update: published %d latest %d size %d", a.PublishedVersion, a.LatestVersion, a.SizeBytes)
	}
	if !a.UpdatedAt.Equal(e.clock.Now()) || !a.CreatedAt.Equal(start) {
		t.Fatalf("timestamps after update: created %v updated %v", a.CreatedAt, a.UpdatedAt)
	}
	if body := e.read(t, alice, "demo", "b.txt", 1); body != "bbb" {
		t.Fatalf("v1 b.txt = %q", body)
	}
	if body := e.read(t, alice, "demo", "c.txt", 0); body != "new c" {
		t.Fatalf("published c.txt = %q", body)
	}
	_, _, err = e.svc.OpenFile(e.ctx, alice, "demo", "b.txt", 0)
	wantErr(t, "deleted file in v2", err, artifact.ErrFileNotFound)

	_, _, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{
		Slug: "demo", Files: []artifact.FileInput{del("a.txt"), del("c.txt"), del("d/e.txt")},
	})
	wantErr(t, "empty version", err, artifact.ErrInvalidArgument)

	page, err := e.svc.List(e.ctx, bob, artifact.ListQuery{Mine: "updated"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].Slug != "demo" {
		t.Fatalf("bob mine=updated = %+v", page.Items)
	}
	if got := e.rec.Events[len(e.rec.Events)-1]; got.Action != audit.ArtifactUpdate || got.Actor != "bob" ||
		got.Details["version"] != "2" || got.Details["size"] != "11" {
		t.Fatalf("update audit = %+v", got)
	}
}

func TestUpdateExpectedVersion(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	e.create(t, alice, "demo")

	_, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", ExpectedVersion: 5, Files: files("x", "x")})
	wantErr(t, "files with stale expectation", err, artifact.ErrVersionConflict)
	_, _, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", ExpectedVersion: 2, Name: new("n")})
	wantErr(t, "fields with stale expectation", err, artifact.ErrVersionConflict)
	a, _, _ := e.svc.Get(e.ctx, alice, "demo")
	if a.LatestVersion != 1 || a.Name != "" {
		t.Fatalf("conflicting updates wrote: %+v", a)
	}

	if _, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", ExpectedVersion: 1, Files: files("x", "x")}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", ExpectedVersion: 2, Name: new("n")}); err != nil {
		t.Fatal(err)
	}

	const n = 6
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			_, _, errs[i] = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{
				Slug: "demo", ExpectedVersion: 2, Files: files("race.txt", strings.Repeat("r", i+1)),
			})
		})
	}
	wg.Wait()
	wins := 0
	for _, err := range errs {
		if err == nil {
			wins++
		} else if !errors.Is(err, artifact.ErrVersionConflict) {
			t.Errorf("concurrent update: %v", err)
		}
	}
	if wins != 1 {
		t.Fatalf("%d concurrent updates won, want 1", wins)
	}
}

func TestFieldsOnlyUpdate(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	e.create(t, alice, "demo")
	e.clock.Advance(time.Hour)

	a, v, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{
		Slug: "demo", Name: new("New"), Description: new("Desc"), Visibility: ptr(artifact.Unlisted),
	})
	if err != nil {
		t.Fatal(err)
	}
	if v != nil {
		t.Fatalf("fields-only update returned version %+v", v)
	}
	if a.Name != "New" || a.Description != "Desc" || a.Visibility != artifact.Unlisted ||
		a.LatestVersion != 1 || !a.UpdatedAt.Equal(e.clock.Now()) {
		t.Fatalf("after fields-only update: %+v", a)
	}
	a, _, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Name: new("")})
	if err != nil {
		t.Fatal(err)
	}
	if a.Name != "" || a.Description != "Desc" {
		t.Fatalf("after clearing name: %+v", a)
	}
	_, _, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Visibility: ptr(artifact.Visibility("secret"))})
	wantErr(t, "bad visibility", err, artifact.ErrInvalidArgument)
	_, _, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "missing", Name: new("x")})
	wantErr(t, "missing artifact", err, artifact.ErrNotFound)
}

func TestMetadataMerge(t *testing.T) {
	e := newEnv(t, artifact.Options{MaxMetadataPairs: 3})
	alice := e.user(t, "alice")
	if _, _, err := e.svc.Create(e.ctx, alice, artifact.CreateRequest{
		Slug: "demo", Metadata: map[string]string{"a": "1", "b": "2"}, Files: files("x", "x"),
	}); err != nil {
		t.Fatal(err)
	}
	a, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{
		Slug: "demo", Metadata: map[string]*string{"b": nil, "c": new("3"), "missing": nil},
	})
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(map[string]string{"a": "1", "c": "3"}, a.Metadata); diff != "" {
		t.Fatalf("merged metadata (-want +got):\n%s", diff)
	}
	_, _, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Metadata: map[string]*string{"kazari.x": new("1")}})
	wantErr(t, "unknown kazari key", err, artifact.ErrInvalidMetadata)
	_, _, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Metadata: map[string]*string{"d": new("4"), "e": new("5")}})
	wantErr(t, "pair cap", err, artifact.ErrInvalidMetadata)
	a, _, _ = e.svc.Get(e.ctx, alice, "demo")
	if diff := cmp.Diff(map[string]string{"a": "1", "c": "3"}, a.Metadata); diff != "" {
		t.Fatalf("metadata after rejected updates (-want +got):\n%s", diff)
	}
}

func TestWritePolicy(t *testing.T) {
	tests := []struct {
		policy string
		locked bool
		actor  artifact.Actor
		ok     bool
	}{
		{"", false, artifact.Actor{Handle: "bob", CanDelete: true}, true}, // default is shared
		{artifact.WriteShared, false, artifact.Actor{Handle: "bob", CanDelete: true}, true},
		{artifact.WriteShared, false, artifact.Actor{Handle: "alice"}, true},
		{artifact.WriteOwner, false, artifact.Actor{Handle: "alice"}, true},
		{artifact.WriteOwner, false, artifact.Actor{Handle: "bob"}, false},
		{artifact.WriteOwner, false, artifact.Actor{Handle: "root", Admin: true}, true},
		// A lock narrows the shared policy to the owner policy.
		{artifact.WriteShared, true, artifact.Actor{Handle: "bob", CanDelete: true}, false},
		{artifact.WriteShared, true, artifact.Actor{Handle: "alice"}, true},
		{artifact.WriteShared, true, artifact.Actor{Handle: "root", Admin: true}, true},
		{artifact.WriteOwner, true, artifact.Actor{Handle: "bob"}, false},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%s/locked=%t/%s", tt.policy, tt.locked, tt.actor.Handle), func(t *testing.T) {
			e := newEnv(t, artifact.Options{WritePolicy: tt.policy})
			alice := e.user(t, "alice")
			e.user(t, "bob")
			e.user(t, "root")
			for _, slug := range []string{"demo", "demo-two"} {
				if _, _, err := e.svc.Create(e.ctx, alice, artifact.CreateRequest{Slug: slug, Locked: tt.locked,
					Files: files("index.html", slug)}); err != nil {
					t.Fatalf("Create(%s): %v", slug, err)
				}
			}

			mutations := []struct {
				name string
				fn   func() error
			}{
				{"update", func() error {
					_, _, err := e.svc.Update(e.ctx, tt.actor, artifact.UpdateRequest{Slug: "demo", Name: new("x")})
					return err
				}},
				{"update files", func() error {
					_, _, err := e.svc.Update(e.ctx, tt.actor, artifact.UpdateRequest{Slug: "demo", Files: files("y", "y")})
					return err
				}},
				{"publish", func() error { _, err := e.svc.Publish(e.ctx, tt.actor, "demo", 1); return err }},
				{"stale", func() error { _, err := e.svc.MarkStale(e.ctx, tt.actor, "demo", 0); return err }},
				{"unstale", func() error { _, err := e.svc.UnmarkStale(e.ctx, tt.actor, "demo"); return err }},
				{"visibility", func() error {
					_, err := e.svc.SetVisibility(e.ctx, tt.actor, "demo", "unlisted")
					return err
				}},
				{"delete", func() error { return e.svc.Delete(e.ctx, tt.actor, "demo-two", false) }},
				{"hard delete", func() error { return e.svc.Delete(e.ctx, tt.actor, "demo-two", true) }},
			}
			for _, m := range mutations {
				name, err := m.name, m.fn()
				if tt.ok && err != nil {
					t.Errorf("%s: %v", name, err)
				}
				if !tt.ok && !errors.Is(err, artifact.ErrForbidden) {
					t.Errorf("%s: err = %v, want ErrForbidden", name, err)
				}
			}
		})
	}
}

// Only the owner and admins lock or unlock, also under the shared policy, so
// another writer can neither shut the owner out nor open the artifact up.
func TestLock(t *testing.T) {
	e := newEnv(t, artifact.Options{WritePolicy: artifact.WriteShared})
	alice := e.user(t, "alice")
	bob := e.user(t, "bob")
	root := artifact.Actor{Handle: "root", Admin: true}
	e.create(t, alice, "demo")

	_, err := e.svc.SetLocked(e.ctx, bob, "demo", true)
	wantErr(t, "SetLocked by another member", err, artifact.ErrForbidden)
	// The lock is checked in the same transaction as the fields, so a refusal writes neither.
	_, _, err = e.svc.Update(e.ctx, bob, artifact.UpdateRequest{Slug: "demo", Name: new("bob's"), Locked: new(true)})
	wantErr(t, "Update with a name and a lock by another member", err, artifact.ErrForbidden)
	if a, _, _ := e.svc.Get(e.ctx, alice, "demo"); a.Name != "" || a.Locked {
		t.Fatalf("after refused updates: name %q, locked %t; want unchanged", a.Name, a.Locked)
	}

	n := len(e.rec.Events)
	a, v, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Locked: new(true)})
	if err != nil || v != nil || !a.Locked {
		t.Fatalf("Update with only Locked by the owner = %+v, version %+v, %v; want locked, no version", a, v, err)
	}
	var got []string
	for _, ev := range e.rec.Events[n:] {
		got = append(got, ev.Action+" "+ev.Details["locked"])
	}
	if diff := cmp.Diff([]string{audit.ArtifactLock + " true"}, got); diff != "" {
		t.Errorf("audit of a lock (-want +got):\n%s", diff)
	}

	_, _, err = e.svc.Update(e.ctx, bob, artifact.UpdateRequest{Slug: "demo", Files: files("index.html", "bob")})
	wantErr(t, "Update of a locked artifact by another member", err, artifact.ErrForbidden)
	_, err = e.svc.SetLocked(e.ctx, bob, "demo", false)
	wantErr(t, "unlock by another member", err, artifact.ErrForbidden)

	// A transfer keeps the lock, which then holds the new owner's way.
	e.user(t, "root")
	if _, err := e.svc.Transfer(e.ctx, root, "demo", "bob"); err != nil {
		t.Fatal(err)
	}
	_, _, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Name: new("alice's")})
	wantErr(t, "Update by the former owner after a transfer", err, artifact.ErrForbidden)
	if a, err := e.svc.SetLocked(e.ctx, root, "demo", false); err != nil || a.Locked {
		t.Fatalf("unlock by an admin = %+v, %v; want unlocked", a, err)
	}
	if _, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Name: new("alice's")}); err != nil {
		t.Errorf("Update by another member after the unlock: %v", err)
	}
}

// A worker script stays in a browser only while the person who uploaded it
// could still change the artifact.
func TestWorkerControlled(t *testing.T) {
	for _, tt := range []struct {
		name   string
		policy string
		change func(t *testing.T, e *env)
		want   bool
	}{
		{"shared", artifact.WriteShared, nil, true},
		{"shared, author not owner", artifact.WriteShared, func(t *testing.T, e *env) { t.Helper(); e.transfer(t, "bob") }, true},
		{"shared, author disabled", artifact.WriteShared, func(t *testing.T, e *env) { t.Helper(); e.setUser(t, "disabled_at = 1") }, false},
		{"shared, author enabled again", artifact.WriteShared, func(t *testing.T, e *env) {
			t.Helper()
			e.setUser(t, "disabled_at = 1")
			e.setUser(t, "disabled_at = NULL")
		}, true},
		{"shared, author not owner, locked", artifact.WriteShared, func(t *testing.T, e *env) {
			t.Helper()
			e.transfer(t, "bob")
			if _, err := e.svc.SetLocked(e.ctx, artifact.Actor{Handle: "bob"}, "demo", true); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"owner policy, author owner", artifact.WriteOwner, nil, true},
		{"owner policy, author disabled", artifact.WriteOwner, func(t *testing.T, e *env) { t.Helper(); e.setUser(t, "disabled_at = 1") }, false},
		{"owner policy, author not owner", artifact.WriteOwner, func(t *testing.T, e *env) { t.Helper(); e.transfer(t, "bob") }, false},
		{"owner policy, author admin", artifact.WriteOwner, func(t *testing.T, e *env) {
			t.Helper()
			e.transfer(t, "bob")
			e.setUser(t, "role = 'admin'")
		}, true},
		{"owner policy, admin disabled", artifact.WriteOwner, func(t *testing.T, e *env) {
			t.Helper()
			e.transfer(t, "bob")
			e.setUser(t, "role = 'admin', disabled_at = 1")
		}, false},
		// The new owner carries the script on unchanged, then deletes the
		// version alice uploaded it in: it is still hers.
		{"owner policy, the upload's version deleted", artifact.WriteOwner, func(t *testing.T, e *env) {
			t.Helper()
			e.transfer(t, "bob")
			bob := artifact.Actor{Handle: "bob"}
			e.versions(t, bob, "demo", 3, false)
			if _, err := e.svc.DeleteVersion(e.ctx, bob, "demo", 1); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"shared, author disabled, the upload's version deleted", artifact.WriteShared, func(t *testing.T, e *env) {
			t.Helper()
			e.versions(t, artifact.Actor{Handle: "bob"}, "demo", 3, false)
			e.setUser(t, "disabled_at = 1")
			if _, _, err := e.svc.PruneVersions(e.ctx, artifact.System, "demo", 1, false); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, artifact.Options{WritePolicy: tt.policy})
			e.create(t, e.user(t, "alice"), "demo", "sw.js", "self")
			e.user(t, "bob")
			if tt.change != nil {
				tt.change(t, e)
			}
			p, err := e.svc.ResolvePublished(e.ctx, "demo")
			if err != nil {
				t.Fatal(err)
			}
			got, err := e.svc.WorkerControlled(e.ctx, p.VersionID, "sw.js")
			if err != nil || got != tt.want {
				t.Errorf("WorkerControlled = %t, %v, want %t", got, err, tt.want)
			}
		})
	}
}

func (e *env) transfer(t *testing.T, to string) {
	t.Helper()
	if _, err := e.svc.Transfer(e.ctx, artifact.Actor{Handle: "root", Admin: true}, "demo", to); err != nil {
		t.Fatal(err)
	}
}

func (e *env) setUser(t *testing.T, set string) {
	t.Helper()
	if _, err := e.db.ExecContext(e.ctx, `UPDATE user SET `+set+` WHERE handle = 'alice'`); err != nil {
		t.Fatal(err)
	}
}

// An offline artifact (unpublished or soft-deleted) can be changed,
// republished or restored only by those who can read it: whoever cannot
// see it gets not_found, under either policy.
func TestOfflineWritesNeedInvolvement(t *testing.T) {
	for _, policy := range []string{artifact.WriteShared, artifact.WriteOwner} {
		t.Run(policy, func(t *testing.T) {
			e := newEnv(t, artifact.Options{WritePolicy: policy})
			alice := e.user(t, "alice")
			bob := e.user(t, "bob")
			carol := e.user(t, "carol")
			root := artifact.Actor{Handle: "root", Admin: true}
			e.create(t, alice, "demo")
			// bob gets involved while the page is live.
			if _, _, err := e.svc.Update(e.ctx, root, artifact.UpdateRequest{Slug: "demo", Files: files("b.txt", "b")}); err != nil {
				t.Fatal(err)
			}
			if policy == artifact.WriteShared {
				if _, _, err := e.svc.Update(e.ctx, bob, artifact.UpdateRequest{Slug: "demo", Name: new("bob was here")}); err != nil {
					t.Fatal(err)
				}
			} else if err := e.store.Update(e.ctx, "demo", "bob", func(*artifact.Artifact) error { return nil }); err != nil {
				t.Fatal(err)
			}
			if _, err := e.svc.SetVisibility(e.ctx, alice, "demo", artifact.Unpublished); err != nil {
				t.Fatal(err)
			}

			writes := []struct {
				name string
				fn   func(actor artifact.Actor) error
			}{
				{"publish", func(a artifact.Actor) error { _, err := e.svc.Publish(e.ctx, a, "demo", 1); return err }},
				{"visibility", func(a artifact.Actor) error { _, err := e.svc.SetVisibility(e.ctx, a, "demo", "public"); return err }},
				{"update", func(a artifact.Actor) error {
					_, _, err := e.svc.Update(e.ctx, a, artifact.UpdateRequest{Slug: "demo", Name: new("x")})
					return err
				}},
				{"update files", func(a artifact.Actor) error {
					_, _, err := e.svc.Update(e.ctx, a, artifact.UpdateRequest{Slug: "demo", Files: files("c.txt", "c")})
					return err
				}},
				{"stale", func(a artifact.Actor) error { _, err := e.svc.MarkStale(e.ctx, a, "demo", 0); return err }},
				{"delete", func(a artifact.Actor) error { return e.svc.Delete(e.ctx, a, "demo", false) }},
				{"hard delete", func(a artifact.Actor) error { return e.svc.Delete(e.ctx, a, "demo", true) }},
			}
			for _, w := range writes {
				wantErr(t, w.name+" by carol, uninvolved", w.fn(carol), artifact.ErrNotFound)
			}
			// bob can see it; the policy then decides.
			wantBob := error(nil)
			if policy == artifact.WriteOwner {
				wantBob = artifact.ErrForbidden
			}
			if err := writes[2].fn(bob); !errors.Is(err, wantBob) {
				t.Fatalf("update by bob, involved, under %s: err = %v, want %v", policy, err, wantBob)
			}

			if err := e.svc.Delete(e.ctx, alice, "demo", false); err != nil {
				t.Fatal(err)
			}
			restore := func(a artifact.Actor) error {
				_, _, err := e.svc.Update(e.ctx, a, artifact.UpdateRequest{Slug: "demo", Restore: true})
				return err
			}
			wantErr(t, "restore by carol", restore(carol), artifact.ErrNotFound)
			wantErr(t, "hard delete by carol", e.svc.Delete(e.ctx, carol, "demo", true), artifact.ErrNotFound)
			if err := restore(bob); !errors.Is(err, wantBob) {
				t.Fatalf("restore by bob under %s: err = %v, want %v", policy, err, wantBob)
			}
			if err := restore(alice); err != nil {
				t.Fatalf("restore by the owner: %v", err)
			}
		})
	}
}

func TestStale(t *testing.T) {
	e := newEnv(t, artifact.Options{DefaultGrace: units.Duration(48 * time.Hour)})
	alice := e.user(t, "alice")
	e.create(t, alice, "demo")

	a, err := e.svc.MarkStale(e.ctx, alice, "demo", 0)
	if err != nil {
		t.Fatal(err)
	}
	if a.StaleAt == nil || !a.StaleAt.Equal(start) || a.ExpiresAt == nil || !a.ExpiresAt.Equal(start.Add(48*time.Hour)) {
		t.Fatalf("default grace: stale %v expires %v", a.StaleAt, a.ExpiresAt)
	}
	a, err = e.svc.MarkStale(e.ctx, alice, "demo", 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !a.ExpiresAt.Equal(start.Add(2 * time.Hour)) {
		t.Fatalf("explicit grace: expires %v", a.ExpiresAt)
	}
	p, err := e.svc.ResolvePublished(e.ctx, "demo")
	if err != nil || !p.Servable() {
		t.Fatalf("stale artifact not servable: %+v, %v", p, err)
	}

	a, _, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", KeepStale: true, Files: files("k", "k")})
	if err != nil {
		t.Fatal(err)
	}
	if a.StaleAt == nil || a.ExpiresAt == nil {
		t.Fatalf("KeepStale cleared the timer")
	}
	a, _, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Name: new("n")})
	if err != nil {
		t.Fatal(err)
	}
	if a.StaleAt == nil {
		t.Fatalf("fields-only update cleared the timer")
	}
	a, _, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Files: files("k", "k2")})
	if err != nil {
		t.Fatal(err)
	}
	if a.StaleAt != nil || a.ExpiresAt != nil {
		t.Fatalf("new version kept the timer: %v %v", a.StaleAt, a.ExpiresAt)
	}

	if _, err := e.svc.MarkStale(e.ctx, alice, "demo", time.Hour); err != nil {
		t.Fatal(err)
	}
	a, err = e.svc.UnmarkStale(e.ctx, alice, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if a.StaleAt != nil || a.ExpiresAt != nil {
		t.Fatalf("UnmarkStale left %v %v", a.StaleAt, a.ExpiresAt)
	}
	want := []string{audit.ArtifactCreate, audit.ArtifactStale, audit.ArtifactStale, audit.ArtifactUpdate,
		audit.ArtifactUpdate, audit.ArtifactUpdate, audit.ArtifactStale, audit.ArtifactUnstale}
	if diff := cmp.Diff(want, e.actions()); diff != "" {
		t.Fatalf("audit actions (-want +got):\n%s", diff)
	}
}

// A credential without artifacts:delete retires what its user owns, and only
// that: the sweep would otherwise carry its mark through to a purge the
// credential cannot ask for directly.
func TestMarkStaleOthersArtifactNeedsDelete(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	bob := e.user(t, "bob")
	e.create(t, alice, "demo")
	e.create(t, alice, "open")
	e.create(t, bob, "preview")
	// Having updated an artifact does not make it bob's.
	if _, _, err := e.svc.Update(e.ctx, bob, artifact.UpdateRequest{Slug: "demo", Name: new("bob was here")}); err != nil {
		t.Fatal(err)
	}

	_, err := e.svc.MarkStale(e.ctx, bob, "demo", time.Nanosecond)
	if !errors.Is(err, artifact.ErrForbidden) {
		t.Errorf("stale of alice's artifact without delete: err = %v, want ErrForbidden", err)
	}
	e.clock.Advance(time.Second)
	if _, err := e.svc.Sweep(e.ctx); err != nil {
		t.Fatal(err)
	}
	a, _, err := e.svc.Get(e.ctx, alice, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if a.StaleAt != nil || a.ExpiresAt != nil || a.DeletedAt != nil {
		t.Errorf("after the refused call and a sweep: stale %v expires %v deleted %v", a.StaleAt, a.ExpiresAt, a.DeletedAt)
	}

	// Only a mark is refused: bob can still cancel one.
	if _, err := e.svc.MarkStale(e.ctx, alice, "demo", time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.UnmarkStale(e.ctx, bob, "demo"); err != nil {
		t.Errorf("unstale without delete: %v", err)
	}

	allowed := []struct {
		name  string
		actor artifact.Actor
		slug  string
	}{
		{"owner without delete", bob, "preview"},
		{"member with delete", artifact.Actor{Handle: "bob", CanDelete: true}, "demo"},
		{"admin", artifact.Actor{Handle: "root", Admin: true}, "open"},
	}
	for _, tt := range allowed {
		if _, err := e.svc.MarkStale(e.ctx, tt.actor, tt.slug, time.Hour); err != nil {
			t.Errorf("%s: %v", tt.name, err)
		}
	}

	// Ownership is read from the row, so it follows a transfer.
	if _, err := e.svc.Transfer(e.ctx, artifact.System, "preview", "alice"); err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.MarkStale(e.ctx, bob, "preview", time.Hour)
	wantErr(t, "stale after transfer away", err, artifact.ErrForbidden)
}

// A restore without files clears the mark that expired, as one with files
// does, or the next sweep would soft-delete the artifact again.
func TestRestoreClearsStaleMark(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	e.create(t, alice, "demo")
	expire := func() {
		t.Helper()
		if _, err := e.svc.MarkStale(e.ctx, alice, "demo", time.Hour); err != nil {
			t.Fatal(err)
		}
		e.clock.Advance(2 * time.Hour)
		if got, err := e.svc.Sweep(e.ctx); err != nil || got.SoftDeleted != 1 {
			t.Fatalf("Sweep = %+v, %v", got, err)
		}
	}

	expire()
	a, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Restore: true})
	if err != nil {
		t.Fatal(err)
	}
	if a.DeletedAt != nil || a.StaleAt != nil || a.ExpiresAt != nil {
		t.Errorf("restore: deleted %v stale %v expires %v", a.DeletedAt, a.StaleAt, a.ExpiresAt)
	}
	e.clock.Advance(time.Hour)
	if got, err := e.svc.Sweep(e.ctx); err != nil || got.SoftDeleted != 0 {
		t.Errorf("sweep after restore = %+v, %v", got, err)
	}

	expire()
	a, _, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Restore: true, KeepStale: true})
	if err != nil {
		t.Fatal(err)
	}
	if a.DeletedAt != nil || a.StaleAt == nil || a.ExpiresAt == nil {
		t.Errorf("restore with KeepStale: deleted %v stale %v expires %v", a.DeletedAt, a.StaleAt, a.ExpiresAt)
	}
}

func TestVisibility(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	e.create(t, alice, "demo")

	a, err := e.svc.SetVisibility(e.ctx, alice, "demo", "unlisted")
	if err != nil {
		t.Fatal(err)
	}
	if a.Visibility != artifact.Unlisted || a.UnpublishedAt != nil {
		t.Fatalf("unlisted: %+v", a)
	}
	e.clock.Advance(time.Minute)
	a, err = e.svc.SetVisibility(e.ctx, alice, "demo", artifact.Unpublished)
	if err != nil {
		t.Fatal(err)
	}
	if a.Visibility != artifact.Unlisted || a.UnpublishedAt == nil || !a.UnpublishedAt.Equal(e.clock.Now()) {
		t.Fatalf("unpublished: %+v", a)
	}
	p, err := e.svc.ResolvePublished(e.ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if p.Servable() || p.UnpublishedAt == nil {
		t.Fatalf("unpublished artifact resolves as servable: %+v", p)
	}
	e.clock.Advance(time.Minute)
	a, _ = e.svc.SetVisibility(e.ctx, alice, "demo", artifact.Unpublished)
	if !a.UnpublishedAt.Equal(start.Add(time.Minute)) {
		t.Fatalf("second unpublish moved UnpublishedAt to %v", a.UnpublishedAt)
	}
	a, err = e.svc.SetVisibility(e.ctx, alice, "demo", "public")
	if err != nil {
		t.Fatal(err)
	}
	if a.Visibility != artifact.Public || a.UnpublishedAt != nil {
		t.Fatalf("public: %+v", a)
	}
	_, err = e.svc.SetVisibility(e.ctx, alice, "demo", "private")
	wantErr(t, "bad visibility", err, artifact.ErrInvalidArgument)

	ev := e.rec.Events[1]
	if ev.Action != audit.ArtifactVisibility || ev.Details["visibility"] != "unlisted" {
		t.Fatalf("visibility audit = %+v", ev)
	}
}

func TestAccessOnly(t *testing.T) {
	members := artifact.Members
	cases := []struct {
		name string
		req  artifact.UpdateRequest
		want bool
	}{
		{"visibility alone", artifact.UpdateRequest{Visibility: &members, Label: "l", KeepStale: true}, true},
		{"no visibility", artifact.UpdateRequest{}, false},
		{"lock alone", artifact.UpdateRequest{Locked: new(true)}, true},
		{"lock and visibility", artifact.UpdateRequest{Locked: new(false), Visibility: &members}, true},
		{"lock and name", artifact.UpdateRequest{Locked: new(true), Name: new("n")}, false},
		{"lock and files", artifact.UpdateRequest{Locked: new(true), Files: files("a.txt", "a")}, false},
		{"name", artifact.UpdateRequest{Visibility: &members, Name: new("n")}, false},
		{"description", artifact.UpdateRequest{Visibility: &members, Description: new("d")}, false},
		{"metadata", artifact.UpdateRequest{Visibility: &members, Metadata: map[string]*string{"k": nil}}, false},
		{"review on", artifact.UpdateRequest{Visibility: &members, Review: new(true)}, false},
		{"review off", artifact.UpdateRequest{Visibility: &members, Review: new(false)}, false},
		{"restore", artifact.UpdateRequest{Visibility: &members, Restore: true}, false},
		{"stage", artifact.UpdateRequest{Visibility: &members, Stage: true}, false},
		{"expected version", artifact.UpdateRequest{Visibility: &members, ExpectedVersion: 1}, false},
		{"files", artifact.UpdateRequest{Visibility: &members, Files: files("a.txt", "a")}, false},
	}
	for _, c := range cases {
		if got := c.req.AccessOnly(); got != c.want {
			t.Errorf("%s: AccessOnly() = %v, want %v", c.name, got, c.want)
		}
	}
}

// Update applies a visibility as SetVisibility does, after everything else,
// and refuses it before anything else is written.
func TestUpdateVisibility(t *testing.T) {
	type state struct {
		Name        string
		Visibility  artifact.Visibility
		Unpublished bool
		Deleted     bool
		Latest      int
	}
	cases := []struct {
		name    string
		prepare func(e *env, alice artifact.Actor)
		req     artifact.UpdateRequest
		wantErr error
		want    state
		actions []string
	}{
		{
			name:    "unpublished",
			req:     artifact.UpdateRequest{Visibility: ptr(artifact.Visibility(artifact.Unpublished))},
			want:    state{Name: "Demo", Visibility: artifact.Public, Unpublished: true, Latest: 1},
			actions: []string{audit.ArtifactVisibility},
		},
		{
			name: "republished",
			prepare: func(e *env, alice artifact.Actor) {
				if _, err := e.svc.SetVisibility(e.ctx, alice, "demo", artifact.Unpublished); err != nil {
					t.Fatal(err)
				}
			},
			req:     artifact.UpdateRequest{Visibility: ptr(artifact.Members)},
			want:    state{Name: "Demo", Visibility: artifact.Members, Latest: 1},
			actions: []string{audit.ArtifactVisibility},
		},
		{
			name:    "with files",
			req:     artifact.UpdateRequest{Visibility: ptr(artifact.Unlisted), Files: files("index.html", "two")},
			want:    state{Name: "Demo", Visibility: artifact.Unlisted, Latest: 2},
			actions: []string{audit.ArtifactUpdate, audit.ArtifactVisibility},
		},
		{
			name: "after a restore",
			prepare: func(e *env, alice artifact.Actor) {
				if err := e.svc.Delete(e.ctx, alice, "demo", false); err != nil {
					t.Fatal(err)
				}
			},
			req:     artifact.UpdateRequest{Visibility: ptr(artifact.Members), Restore: true},
			want:    state{Name: "Demo", Visibility: artifact.Members, Latest: 1},
			actions: []string{audit.ArtifactRestore, audit.ArtifactUpdate, audit.ArtifactVisibility},
		},
		{
			name:    "stage without files",
			req:     artifact.UpdateRequest{Visibility: ptr(artifact.Members), Stage: true},
			wantErr: artifact.ErrInvalidArgument,
			want:    state{Name: "Demo", Visibility: artifact.Public, Latest: 1},
		},
		{
			name:    "version conflict",
			req:     artifact.UpdateRequest{Visibility: ptr(artifact.Members), ExpectedVersion: 7},
			wantErr: artifact.ErrVersionConflict,
			want:    state{Name: "Demo", Visibility: artifact.Public, Latest: 1},
		},
		{
			name:    "invalid with a name",
			req:     artifact.UpdateRequest{Visibility: ptr(artifact.Visibility("private")), Name: new("Renamed")},
			wantErr: artifact.ErrInvalidArgument,
			want:    state{Name: "Demo", Visibility: artifact.Public, Latest: 1},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, artifact.Options{})
			alice := e.user(t, "alice")
			if _, _, err := e.svc.Create(e.ctx, alice, artifact.CreateRequest{Slug: "demo", Name: "Demo",
				Files: files("index.html", "one")}); err != nil {
				t.Fatal(err)
			}
			if c.prepare != nil {
				c.prepare(e, alice)
			}
			before := len(e.rec.Events)
			c.req.Slug = "demo"
			_, _, err := e.svc.Update(e.ctx, alice, c.req)
			if !errors.Is(err, c.wantErr) {
				t.Fatalf("Update(%+v) = %v, want %v", c.req, err, c.wantErr)
			}
			a, _, err := e.svc.Get(e.ctx, alice, "demo")
			if err != nil {
				t.Fatal(err)
			}
			got := state{Name: a.Name, Visibility: a.Visibility, Unpublished: a.UnpublishedAt != nil,
				Deleted: a.DeletedAt != nil, Latest: a.LatestVersion}
			if diff := cmp.Diff(c.want, got); diff != "" {
				t.Errorf("after Update(%+v) (-want +got):\n%s", c.req, diff)
			}
			if diff := cmp.Diff(c.actions, e.actions()[before:], cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("audit of Update(%+v) (-want +got):\n%s", c.req, diff)
			}
		})
	}
}

func TestDeleteAndRestore(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	e.create(t, alice, "demo", "index.html", "keep me")

	if err := e.svc.Delete(e.ctx, alice, "demo", false); err != nil {
		t.Fatal(err)
	}
	a, _, err := e.svc.Get(e.ctx, alice, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if a.DeletedAt == nil || !a.DeletedAt.Equal(start) {
		t.Fatalf("DeletedAt = %v", a.DeletedAt)
	}
	e.clock.Advance(time.Minute)
	if err := e.svc.Delete(e.ctx, alice, "demo", false); err != nil {
		t.Fatal(err)
	}
	if a, _, _ := e.svc.Get(e.ctx, alice, "demo"); !a.DeletedAt.Equal(start) {
		t.Fatalf("second soft delete moved DeletedAt to %v", a.DeletedAt)
	}

	_, _, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Name: new("x")})
	wantErr(t, "update deleted", err, artifact.ErrNotFound)
	_, err = e.svc.MarkStale(e.ctx, alice, "demo", 0)
	wantErr(t, "stale deleted", err, artifact.ErrNotFound)
	_, err = e.svc.Publish(e.ctx, alice, "demo", 1)
	wantErr(t, "publish deleted", err, artifact.ErrNotFound)
	page, err := e.svc.List(e.ctx, alice, artifact.ListQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 0 {
		t.Fatalf("deleted artifact listed: %+v", page.Items)
	}
	if body := e.read(t, alice, "demo", "index.html", 0); body != "keep me" {
		t.Fatalf("recovered content = %q", body)
	}
	p, err := e.svc.ResolvePublished(e.ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if p.Servable() || p.DeletedAt == nil {
		t.Fatalf("deleted artifact resolves as servable: %+v", p)
	}

	a, _, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Restore: true, Name: new("back")})
	if err != nil {
		t.Fatal(err)
	}
	if a.DeletedAt != nil || a.Name != "back" {
		t.Fatalf("after restore: %+v", a)
	}
	want := []string{audit.ArtifactCreate, audit.ArtifactDelete, audit.ArtifactRestore, audit.ArtifactUpdate}
	if diff := cmp.Diff(want, e.actions()); diff != "" {
		t.Fatalf("audit actions (-want +got):\n%s", diff)
	}

	if err := e.svc.Delete(e.ctx, alice, "demo", true); err != nil {
		t.Fatal(err)
	}
	_, _, err = e.svc.Get(e.ctx, alice, "demo")
	wantErr(t, "Get purged", err, artifact.ErrGone)
	_, _, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Restore: true})
	wantErr(t, "restore purged", err, artifact.ErrGone)
	_, _, err = e.svc.OpenFile(e.ctx, alice, "demo", "index.html", 0)
	wantErr(t, "OpenFile purged", err, artifact.ErrGone)
	_, _, err = e.svc.OpenVersion(e.ctx, alice, "demo", 0)
	wantErr(t, "OpenVersion purged", err, artifact.ErrGone)
	wantErr(t, "delete purged", e.svc.Delete(e.ctx, alice, "demo", false), artifact.ErrGone)
	p, err = e.svc.ResolvePublished(e.ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if p.PurgedAt == nil || p.VersionID != 0 {
		t.Fatalf("purged resolve: %+v", p)
	}
	_, _, err = e.svc.Create(e.ctx, alice, artifact.CreateRequest{Slug: "demo", Files: files("a", "a")})
	wantErr(t, "reuse tombstoned slug", err, artifact.ErrSlugTaken)
	if got := e.actions(); got[len(got)-1] != audit.ArtifactPurge {
		t.Fatalf("last audit action = %s, want purge", got[len(got)-1])
	}
}

func TestDeleteSoftDeletedArtifactHard(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	e.create(t, alice, "demo")
	if err := e.svc.Delete(e.ctx, alice, "demo", false); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Delete(e.ctx, alice, "demo", true); err != nil {
		t.Fatalf("hard delete of a soft-deleted artifact: %v", err)
	}
	a, err := e.store.Get(e.ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if a.PurgedAt == nil {
		t.Fatal("not purged")
	}
}

func TestPublishRollback(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	e.create(t, alice, "demo", "index.html", "one")
	if _, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Files: files("index.html", "two")}); err != nil {
		t.Fatal(err)
	}

	a, err := e.svc.Publish(e.ctx, alice, "demo", 1)
	if err != nil {
		t.Fatal(err)
	}
	if a.PublishedVersion != 1 || a.LatestVersion != 2 {
		t.Fatalf("after rollback: published %d latest %d", a.PublishedVersion, a.LatestVersion)
	}
	if body := e.read(t, alice, "demo", "index.html", 0); body != "one" {
		t.Fatalf("served after rollback = %q", body)
	}
	p, err := e.svc.ResolvePublished(e.ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if p.VersionNumber != 1 {
		t.Fatalf("resolved version = %d", p.VersionNumber)
	}
	if _, err := e.svc.Publish(e.ctx, alice, "demo", 2); err != nil {
		t.Fatal(err)
	}
	if body := e.read(t, alice, "demo", "index.html", 0); body != "two" {
		t.Fatalf("served after roll-forward = %q", body)
	}
	for _, n := range []int{0, -1, 3} {
		_, err := e.svc.Publish(e.ctx, alice, "demo", n)
		wantErr(t, "publish missing version", err, artifact.ErrVersionNotFound)
	}
	ev := e.rec.Events[2]
	if ev.Action != audit.ArtifactPublish || ev.Details["version"] != "1" {
		t.Fatalf("publish audit = %+v", ev)
	}
}

func TestOpenFile(t *testing.T) {
	e := newEnv(t, artifact.Options{WritePolicy: artifact.WriteOwner})
	alice, bob := e.user(t, "alice"), e.user(t, "bob")
	e.create(t, alice, "demo", "index.html", "v1", "css/a.css", "a{}")
	if _, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Files: files("index.html", "v2")}); err != nil {
		t.Fatal(err)
	}

	f, rc, err := e.svc.OpenFile(e.ctx, bob, "demo", "./css//a.css", 0)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	rc.Close()
	if f.Path != "css/a.css" || f.ContentType != "text/css; charset=utf-8" || string(b) != "a{}" {
		t.Fatalf("OpenFile = %+v %q", f, b)
	}
	if body := e.read(t, bob, "demo", "index.html", 0); body != "v2" {
		t.Fatalf("published = %q", body)
	}
	if body := e.read(t, bob, "demo", "index.html", 1); body != "v1" {
		t.Fatalf("pinned v1 = %q", body)
	}

	_, rc, err = e.svc.OpenFile(e.ctx, bob, "demo", "index.html", 1)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := rc.Seek(0, io.SeekEnd); err != nil || n != 2 {
		t.Fatalf("Seek = %d, %v", n, err)
	}
	rc.Close()

	_, _, err = e.svc.OpenFile(e.ctx, bob, "demo", "nope.html", 0)
	wantErr(t, "missing file", err, artifact.ErrFileNotFound)
	_, _, err = e.svc.OpenFile(e.ctx, bob, "demo", "index.html", 9)
	wantErr(t, "missing version", err, artifact.ErrVersionNotFound)
	_, _, err = e.svc.OpenFile(e.ctx, bob, "demo", "../x", 0)
	wantErr(t, "bad path", err, artifact.ErrInvalidPath)
	_, _, err = e.svc.OpenFile(e.ctx, bob, "missing", "index.html", 0)
	wantErr(t, "missing artifact", err, artifact.ErrNotFound)

	if err := e.svc.Delete(e.ctx, alice, "demo", false); err != nil {
		t.Fatal(err)
	}
	_, _, err = e.svc.OpenFile(e.ctx, bob, "demo", "index.html", 0)
	wantErr(t, "stranger reads deleted", err, artifact.ErrNotFound)
	if body := e.read(t, alice, "demo", "index.html", 0); body != "v2" {
		t.Fatalf("owner reads deleted = %q", body)
	}
}

func TestResolveDerivesFlags(t *testing.T) {
	e := newEnv(t, artifact.Options{AllowCSPOverride: true})
	alice := e.user(t, "alice")
	_, v, err := e.svc.Create(e.ctx, alice, artifact.CreateRequest{
		Slug: "spa",
		Metadata: map[string]string{
			artifact.MetaSPA: "true", artifact.MetaIndexable: "true", artifact.MetaCSP: "default-src 'self'",
		},
		Files: files("index.html", "<div id=app>"),
	})
	if err != nil {
		t.Fatal(err)
	}
	e.create(t, alice, "plain")

	p, err := e.svc.ResolvePublished(e.ctx, "spa")
	if err != nil {
		t.Fatal(err)
	}
	if !p.SPA || !p.Indexable || p.CSP != "default-src 'self'" || p.VersionID != v.ID || !p.Servable() {
		t.Fatalf("ResolvePublished = %+v", p)
	}
	p, err = e.svc.ResolveVersion(e.ctx, "spa", 1)
	if err != nil {
		t.Fatal(err)
	}
	if !p.SPA || p.VersionNumber != 1 {
		t.Fatalf("ResolveVersion = %+v", p)
	}
	p, err = e.svc.ResolvePublished(e.ctx, "plain")
	if err != nil {
		t.Fatal(err)
	}
	if p.SPA || p.Indexable || p.CSP != "" {
		t.Fatalf("plain flags = %+v", p)
	}
	fm, err := e.svc.Files(e.ctx, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	if f, ok := fm["index.html"]; !ok || f.Hash != sha("<div id=app>") {
		t.Fatalf("Files = %+v", fm)
	}
	if f, ok, err := e.svc.File(e.ctx, v.ID, "index.html"); err != nil || !ok || f.Hash != sha("<div id=app>") {
		t.Fatalf("File(index.html) = %+v, %t, %v", f, ok, err)
	}
	if f, ok, err := e.svc.File(e.ctx, v.ID, "missing.html"); err != nil || ok {
		t.Fatalf("File(missing.html) = %+v, %t, %v; want not found", f, ok, err)
	}
	_, err = e.svc.ResolveVersion(e.ctx, "spa", 2)
	wantErr(t, "ResolveVersion missing", err, artifact.ErrVersionNotFound)
	_, err = e.svc.ResolvePublished(e.ctx, "nope")
	wantErr(t, "ResolvePublished missing", err, artifact.ErrNotFound)
}

func TestList(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice, bob := e.user(t, "alice"), e.user(t, "bob")
	admin := artifact.Actor{Handle: "root", Admin: true}
	e.user(t, "root")
	e.create(t, alice, "pub-a")
	e.clock.Advance(time.Second)
	if _, _, err := e.svc.Create(e.ctx, alice, artifact.CreateRequest{
		Slug: "hidden-a", Visibility: artifact.Unlisted, Files: files("x", "x"),
	}); err != nil {
		t.Fatal(err)
	}

	list := func(actor artifact.Actor, q artifact.ListQuery) []string {
		t.Helper()
		page, err := e.svc.List(e.ctx, actor, q)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, a := range page.Items {
			out = append(out, a.Slug)
		}
		return out
	}
	if got := list(bob, artifact.ListQuery{All: true}); !slices.Equal(got, []string{"pub-a"}) {
		t.Fatalf("non-admin All = %v, want [pub-a]", got)
	}
	if got := list(admin, artifact.ListQuery{All: true}); !slices.Equal(got, []string{"hidden-a", "pub-a"}) {
		t.Fatalf("admin All = %v", got)
	}
	if got := list(bob, artifact.ListQuery{Viewer: "alice"}); !slices.Equal(got, []string{"pub-a"}) {
		t.Fatalf("spoofed viewer = %v", got)
	}
	if got := list(alice, artifact.ListQuery{Mine: "created"}); !slices.Equal(got, []string{"hidden-a", "pub-a"}) {
		t.Fatalf("alice mine=created = %v", got)
	}
	page, err := e.svc.List(e.ctx, alice, artifact.ListQuery{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatalf("limit 1: %d items, cursor %q", len(page.Items), page.NextCursor)
	}
	if _, err := e.svc.List(e.ctx, alice, artifact.ListQuery{Limit: 100000}); err != nil {
		t.Fatalf("huge limit is capped, not rejected: %v", err)
	}

	for _, q := range []artifact.ListQuery{
		{Mine: "yours"},
		{Stale: "sometimes"},
		{Deleted: "maybe"},
		{Metadata: map[string]string{"bad key": "x"}},
	} {
		_, err := e.svc.List(e.ctx, alice, q)
		if !errors.Is(err, artifact.ErrInvalidArgument) && !errors.Is(err, artifact.ErrInvalidMetadata) {
			t.Errorf("List(%+v): err = %v, want a validation error", q, err)
		}
	}
}

func TestSweepLifecycle(t *testing.T) {
	e := newEnv(t, artifact.Options{Retention: units.Duration(24 * time.Hour), Tombstone: units.Duration(48 * time.Hour)})
	alice := e.user(t, "alice")
	e.create(t, alice, "doomed")
	e.create(t, alice, "keeper")
	if _, err := e.svc.MarkStale(e.ctx, alice, "doomed", time.Hour); err != nil {
		t.Fatal(err)
	}
	sweep := func(want artifact.SweepReport) {
		t.Helper()
		got, err := e.svc.Sweep(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("Sweep = %+v, want %+v", got, want)
		}
	}

	e.clock.Advance(30 * time.Minute)
	sweep(artifact.SweepReport{})

	e.clock.Advance(31 * time.Minute)
	sweep(artifact.SweepReport{SoftDeleted: 1})
	a, _, err := e.svc.Get(e.ctx, alice, "doomed")
	if err != nil {
		t.Fatal(err)
	}
	if a.DeletedAt == nil || !a.DeletedAt.Equal(e.clock.Now()) {
		t.Fatalf("DeletedAt = %v, want %v", a.DeletedAt, e.clock.Now())
	}
	p, _ := e.svc.ResolvePublished(e.ctx, "doomed")
	if p.Servable() {
		t.Fatal("expired artifact still servable")
	}
	sweep(artifact.SweepReport{})

	e.clock.Advance(24 * time.Hour)
	sweep(artifact.SweepReport{Purged: 1})
	_, _, err = e.svc.Get(e.ctx, alice, "doomed")
	wantErr(t, "Get after purge", err, artifact.ErrGone)

	e.clock.Advance(47 * time.Hour)
	sweep(artifact.SweepReport{})
	e.clock.Advance(time.Hour)
	sweep(artifact.SweepReport{Freed: 1})
	_, err = e.store.Get(e.ctx, "doomed")
	wantErr(t, "store Get after free", err, artifact.ErrNotFound)
	e.create(t, alice, "doomed")

	if a, _, err := e.svc.Get(e.ctx, alice, "keeper"); err != nil || a.DeletedAt != nil {
		t.Fatalf("keeper: %+v, %v", a, err)
	}

	var sys []audit.Event
	for _, ev := range e.rec.Events {
		if ev.Actor == artifact.System.Handle {
			sys = append(sys, ev)
		}
	}
	wantSys := []struct{ action, reason string }{
		{audit.ArtifactDelete, "expired"},
		{audit.ArtifactPurge, "retention"},
		{audit.ArtifactFree, ""},
	}
	if len(sys) != len(wantSys) {
		t.Fatalf("scheduler events = %+v", sys)
	}
	for i, w := range wantSys {
		if sys[i].Action != w.action || sys[i].Slug != "doomed" || sys[i].Details["reason"] != w.reason {
			t.Errorf("scheduler event %d = %+v, want %s %q", i, sys[i], w.action, w.reason)
		}
	}
}

type cancellingReader struct {
	cancel context.CancelFunc
}

func (r cancellingReader) Read(p []byte) (int, error) {
	r.cancel()
	return copy(p, "tail"), nil
}

func TestFailedPublishRemovesItsBlobs(t *testing.T) {
	const orphan = "orphan content"
	big := strings.Repeat("x", 101)
	// A trigger refuses every insert into refuse, so the store fails as a
	// write of its starts.
	errStore := sqlite3.CONSTRAINT_TRIGGER

	for name, tc := range map[string]struct {
		refuse  string
		actor   artifact.Actor
		publish func(e *env, svc *artifact.Service, actor artifact.Actor) error
		want    error
	}{
		"create over a limit": {
			publish: func(e *env, svc *artifact.Service, actor artifact.Actor) error {
				_, _, err := svc.Create(e.ctx, actor, artifact.CreateRequest{Slug: "failed", Files: files("ok.txt", orphan, "big.txt", big)})
				return err
			},
			want: artifact.ErrTooLarge,
		},
		"create over quota": {
			actor: artifact.Actor{QuotaBytes: 100},
			publish: func(e *env, svc *artifact.Service, actor artifact.Actor) error {
				_, _, err := svc.Create(e.ctx, actor, artifact.CreateRequest{Slug: "failed",
					Files: files("ok.txt", strings.Repeat(orphan, 2), "more.txt", strings.Repeat("y", 70))})
				return err
			},
			want: artifact.ErrQuotaExceeded,
		},
		"update over a limit": {
			publish: func(e *env, svc *artifact.Service, actor artifact.Actor) error {
				_, _, err := svc.Update(e.ctx, actor, artifact.UpdateRequest{Slug: "kept", Files: files("ok.txt", orphan, "big.txt", big)})
				return err
			},
			want: artifact.ErrTooLarge,
		},
		"create refused by the store": {
			refuse: "artifact",
			publish: func(e *env, svc *artifact.Service, actor artifact.Actor) error {
				_, _, err := svc.Create(e.ctx, actor, artifact.CreateRequest{Slug: "failed", Files: files("ok.txt", orphan)})
				return err
			},
			want: errStore,
		},
		"update refused by the store": {
			refuse: "version",
			publish: func(e *env, svc *artifact.Service, actor artifact.Actor) error {
				_, _, err := svc.Update(e.ctx, actor, artifact.UpdateRequest{Slug: "kept", Files: files("ok.txt", orphan)})
				return err
			},
			want: errStore,
		},
		"blob row refused": {
			refuse: "blob",
			publish: func(e *env, svc *artifact.Service, actor artifact.Actor) error {
				_, _, err := svc.Create(e.ctx, actor, artifact.CreateRequest{Slug: "failed", Files: files("ok.txt", orphan)})
				return err
			},
			want: errStore,
		},
		"request cancelled": {
			publish: func(e *env, svc *artifact.Service, actor artifact.Actor) error {
				ctx, cancel := context.WithCancel(e.ctx)
				defer cancel()
				_, _, err := svc.Create(ctx, actor, artifact.CreateRequest{Slug: "failed", Files: []artifact.FileInput{
					{Path: "ok.txt", Content: strings.NewReader(orphan)},
					{Path: "tail.txt", Content: cancellingReader{cancel}},
				}})
				return err
			},
			want: context.Canceled,
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, artifact.Options{MaxFileBytes: 100})
			alice := e.user(t, "alice")
			e.create(t, alice, "kept", "index.html", "kept content")
			before := e.storedBytes(t)
			totals, err := e.store.BlobTotals(e.ctx)
			if err != nil {
				t.Fatal(err)
			}

			if tc.refuse != "" {
				if _, err := e.db.ExecContext(e.ctx, `CREATE TRIGGER refuse BEFORE INSERT ON `+tc.refuse+`
					BEGIN SELECT RAISE(ABORT, 'store failed'); END`); err != nil {
					t.Fatal(err)
				}
			}
			svc := e.service(t, e.blobs, artifact.NoQuotas{}, e.rec, artifact.Options{MaxFileBytes: 100, Now: e.clock.Now})
			actor := alice
			actor.QuotaBytes = tc.actor.QuotaBytes
			wantErr(t, "failed publish", tc.publish(e, svc, actor), tc.want)

			if got := e.storedBytes(t); got != before {
				t.Errorf("blob directory holds %d bytes after the failed publish, want %d", got, before)
			}
			got, err := e.store.BlobTotals(e.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if got != totals {
				t.Errorf("BlobTotals = %+v, want %+v", got, totals)
			}
			if body := e.read(t, alice, "kept", "index.html", 0); body != "kept content" {
				t.Errorf("kept index.html = %q", body)
			}
		})
	}
}

func TestFailedPublishKeepsBlobAVersionReferences(t *testing.T) {
	e := newEnv(t, artifact.Options{MaxFileBytes: 100})
	alice := e.user(t, "alice")
	const content = "live content"
	e.create(t, alice, "live", "index.html", content)
	before := e.storedBytes(t)

	_, _, err := e.svc.Create(e.ctx, alice, artifact.CreateRequest{
		Slug: "failed", Files: files("copy.txt", content, "orphan.txt", "orphan content", "big.txt", strings.Repeat("x", 101)),
	})
	wantErr(t, "failed create", err, artifact.ErrTooLarge)

	if got := e.storedBytes(t); got != before {
		t.Errorf("blob directory holds %d bytes, want %d", got, before)
	}
	if body := e.read(t, alice, "live", "index.html", 0); body != content {
		t.Fatalf("live index.html = %q", body)
	}
	// The orphan is gone already, so gc has nothing left to do.
	e.clock.Advance(2 * time.Hour)
	if n, err := e.svc.CollectGarbage(e.ctx); err != nil || n != 0 {
		t.Fatalf("CollectGarbage = %d, %v; want 0 deleted", n, err)
	}
}

func TestCollectGarbage(t *testing.T) {
	e := newEnv(t, artifact.Options{BlobGrace: time.Hour, MaxFileBytes: 100})
	alice := e.user(t, "alice")

	e.create(t, alice, "kept", "f.txt", "old content")
	if _, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "kept", Files: files("f.txt", "new content")}); err != nil {
		t.Fatal(err)
	}
	e.create(t, alice, "purged", "p.txt", "purged content")
	if err := e.svc.Delete(e.ctx, alice, "purged", true); err != nil {
		t.Fatal(err)
	}
	// What a crash between the blob and its version leaves behind.
	hash, size, err := e.blobs.Put(e.ctx, strings.NewReader("orphan content"))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.RecordBlobs(e.ctx, []artifact.StoredBlob{{Hash: hash, Size: size}}, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	e.create(t, alice, "shared-live", "s.txt", "shared content")
	e.create(t, alice, "shared-dead", "s.txt", "shared content")
	if err := e.svc.Delete(e.ctx, alice, "shared-dead", true); err != nil {
		t.Fatal(err)
	}

	stat := func(content string) bool {
		t.Helper()
		_, err := e.blobs.Stat(e.ctx, sha(content))
		if err != nil && !errors.Is(err, blob.ErrNotFound) {
			t.Fatal(err)
		}
		return err == nil
	}

	n, err := e.svc.CollectGarbage(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("GC inside the grace window deleted %d blobs", n)
	}

	e.clock.Advance(2 * time.Hour)
	n, err = e.svc.CollectGarbage(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("GC deleted %d blobs, want 2", n)
	}
	for content, want := range map[string]bool{
		"old content":    true,
		"new content":    true,
		"shared content": true,
		"purged content": false,
		"orphan content": false,
	} {
		if got := stat(content); got != want {
			t.Errorf("blob %q present = %v, want %v", content, got, want)
		}
	}
	if n, err := e.svc.CollectGarbage(e.ctx); err != nil || n != 0 {
		t.Fatalf("second GC = %d, %v", n, err)
	}

	e.create(t, alice, "again", "p.txt", "purged content")
	if !stat("purged content") {
		t.Fatal("re-put blob missing")
	}
	if body := e.read(t, alice, "again", "p.txt", 0); body != "purged content" {
		t.Fatalf("re-put content = %q", body)
	}
}

func TestAuditTrail(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	steps := []func() error{
		func() error {
			_, _, err := e.svc.Create(e.ctx, alice, artifact.CreateRequest{Slug: "demo", Files: files("a", "a")})
			return err
		},
		func() error {
			_, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Files: files("b", "b")})
			return err
		},
		func() error { _, err := e.svc.Publish(e.ctx, alice, "demo", 1); return err },
		func() error { _, err := e.svc.MarkStale(e.ctx, alice, "demo", 0); return err },
		func() error { _, err := e.svc.UnmarkStale(e.ctx, alice, "demo"); return err },
		func() error { _, err := e.svc.SetVisibility(e.ctx, alice, "demo", "unpublished"); return err },
		func() error { return e.svc.Delete(e.ctx, alice, "demo", false) },
		func() error {
			_, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Restore: true})
			return err
		},
		func() error { return e.svc.Delete(e.ctx, alice, "demo", true) },
	}
	for i, step := range steps {
		e.clock.Advance(time.Second)
		if err := step(); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	want := []string{
		audit.ArtifactCreate, audit.ArtifactUpdate, audit.ArtifactPublish, audit.ArtifactStale,
		audit.ArtifactUnstale, audit.ArtifactVisibility, audit.ArtifactDelete, audit.ArtifactRestore,
		audit.ArtifactUpdate, audit.ArtifactPurge,
	}
	if diff := cmp.Diff(want, e.actions()); diff != "" {
		t.Fatalf("audit actions (-want +got):\n%s", diff)
	}
	for i, ev := range e.rec.Events {
		if ev.Actor != "alice" || ev.Slug != "demo" || ev.At.IsZero() {
			t.Errorf("event %d = %+v", i, ev)
		}
	}
}

type failingRecorder struct{}

func (failingRecorder) Record(context.Context, audit.Event) error { return errors.New("audit down") }

func TestAuditFailureDoesNotFailOperation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "kazari.db")
	emptyDB.Copy(t, path)
	db, err := db.Open(ctx, path, db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `INSERT INTO user (handle, role, quota_bytes, created_at) VALUES ('alice', 'member', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	blobs, err := blob.NewFS(filepath.Join(dir, "blobs"), blob.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	svc, err := artifact.New(db, blobs, artifact.NoQuotas{}, failingRecorder{}, artifact.Options{
		Logger: slog.New(slog.NewTextHandler(&logs, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Create(ctx, artifact.Actor{Handle: "alice"}, artifact.CreateRequest{Slug: "demo", Files: files("a", "a")}); err != nil {
		t.Fatalf("Create with failing audit: %v", err)
	}
	if !strings.Contains(logs.String(), "audit down") {
		t.Fatalf("audit failure not logged: %q", logs.String())
	}
}

// The admin token and socket act under a handle that a user created before
// it was reserved can hold: their writes must not make that user involved.
func TestOperatorWritesLeaveNoInvolvement(t *testing.T) {
	for _, source := range []string{auth.SourceAdminToken, auth.SourceLocal} {
		t.Run(source, func(t *testing.T) {
			e := newEnv(t, artifact.Options{WritePolicy: artifact.WriteShared})
			alice := e.user(t, "alice")
			e.user(t, "bob")
			legacy := e.user(t, "admin")
			operator := artifact.ActorOf(auth.Principal{Handle: "admin", Admin: true, Scopes: auth.AllScopes, Source: source})

			e.create(t, alice, "hidden")
			if _, err := e.svc.SetVisibility(e.ctx, operator, "hidden", artifact.Unpublished); err != nil {
				t.Fatal(err)
			}
			e.create(t, alice, "moved")
			if err := e.svc.Delete(e.ctx, alice, "moved", false); err != nil {
				t.Fatal(err)
			}
			if _, err := e.svc.Transfer(e.ctx, operator, "moved", "bob"); err != nil {
				t.Fatal(err)
			}

			for _, slug := range []string{"hidden", "moved"} {
				if ok, err := e.store.Involved(e.ctx, slug, "admin"); err != nil || ok {
					t.Errorf("Involved(%s, admin) = %v, %v, want false", slug, ok, err)
				}
				if _, _, err := e.svc.Get(e.ctx, legacy, slug); !errors.Is(err, artifact.ErrNotFound) {
					t.Errorf("read %s: err = %v, want not found", slug, err)
				}
			}
			if _, err := e.svc.SetVisibility(e.ctx, legacy, "hidden", "public"); !errors.Is(err, artifact.ErrNotFound) {
				t.Errorf("republish: err = %v, want not found", err)
			}
			req := artifact.UpdateRequest{Slug: "moved", Restore: true}
			if _, _, err := e.svc.Update(e.ctx, legacy, req); !errors.Is(err, artifact.ErrNotFound) {
				t.Errorf("restore: err = %v, want not found", err)
			}

			// Those who own the artifacts keep it, and the log still names
			// the operator.
			if _, _, err := e.svc.Get(e.ctx, alice, "hidden"); err != nil {
				t.Errorf("owner read: %v", err)
			}
			var found bool
			for _, ev := range e.rec.Events {
				if ev.Action == audit.ArtifactVisibility && ev.Slug == "hidden" && ev.Actor == "admin" && ev.Details["credential"] == source {
					found = true
				}
			}
			if !found {
				t.Errorf("no operator event for the hide in %+v", e.rec.Events)
			}
		})
	}
}

func TestTransfer(t *testing.T) {
	e := newEnv(t, artifact.Options{WritePolicy: artifact.WriteShared})
	alice := e.user(t, "alice")
	bob := e.user(t, "bob")
	root := artifact.Actor{Handle: "root", Admin: true}
	e.create(t, alice, "demo")

	_, err := e.svc.Transfer(e.ctx, bob, "demo", "bob")
	wantErr(t, "transfer by non-owner", err, artifact.ErrForbidden)

	_, err = e.svc.Transfer(e.ctx, root, "demo", "nobody")
	wantErr(t, "transfer to unknown user", err, artifact.ErrInvalidArgument)

	_, err = e.svc.Transfer(e.ctx, root, "demo", "")
	wantErr(t, "transfer to empty handle", err, artifact.ErrInvalidArgument)

	_, err = e.svc.Transfer(e.ctx, root, "missing", "bob")
	wantErr(t, "transfer of unknown slug", err, artifact.ErrNotFound)

	e.clock.Advance(time.Minute)
	a, err := e.svc.Transfer(e.ctx, root, "demo", "bob")
	if err != nil {
		t.Fatalf("Transfer: %v", err)
	}
	if a.OwnerHandle != "bob" || !a.UpdatedAt.Equal(start.Add(time.Minute)) {
		t.Errorf("after transfer: owner %q, updated %v", a.OwnerHandle, a.UpdatedAt)
	}
	ev := e.rec.Events[len(e.rec.Events)-1]
	if ev.Action != audit.ArtifactTransfer || ev.Actor != "root" || ev.Slug != "demo" ||
		ev.Details["from"] != "alice" || ev.Details["to"] != "bob" {
		t.Errorf("audit event = %+v", ev)
	}

	_, err = e.svc.Transfer(e.ctx, alice, "demo", "alice")
	wantErr(t, "transfer by previous owner", err, artifact.ErrForbidden)
	_, err = e.svc.Transfer(e.ctx, bob, "demo", "alice")
	wantErr(t, "transfer by owner", err, artifact.ErrForbidden)

	page, err := e.svc.List(e.ctx, root, artifact.ListQuery{All: true, Owner: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].Slug != "demo" {
		t.Errorf("owner=bob listing = %+v", page.Items)
	}
}

func TestTransferAll(t *testing.T) {
	e := newEnv(t, artifact.Options{WritePolicy: artifact.WriteShared})
	alice := e.user(t, "alice")
	bob := e.user(t, "bob")
	root := artifact.Actor{Handle: "root", Admin: true}
	e.create(t, alice, "one")
	e.create(t, alice, "two")
	e.create(t, bob, "kept")
	if err := e.svc.Delete(e.ctx, alice, "two", false); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name     string
		actor    artifact.Actor
		from, to string
		want     error
	}{
		{"by a member", bob, "alice", "bob", artifact.ErrForbidden},
		{"by the owner", alice, "alice", "bob", artifact.ErrForbidden},
		{"by a restricted admin credential", artifact.Actor{Handle: "root", Admin: true, Slugs: []string{"one"}}, "alice", "bob", artifact.ErrForbidden},
		{"to the same owner", root, "alice", "alice", artifact.ErrInvalidArgument},
		{"without a new owner", root, "alice", "", artifact.ErrInvalidArgument},
		{"from an unknown user", root, "nobody", "bob", artifact.ErrInvalidArgument},
		{"to an unknown user", root, "alice", "nobody", artifact.ErrInvalidArgument},
	} {
		_, err := e.svc.TransferAll(e.ctx, tt.actor, tt.from, tt.to)
		wantErr(t, "transfer all "+tt.name, err, tt.want)
	}

	e.clock.Advance(time.Minute)
	before := len(e.rec.Events)
	moved, err := e.svc.TransferAll(e.ctx, root, "alice", "bob")
	if err != nil {
		t.Fatalf("TransferAll: %v", err)
	}
	if diff := cmp.Diff([]string{"one", "two"}, moved); diff != "" {
		t.Fatalf("moved (-want +got):\n%s", diff)
	}
	events := e.rec.Events[before:]
	if len(events) != 2 {
		t.Fatalf("audit events = %+v, want one per artifact", events)
	}
	for i, ev := range events {
		if ev.Action != audit.ArtifactTransfer || ev.Actor != "root" || ev.Slug != moved[i] ||
			ev.Details["from"] != "alice" || ev.Details["to"] != "bob" {
			t.Errorf("audit event %d = %+v", i, ev)
		}
	}
	page, err := e.svc.List(e.ctx, root, artifact.ListQuery{All: true, Owner: "bob", Deleted: "include"})
	if err != nil {
		t.Fatal(err)
	}
	if got := len(page.Items); got != 3 {
		t.Errorf("bob owns %d artifacts, want 3", got)
	}
	if n, err := e.svc.Usage(e.ctx, "alice"); err != nil || n != 0 {
		t.Errorf("Usage(alice) = %d, %v; want 0", n, err)
	}

	moved, err = e.svc.TransferAll(e.ctx, root, "alice", "bob")
	if err != nil || len(moved) != 0 {
		t.Errorf("second TransferAll = %v, %v; want nothing to move", moved, err)
	}
}

func TestListSearchAndVisibility(t *testing.T) {
	e := newEnv(t, artifact.Options{WritePolicy: artifact.WriteShared})
	alice := e.user(t, "alice")
	e.create(t, alice, "q3-report")
	e.create(t, alice, "roadmap")
	unlisted := artifact.Unlisted
	if _, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "roadmap", Visibility: &unlisted}); err != nil {
		t.Fatal(err)
	}

	list := func(q artifact.ListQuery) []string {
		t.Helper()
		page, err := e.svc.List(e.ctx, alice, q)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, len(page.Items))
		for i, a := range page.Items {
			out[i] = a.Slug
		}
		return out
	}
	if diff := cmp.Diff([]string{"q3-report"}, list(artifact.ListQuery{Search: "  Q3  "})); diff != "" {
		t.Errorf("search, trimmed and case-insensitive (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{"roadmap"}, list(artifact.ListQuery{Visibility: "unlisted"})); diff != "" {
		t.Errorf("visibility (-want +got):\n%s", diff)
	}
	if got := list(artifact.ListQuery{Visibility: "unpublished"}); len(got) != 0 {
		t.Errorf("unpublished = %v, want none", got)
	}

	_, err := e.svc.List(e.ctx, alice, artifact.ListQuery{Visibility: "private"})
	wantErr(t, "unknown visibility", err, artifact.ErrInvalidArgument)
	_, err = e.svc.List(e.ctx, alice, artifact.ListQuery{Search: strings.Repeat("x", artifact.MaxSearchLen+1)})
	wantErr(t, "long search", err, artifact.ErrInvalidArgument)
}

func TestContentTypeValidation(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	tests := []struct {
		name string
		ct   string
		ok   bool
	}{
		{"empty derives", "", true},
		{"plain", "text/html", true},
		{"with params", "text/plain; charset=utf-8", true},
		{"CRLF injection", "text/html\r\nSet-Cookie: a=b", false},
		{"NUL", "text/html\x00", false},
		{"non-ASCII", "text/html; charset=é", false},
		{"not a media type", "no slash here;;", false},
		{"too long", "text/" + strings.Repeat("a", artifact.ContentTypeMaxLen), false},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := e.svc.Create(e.ctx, alice, artifact.CreateRequest{
				Slug:  fmt.Sprintf("ct-%d", i),
				Files: []artifact.FileInput{{Path: "index.html", Content: strings.NewReader("x"), ContentType: tt.ct}},
			})
			if tt.ok && err != nil {
				t.Fatalf("Create: %v", err)
			}
			if !tt.ok && !errors.Is(err, artifact.ErrInvalidArgument) {
				t.Fatalf("Create err = %v, want invalid_argument", err)
			}
		})
	}
}

func TestTextFieldLimits(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	e.create(t, alice, "demo")
	longName := strings.Repeat("n", artifact.NameMaxBytes+1)
	longDesc := strings.Repeat("d", artifact.DescriptionMaxBytes+1)
	longLabel := strings.Repeat("l", artifact.LabelMaxBytes+1)

	creates := map[string]artifact.CreateRequest{
		"name":        {Slug: "new-name", Name: longName},
		"description": {Slug: "new-desc", Description: longDesc},
		"label":       {Slug: "new-label", Label: longLabel},
		"bidi name":   {Slug: "new-bidi", Name: "invoice\u202efdp.exe"},
	}
	for what, req := range creates {
		big := &countingReader{r: strings.NewReader("<p>content</p>")}
		req.Files = []artifact.FileInput{{Path: "index.html", Content: big}}
		_, _, err := e.svc.Create(e.ctx, alice, req)
		wantErr(t, "Create with bad "+what, err, artifact.ErrInvalidArgument)
		if big.n != 0 {
			t.Errorf("Create with bad %s read %d bytes of content", what, big.n)
		}
		if _, err := e.store.Get(e.ctx, req.Slug); !errors.Is(err, artifact.ErrNotFound) {
			t.Errorf("Create with bad %s left a row: %v", what, err)
		}
	}

	updates := map[string]artifact.UpdateRequest{
		"name":               {Slug: "demo", Name: new(longName)},
		"description":        {Slug: "demo", Description: new(longDesc)},
		"name with files":    {Slug: "demo", Name: new("a\nb"), Files: files("x.txt", "x")},
		"label":              {Slug: "demo", Label: longLabel, Files: files("x.txt", "x")},
		"label, fields only": {Slug: "demo", Label: "v2\x00"},
	}
	for what, req := range updates {
		_, _, err := e.svc.Update(e.ctx, alice, req)
		wantErr(t, "Update with bad "+what, err, artifact.ErrInvalidArgument)
	}
	a, _, err := e.svc.Get(e.ctx, alice, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if a.Name != "" || a.Description != "" || a.LatestVersion != 1 {
		t.Fatalf("rejected updates changed demo: %+v", a)
	}

	desc := strings.Repeat("d", artifact.DescriptionMaxBytes-2) + "\n\t"
	a, v, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{
		Slug: "demo", Name: new(longName[1:]), Description: new(desc), Label: longLabel[1:], Files: files("x.txt", "x"),
	})
	if err != nil {
		t.Fatalf("Update at the limits: %v", err)
	}
	if a.Name != longName[1:] || a.Description != desc || v.Label != longLabel[1:] {
		t.Fatalf("Update at the limits stored name %d, description %d, label %d bytes", len(a.Name), len(a.Description), len(v.Label))
	}
}

func TestOpenVersion(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	e.create(t, alice, "demo", "index.html", "one", "css/a.css", "a{}")
	if _, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Stage: true, Files: files("index.html", "two")}); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		version int
		number  int
		files   map[string]string
	}{
		{"zero is the published version", 0, 1, map[string]string{"css/a.css": "a{}", "index.html": "one"}},
		{"a staged version", 2, 2, map[string]string{"css/a.css": "a{}", "index.html": "two"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v, open, err := e.svc.OpenVersion(e.ctx, alice, "demo", tt.version)
			if err != nil {
				t.Fatalf("OpenVersion(demo, %d): %v", tt.version, err)
			}
			if v.Number != tt.number {
				t.Errorf("OpenVersion(demo, %d) = version %d, want %d", tt.version, v.Number, tt.number)
			}
			got := map[string]string{}
			var paths []string
			for _, f := range v.Files {
				rc, err := open(e.ctx, f)
				if err != nil {
					t.Fatalf("open %s: %v", f.Path, err)
				}
				b, err := io.ReadAll(rc)
				rc.Close()
				if err != nil {
					t.Fatalf("read %s: %v", f.Path, err)
				}
				got[f.Path] = string(b)
				paths = append(paths, f.Path)
			}
			if diff := cmp.Diff(tt.files, got); diff != "" {
				t.Errorf("OpenVersion(demo, %d) files (-want +got):\n%s", tt.version, diff)
			}
			if !slices.IsSorted(paths) {
				t.Errorf("OpenVersion(demo, %d) files in order %v, want sorted by path", tt.version, paths)
			}
		})
	}
	_, _, err := e.svc.OpenVersion(e.ctx, alice, "demo", 9)
	wantErr(t, "OpenVersion of a missing version", err, artifact.ErrVersionNotFound)
	_, _, err = e.svc.OpenVersion(e.ctx, alice, "missing", 0)
	wantErr(t, "OpenVersion of a missing artifact", err, artifact.ErrNotFound)
}

func TestGetOpenFileAndOpenVersionHideOfflineArtifacts(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice, bob, carol, dave := e.user(t, "alice"), e.user(t, "bob"), e.user(t, "carol"), e.user(t, "dave")
	root := artifact.Actor{Handle: "root", Admin: true}
	e.create(t, alice, "demo", "index.html", "hi")
	if _, _, err := e.svc.Update(e.ctx, bob, artifact.UpdateRequest{Slug: "demo", Name: new("by bob")}); err != nil {
		t.Fatal(err)
	}

	readable := func(actor artifact.Actor) bool {
		t.Helper()
		var oks []bool
		_, _, err := e.svc.Get(e.ctx, actor, "demo")
		errs := []error{err}
		for _, version := range []int{0, 1} {
			_, rc, err := e.svc.OpenFile(e.ctx, actor, "demo", "index.html", version)
			if err == nil {
				rc.Close()
			}
			errs = append(errs, err)
			_, _, err = e.svc.OpenVersion(e.ctx, actor, "demo", version)
			errs = append(errs, err)
		}
		for _, err := range errs {
			if err != nil && !errors.Is(err, artifact.ErrNotFound) {
				t.Fatalf("read as %q: %v", actor.Handle, err)
			}
			oks = append(oks, err == nil)
		}
		if !slices.Equal(oks, []bool{oks[0], oks[0], oks[0], oks[0], oks[0]}) {
			t.Fatalf("Get, OpenFile and OpenVersion disagree for %q: %v", actor.Handle, errs)
		}
		return oks[0]
	}
	want := func(state string, wants map[string]bool) {
		t.Helper()
		for _, actor := range []artifact.Actor{alice, bob, carol, dave, root, {}} {
			if got := readable(actor); got != wants[actor.Handle] {
				t.Errorf("%s: readable by %q = %v, want %v", state, actor.Handle, got, wants[actor.Handle])
			}
		}
	}
	everyone := map[string]bool{"alice": true, "bob": true, "carol": true, "dave": true, "root": true, "": true}

	if _, err := e.svc.SetVisibility(e.ctx, alice, "demo", string(artifact.Unlisted)); err != nil {
		t.Fatal(err)
	}
	want("unlisted", everyone)

	if _, err := e.svc.SetVisibility(e.ctx, alice, "demo", artifact.Unpublished); err != nil {
		t.Fatal(err)
	}
	want("unpublished", map[string]bool{"alice": true, "bob": true, "root": true})

	if _, err := e.svc.Transfer(e.ctx, root, "demo", "dave"); err != nil {
		t.Fatal(err)
	}
	want("transferred", map[string]bool{"alice": true, "bob": true, "dave": true, "root": true})

	if _, err := e.svc.SetVisibility(e.ctx, dave, "demo", string(artifact.Public)); err != nil {
		t.Fatal(err)
	}
	want("republished", everyone)

	if err := e.svc.Delete(e.ctx, dave, "demo", false); err != nil {
		t.Fatal(err)
	}
	want("soft-deleted", map[string]bool{"alice": true, "bob": true, "dave": true, "root": true})
}

func TestAuditRecordsCredential(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	e.user(t, "alice")
	alice := artifact.Actor{Handle: "alice", Credential: "api_key:kzk_abc123"}
	steps := []func() error{
		func() error {
			_, _, err := e.svc.Create(e.ctx, alice, artifact.CreateRequest{Slug: "demo", Files: files("a", "a")})
			return err
		},
		func() error {
			_, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Name: new("n")})
			return err
		},
		func() error { _, err := e.svc.Publish(e.ctx, alice, "demo", 1); return err },
		func() error { _, err := e.svc.MarkStale(e.ctx, alice, "demo", time.Hour); return err },
	}
	for i, step := range steps {
		if err := step(); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	e.clock.Advance(2 * time.Hour)
	if _, err := e.svc.Sweep(e.ctx); err != nil {
		t.Fatal(err)
	}

	if len(e.rec.Events) != len(steps)+1 {
		t.Fatalf("events = %v", e.actions())
	}
	for _, ev := range e.rec.Events[:len(steps)] {
		if ev.Details["credential"] != "api_key:kzk_abc123" {
			t.Errorf("%s event details = %v, want the credential", ev.Action, ev.Details)
		}
	}
	if d := e.rec.Events[0].Details; d["version"] != "1" || d["size"] != "1" {
		t.Errorf("create details = %v", d)
	}
	if sys := e.rec.Events[len(steps)]; sys.Actor != artifact.System.Handle {
		t.Errorf("last event = %+v, want the sweep's", sys)
	} else if _, ok := sys.Details["credential"]; ok {
		t.Errorf("scheduler event has a credential: %v", sys.Details)
	}
}

// A change to an artifact in the bin says how to restore it, to those who
// may see it there, and nothing to anyone else.
func TestChangeInTheBinSaysRestore(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice, bob := e.user(t, "alice"), e.user(t, "bob")
	e.create(t, alice, "demo")
	if err := e.svc.Delete(e.ctx, alice, "demo", false); err != nil {
		t.Fatal(err)
	}
	change := artifact.UpdateRequest{Slug: "demo", Files: files("index.html", "v2")}
	_, _, err := e.svc.Update(e.ctx, alice, change)
	if !errors.Is(err, artifact.ErrNotFound) || !strings.Contains(err.Error(), "kazari restore demo") {
		t.Errorf("owner's Update in the bin: err = %v, want not_found naming kazari restore demo", err)
	}
	_, _, err = e.svc.Update(e.ctx, bob, change)
	if !errors.Is(err, artifact.ErrNotFound) || strings.Contains(err.Error(), "bin") {
		t.Errorf("stranger's Update in the bin: err = %v, want a bare not_found", err)
	}
}

// Under the owner policy, someone involved in an artifact sees it in the bin
// but cannot restore it, so they are not told to.
func TestChangeInTheBinNamesRestoreToWriters(t *testing.T) {
	e := newEnv(t, artifact.Options{WritePolicy: artifact.WriteOwner})
	alice := e.user(t, "alice")
	e.user(t, "bob")
	e.create(t, alice, "demo")
	e.transfer(t, "bob")
	if err := e.svc.Delete(e.ctx, artifact.Actor{Handle: "bob"}, "demo", false); err != nil {
		t.Fatal(err)
	}
	_, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Files: files("index.html", "v2")})
	if !errors.Is(err, artifact.ErrNotFound) || strings.Contains(err.Error(), "restore") {
		t.Errorf("Update by the involved alice, who cannot write: err = %v, want a bare not_found", err)
	}
}
