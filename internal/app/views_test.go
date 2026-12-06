package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/PeterBooker/kazari/internal/apiclient"
	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/user"
	"github.com/PeterBooker/kazari/internal/views"
)

func open(t *testing.T, addr, url string, edit func(r *http.Request)) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Sec-Fetch-Dest", "document")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("User-Agent", "Mozilla/5.0 Firefox/140.0")
	if edit != nil {
		edit(req)
	}
	resp, err := client(addr).Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status %d", url, resp.StatusCode)
	}
}

func publishPage(t *testing.T, ctx context.Context, addr, slug string) *apiclient.Client {
	t.Helper()
	admin := apiclient.New("http://admin.localhost", adminToken, apiclient.Options{HTTP: client(addr)})
	alice := member(t, ctx, admin, addr, "alice")
	if _, err := alice.Create(ctx, artifact.CreateBody{Slug: slug, Files: []artifact.FileBody{
		{Path: "index.html", Content: "<h1>page</h1>"},
		{Path: "app.js", Content: "1"},
	}}); err != nil {
		t.Fatal(err)
	}
	return admin
}

func TestViewsCounted(t *testing.T) {
	in := start(t, testConfig(t))
	ctx := t.Context()
	addr := in.app.Addrs().HTTP
	admin := publishPage(t, ctx, addr, "demo")

	open(t, addr, "http://demo.localhost/", nil)
	open(t, addr, "http://demo--v1.localhost/", nil)
	open(t, addr, "http://demo.localhost/app.js", func(r *http.Request) { r.Header.Set("Sec-Fetch-Dest", "script") })
	open(t, addr, "http://demo.localhost/", func(r *http.Request) { r.Header.Set("Sec-Purpose", "prefetch") })
	open(t, addr, "http://demo.localhost/", func(r *http.Request) { r.Header.Set("User-Agent", "Slackbot-LinkExpanding 1.0") })
	if err := in.app.Scheduler().Trigger(ctx, "views-flush"); err != nil {
		t.Fatalf("trigger views-flush: %v", err)
	}

	got, err := views.Client{Client: admin}.Report(ctx, "demo", 1)
	if err != nil {
		t.Fatalf("ArtifactViews(demo): %v", err)
	}
	if want := (views.Totals{Views: 2, Visitors: 1}); got.Totals != want {
		t.Errorf("ArtifactViews(demo).Totals = %+v, want %+v", got.Totals, want)
	}
}

