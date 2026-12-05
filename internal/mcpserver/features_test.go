package mcpserver_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/mcpserver"
	"github.com/PeterBooker/kazari/internal/textedit"
	"github.com/PeterBooker/kazari/internal/wire"
)

func (e *env) connectWith(t *testing.T, p auth.Principal, opts *mcp.ClientOptions) *mcp.ClientSession {
	t.Helper()
	st, ct := mcp.NewInMemoryTransports()
	ss, err := mcpserver.NewServer(e.deps, e.opts, p).Connect(e.ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "v0"}, opts)
	if err := mcp.AddSendingCustomMethod[*skillsGetParams, *skillsGetResult](c, "skills/get"); err != nil {
		t.Fatal(err)
	}
	if err := mcp.AddSendingCustomMethod[*skillsListParams, *skillsListResult](c, "skills/list"); err != nil {
		t.Fatal(err)
	}
	cs, err := c.Connect(e.ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

const editPage = "<html>\n  <body>\n    <h1>Q3</h1>\n    <p>Up.</p>\n  </body>\n</html>\n"

func TestEditFile(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, member)
	ok[mcpserver.WriteResult](t, cs, "create_artifact", map[string]any{"slug": "demo", "name": "Demo", "description": "d",
		"files": []map[string]any{{"path": "index.html", "content": editPage}, {"path": "app.js", "content": "run()"}}})

	rf, res := ok[mcpserver.ReadFileResult](t, cs, "read_file", map[string]any{"slug": "demo", "path": "index.html", "anchors": true})
	if !rf.Anchored || rf.Version != 1 || rf.LatestVersion != 1 || readBody(res) != textedit.AnchorLines(editPage) ||
		rf.Content != readBody(res) || firstLine(res) != "index.html, version 1 (the latest), 6 lines" {
		t.Fatalf("read_file anchors = %+v %q", rf, text(res))
	}

	out, res := ok[mcpserver.EditFileResult](t, cs, "edit_file", map[string]any{"slug": "demo", "path": "index.html", "expected_version": 1,
		"edits": []map[string]any{{"old_text": "<h1>Q3</h1>", "new_text": "<h1>Q4</h1>"}}})
	if out.Version != 2 || out.Edits[0].Match != textedit.MatchExact ||
		firstLine(res) != "Published https://demo.art.test/ (version 2): edited index.html; edit 1 lines 3-3 (exact)." {
		t.Fatalf("edit_file = %+v %q", out, firstLine(res))
	}

	out, res = ok[mcpserver.EditFileResult](t, cs, "edit_file", map[string]any{"slug": "demo", "path": "index.html",
		"edits": []map[string]any{{"old_text": "<h1>Q4</h1>\n<p>Up.</p>", "new_text": "<h1>Q4</h1>\n<p>Up 4%.</p>\n<p>Costs flat.</p>"}}})
	if !strings.Contains(firstLine(res), "lines 3-5 (indentation)") {
		t.Errorf("fuzzy edit summary = %q", firstLine(res))
	}
	if !strings.Contains(out.Edits[0].Excerpt, "|    <p>Costs flat.</p>") {
		t.Errorf("excerpt = %q", out.Edits[0].Excerpt)
	}

	var start string
	for l := range strings.SplitSeq(out.Edits[0].Excerpt, "\n") {
		if strings.HasPrefix(l, "5:") {
			start, _, _ = strings.Cut(l, "|")
		}
	}
	out, _ = ok[mcpserver.EditFileResult](t, cs, "edit_file", map[string]any{"slug": "demo", "path": "index.html", "expected_version": 3,
		"edits": []map[string]any{{"old_text": "", "start": start, "new_text": ""}}})
	if out.Version != 4 || out.Edits[0].Match != textedit.MatchAnchor || out.Edits[0].EndLine != 4 {
		t.Errorf("anchor edit = %+v", out)
	}
	rf, res = ok[mcpserver.ReadFileResult](t, cs, "read_file", map[string]any{"slug": "demo", "path": "index.html"})
	if want := "<html>\n  <body>\n    <h1>Q4</h1>\n    <p>Up 4%.</p>\n  </body>\n</html>\n"; readBody(res) != want || rf.Anchored {
		t.Errorf("index.html = %q", readBody(res))
	}

	msg := fails(t, cs, "edit_file", map[string]any{"slug": "demo", "path": "index.html", "expected_version": 1,
		"edits": []map[string]any{{"old_text": "Q4", "new_text": "Q1"}}})
	if !strings.HasPrefix(msg, "version_conflict: latest version is 4, expected 1; every edit still applies to version 4 as sent: "+
		"resend the same edits with expected_version 4\nNext step: If the message says every edit still applies") {
		t.Errorf("stale edit = %q", msg)
	}
	msg = fails(t, cs, "edit_file", map[string]any{"slug": "demo", "path": "index.html",
		"edits": []map[string]any{{"start": start, "new_text": "x"}}})
	if !strings.HasPrefix(msg, "anchor_mismatch: edit 1: anchor") || !strings.Contains(msg, "Next step: The file changed") {
		t.Errorf("stale anchor = %q", msg)
	}
	if msg := fails(t, cs, "edit_file", map[string]any{"slug": "demo", "path": "index.html",
		"edits": []map[string]any{{"old_text": "Q4", "start": start, "new_text": "x"}}}); !strings.HasPrefix(msg, "invalid_argument: ") ||
		!strings.Contains(msg, "each edit needs one of old_text, start, after or before") {
		t.Errorf("edit with both kinds = %q", msg)
	}

	tools, err := cs.ListTools(e.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name != "edit_file" {
			continue
		}
		js, _ := json.Marshal(tool.InputSchema)
		if !strings.Contains(string(js), `"oneOf":[{"properties":{"old_text":{"minLength":1,"type":"string"}},"required":["old_text"]}`) {
			t.Errorf("edit_file schema = %s", js)
		}
		if !strings.Contains(tool.Description, "anchor_mismatch") || !strings.Contains(tool.Description, "100") {
			t.Errorf("edit_file description lacks the anchor rules: %s", tool.Description)
		}
	}
}

