package mcpserver_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/blob"
	"github.com/PeterBooker/kazari/internal/config"
	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/dbtemplate"
	"github.com/PeterBooker/kazari/internal/fetch"
	"github.com/PeterBooker/kazari/internal/httpx"
	"github.com/PeterBooker/kazari/internal/mcpserver"
	"github.com/PeterBooker/kazari/internal/mcpx"
	"github.com/PeterBooker/kazari/internal/ratelimit"
	"github.com/PeterBooker/kazari/internal/review"
	"github.com/PeterBooker/kazari/internal/scheduler"
	"github.com/PeterBooker/kazari/internal/snapshot"
	"github.com/PeterBooker/kazari/internal/upload"
	"github.com/PeterBooker/kazari/internal/views"
	"github.com/PeterBooker/kazari/internal/wire"
)

var emptyDB = dbtemplate.New(func(ctx context.Context, path string) error {
	db, err := db.Open(ctx, path, db.Options{})
	if err != nil {
		return err
	}
	return db.Close()
})

const testCSP = "default-src 'self'; " +
	"script-src 'self' 'unsafe-inline' https://cdnjs.cloudflare.com https://cdn.jsdelivr.net https://unpkg.com; " +
	"style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; " +
	"font-src 'self' https://fonts.gstatic.com; " +
	"img-src 'self' data: https:; " +
	"connect-src 'self'; " +
	"frame-ancestors 'none'"

var (
	member   = auth.Principal{Handle: "alice", Scopes: auth.MemberScopes, Source: auth.SourceAPIKey}
	readOnly = auth.Principal{Handle: "alice", Scopes: []string{auth.ScopeRead}, Source: auth.SourceAPIKey}

	pngBytes = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0x0d, 'I', 'H', 'D', 'R', 0xff, 0xfe}
)

type env struct {
	ctx  context.Context
	deps mcpserver.Deps
	opts mcpserver.Options
	db   *db.DB
	// blobs backs a second artifact.Service on db.
	blobs *blob.FS
}

func newEnv(t testing.TB) *env {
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
	if _, err := db.ExecContext(ctx,
		`INSERT INTO user (handle, role, quota_bytes, created_at) VALUES ('alice', 'member', 0, ?1), ('carol', 'member', 0, ?1)`,
		time.Now().UnixNano()); err != nil {
		t.Fatal(err)
	}
	blobs, err := blob.NewFS(filepath.Join(dir, "blobs"), blob.Options{})
	if err != nil {
		t.Fatal(err)
	}
	reserved := []string{"api", "mcp", "admin"}
	// Loopback is allowed so tests can fetch from httptest servers.
	fc := fetch.New(fetch.Options{Transport: http.DefaultTransport, Dir: dir})
	var comments *review.Service
	arts, err := artifact.New(db, blobs, artifact.NoQuotas{}, nil, artifact.Options{ReservedSlugs: reserved, Review: true,
		OnVersion: func(ctx context.Context, slug string, version int) {
			if err := comments.Track(ctx, slug, version); err != nil {
				t.Errorf("Track(%s, %d): %v", slug, version, err)
			}
		},
		Pages: snapshot.New(fc, snapshot.Options{CSP: testCSP}), Passwords: plainPasswords{}})
	if err != nil {
		t.Fatal(err)
	}
	ups := upload.New(db, upload.Options{Dir: filepath.Join(dir, "uploads"), MaxChunkBytes: 1 << 20})
	comments = review.New(db, arts, nil, review.Options{Enabled: true})
	e := &env{
		ctx:   ctx,
		db:    db,
		blobs: blobs,
		deps: mcpserver.Deps{
			Artifacts:  arts,
			ShareLinks: artifact.NewShareLinks(arts),
			Uploads:    ups,
			Logger:     slog.New(slog.DiscardHandler),
			Links:      artifact.Links{URL: func(sub string) string { return "https://" + sub + ".art.test/" }},
			Fetch:      fc,
		},
		opts: mcpserver.Options{
			BaseDomain:    "art.test",
			CSP:           testCSP,
			ReservedSlugs: reserved,
			APIBaseURL:    "https://api.art.test/v1",
			Fetch:         fetch.Config{Enabled: true},
		},
	}
	e.withReview(comments)
	return e
}

// withReview wires svc as the app does: its tools beside the server's, and its hooks on the artifact tools;
// views' tools come too, analytics being on by default.
func (e *env) withReview(svc *review.Service) {
	e.deps.Tools = reviewTools(svc)
	addViews(e.deps.Tools, views.New(e.db, e.deps.Artifacts, views.Options{Config: config.Default().Analytics}))
	e.deps.Comments = review.MCPHooks{Service: svc}
	e.opts.Review = svc.Enabled()
}

func addViews(tools *mcpx.Registry, svc *views.Service) {
	views.Register(views.Deps{Service: svc}, &httpx.Registry{}, tools, &scheduler.Registry{})
}

func reviewTools(svc *review.Service) *mcpx.Registry {
	tools := &mcpx.Registry{}
	review.Register(review.Deps{Service: svc}, &httpx.Registry{}, tools)
	return tools
}

