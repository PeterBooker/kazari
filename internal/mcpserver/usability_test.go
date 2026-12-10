package mcpserver_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/mcpserver"
)

// After a rollback, the read names its version and base_version lets the edit change the published text.
func TestEditAfterRollback(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, member)
	ok[mcpserver.WriteResult](t, cs, "create_artifact", map[string]any{"slug": "demo", "name": "Demo", "description": "d",
		"files": []map[string]any{{"path": "index.html", "content": editPage}}})
	ok[mcpserver.EditFileResult](t, cs, "edit_file", map[string]any{"slug": "demo", "path": "index.html",
		"edits": []map[string]any{{"old_text": "Q3", "new_text": "Bad"}}})
	ok[mcpserver.WriteResult](t, cs, "publish_version", map[string]any{"slug": "demo", "version": 1})

	_, res := ok[mcpserver.ReadFileResult](t, cs, "read_file", map[string]any{"slug": "demo", "path": "index.html"})
	if got, want := firstLine(res), "index.html, version 1 (latest 2; edit_file and update_artifact need base_version: 1 "+
		"to change this text), 6 lines"; got != want {
		t.Errorf("read header after a rollback = %q, want %q", got, want)
	}
	_, res = ok[mcpserver.ReadFileResult](t, cs, "read_file", map[string]any{"slug": "demo", "path": "index.html", "version": 2})
	if got := firstLine(res); !strings.Contains(got, "version 2 (the latest; version 1 is published, so edit_file and "+
		"update_artifact need base_version: 2") {
		t.Errorf("read header of the latest after a rollback = %q", got)
	}

	if msg := fails(t, cs, "edit_file", map[string]any{"slug": "demo", "path": "index.html",
		"edits": []map[string]any{{"old_text": "Q3", "new_text": "Q4"}}}); !strings.HasPrefix(msg, "published_not_latest: ") {
		t.Errorf("edit after a rollback without base_version = %q", msg)
	}
	out, _ := ok[mcpserver.EditFileResult](t, cs, "edit_file", map[string]any{"slug": "demo", "path": "index.html",
		"base_version": 1, "expected_version": 2, "edits": []map[string]any{{"old_text": "Q3", "new_text": "Q4"}}})
	if out.Version != 3 || out.PublishedVersion != 3 || out.VersionURL != "https://demo--v3.art.test/" {
		t.Errorf("edit on base 1 = %+v", out)
	}
	rf, _ := ok[mcpserver.ReadFileResult](t, cs, "read_file", map[string]any{"slug": "demo", "path": "index.html"})
	if !strings.Contains(rf.Content, "<h1>Q4</h1>") {
		t.Errorf("index.html after the edit on base 1 = %q", rf.Content)
	}
}

func TestWriteResultWarnsAndSaysUnchanged(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, member)
	out, res := ok[mcpserver.WriteResult](t, cs, "create_artifact", map[string]any{"slug": "demo", "name": "Demo", "description": "d",
		"files": []map[string]any{{"path": "report.html", "content": "<p>hi</p>"}}})
	if len(out.Warnings) != 1 || out.VersionURL != "https://demo--v1.art.test/" {
		t.Errorf("create without index.html = %+v", out)
	}
	if lines := strings.Split(firstLine(res), "\n"); len(lines) != 2 || !strings.HasPrefix(lines[1], "Warning: there is no index.html") {
		t.Errorf("create summary = %q, want a warning on its own line", firstLine(res))
	}

	out, res = ok[mcpserver.WriteResult](t, cs, "update_artifact", map[string]any{"slug": "demo",
		"files": []map[string]any{{"path": "report.html", "content": "<p>hi</p>"}}})
	if !out.Unchanged || out.Version != 1 || out.LatestVersion != 1 {
		t.Errorf("update with the same files = %+v", out)
	}
	if got := firstLine(res); !strings.HasPrefix(got, "No change: the files match version 1; no version was added.") {
		t.Errorf("unchanged summary = %q", got)
	}

	latest := []map[string]any{{"path": "report.html", "content": "<p>bye</p>"}}
	ok[mcpserver.WriteResult](t, cs, "update_artifact", map[string]any{"slug": "demo", "files": latest})
	ok[mcpserver.WriteResult](t, cs, "publish_version", map[string]any{"slug": "demo", "version": 1})
	out, res = ok[mcpserver.WriteResult](t, cs, "update_artifact", map[string]any{"slug": "demo", "base_version": 2, "files": latest})
	if out.Unchanged || out.Version != 2 || out.PublishedVersion != 2 {
		t.Errorf("update with the latest version's files after a rollback = %+v, want version 2 published and not unchanged", out)
	}
	if got, want := strings.Split(firstLine(res), "\n")[0], "Published https://demo.art.test/ (version 2)"; got != want {
		t.Errorf("summary of an update with the latest version's files after a rollback = %q, want %q", got, want)
	}
}