type skillsListParams struct {
	mcp.ParamsBase
}

type skillsListResult struct {
	mcp.ResultBase
	ResultType string       `json:"resultType"`
	TTLMs      int          `json:"ttlMs"`
	CacheScope string       `json:"cacheScope"`
	Skills     []skillEntry `json:"skills"`
}

type skillsGetParams struct {
	mcp.ParamsBase
	URI string `json:"uri"`
}

type skillsGetResult struct {
	mcp.ResultBase
	ResultType string     `json:"resultType"`
	TTLMs      *int       `json:"ttlMs"`
	CacheScope string     `json:"cacheScope"`
	Skill      skillEntry `json:"skill"`
}

type skillEntry struct {
	URI         string            `json:"uri"`
	Frontmatter map[string]string `json:"frontmatter"`
	Resources   []struct {
		URI    string `json:"uri"`
		Digest string `json:"digest"`
		Size   int    `json:"size"`
	} `json:"resources"`
}

func TestSkill(t *testing.T) {
	e := newEnv(t)
	e.opts.MCPURL = "https://mcp.art.test/"
	cs := e.connectWith(t, member, nil)

	if _, ok := cs.InitializeResult().Capabilities.Extensions["io.modelcontextprotocol/skills"]; !ok {
		t.Errorf("skills extension not declared: %+v", cs.InitializeResult().Capabilities)
	}
	if !strings.Contains(cs.InitializeResult().Instructions, "skill://kazari/SKILL.md") {
		t.Errorf("instructions do not point to the skill")
	}

	rr, err := cs.ReadResource(e.ctx, &mcp.ReadResourceParams{URI: "skill://kazari/SKILL.md"})
	if err != nil {
		t.Fatal(err)
	}
	md := rr.Contents[0].Text
	if rr.Contents[0].MIMEType != "text/markdown" || md != mcpserver.Skill(e.deps.Links, e.opts, e.deps.Tools) {
		t.Fatalf("skill resource differs from mcpserver.Skill")
	}
	for _, s := range []string{"---\nname: kazari\ndescription: \"Publish, edit and retire", "\n---\n\n# Kazari\n", "art.test", "edit_file",
		"anchors: true", "https://cdn.jsdelivr.net", "25 MiB", "claude mcp add --transport http kazari https://mcp.art.test/",
		"| `version_conflict` | If the message says every edit still applies"} {
		if !strings.Contains(md, s) {
			t.Errorf("skill lacks %q", s)
		}
	}

	list, err := mcp.CallCustomMethod[*skillsListParams, *skillsListResult](e.ctx, cs, "skills/list", &skillsListParams{})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(md))
	if len(list.Skills) != 1 || list.ResultType != "complete" || list.TTLMs != 300000 || list.CacheScope != "private" {
		t.Fatalf("skills/list = %+v", list)
	}
	s := list.Skills[0]
	if s.URI != "skill://kazari/SKILL.md" || s.Frontmatter["name"] != "kazari" || !strings.HasPrefix(s.Frontmatter["description"], "Publish") ||
		len(s.Resources) != 1 || s.Resources[0].Digest != "sha256:"+hex.EncodeToString(sum[:]) || s.Resources[0].Size != len(md) {
		t.Errorf("skills/list entry = %+v", s)
	}
	got, err := mcp.CallCustomMethod[*skillsGetParams, *skillsGetResult](e.ctx, cs, "skills/get", &skillsGetParams{URI: s.URI})
	if err != nil {
		t.Fatalf("skills/get: %v", err)
	}
	if got.Skill.Resources[0].Digest != s.Resources[0].Digest || got.ResultType != "complete" {
		t.Errorf("skills/get = %+v", got)
	}
	// The extension requires the cache fields on skills/get as on skills/list.
	if got.TTLMs == nil || *got.TTLMs != list.TTLMs || got.CacheScope != list.CacheScope {
		t.Errorf("skills/get ttlMs, cacheScope = %v, %q; want %d, %q", got.TTLMs, got.CacheScope, list.TTLMs, list.CacheScope)
	}
	_, err = mcp.CallCustomMethod[*skillsGetParams, *skillsGetResult](e.ctx, cs, "skills/get", &skillsGetParams{URI: "skill://other/SKILL.md"})
	var werr *jsonrpc.Error
	if !errors.As(err, &werr) || werr.Code != jsonrpc.CodeInvalidParams {
		t.Errorf("skills/get of an unknown skill: err = %v", err)
	}

	res := call(t, cs, "get_guide", map[string]any{})
	if res.IsError || text(res) != md || res.StructuredContent != nil {
		t.Errorf("get_guide = %q, structured %v", text(res), res.StructuredContent)
	}
}