func (e *env) connect(t testing.TB, p auth.Principal) *mcp.ClientSession {
	t.Helper()
	st, ct := mcp.NewInMemoryTransports()
	ss, err := mcpserver.NewServer(e.deps, e.opts, p).Connect(e.ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "v0"}, nil).Connect(e.ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

// get_artifact bounds its listing so a response never grows with versions times files.
func TestGetArtifactPagesFileLists(t *testing.T) {
	const maxListed = 5000
	e := newEnv(t)
	cs := e.connect(t, readOnly)
	alice := artifact.Actor{Handle: "alice"}
	var rows []artifact.FileInput
	for i := range 2000 {
		rows = append(rows, artifact.FileInput{Path: fmt.Sprintf("f%d", i), Content: strings.NewReader("")})
	}
	if _, _, err := e.deps.Artifacts.Create(e.ctx, alice, artifact.CreateRequest{Slug: "wide", Files: rows}); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if _, _, err := e.deps.Artifacts.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "wide",
			Files: []artifact.FileInput{{Path: "f0", Content: strings.NewReader(fmt.Sprint(i))}}}); err != nil {
			t.Fatal(err)
		}
	}

	type page struct {
		Versions []artifact.VersionView `json:"versions"`
		Next     int                    `json:"next_files_before"`
	}
	first, _ := ok[page](t, cs, "get_artifact", map[string]any{"slug": "wide", "include_files": true})
	total := 0
	for _, v := range first.Versions {
		total += len(v.Files)
	}
	if total > maxListed {
		t.Fatalf("one result listed %d files, want at most %d", total, maxListed)
	}
	if len(first.Versions[0].Files) != 2000 || first.Next != 2 {
		t.Fatalf("first page: latest has %d files, next %d, want 2000 and 2", len(first.Versions[0].Files), first.Next)
	}
	rest, _ := ok[page](t, cs, "get_artifact", map[string]any{"slug": "wide", "include_files": true, "files_before": first.Next})
	if got := len(rest.Versions[2].Files); got != 2000 || rest.Next != 0 {
		t.Fatalf("last page: version 1 has %d files, next %d, want 2000 and 0", got, rest.Next)
	}
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return res
}