func TestViewsFlushedAtShutdown(t *testing.T) {
	cfg := testConfig(t)
	in := start(t, cfg)
	ctx := t.Context()
	addr := in.app.Addrs().HTTP
	publishPage(t, ctx, addr, "demo")
	open(t, addr, "http://demo.localhost/", nil)

	in.stop()
	select {
	case err := <-in.done:
		in.done <- err
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return after cancel")
	}

	db, err := db.Open(ctx, cfg.DBPath(), db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rep, err := views.New(db, anyPage{}, views.Options{Now: in.clock.Now}).Report(ctx, artifact.System, "demo", 1)
	if err != nil {
		t.Fatalf("Report(demo): %v", err)
	}
	if rep.Totals.Views != 1 {
		t.Errorf("views of demo after shutdown = %d, want 1", rep.Totals.Views)
	}
}

// anyPage lets the system read any page's views, with no artifact service.
type anyPage struct{}

func (anyPage) Get(context.Context, artifact.Actor, string) (*artifact.Artifact, []artifact.Version, error) {
	return &artifact.Artifact{}, nil, nil
}

func TestViewsOff(t *testing.T) {
	cfg := testConfig(t)
	cfg.Analytics.Enabled = false
	in := start(t, cfg)
	ctx := t.Context()
	addr := in.app.Addrs().HTTP
	admin := publishPage(t, ctx, addr, "demo")
	open(t, addr, "http://demo.localhost/", nil)
	if err := in.app.Scheduler().Trigger(ctx, "views-flush"); err == nil {
		t.Error("views-flush ran with analytics off")
	}
	if _, err := (views.Client{Client: admin}).Summary(ctx, views.ScopeInstance, 1); err == nil {
		t.Error("ViewSummary with analytics off succeeded")
	}
}

// A member's key sees the views of their own pages alone, through the API and MCP.
func TestViewsOfOwnPages(t *testing.T) {
	in := start(t, testConfig(t))
	ctx := t.Context()
	addr := in.app.Addrs().HTTP
	admin := publishPage(t, ctx, addr, "demo")
	if _, err := admin.CreateUser(ctx, user.CreateBody{Handle: "bob"}); err != nil {
		t.Fatal(err)
	}
	issued, err := admin.IssueKey(ctx, "bob", user.IssueKeyBody{Label: "test"})
	if err != nil {
		t.Fatal(err)
	}
	bob := apiclient.New("http://api.localhost", issued.Key, apiclient.Options{HTTP: client(addr)})
	if _, err := bob.Create(ctx, artifact.CreateBody{Slug: "bobs", Files: []artifact.FileBody{{Path: "index.html", Content: "<h1>bob</h1>"}}}); err != nil {
		t.Fatal(err)
	}
	open(t, addr, "http://demo.localhost/", nil)
	open(t, addr, "http://bobs.localhost/", nil)
	open(t, addr, "http://bobs.localhost/", func(r *http.Request) { r.Header.Set("User-Agent", "Mozilla/5.0 Chrome/140.0") })
	if err := in.app.Scheduler().Trigger(ctx, "views-flush"); err != nil {
		t.Fatalf("trigger views-flush: %v", err)
	}

	sum, err := views.Client{Client: bob}.Summary(ctx, views.ScopeMine, 0)
	if err != nil {
		t.Fatalf("Summary(mine) as bob: %v", err)
	}
	if sum.Totals.Views != 2 || len(sum.Top) != 1 || sum.Top[0].Slug != "bobs" {
		t.Errorf("Summary(mine) as bob = %d views, top %+v; want 2 views of bobs alone", sum.Totals.Views, sum.Top)
	}
	if _, err := (views.Client{Client: bob}).Report(ctx, "demo", 0); !apiclient.IsCode(err, errcode.Forbidden) {
		t.Errorf("Report(demo) as bob = %v, want forbidden", err)
	}
	if _, err := (views.Client{Client: bob}).Summary(ctx, views.ScopeInstance, 0); !apiclient.IsCode(err, errcode.Forbidden) {
		t.Errorf("Summary(instance) as bob = %v, want forbidden", err)
	}
	list, err := bob.List(ctx, apiclient.ListParams{Mine: "any"})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range list.Items {
		if want := map[string]int64{"bobs": 2}[a.Slug]; a.Views30d != want {
			t.Errorf("views_30d of %s as bob = %d, want %d", a.Slug, a.Views30d, want)
		}
	}

	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "v0"}, nil).Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             "http://mcp.localhost/",
		HTTPClient:           &http.Client{Transport: bearer{issued.Key, pinnedTransport(addr)}},
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
	}, nil)
	if err != nil {
		t.Fatalf("mcp connect: %v", err)
	}
	defer cs.Close()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_views", Arguments: map[string]any{}})
	if err != nil || res.IsError {
		t.Fatalf("get_views as bob: %v %+v", err, res)
	}
	var d views.Digest
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatalf("get_views as bob: %v", err)
	}
	if d.Totals.Views != 2 || len(d.Top) != 1 || d.Top[0].Slug != "bobs" {
		t.Errorf("get_views as bob = %+v, want 2 views of bobs alone", d)
	}
	if res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_views", Arguments: map[string]any{"slug": "demo"}}); err != nil || !res.IsError {
		t.Errorf("get_views of demo as bob = %v %+v, want an error", err, res)
	}
}