func TestPreview(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, member)
	tools, err := cs.ListTools(e.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	linked := map[string]bool{}
	for _, tool := range tools.Tools {
		if ui, ok := tool.Meta["ui"].(map[string]any); ok && ui["resourceUri"] == "ui://kazari/preview.html" {
			linked[tool.Name] = true
		}
	}
	for _, name := range []string{"create_artifact", "import_page", "update_artifact", "edit_file", "publish_version"} {
		if !linked[name] {
			t.Errorf("%s is not linked to the preview", name)
		}
	}
	if len(linked) != 5 {
		t.Errorf("tools linked to the preview = %v", linked)
	}

	read := func(cs *mcp.ClientSession) (*mcp.ResourceContents, map[string]any) {
		t.Helper()
		rr, err := cs.ReadResource(e.ctx, &mcp.ReadResourceParams{URI: "ui://kazari/preview.html"})
		if err != nil {
			t.Fatal(err)
		}
		c := rr.Contents[0]
		ui, _ := c.Meta["ui"].(map[string]any)
		return c, ui
	}
	c, ui := read(cs)
	if c.MIMEType != "text/html;profile=mcp-app" || !strings.Contains(c.Text, `"embed":false`) ||
		!strings.Contains(c.Text, `"versionURL":"https://{slug}--v{version}.art.test/"`) || ui["prefersBorder"] != true || ui["csp"] != nil {
		t.Errorf("preview with frame-ancestors 'none' = %s %v", c.MIMEType, ui)
	}
	if strings.Contains(c.Text, "KAZARI_CONFIG") {
		t.Errorf("preview config placeholder not replaced")
	}

	e.opts.CSP = "default-src 'self'; frame-ancestors https://*.example-host.test"
	c, ui = read(e.connect(t, member))
	frames, _ := json.Marshal(ui["csp"])
	if !strings.Contains(c.Text, `"embed":true`) || string(frames) != `{"frameDomains":["https://*.art.test"]}` {
		t.Errorf("preview with framing allowed: csp %s", frames)
	}
}