func text(res *mcp.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func ok[Out any](t *testing.T, cs *mcp.ClientSession, name string, args any) (Out, *mcp.CallToolResult) {
	t.Helper()
	res := call(t, cs, name, args)
	var out Out
	if res.IsError {
		t.Fatalf("%s failed: %s", name, text(res))
	}
	js, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(js, &out); err != nil {
		t.Fatalf("%s: decode %s: %v", name, js, err)
	}
	return out, res
}

func fails(t *testing.T, cs *mcp.ClientSession, name string, args any) string {
	t.Helper()
	res := call(t, cs, name, args)
	if !res.IsError {
		t.Fatalf("%s succeeded, want an error: %s", name, text(res))
	}
	return text(res)
}

func readBody(res *mcp.CallToolResult) string {
	if len(res.Content) < 2 {
		return ""
	}
	tc, _ := res.Content[1].(*mcp.TextContent)
	if tc == nil {
		return ""
	}
	return tc.Text
}

func offered(t *testing.T, cs *mcp.ClientSession, name string) bool {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(res.Tools, func(tool *mcp.Tool) bool { return tool.Name == name })
}

func firstLine(res *mcp.CallToolResult) string {
	if len(res.Content) == 0 {
		return ""
	}
	tc, _ := res.Content[0].(*mcp.TextContent)
	if tc == nil {
		return ""
	}
	return tc.Text
}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func sha(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func TestIntegerArgumentsTakeStrings(t *testing.T) {
	e := newEnv(t)
	res, err := e.connect(t, member).ListTools(e.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	type property struct {
		Type  json.RawMessage `json:"type"`
		Items struct {
			Type json.RawMessage `json:"type"`
		} `json:"items"`
	}
	integer := func(typ json.RawMessage) bool { return strings.Contains(string(typ), `"integer"`) }
	for _, tool := range res.Tools {
		js, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			Properties map[string]property `json:"properties"`
		}
		if err := json.Unmarshal(js, &schema); err != nil {
			t.Fatalf("the input schema of %s: %v", tool.Name, err)
		}
		for name, prop := range schema.Properties {
			// Sent as a string, an integer becomes one and anything else stays as it was sent.
			in, want := fmt.Sprintf(`{%q:"7"}`, name), fmt.Sprintf(`{%q:"7"}`, name)
			switch {
			case integer(prop.Type):
				want = fmt.Sprintf(`{%q:7}`, name)
			case integer(prop.Items.Type):
				in, want = fmt.Sprintf(`{%q:["7",8]}`, name), fmt.Sprintf(`{%q:[7,8]}`, name)
			}
			if got := mcpserver.NormalizeArgs(tool.Name, json.RawMessage(in)); string(got) != want {
				t.Errorf("NormalizeArgs(%q, %s) = %s, want %s, by the tool's input schema", tool.Name, in, got, want)
			}
		}
	}
}

func TestShareLinkDefaultWithinTheLongest(t *testing.T) {
	e := newEnv(t)
	e.opts.MaxShareLinkTTL = 3 * 24 * time.Hour
	res, err := e.connect(t, member).ListTools(e.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	said := ""
	for _, tool := range res.Tools {
		if tool.Name != "create_share_link" {
			continue
		}
		schema, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		said = tool.Description + string(schema)
	}
	if !strings.Contains(said, "default 3 days, at most 3 days") || strings.Contains(said, "7 days") || strings.Contains(said, "7d") {
		t.Errorf("create_share_link where a link lasts at most 3 days says %q, want that as the default too", said)
	}
}

func TestListTools(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, member)
	res, err := cs.ListTools(e.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"add_comment", "begin_upload", "create_artifact", "create_share_link", "delete_artifact", "discard_upload", "edit_file",
		"get_artifact", "get_guide", "get_views", "import_page", "list_artifacts", "list_comments", "list_share_links", "mark_stale", "publish_version",
		"read_file", "resolve_comments", "revoke_share_link", "set_visibility", "unmark_stale", "update_artifact", "upload_chunk"}
	var got []string
	byName := map[string]*mcp.Tool{}
	for _, tool := range res.Tools {
		got = append(got, tool.Name)
		byName[tool.Name] = tool
		if strings.TrimSpace(tool.Description) == "" {
			t.Errorf("%s has no description", tool.Name)
		}
		if tool.Annotations == nil {
			t.Errorf("%s has no annotations", tool.Name)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("tools = %v, want %v", got, want)
	}

	create := byName["create_artifact"].Description
	for _, s := range []string{"https://<slug>.art.test/", "3 to 63", "\"--\"", "api, mcp, admin", "25 MiB", "50 MiB",
		"2000 files", "index.html", "relative links", "https://cdn.jsdelivr.net", "https://fonts.gstatic.com",
		"kazari.spa", "kazari.indexable", "kazari.csp", "2 MiB", "begin_upload"} {
		if !strings.Contains(create, s) {
			t.Errorf("create_artifact description lacks %q", s)
		}
	}
	if d := byName["update_artifact"].Description; !strings.Contains(d, "version_conflict") || !strings.Contains(d, "latest_version") {
		t.Errorf("update_artifact description lacks the expected_version rule")
	}
	chunk := byName["upload_chunk"].Description
	for _, s := range []string{"offset 0", "bytes_received", "current=", "1 MiB", "base64"} {
		if !strings.Contains(chunk, s) {
			t.Errorf("upload_chunk description lacks %q", s)
		}
	}
	if d := byName["set_visibility"].Description; !strings.Contains(d, "unpublished") || !strings.Contains(d, "\"members\"") {
		t.Errorf("set_visibility description lacks unpublished or members")
	}
	if d := create; !strings.Contains(d, "\"members\"") || !strings.Contains(d, `"public" on this instance`) {
		t.Errorf("create_artifact description lacks members or the default visibility")
	}
	if d := byName["create_share_link"].Description; !strings.Contains(d, "90 days") || !strings.Contains(d, "only this once") {
		t.Errorf("create_share_link description lacks the maximum lifetime or the one-time url")
	}
	if a := byName["list_share_links"].Annotations; !a.ReadOnlyHint {
		t.Errorf("list_share_links is not read-only")
	}
	if a := byName["revoke_share_link"].Annotations; a.DestructiveHint == nil || !*a.DestructiveHint || !a.IdempotentHint {
		t.Errorf("revoke_share_link annotations = %+v", a)
	}
	if a := byName["get_artifact"].Annotations; !a.ReadOnlyHint {
		t.Errorf("get_artifact is not read-only")
	}
	if a := byName["delete_artifact"].Annotations; a.DestructiveHint == nil || !*a.DestructiveHint || !a.IdempotentHint {
		t.Errorf("delete_artifact annotations = %+v", a)
	}
}

func TestToolsRoundTrip(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, member)
	const html = "<!doctype html><title>Demo</title><img src=\"assets/logo.png\">"

	created, res := ok[mcpserver.WriteResult](t, cs, "create_artifact", map[string]any{
		"slug":        "demo",
		"name":        "Demo",
		"description": "A demo page",
		"metadata":    map[string]string{"team": "docs"},
		"label":       "first",
		"files": []map[string]any{
			{"path": "index.html", "content": html},
			{"path": "assets/logo.png", "content": b64(pngBytes), "encoding": "base64"},
		},
	})
	if created.URL != "https://demo.art.test/" || created.Version != 1 || created.LatestVersion != 1 || created.Slug != "demo" {
		t.Fatalf("create = %+v", created)
	}
	if got := firstLine(res); got != "Published https://demo.art.test/ (version 1)" {
		t.Errorf("create summary = %q", got)
	}

	detail, _ := ok[artifact.Detail](t, cs, "get_artifact", map[string]any{"slug": "demo", "include_files": true})
	if len(detail.Versions) != 1 || len(detail.Versions[0].Files) != 2 {
		t.Fatalf("get = %+v", detail)
	}
	if f := detail.Versions[0].Files[0]; f.Path != "assets/logo.png" || f.ContentType != "image/png" || f.Hash != sha(pngBytes) {
		t.Errorf("first file = %+v", f)
	}

	rf, res := ok[mcpserver.ReadFileResult](t, cs, "read_file", map[string]any{"slug": "demo", "path": "index.html"})
	if rf.Encoding != "utf8" || rf.Size != int64(len(html)) || readBody(res) != html || rf.Content != html {
		t.Errorf("read_file index.html = %+v, %q", rf, text(res))
	}
	rf, res = ok[mcpserver.ReadFileResult](t, cs, "read_file", map[string]any{"slug": "demo", "path": "assets/logo.png", "version": 1})
	if rf.Encoding != "base64" || rf.ContentType != "image/png" || rf.Content != "" {
		t.Errorf("read_file logo = %+v", rf)
	}
	if got := firstLine(res); got != "assets/logo.png, version 1 (the latest), 18 B image/png" {
		t.Errorf("read_file logo header = %q", got)
	}
	er, isRes := res.Content[1].(*mcp.EmbeddedResource)
	if !isRes || !bytes.Equal(er.Resource.Blob, pngBytes) || er.Resource.URI != "kazari://artifacts/demo/files/assets/logo.png" {
		t.Errorf("read_file logo content = %#v", res.Content[1])
	}

	list, _ := ok[artifact.List](t, cs, "list_artifacts", map[string]any{"mine": "created"})
	if len(list.Items) != 1 || list.Items[0].Slug != "demo" {
		t.Errorf("list = %+v", list)
	}
	list, _ = ok[artifact.List](t, cs, "list_artifacts", map[string]any{"metadata": map[string]string{"team": "other"}})
	if len(list.Items) != 0 {
		t.Errorf("list by other team = %+v", list)
	}

	updated, _ := ok[mcpserver.WriteResult](t, cs, "update_artifact", map[string]any{
		"slug":             "demo",
		"expected_version": 1,
		"metadata":         map[string]any{"team": nil, "topic": "otters"},
		"files": []map[string]any{
			{"path": "assets/logo.png", "delete": true},
			{"path": "about.html", "content": "<p>about</p>"},
		},
	})
	if updated.Version != 2 || updated.LatestVersion != 2 {
		t.Fatalf("update = %+v", updated)
	}
	if md, _ := ok[artifact.Detail](t, cs, "get_artifact", map[string]any{"slug": "demo"}); md.Artifact.Metadata["topic"] != "otters" {
		t.Errorf("metadata topic not set: %v", md.Artifact.Metadata)
	} else if _, has := md.Artifact.Metadata["team"]; has {
		t.Errorf("metadata team not deleted: %v", md.Artifact.Metadata)
	}
	msg := fails(t, cs, "update_artifact", map[string]any{
		"slug": "demo", "expected_version": 1,
		"files": []map[string]any{{"path": "index.html", "content": "late"}},
	})
	if !strings.Contains(msg, "version_conflict") {
		t.Errorf("conflict error = %q", msg)
	}
	detail, _ = ok[artifact.Detail](t, cs, "get_artifact", map[string]any{"slug": "demo", "include_files": true})
	var paths []string
	for _, f := range detail.Versions[0].Files {
		paths = append(paths, f.Path)
	}
	if detail.Versions[0].Number != 2 || !slices.Equal(paths, []string{"about.html", "index.html"}) {
		t.Errorf("v2 files = %v (version %d)", paths, detail.Versions[0].Number)
	}

	rolled, res := ok[mcpserver.WriteResult](t, cs, "publish_version", map[string]any{"slug": "demo", "version": 1})
	if rolled.Version != 1 || rolled.PublishedVersion != 1 || rolled.LatestVersion != 2 {
		t.Errorf("publish_version = %+v", rolled)
	}
	if got := firstLine(res); got != "Published https://demo.art.test/ (version 1)" {
		t.Errorf("publish_version summary = %q", got)
	}
	if msg := fails(t, cs, "publish_version", map[string]any{"slug": "demo", "version": 9}); !strings.HasPrefix(msg, "version_not_found: ") {
		t.Errorf("publish missing version = %q", msg)
	}

	stale, _ := ok[artifact.StaleResult](t, cs, "mark_stale", map[string]any{"slug": "demo", "grace": "3d"})
	if got := stale.ExpiresAt.Sub(stale.StaleAt); got != 72*time.Hour {
		t.Errorf("stale grace = %v", got)
	}
	unstale, _ := ok[mcpserver.WriteResult](t, cs, "unmark_stale", map[string]any{"slug": "demo"})
	if unstale.ExpiresAt != nil {
		t.Errorf("unmark_stale = %+v", unstale)
	}

	off, res := ok[mcpserver.WriteResult](t, cs, "set_visibility", map[string]any{"slug": "demo", "visibility": "unpublished"})
	if off.UnpublishedAt == nil || !strings.HasPrefix(firstLine(res), "Unpublished https://demo.art.test/") {
		t.Errorf("unpublish = %+v, %q", off, firstLine(res))
	}
	on, _ := ok[mcpserver.WriteResult](t, cs, "set_visibility", map[string]any{"slug": "demo", "visibility": "public"})
	if on.UnpublishedAt != nil || on.Visibility != "public" {
		t.Errorf("republish = %+v", on)
	}

	if done, res := ok[wire.OK](t, cs, "delete_artifact", map[string]any{"slug": "demo"}); !done.OK ||
		!strings.Contains(firstLine(res), "update_artifact with restore: true brings it back") {
		t.Errorf("soft delete = %+v, %q", done, firstLine(res))
	}
	detail, _ = ok[artifact.Detail](t, cs, "get_artifact", map[string]any{"slug": "demo"})
	if detail.Artifact.DeletedAt == nil {
		t.Errorf("soft-deleted artifact has no deleted_at")
	}
	msg = fails(t, cs, "update_artifact", map[string]any{"slug": "demo", "name": "Demo again"})
	if !strings.HasPrefix(msg, "not_found: ") || !strings.Contains(msg, "restore: true") {
		t.Errorf("update of a soft-deleted artifact = %q", msg)
	}
	list, _ = ok[artifact.List](t, cs, "list_artifacts", map[string]any{"mine": "any"})
	if len(list.Items) != 0 {
		t.Errorf("default list shows deleted artifacts: %+v", list.Items)
	}
	list, _ = ok[artifact.List](t, cs, "list_artifacts", map[string]any{"mine": "any", "deleted": "only"})
	if len(list.Items) != 1 || list.Items[0].DeletedAt == nil {
		t.Errorf("list deleted only = %+v", list.Items)
	}
	restored, _ := ok[mcpserver.WriteResult](t, cs, "update_artifact", map[string]any{"slug": "demo", "name": "Demo again", "restore": true})
	if restored.DeletedAt != nil || restored.Name != "Demo again" || restored.LatestVersion != 2 {
		t.Errorf("restore = %+v", restored)
	}
	if done, _ := ok[wire.OK](t, cs, "delete_artifact", map[string]any{"slug": "demo", "hard": true}); !done.OK {
		t.Errorf("hard delete = %+v", done)
	}
	if msg := fails(t, cs, "get_artifact", map[string]any{"slug": "demo"}); !strings.HasPrefix(msg, "gone: ") {
		t.Errorf("get after purge = %q", msg)
	}
}

func TestToolErrors(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, member)
	cases := []struct {
		tool string
		args map[string]any
		want string
	}{
		{"create_artifact", map[string]any{"slug": "api", "name": "x", "description": "x",
			"files": []map[string]any{{"path": "index.html", "content": "x"}}}, "invalid_slug: "},
		{"create_artifact", map[string]any{"slug": "bad", "name": "x", "description": "x",
			"files": []map[string]any{{"path": "a.bin", "content": "%%%", "encoding": "base64"}}}, "invalid_argument: "},
		{"create_artifact", map[string]any{"slug": "bad", "name": "x", "description": "x",
			"files": []map[string]any{{"path": "../x.html", "content": "x"}}}, "invalid_path: "},
		{"get_artifact", map[string]any{"slug": "nope"}, "not_found: "},
		{"mark_stale", map[string]any{"slug": "nope", "grace": "soon"}, "invalid_argument: "},
		{"set_visibility", map[string]any{"slug": "nope", "visibility": "secret"}, "invalid_argument: "},
		{"upload_chunk", map[string]any{"upload_id": "missing", "path": "a", "offset": 0, "content": "x"}, "upload_not_found: "},
	}
	for _, c := range cases {
		if msg := fails(t, cs, c.tool, c.args); !strings.HasPrefix(msg, c.want) {
			t.Errorf("%s %v = %q, want prefix %q", c.tool, c.args, msg, c.want)
		}
	}
}

func TestReadOnlyPrincipal(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, readOnly)
	res, err := cs.ListTools(e.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, tool := range res.Tools {
		got = append(got, tool.Name)
	}
	slices.Sort(got)
	want := []string{"get_artifact", "get_guide", "get_views", "list_artifacts", "list_share_links", "read_file"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("tools offered to a reader (-want +got):\n%s", diff)
	}
	if msg := fails(t, cs, "get_artifact", map[string]any{"slug": "demo"}); !strings.HasPrefix(msg, "not_found: ") {
		t.Errorf("get as reader = %q", msg)
	}
}

func TestChunkedPublish(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, member)

	data := make([]byte, 3<<20)
	r := rand.NewChaCha8([32]byte{1})
	r.Read(data)

	up, res := ok[upload.View](t, cs, "begin_upload", map[string]any{})
	if up.UploadID == "" || up.MaxChunkBytes != 1<<20 || up.MaxTotalBytes != artifact.DefaultMaxVersionBytes {
		t.Fatalf("begin_upload = %+v", up)
	}
	if !strings.Contains(firstLine(res), up.UploadID) {
		t.Errorf("begin_upload summary = %q", firstLine(res))
	}

	chunk := func(offset int64, b []byte) map[string]any {
		return map[string]any{"upload_id": up.UploadID, "path": "data.bin", "offset": offset,
			"content": b64(b), "encoding": "base64", "content_type": "application/octet-stream"}
	}
	const n = 1 << 20
	got, _ := ok[upload.ChunkResult](t, cs, "upload_chunk", chunk(0, data[:n]))
	if got.BytesReceived != n {
		t.Fatalf("first chunk = %+v", got)
	}
	msg := fails(t, cs, "upload_chunk", chunk(12345, data[n:2*n]))
	if !strings.HasPrefix(msg, "upload_offset_mismatch: ") || !strings.Contains(msg, "current=1048576") {
		t.Fatalf("mismatch = %q", msg)
	}
	if got, _ := ok[upload.ChunkResult](t, cs, "upload_chunk", chunk(0, data[:n])); got.BytesReceived != n {
		t.Fatalf("retry = %+v", got)
	}
	for off := int64(n); off < int64(len(data)); off += n {
		got, _ := ok[upload.ChunkResult](t, cs, "upload_chunk", chunk(off, data[off:off+n]))
		if got.BytesReceived != off+n {
			t.Fatalf("chunk at %d = %+v", off, got)
		}
	}
	ok[upload.ChunkResult](t, cs, "upload_chunk", map[string]any{"upload_id": up.UploadID, "path": "index.html",
		"offset": 0, "content": "staged"})

	pub, _ := ok[mcpserver.WriteResult](t, cs, "create_artifact", map[string]any{
		"slug": "bundle", "name": "Bundle", "description": "A large bundle", "upload_id": up.UploadID,
		"files": []map[string]any{{"path": "index.html", "content": "inline wins"}},
	})
	if pub.Version != 1 {
		t.Fatalf("create from upload = %+v", pub)
	}
	if d, _ := ok[artifact.Detail](t, cs, "get_artifact", map[string]any{"slug": "bundle"}); d.Artifact.SizeBytes != int64(len(data))+int64(len("inline wins")) {
		t.Fatalf("size after create from upload = %d", d.Artifact.SizeBytes)
	}

	rf, res := ok[mcpserver.ReadFileResult](t, cs, "read_file", map[string]any{"slug": "bundle", "path": "data.bin"})
	if rf.Size != int64(len(data)) || rf.Hash != sha(data) || rf.Encoding != "url" ||
		rf.URL != "https://api.art.test/v1/artifacts/bundle/files/data.bin?version=1" {
		t.Errorf("read_file data.bin = %+v", rf)
	}
	if !strings.Contains(text(res), rf.URL) {
		t.Errorf("read_file text = %q", text(res))
	}
	if _, res := ok[mcpserver.ReadFileResult](t, cs, "read_file", map[string]any{"slug": "bundle", "path": "index.html"}); readBody(res) != "inline wins" {
		t.Errorf("index.html = %q", readBody(res))
	}

	if msg := fails(t, cs, "upload_chunk", chunk(0, data[:10])); !strings.HasPrefix(msg, "upload_not_found: ") {
		t.Errorf("chunk after publish = %q", msg)
	}
}