func TestUpdateWithEditsPerFile(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, member)
	ok[mcpserver.WriteResult](t, cs, "create_artifact", map[string]any{"slug": "demo", "name": "Demo", "description": "d",
		"files": []map[string]any{{"path": "index.html", "content": editPage}, {"path": "app.css", "content": "h1 { color: red }"}}})
	out, res := ok[mcpserver.WriteResult](t, cs, "update_artifact", map[string]any{"slug": "demo", "expected_version": 1,
		"files": []map[string]any{
			{"path": "index.html", "edits": []map[string]any{{"old_text": "Q3", "new_text": "Q4"}}},
			{"path": "/app.css", "edits": []map[string]any{{"old_text": "red", "new_text": "blue"}}},
			{"path": "empty.txt", "content": ""},
		}})
	if out.Version != 2 || len(out.Edited) != 2 || out.Edited[0].Path != "index.html" || out.Edited[1].Path != "app.css" {
		t.Errorf("update with edits = %+v", out)
	}
	if got := firstLine(res); !strings.Contains(got, "edited index.html (edit 1 lines 3-3 (exact))") {
		t.Errorf("update summary = %q", got)
	}
	rf, _ := ok[mcpserver.ReadFileResult](t, cs, "read_file", map[string]any{"slug": "demo", "path": "app.css"})
	if rf.Content != "h1 { color: blue }" {
		t.Errorf("app.css = %q", rf.Content)
	}

	if msg := fails(t, cs, "update_artifact", map[string]any{"slug": "demo",
		"files": []map[string]any{{"path": "new.html"}}}); !strings.HasPrefix(msg, `invalid_argument: file "new.html" has no content`) {
		t.Errorf("file entry without content = %q", msg)
	}
	if msg := fails(t, cs, "update_artifact", map[string]any{"slug": "demo",
		"files": []map[string]any{{"path": "nope.html", "edits": []map[string]any{{"old_text": "a", "new_text": "b"}}}}}); !strings.HasPrefix(msg, "file_not_found: ") ||
		!strings.Contains(msg, "update_artifact") {
		t.Errorf("edits of a missing file = %q", msg)
	}
}

func TestVisibilityWords(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, member)
	ok[mcpserver.WriteResult](t, cs, "create_artifact", map[string]any{"slug": "demo", "name": "Demo", "description": "d",
		"files": []map[string]any{{"path": "index.html", "content": "x"}}})

	if msg := fails(t, cs, "set_visibility", map[string]any{"slug": "demo", "visibility": "private"}); !strings.Contains(msg, `did you mean "members"?`) {
		t.Errorf("set_visibility private = %q", msg)
	}
	if msg := fails(t, cs, "create_artifact", map[string]any{"slug": "other", "name": "x", "description": "x", "visibility": "hidden",
		"files": []map[string]any{{"path": "index.html", "content": "x"}}}); !strings.Contains(msg, `did you mean "members"?`) {
		t.Errorf("create_artifact hidden = %q", msg)
	}
	_, res := ok[mcpserver.WriteResult](t, cs, "set_visibility", map[string]any{"slug": "demo", "visibility": "members"})
	if got, want := firstLine(res), "demo is now members-only: people who sign in to this instance, or who hold a share link, "+
		"can open it at https://demo.art.test/ (version 1)."; got != want {
		t.Errorf("set_visibility members = %q, want %q", got, want)
	}
	off, res := ok[mcpserver.WriteResult](t, cs, "update_artifact", map[string]any{"slug": "demo", "visibility": "unpublished"})
	if off.UnpublishedAt == nil || !strings.HasPrefix(firstLine(res), "Unpublished https://demo.art.test/") {
		t.Errorf("update_artifact unpublished = %+v, %q", off, firstLine(res))
	}
	on, _ := ok[mcpserver.WriteResult](t, cs, "update_artifact", map[string]any{"slug": "demo", "visibility": "public", "name": "Back"})
	if on.UnpublishedAt != nil || on.Visibility != "public" || on.Name != "Back" {
		t.Errorf("update_artifact public = %+v", on)
	}
}