func TestHardDeleteConfirmation(t *testing.T) {
	e := newEnv(t)
	answer := map[string]any{}
	asked := 0
	cs := e.connectWith(t, member, &mcp.ClientOptions{
		ElicitationHandler: func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			asked++
			if !strings.Contains(req.Params.Message, `"demo"`) {
				t.Errorf("question = %q", req.Params.Message)
			}
			if answer["action"] != "accept" {
				return &mcp.ElicitResult{Action: answer["action"].(string)}, nil
			}
			return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": answer["confirm"]}}, nil
		},
	})
	create := func(cs *mcp.ClientSession) {
		ok[mcpserver.WriteResult](t, cs, "create_artifact", map[string]any{"slug": "demo", "name": "Demo", "description": "d",
			"files": []map[string]any{{"path": "index.html", "content": "x"}}})
	}
	create(cs)

	for _, a := range []map[string]any{{"action": "decline"}, {"action": "accept", "confirm": false}} {
		answer = a
		out, res := ok[wire.OK](t, cs, "delete_artifact", map[string]any{"slug": "demo", "hard": true})
		if out.OK || !strings.HasPrefix(firstLine(res), "Not purged") {
			t.Errorf("%v: delete = %+v %q", a, out, firstLine(res))
		}
	}
	ok[artifact.Detail](t, cs, "get_artifact", map[string]any{"slug": "demo"})

	before := asked
	answer = map[string]any{"action": "accept", "confirm": true}
	if out, _ := ok[wire.OK](t, cs, "delete_artifact", map[string]any{"slug": "demo"}); !out.OK || asked != before {
		t.Errorf("soft delete = %+v, asked %d times", out, asked-before)
	}
	out, res := ok[wire.OK](t, cs, "delete_artifact", map[string]any{"slug": "demo", "hard": true})
	if !out.OK || firstLine(res) != "Purged demo permanently." || asked != before+1 {
		t.Errorf("confirmed purge = %+v %q, asked %d", out, firstLine(res), asked-before)
	}

	plain := e.connect(t, member)
	ok[mcpserver.WriteResult](t, plain, "create_artifact", map[string]any{"slug": "other", "name": "x", "description": "x",
		"files": []map[string]any{{"path": "index.html", "content": "x"}}})
	if out, _ := ok[wire.OK](t, plain, "delete_artifact", map[string]any{"slug": "other", "hard": true}); !out.OK {
		t.Errorf("purge without elicitation = %+v", out)
	}
}

func TestTextsUsePublicLinks(t *testing.T) {
	e := newEnv(t)
	e.deps.Links.URL = func(sub string) string { return "http://" + sub + ".localhost:8080/" }
	e.opts.BaseDomain = "localhost"
	e.opts.CSP = ""
	cs := e.connect(t, member)
	if in := cs.InitializeResult().Instructions; !strings.Contains(in, "http://<slug>.localhost:8080/") {
		t.Errorf("instructions = %q", in)
	}
	if md := mcpserver.Skill(e.deps.Links, e.opts, e.deps.Tools); !strings.Contains(md, "http://<slug>--v<N>.localhost:8080/") {
		t.Errorf("skill lacks the development URL shape")
	}
	rr, err := cs.ReadResource(e.ctx, &mcp.ReadResourceParams{URI: "ui://kazari/preview.html"})
	if err != nil {
		t.Fatal(err)
	}
	c := rr.Contents[0]
	frames, _ := json.Marshal(c.Meta["ui"].(map[string]any)["csp"])
	if !strings.Contains(c.Text, `"versionURL":"http://{slug}--v{version}.localhost:8080/"`) ||
		string(frames) != `{"frameDomains":["http://*.localhost:8080"]}` {
		t.Errorf("preview versionURL or frames wrong: %s", frames)
	}
}

