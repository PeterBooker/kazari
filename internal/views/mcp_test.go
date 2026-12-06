package views_test

import (
	"encoding/json"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/gate"
	"github.com/PeterBooker/kazari/internal/mcpserver"
	"github.com/PeterBooker/kazari/internal/upload"
	"github.com/PeterBooker/kazari/internal/views"
)

// connect opens an MCP session for p to the server with the surface's tools, as Kazari serves them.
func (s *surface) connect(p auth.Principal) *mcp.ClientSession {
	s.t.Helper()
	deps := mcpserver.Deps{
		Artifacts: s.arts, ShareLinks: artifact.NewShareLinks(s.arts), Logger: slog.New(slog.DiscardHandler),
		Uploads: upload.New(s.db, upload.Options{Dir: filepath.Join(s.t.TempDir(), "uploads")}),
		Links:   artifact.Links{URL: func(sub string) string { return "https://" + sub + ".art.test/" }},
		Tools:   s.tools,
	}
	st, ct := mcp.NewInMemoryTransports()
	ss, err := mcpserver.NewServer(deps, mcpserver.Options{BaseDomain: "art.test"}, p).Connect(s.ctx, st, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "v0"}, nil).Connect(s.ctx, ct, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { cs.Close() })
	return cs
}

// getViews calls get_views and returns its digest, or the error text of a failed call.
func getViews(t *testing.T, cs *mcp.ClientSession, args map[string]any) (views.Digest, string) {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_views", Arguments: args})
	if err != nil {
		t.Fatalf("get_views %v: %v", args, err)
	}
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}
	if res.IsError {
		return views.Digest{}, strings.Join(parts, "\n")
	}
	var d views.Digest
	if err := json.Unmarshal([]byte(parts[len(parts)-1]), &d); err != nil {
		t.Fatalf("get_views %v: decode %q: %v", args, parts[len(parts)-1], err)
	}
	return d, ""
}

var (
	alice    = auth.Principal{Handle: "alice", Scopes: auth.MemberScopes, Source: auth.SourceAPIKey}
	theAdmin = auth.Principal{Handle: "boss", Admin: true, Scopes: auth.AllScopes, Source: auth.SourceAPIKey}
)

func TestGetViews(t *testing.T) {
	s := newSurface(t, &views.Config{Enabled: true, Readers: true})
	s.member("bob")
	s.admin("boss")
	s.create("alice", "demo")
	s.create("bob", "bobs")
	s.view("demo", gate.Access{Via: gate.ViaMember, Handle: "bob"}, "192.0.2.1")
	s.view("demo", gate.Access{Via: gate.ViaPublic}, "192.0.2.2")
	s.view("bobs", gate.Access{Via: gate.ViaPublic}, "192.0.2.2")
	s.flush()

	cs := s.connect(alice)
	mine, msg := getViews(t, cs, map[string]any{})
	if msg != "" || mine.Scope != views.ScopeMine || mine.Totals.Views != 2 || len(mine.Top) != 1 || mine.Top[0].Slug != "demo" ||
		mine.Busiest == nil || mine.Busiest.Views != 2 || mine.RecentShare != 100 || mine.Previous == nil {
		t.Errorf("get_views as alice = %+v %q; want her page, 2 views, all of them today and in the last 7 days, and the days before", mine, msg)
	}
	page, msg := getViews(t, cs, map[string]any{"slug": "demo", "days": 7})
	if msg != "" || page.Slug != "demo" || page.Totals.Views != 2 || len(page.Files) != 1 || len(page.Versions) != 1 || page.Readers != nil {
		t.Errorf("get_views demo as its owner = %+v %q; want 2 views of index.html in version 1 and no readers", page, msg)
	}
	if _, msg := getViews(t, cs, map[string]any{"scope": "instance"}); !strings.HasPrefix(msg, "forbidden") {
		t.Errorf("get_views of the instance as a member = %q, want forbidden", msg)
	}
	if _, msg := getViews(t, cs, map[string]any{"slug": "bobs"}); !strings.HasPrefix(msg, "forbidden") {
		t.Errorf("get_views of another's page = %q, want forbidden", msg)
	}
	if _, msg := getViews(t, cs, map[string]any{"slug": "demo", "scope": "instance"}); !strings.HasPrefix(msg, "invalid_argument") {
		t.Errorf("get_views with a slug and a scope = %q, want invalid_argument", msg)
	}

	admin := s.connect(theAdmin)
	all, msg := getViews(t, admin, map[string]any{"scope": "instance"})
	if msg != "" || all.Totals.Views != 3 || all.InstanceVisitors == nil || *all.InstanceVisitors != 2 {
		t.Errorf("get_views of the instance as an admin = %+v %q; want 3 views by 2 visitors of the instance", all, msg)
	}
	withReaders, msg := getViews(t, admin, map[string]any{"slug": "demo"})
	if msg != "" || len(withReaders.Readers) != 1 || withReaders.Readers[0].Handle != "bob" {
		t.Errorf("get_views demo as an admin = %+v %q; want bob among its readers", withReaders, msg)
	}
}

// The tool is a read: it is offered to a key that can read, and not with analytics off.
func TestGetViewsOffered(t *testing.T) {
	for _, tt := range []struct {
		name string
		cfg  *views.Config
		p    auth.Principal
		want bool
	}{
		{"a reader", &views.Config{Enabled: true}, auth.Principal{Handle: "alice", Scopes: []string{auth.ScopeRead}, Source: auth.SourceAPIKey}, true},
		{"a writer without read", &views.Config{Enabled: true}, auth.Principal{Handle: "alice", Scopes: []string{auth.ScopeWrite}, Source: auth.SourceAPIKey}, false},
		{"analytics off", nil, alice, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newSurface(t, tt.cfg)
			res, err := s.connect(tt.p).ListTools(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(res.Tools, func(tool *mcp.Tool) bool { return tool.Name == "get_views" })
			if (i >= 0) != tt.want {
				t.Fatalf("get_views offered %v, want %v", i >= 0, tt.want)
			}
			if i >= 0 {
				if a := res.Tools[i].Annotations; a == nil || !a.ReadOnlyHint || !a.IdempotentHint {
					t.Errorf("get_views annotations = %+v, want read-only and idempotent", a)
				}
			}
		})
	}
}