// A refused publish keeps the upload; only a success consumes it.
func TestUploadKeptOnRefusal(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, member)
	ok[mcpserver.WriteResult](t, cs, "create_artifact", map[string]any{"slug": "taken", "name": "x", "description": "x",
		"files": []map[string]any{{"path": "index.html", "content": "x"}}})
	up, _ := ok[upload.View](t, cs, "begin_upload", map[string]any{})
	ok[upload.ChunkResult](t, cs, "upload_chunk", map[string]any{"upload_id": up.UploadID, "path": "index.html", "offset": 0, "content": "staged"})
	refusals := []struct {
		name string
		tool string
		args map[string]any
		want string
	}{
		{"invalid slug", "create_artifact", map[string]any{"slug": "Bad Slug"}, "invalid_slug: "},
		{"slug taken", "create_artifact", map[string]any{"slug": "taken"}, "slug_taken: "},
		{"bad metadata", "create_artifact", map[string]any{"slug": "fine", "metadata": map[string]any{"kazari.nope": "1"}}, "invalid_metadata: "},
		{"bad inline file", "create_artifact", map[string]any{"slug": "fine",
			"files": []map[string]any{{"path": "a.bin", "content": "!!", "encoding": "base64"}}}, "invalid_argument: "},
		{"version conflict", "update_artifact", map[string]any{"slug": "taken", "expected_version": 7}, "version_conflict: "},
	}
	for _, r := range refusals {
		args := map[string]any{"name": "x", "description": "x", "upload_id": up.UploadID}
		maps.Copy(args, r.args)
		if msg := fails(t, cs, r.tool, args); !strings.HasPrefix(msg, r.want) {
			t.Errorf("%s: %s = %q, want prefix %q", r.name, r.tool, msg, r.want)
		}
	}
	if _, res := ok[mcpserver.WriteResult](t, cs, "create_artifact", map[string]any{"slug": "fine", "name": "x", "description": "x",
		"upload_id": up.UploadID}); !strings.HasPrefix(firstLine(res), "Published https://fine.art.test/") {
		t.Errorf("create after the refusals = %q", firstLine(res))
	}
	if msg := fails(t, cs, "upload_chunk", map[string]any{"upload_id": up.UploadID, "path": "index.html", "offset": 6, "content": "y"}); !strings.HasPrefix(msg, "upload_not_found: ") {
		t.Errorf("chunk after a publish = %q", msg)
	}
}