// TestReadFileWindowDoesNotBufferTheFile counts every allocated byte, so even a brief whole-file buffer shows.
func TestReadFileWindowDoesNotBufferTheFile(t *testing.T) {
	const fileBytes, budget = 4 << 20, 1 << 20
	e := newEnv(t)
	cs := e.connect(t, member)
	var sb strings.Builder
	for sb.Len() < fileBytes {
		fmt.Fprintf(&sb, "<p>%s</p>\n", strings.Repeat("x", 90))
	}
	big := sb.String()
	ok[mcpserver.WriteResult](t, cs, "create_artifact", map[string]any{"slug": "demo", "name": "Demo", "description": "d",
		"files": []map[string]any{{"path": "index.html", "content": big}}})

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	rf, _ := ok[mcpserver.ReadFileResult](t, cs, "read_file", map[string]any{"slug": "demo", "path": "index.html",
		"start_line": 2, "end_line": 2})
	runtime.ReadMemStats(&after)
	if want := strings.Count(big, "\n"); rf.TotalLines != want || rf.Content != big[:strings.IndexByte(big, '\n')] {
		t.Errorf("window = %d of %d lines, %q", rf.EndLine, rf.TotalLines, rf.Content)
	}
	if n := after.TotalAlloc - before.TotalAlloc; n > budget {
		t.Errorf("a one-line window of a %d byte file allocated %d bytes, want at most %d", fileBytes, n, budget)
	}
}

