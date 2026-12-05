package review_test

import (
	"bufio"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/blob"
	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/httpx"
	"github.com/PeterBooker/kazari/internal/mcpserver"
	"github.com/PeterBooker/kazari/internal/mcpx"
	"github.com/PeterBooker/kazari/internal/present"
	"github.com/PeterBooker/kazari/internal/review"
	"github.com/PeterBooker/kazari/internal/upload"
)

var (
	member   = auth.Principal{Handle: "alice", Scopes: auth.MemberScopes, Source: auth.SourceAPIKey}
	readOnly = auth.Principal{Handle: "alice", Scopes: []string{auth.ScopeRead}, Source: auth.SourceAPIKey}
)

// mcpEnv serves review's tools beside the MCP server's own, as Kazari does.
type mcpEnv struct {
	ctx   context.Context
	deps  mcpserver.Deps
	opts  mcpserver.Options
	db    *db.DB
	blobs *blob.FS
}

func newMCP(t testing.TB) *mcpEnv {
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
	var comments *review.Service
	arts, err := artifact.New(db, blobs, artifact.NoQuotas{}, nil, artifact.Options{Review: true,
		OnVersion: func(ctx context.Context, slug string, version int) {
			if err := comments.Track(ctx, slug, version); err != nil {
				t.Errorf("Track(%s, %d): %v", slug, version, err)
			}
		}})
	if err != nil {
		t.Fatal(err)
	}
	comments = review.New(db, arts, nil, review.Options{Config: review.Config{Enabled: true}})
	e := &mcpEnv{
		ctx:   ctx,
		db:    db,
		blobs: blobs,
		deps: mcpserver.Deps{
			Artifacts:  arts,
			ShareLinks: artifact.NewShareLinks(arts),
			Uploads:    upload.New(db, upload.Options{Dir: filepath.Join(dir, "uploads"), MaxChunkBytes: 1 << 20}),
			Logger:     slog.New(slog.DiscardHandler),
			Links:      present.Links{URL: func(sub string) string { return "https://" + sub + ".art.test/" }},
		},
		opts: mcpserver.Options{BaseDomain: "art.test", APIBaseURL: "https://api.art.test/v1"},
	}
	e.withReview(comments)
	return e
}

// withReview wires svc as the app does: its tools beside the server's, and its hooks on the artifact tools.
func (e *mcpEnv) withReview(svc *review.Service) {
	e.deps.Tools = &mcpx.Registry{}
	review.Register(review.Deps{Service: svc}, &httpx.Registry{}, e.deps.Tools)
	e.deps.Comments = review.MCPHooks{Service: svc}
	e.opts.Review = svc.Enabled()
}

// reviewOff is the review of an instance that keeps no comments.
func (e *mcpEnv) reviewOff() {
	e.withReview(review.New(e.db, e.deps.Artifacts, nil, review.Options{}))
}

func (e *mcpEnv) connect(t testing.TB, p auth.Principal) *mcp.ClientSession {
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

const meta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28",` +
	`"io.modelcontextprotocol/clientInfo":{"name":"test","version":"v0"},` +
	`"io.modelcontextprotocol/clientCapabilities":{}}`

// postRPC returns the status and JSON-RPC message, from the body or its first SSE event.
func postRPC(t *testing.T, url string, headers map[string]string, body string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer t")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var msg map[string]any
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if data, ok := strings.CutPrefix(line, "data: "); ok {
			line = data
		}
		if strings.HasPrefix(line, "{") {
			if err := json.Unmarshal([]byte(line), &msg); err != nil {
				t.Fatalf("decode %s: %v", line, err)
			}
			break
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("read the response: %v", err)
	}
	return resp.StatusCode, msg
}