func TestResourcesAndPrompt(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, member)
	ok[mcpserver.WriteResult](t, cs, "create_artifact", map[string]any{
		"slug": "demo", "name": "Demo", "description": "d",
		"files": []map[string]any{
			{"path": "index.html", "content": "<h1>hi</h1>"},
			{"path": "assets/logo.png", "content": b64(pngBytes), "encoding": "base64"},
		},
	})

	tmpls, err := cs.ListResourceTemplates(e.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var uris []string
	for _, rt := range tmpls.ResourceTemplates {
		uris = append(uris, rt.URITemplate)
	}
	slices.Sort(uris)
	if !slices.Equal(uris, []string{"kazari://artifacts/{slug}", "kazari://artifacts/{slug}/files/{+path}"}) {
		t.Errorf("templates = %v", uris)
	}

	rr, err := cs.ReadResource(e.ctx, &mcp.ReadResourceParams{URI: "kazari://artifacts/demo"})
	if err != nil {
		t.Fatal(err)
	}
	var d artifact.Detail
	if c := rr.Contents[0]; c.MIMEType != "application/json" || json.Unmarshal([]byte(c.Text), &d) != nil {
		t.Fatalf("artifact resource = %+v", c)
	}
	if d.Artifact.Slug != "demo" || len(d.Versions) != 1 || len(d.Versions[0].Files) != 2 {
		t.Errorf("artifact resource detail = %+v", d)
	}

	rr, err = cs.ReadResource(e.ctx, &mcp.ReadResourceParams{URI: "kazari://artifacts/demo/files/assets/logo.png"})
	if err != nil {
		t.Fatal(err)
	}
	if c := rr.Contents[0]; c.MIMEType != "image/png" || !bytes.Equal(c.Blob, pngBytes) || c.Text != "" {
		t.Errorf("logo resource = %+v", c)
	}
	rr, err = cs.ReadResource(e.ctx, &mcp.ReadResourceParams{URI: "kazari://artifacts/demo/files/index.html"})
	if err != nil {
		t.Fatal(err)
	}
	if c := rr.Contents[0]; !strings.HasPrefix(c.MIMEType, "text/html") || c.Text != "<h1>hi</h1>" {
		t.Errorf("index resource = %+v", c)
	}
	if _, err := cs.ReadResource(e.ctx, &mcp.ReadResourceParams{URI: "kazari://artifacts/demo/files/missing.html"}); err == nil {
		t.Errorf("missing file resource: no error")
	}

	pr, err := cs.GetPrompt(e.ctx, &mcp.GetPromptParams{Name: "publish-page", Arguments: map[string]string{"topic": "sea otters"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(pr.Messages) != 1 || pr.Messages[0].Role != "user" {
		t.Fatalf("prompt = %+v", pr)
	}
	body := pr.Messages[0].Content.(*mcp.TextContent).Text
	for _, s := range []string{"sea otters", "index.html", "relative links", "https://cdnjs.cloudflare.com",
		"https://cdn.jsdelivr.net", "https://unpkg.com", "https://fonts.googleapis.com", "No server-side code",
		"begin_upload", "2 MiB", "slug", "report the url"} {
		if !strings.Contains(body, s) {
			t.Errorf("prompt lacks %q", s)
		}
	}
}

func TestWriteRateLimit(t *testing.T) {
	e := newEnv(t)
	now := time.Unix(0, 0)
	e.deps.Writes = ratelimit.New(1, ratelimit.Options{Now: func() time.Time { return now }, Scope: ratelimit.ScopeCredential})
	p := member
	p.KeyID = "abcd1234"
	cs := e.connect(t, p)
	ok[upload.View](t, cs, "begin_upload", map[string]any{})
	if msg := fails(t, cs, "begin_upload", map[string]any{}); msg != "rate_limited: too many writes; retry in 60s\n"+
		"Next step: Wait as long as the message says, then repeat the call." {
		t.Errorf("second write = %q", msg)
	}
	if msg := fails(t, cs, "delete_artifact", map[string]any{"slug": "nope"}); !strings.HasPrefix(msg, "rate_limited: ") {
		t.Errorf("delete over the limit = %q", msg)
	}
	ok[artifact.List](t, cs, "list_artifacts", map[string]any{})
	other := member
	other.KeyID = "efgh5678"
	ok[upload.View](t, e.connect(t, other), "begin_upload", map[string]any{})
}

func TestToolPanicRecovered(t *testing.T) {
	e := newEnv(t)
	e.deps.Uploads = nil // begin_upload now dereferences a nil service
	e.opts.MaxChunkBytes = 1 << 20
	cs := e.connect(t, member)
	if msg := fails(t, cs, "begin_upload", map[string]any{}); !strings.HasPrefix(msg, "internal: internal error\nNext step: ") {
		t.Errorf("panicking tool = %q", msg)
	}
	ok[artifact.List](t, cs, "list_artifacts", map[string]any{})
}

func TestUpdateFromUpload(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, member)
	ok[mcpserver.WriteResult](t, cs, "create_artifact", map[string]any{"slug": "demo", "name": "Demo", "description": "d",
		"files": []map[string]any{{"path": "index.html", "content": "<p>v1</p>"}, {"path": "old.txt", "content": "x"}}})
	up, _ := ok[upload.View](t, cs, "begin_upload", map[string]any{})
	ok[upload.ChunkResult](t, cs, "upload_chunk", map[string]any{"upload_id": up.UploadID, "path": "data.json", "offset": 0, "content": `{"n":1}`})
	pub, _ := ok[mcpserver.WriteResult](t, cs, "update_artifact", map[string]any{"slug": "demo", "expected_version": 1,
		"upload_id": up.UploadID, "files": []map[string]any{{"path": "old.txt", "delete": true}}})
	if pub.Version != 2 {
		t.Fatalf("update from upload = %+v", pub)
	}
	detail, _ := ok[artifact.Detail](t, cs, "get_artifact", map[string]any{"slug": "demo", "include_files": true})
	var paths []string
	for _, f := range detail.Versions[0].Files {
		paths = append(paths, f.Path)
	}
	if !slices.Equal(paths, []string{"data.json", "index.html"}) {
		t.Errorf("v2 files = %v", paths)
	}
	if msg := fails(t, cs, "upload_chunk", map[string]any{"upload_id": up.UploadID, "path": "data.json", "offset": 7, "content": "x"}); !strings.HasPrefix(msg, "upload_not_found: ") {
		t.Errorf("chunk after publish = %q", msg)
	}
}

func TestDiscardUpload(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, member)
	var ids []string
	for range upload.DefaultMaxOpenPerOwner {
		up, _ := ok[upload.View](t, cs, "begin_upload", map[string]any{})
		ids = append(ids, up.UploadID)
	}
	msg := fails(t, cs, "begin_upload", map[string]any{})
	if !strings.HasPrefix(msg, "too_many_uploads: ") || !strings.Contains(msg, "discard_upload") {
		t.Fatalf("begin_upload over the limit = %q", msg)
	}
	ok[upload.ChunkResult](t, cs, "upload_chunk", map[string]any{"upload_id": ids[0], "path": "a.txt", "offset": 0, "content": "x"})
	done, res := ok[wire.OK](t, cs, "discard_upload", map[string]any{"upload_id": ids[0]})
	if !done.OK || !strings.Contains(firstLine(res), ids[0]) {
		t.Errorf("discard = %+v, %q", done, firstLine(res))
	}
	if msg := fails(t, cs, "upload_chunk", map[string]any{"upload_id": ids[0], "path": "a.txt", "offset": 1, "content": "y"}); !strings.HasPrefix(msg, "upload_not_found: ") {
		t.Errorf("chunk after discard = %q", msg)
	}
	if msg := fails(t, cs, "discard_upload", map[string]any{"upload_id": ids[0]}); !strings.HasPrefix(msg, "upload_not_found: ") {
		t.Errorf("second discard = %q", msg)
	}
	if up, _ := ok[upload.View](t, cs, "begin_upload", map[string]any{}); up.UploadID == "" {
		t.Errorf("begin_upload after a discard failed")
	}
	if msg := fails(t, cs, "discard_upload", map[string]any{"upload_id": "missing"}); !strings.HasPrefix(msg, "upload_not_found: ") {
		t.Errorf("discard of an unknown upload = %q", msg)
	}
	if offered(t, e.connect(t, readOnly), "discard_upload") {
		t.Errorf("discard_upload is offered to a reader")
	}
}

func TestBeginUploadArchive(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, member)
	sum := sha256.Sum256([]byte("archive"))
	digest := hex.EncodeToString(sum[:])
	up, res := ok[upload.View](t, cs, "begin_upload", map[string]any{"archive_sha256": digest, "archive_bytes": 7})
	prefix := "https://api.art.test/v1/uploads/" + up.UploadID + "/archive?token="
	if !strings.HasPrefix(up.ArchiveURL, prefix) || len(up.ArchiveURL) != len(prefix)+43 {
		t.Fatalf("archive_url = %q, want %s<43 characters>", up.ArchiveURL, prefix)
	}
	if line := firstLine(res); !strings.Contains(line, "curl --fail-with-body -T") || !strings.Contains(line, up.ArchiveURL) {
		t.Errorf("summary = %q", line)
	}
	for name, args := range map[string]map[string]any{
		"size alone": {"archive_bytes": 7},
		"bad digest": {"archive_sha256": "abc", "archive_bytes": 7},
	} {
		if msg := fails(t, cs, "begin_upload", args); !strings.HasPrefix(msg, "invalid_argument: ") {
			t.Errorf("%s: %q", name, msg)
		}
	}
	msg := fails(t, cs, "begin_upload", map[string]any{"archive_sha256": digest, "archive_bytes": artifact.DefaultMaxVersionBytes + 1})
	if !strings.HasPrefix(msg, "too_large: ") {
		t.Errorf("over the limit: %q", msg)
	}
}