// TestReadFileWindowEdges splits multi-byte characters and invalid bytes across every read.
func TestReadFileWindowEdges(t *testing.T) {
	const limit = 64
	line := "a\u20ac\U0001F600 fits"
	long := strings.Repeat("\u20ac", limit)
	var many strings.Builder
	for range 20000 {
		many.WriteString(line + "\n")
	}

	for _, c := range []struct {
		name       string
		content    string
		args       map[string]any
		want       string
		first, end int // start_line, end_line
		total      int
		note       string
		fails      string
	}{
		{name: "no final break", content: "a\nb", args: map[string]any{"start_line": 2}, want: "b", first: 2, end: 2, total: 2, note: "lines 2-2 of 2"},
		{name: "final break", content: "a\nb\n", args: map[string]any{"start_line": 2}, want: "b", first: 2, end: 2, total: 2, note: "lines 2-2 of 2"},
		{name: "blank last line", content: "a\n\n", args: map[string]any{"start_line": 2}, want: "", first: 2, end: 2, total: 2, note: "lines 2-2 of 2"},
		{name: "only a break", content: "\n", args: map[string]any{"start_line": 1}, want: "", first: 1, end: 1, total: 1, note: "lines 1-1 of 1"},
		{name: "end_line only", content: "a\nb\nc", args: map[string]any{"end_line": 2}, want: "a\nb", first: 1, end: 2, total: 3, note: "lines 1-2 of 3"},
		{name: "end_line past the end", content: "a\nb", args: map[string]any{"start_line": 2, "end_line": 9}, want: "b", first: 2, end: 2, total: 2, note: "lines 2-2 of 2"},
		{name: "long line after the window", content: "a\n" + long + "\nb\n", args: map[string]any{"start_line": 1, "end_line": 1}, want: "a", first: 1, end: 1, total: 3, note: "lines 1-1 of 3"},
		{name: "long line cuts the window", content: "a\n" + long + "\nb\n", args: map[string]any{"start_line": 1}, want: "a", first: 1, end: 1, total: 3, note: "continue from start_line 2"},
		{name: "line fits, anchor does not", content: strings.Repeat("x", limit-2) + "\n", args: map[string]any{"start_line": 1, "anchors": true}, fails: fmt.Sprintf("too_large: line 1 of index.html is %d bytes", limit-2)},
		{name: "long first line", content: "a\n" + long + "\nb\n", args: map[string]any{"start_line": 2}, fails: fmt.Sprintf("too_large: line 2 of index.html is %d bytes", len(long))},
		{name: "long last line, no break", content: "a\n" + long, args: map[string]any{"start_line": 2}, fails: fmt.Sprintf("too_large: line 2 of index.html is %d bytes", len(long))},
		{name: "past the end", content: "a\n", args: map[string]any{"start_line": 2}, fails: "invalid_argument: start_line 2 is past the end of index.html, which has 1 lines"},
		{name: "invalid byte", content: "a\n\xff\nb\n", args: map[string]any{"start_line": 1, "end_line": 1}, fails: "invalid_argument: index.html is not UTF-8 text"},
		{name: "invalid byte after the window", content: many.String() + "\xff", args: map[string]any{"start_line": 1, "end_line": 1}, fails: "invalid_argument: index.html is not UTF-8 text"},
		{name: "cut character at the end", content: "a\n\xe2\x82", args: map[string]any{"start_line": 1, "end_line": 1}, fails: "invalid_argument: index.html is not UTF-8 text"},
		{name: "surrogate", content: "a\n\xed\xa0\x80\n", args: map[string]any{"start_line": 1, "end_line": 1}, fails: "invalid_argument: index.html is not UTF-8 text"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			e.opts.MaxInlineReadBytes = limit
			cs := e.connect(t, member)
			ok[mcpserver.WriteResult](t, cs, "create_artifact", map[string]any{"slug": "demo", "name": "Demo", "description": "d",
				"files": []map[string]any{{"path": "index.html", "content": b64([]byte(c.content)), "encoding": "base64"}}})
			args := map[string]any{"slug": "demo", "path": "index.html"}
			maps.Copy(args, c.args)
			if c.fails != "" {
				if msg := fails(t, cs, "read_file", args); !strings.HasPrefix(msg, c.fails) {
					t.Errorf("error %q, want prefix %q", msg, c.fails)
				}
				return
			}
			rf, res := ok[mcpserver.ReadFileResult](t, cs, "read_file", args)
			if rf.Content != c.want || rf.StartLine != c.first || rf.EndLine != c.end || rf.TotalLines != c.total ||
				!strings.Contains(text(res), c.note) {
				t.Errorf("window = %+v, %q", rf, text(res))
			}
		})
	}

	e := newEnv(t)
	cs := e.connect(t, member)
	for pad := range 9 {
		slug := fmt.Sprintf("pad-%d", pad)
		ok[mcpserver.WriteResult](t, cs, "create_artifact", map[string]any{"slug": slug, "name": "Demo", "description": "d",
			"files": []map[string]any{{"path": "index.html", "content": strings.Repeat("x", pad) + "\n" + many.String()}}})
		rf, _ := ok[mcpserver.ReadFileResult](t, cs, "read_file", map[string]any{"slug": slug, "path": "index.html",
			"start_line": 20001, "end_line": 20001})
		if rf.Content != line || rf.TotalLines != 20001 {
			t.Errorf("pad %d: window = %+v", pad, rf)
		}
		bad := strings.Repeat("x", pad) + "\n" + many.String()[:32<<10] + "\xe2\x82\n" + many.String()
		ok[mcpserver.WriteResult](t, cs, "create_artifact", map[string]any{"slug": slug + "-bad", "name": "Demo", "description": "d",
			"files": []map[string]any{{"path": "index.html", "content": b64([]byte(bad)), "encoding": "base64"}}})
		if msg := fails(t, cs, "read_file", map[string]any{"slug": slug + "-bad", "path": "index.html", "start_line": 1}); !strings.HasPrefix(msg, "invalid_argument: index.html is not UTF-8 text") {
			t.Errorf("pad %d: error %q", pad, msg)
		}
	}
}