func TestSlugErrorsSuggest(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, member)
	ok[mcpserver.WriteResult](t, cs, "create_artifact", map[string]any{"slug": "q3-report", "name": "Q3", "description": "d",
		"files": []map[string]any{{"path": "index.html", "content": "x"}}})

	if msg := fails(t, cs, "create_artifact", map[string]any{"slug": "Q4_Report", "name": "Q4", "description": "d",
		"files": []map[string]any{{"path": "index.html", "content": "x"}}}); !strings.Contains(msg, `"q4-report" would do`) {
		t.Errorf("invalid slug = %q, want a suggestion", msg)
	}
	cases := []struct {
		tool string
		args map[string]any
		want string
	}{
		{"get_artifact", map[string]any{"slug": "q3-reprot"}, `not_found: artifact "q3-reprot" not found; did you mean "q3-report"?`},
		{"read_file", map[string]any{"slug": "q3-repor", "path": "index.html"}, `not_found: artifact "q3-repor" not found; did you mean "q3-report"?`},
		{"get_artifact", map[string]any{"slug": "budget"}, `not_found: artifact "budget" not found` + "\n"},
	}
	for _, c := range cases {
		if msg := fails(t, cs, c.tool, c.args); !strings.HasPrefix(msg, c.want) {
			t.Errorf("%s %v = %q, want prefix %q", c.tool, c.args, msg, c.want)
		}
	}
}

// Guidance keeps edits to one file in one call, not parallel ones, which conflict.
func TestGuidanceSerializesEdits(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, member)
	skill := mcpserver.Skill(e.deps.Links, e.opts, e.deps.Tools)
	for name, s := range map[string]string{"instructions": cs.InitializeResult().Instructions, "skill": skill} {
		flat := strings.ReplaceAll(s, "`", "")
		if !strings.Contains(flat, "Send every edit to one file in one call, and never call edit_file in parallel on one artifact") {
			t.Errorf("the %s do not keep edits to one file in one call", name)
		}
	}
}

func TestDescriptionsStateEmbedding(t *testing.T) {
	for _, allow := range []bool{true, false} {
		e := newEnv(t)
		e.opts.AllowEmbedding = allow
		cs := e.connect(t, member)
		res, err := cs.ListTools(e.ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range res.Tools {
			if tool.Name != "create_artifact" {
				continue
			}
			if got := strings.Contains(tool.Description, "kazari.frame_ancestors lists the sites that may show the page in a frame"); got != allow {
				t.Errorf("embedding %v: create_artifact describes the kazari.frame_ancestors key = %v", allow, got)
			}
			if got := strings.Contains(tool.Description, "except by the sites a page names in metadata kazari.frame_ancestors"); got != allow {
				t.Errorf("embedding %v: create_artifact says pages can be embedded by named sites = %v", allow, got)
			}
		}
	}
}

func TestDescriptionsStateCSPOverride(t *testing.T) {
	for _, allow := range []bool{true, false} {
		e := newEnv(t)
		e.opts.AllowCSPOverride = allow
		cs := e.connect(t, member)
		res, err := cs.ListTools(e.ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range res.Tools {
			if tool.Name != "create_artifact" {
				continue
			}
			if got := strings.Contains(tool.Description, "add origins with metadata kazari.csp"); got != allow {
				t.Errorf("overrides %v: create_artifact offers kazari.csp = %v", allow, got)
			}
			if got := strings.Contains(tool.Description, "does not take kazari.csp"); got == allow {
				t.Errorf("overrides %v: create_artifact says kazari.csp is not taken = %v", allow, got)
			}
		}
	}
}

type recordedComments struct {
	mcpserver.Comments
	ends *[]bool
}

func (c recordedComments) Answered(ctx context.Context, p auth.Principal, slug string, version int, threads []int) (*artifact.CommentReport, string, error) {
	*c.ends = append(*c.ends, ctx.Done() != nil)
	return c.Comments.Answered(ctx, p, slug, version, threads)
}

// The threads a version answers are resolved once the version is stored, on a
// context the end of the call does not end.
func TestAnsweredOutlivesItsCall(t *testing.T) {
	var ends []bool
	e := newEnv(t)
	e.deps.Comments = recordedComments{e.deps.Comments, &ends}
	cs := e.connect(t, member)
	ok[mcpserver.WriteResult](t, cs, "create_artifact", map[string]any{"slug": "demo", "name": "Demo", "description": "d",
		"files": []map[string]any{{"path": "index.html", "content": "<p>one</p>"}}})
	ok[mcpserver.WriteResult](t, cs, "update_artifact", map[string]any{"slug": "demo",
		"files": []map[string]any{{"path": "index.html", "content": "<p>two</p>"}}})
	ok[mcpserver.EditFileResult](t, cs, "edit_file", map[string]any{"slug": "demo", "path": "index.html",
		"edits": []map[string]any{{"old_text": "two", "new_text": "three"}}})
	ok[mcpserver.WriteResult](t, cs, "publish_version", map[string]any{"slug": "demo", "version": 1})
	if diff := cmp.Diff([]bool{false, false, false}, ends); diff != "" {
		t.Errorf("whether the context of Answered can end, after an update, an edit and a publish (-want +got):\n%s", diff)
	}
}