func TestMarkStaleWithoutDeleteScope(t *testing.T) {
	e := newEnv(t)
	rw := []string{auth.ScopeRead, auth.ScopeWrite}
	alice := e.connect(t, member)
	carol := e.connect(t, auth.Principal{Handle: "carol", Scopes: rw, Source: auth.SourceAPIKey})
	aliceCI := e.connect(t, auth.Principal{Handle: "alice", Scopes: rw, Source: auth.SourceAPIKey})
	page := []map[string]any{{"path": "index.html", "content": "<h1>x</h1>"}}
	ok[mcpserver.WriteResult](t, alice, "create_artifact", map[string]any{"slug": "demo", "name": "Demo", "description": "A page.", "files": page})
	ok[mcpserver.WriteResult](t, carol, "create_artifact", map[string]any{"slug": "preview", "name": "Preview", "description": "A page.", "files": page})

	msg := fails(t, carol, "mark_stale", map[string]any{"slug": "demo", "grace": "72h"})
	if !strings.Contains(msg, "forbidden") || !strings.Contains(msg, "artifacts:delete") {
		t.Errorf("mark_stale of another member's artifact = %q", msg)
	}
	ok[artifact.StaleResult](t, carol, "mark_stale", map[string]any{"slug": "preview", "grace": "72h"})
	ok[artifact.StaleResult](t, aliceCI, "mark_stale", map[string]any{"slug": "demo", "grace": "72h"})
}