func TestReadFileWindow(t *testing.T) {
	e := newEnv(t)
	e.opts.MaxInlineReadBytes = 4 << 10
	cs := e.connect(t, member)
	var sb strings.Builder
	for i := 1; i <= 3000; i++ {
		fmt.Fprintf(&sb, "<p>line %d %s</p>\n", i, strings.Repeat("x", 90))
	}
	big := sb.String()
	ok[mcpserver.WriteResult](t, cs, "create_artifact", map[string]any{"slug": "demo", "name": "Demo", "description": "d",
		"files": []map[string]any{{"path": "index.html", "content": big}, {"path": "logo.png", "content": b64(pngBytes), "encoding": "base64"}}})

	rf, _ := ok[mcpserver.ReadFileResult](t, cs, "read_file", map[string]any{"slug": "demo", "path": "index.html"})
	if rf.Encoding != "url" {
		t.Fatalf("whole read of a large text file = %+v", rf)
	}

	rf, res := ok[mcpserver.ReadFileResult](t, cs, "read_file", map[string]any{"slug": "demo", "path": "index.html",
		"start_line": 2000, "end_line": 2002, "anchors": true})
	lines := strings.Split(big, "\n")
	want := textedit.Anchor(2000, lines[1999]) + "|" + lines[1999] + "\n" + textedit.Anchor(2001, lines[2000]) + "|" + lines[2000] + "\n" +
		textedit.Anchor(2002, lines[2001]) + "|" + lines[2001]
	if rf.Encoding != "utf8" || !rf.Anchored || rf.StartLine != 2000 || rf.EndLine != 2002 || rf.TotalLines != 3000 ||
		rf.Content != want || readBody(res) != want || firstLine(res) != "index.html, version 1 (the latest), lines 2000-2002 of 3000" {
		t.Fatalf("window = %+v\n%q", rf, text(res))
	}

	start, _, _ := strings.Cut(strings.SplitN(rf.Content, "\n", 2)[0], "|")
	out, _ := ok[mcpserver.EditFileResult](t, cs, "edit_file", map[string]any{"slug": "demo", "path": "index.html", "expected_version": 1,
		"edits": []map[string]any{{"start": start, "new_text": "<p>edited</p>"}}})
	if out.Version != 2 || out.Edits[0].StartLine != 2000 {
		t.Errorf("anchor edit from a window = %+v", out)
	}
	rf, _ = ok[mcpserver.ReadFileResult](t, cs, "read_file", map[string]any{"slug": "demo", "path": "index.html", "start_line": 2000, "end_line": 2000})
	if rf.Content != "<p>edited</p>" || rf.Anchored || rf.Version != 2 || rf.LatestVersion != 2 {
		t.Errorf("window after the edit = %+v", rf)
	}

	rf, res = ok[mcpserver.ReadFileResult](t, cs, "read_file", map[string]any{"slug": "demo", "path": "index.html", "start_line": 1})
	if rf.StartLine != 1 || rf.EndLine >= 3000 || rf.EndLine < 30 || int64(len(rf.Content)) > 4<<10 ||
		!strings.Contains(text(res), fmt.Sprintf("continue from start_line %d", rf.EndLine+1)) {
		t.Errorf("cut window = lines %d-%d, %d bytes, %q", rf.StartLine, rf.EndLine, len(rf.Content), text(res))
	}

	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"slug": "demo", "path": "index.html", "start_line": 3001}, "invalid_argument: start_line 3001 is past the end"},
		{map[string]any{"slug": "demo", "path": "index.html", "start_line": 5, "end_line": 4}, "invalid_argument: end_line 4 is before start_line 5"},
		{map[string]any{"slug": "demo", "path": "logo.png", "start_line": 1}, "invalid_argument: logo.png is image/png, not a text file"},
	} {
		if msg := fails(t, cs, "read_file", c.args); !strings.HasPrefix(msg, c.want) {
			t.Errorf("read_file %v = %q, want prefix %q", c.args, msg, c.want)
		}
	}
}
