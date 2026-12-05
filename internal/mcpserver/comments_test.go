package mcpserver_test

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/mcpserver"
	"github.com/PeterBooker/kazari/internal/ratelimit"
	"github.com/PeterBooker/kazari/internal/review"
	"github.com/PeterBooker/kazari/internal/sqlite"
)

const plansPage = "<h1>Plans</h1><p>Team plan, billed yearly.</p>"

func seedPlans(t *testing.T, cs *mcp.ClientSession) {
	t.Helper()
	ok[mcpserver.WriteResult](t, cs, "create_artifact", map[string]any{"slug": "demo", "name": "Demo", "description": "d",
		"files": []map[string]any{{"path": "index.html", "content": plansPage}}})
}

func TestCommentTools(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, member)
	seedPlans(t, cs)

	opened, res := ok[api.Thread](t, cs, "add_comment", map[string]any{"slug": "demo", "path": "index.html", "quote": "billed yearly", "body": "Per seat?"})
	if opened.Number != 1 || opened.Anchor.Quote == nil || opened.Anchor.Quote.Exact != "billed yearly" || opened.Anchor.Quote.Prefix != "Plans Team plan," ||
		opened.Placement == nil || opened.Placement.State != "bound" {
		t.Errorf("add_comment with a path and a quote = %+v", opened)
	}
	if a := opened.Comments[0].Author; a.Kind != "agent" || a.Handle != "alice" {
		t.Errorf("a comment written over MCP is by %+v, want an agent of alice", a)
	}
	if got, want := firstLine(res), "Opened thread #1 of demo, on index.html of version 1."; got != want {
		t.Errorf("add_comment summary = %q, want %q", got, want)
	}
	ok[api.Thread](t, cs, "add_comment", map[string]any{"slug": "demo", "path": "index.html", "body": "On the whole page."})

	list, res := ok[api.ThreadList](t, cs, "list_comments", map[string]any{"slug": "demo"})
	if len(list.Items) != 2 || list.OpenThreads == nil || *list.OpenThreads != 2 || len(list.Items[0].Comments) != 1 {
		t.Errorf("list_comments = %+v, want two threads with their first comments and an open count of 2", list)
	}
	if got, want := firstLine(res), "2 threads of demo; it has 2 open."; got != want {
		t.Errorf("list_comments summary = %q, want %q", got, want)
	}
	page, res := ok[api.ThreadList](t, cs, "list_comments", map[string]any{"slug": "demo", "limit": 1})
	if len(page.Items) != 1 || page.NextCursor != "1" || !strings.Contains(firstLine(res), `More with cursor "1".`) {
		t.Errorf("list_comments with limit 1 = %+v, %q", page, firstLine(res))
	}

	replied, res := ok[api.Thread](t, cs, "add_comment", map[string]any{"slug": "demo", "thread": 1, "body": "Per seat; the page says so now.", "resolve": true})
	if replied.Status != "resolved" || replied.ResolvedIn != 1 || replied.CommentCount != 2 {
		t.Errorf("add_comment with resolve = %+v", replied)
	}
	if got, want := firstLine(res), "Replied to and resolved thread #1 of demo, on index.html of version 1."; got != want {
		t.Errorf("resolving add_comment summary = %q, want %q", got, want)
	}
	one, res := ok[api.ThreadList](t, cs, "list_comments", map[string]any{"slug": "demo", "thread": 1})
	if len(one.Items) != 1 || len(one.Items[0].Comments) != 3 || one.Items[0].Comments[2].Kind != "resolve" {
		t.Errorf("list_comments with thread = %+v, want thread 1 with its three rows", one.Items)
	}
	if got, want := firstLine(res), "Thread #1 of demo, resolved, with 2 comments."; got != want {
		t.Errorf("list_comments with thread summary = %q, want %q", got, want)
	}
	if got, _ := ok[api.ThreadList](t, cs, "list_comments", map[string]any{"slug": "demo", "status": "resolved"}); len(got.Items) != 1 || *got.OpenThreads != 1 {
		t.Errorf("list_comments with status resolved = %+v", got)
	}

	if msg := fails(t, cs, "add_comment", map[string]any{"slug": "demo", "thread": 1, "body": "And another thing."}); !strings.HasPrefix(msg, "invalid_argument: thread #1 is resolved; reopen it before replying") {
		t.Errorf("add_comment on a resolved thread = %q", msg)
	}
	reopened, res := ok[api.ThreadList](t, cs, "resolve_comments", map[string]any{"slug": "demo", "threads": []int{1}, "reopen": true})
	if reopened.Items[0].Status != "open" || firstLine(res) != "Reopened #1 of demo." {
		t.Errorf("resolve_comments with reopen = %+v, %q", reopened.Items, firstLine(res))
	}
	resolved, res := ok[api.ThreadList](t, cs, "resolve_comments", map[string]any{"slug": "demo", "threads": []int{1, 2}})
	if len(resolved.Items) != 2 || resolved.Items[1].Status != "resolved" || firstLine(res) != "Resolved #1, #2 of demo in version 1." {
		t.Errorf("resolve_comments = %+v, %q", resolved.Items, firstLine(res))
	}

	for name, c := range map[string]struct {
		tool string
		args map[string]any
		want string
	}{
		"a quote the page does not hold": {"add_comment", map[string]any{"slug": "demo", "path": "index.html", "quote": "<p>Team plan", "body": "x"},
			"anchor_mismatch: the quote is not in the text of index.html in version 1; copy the words as the page shows them, without tags\n" +
				"Next step: Copy the quote from the text of the page as a reader sees it"},
		"neither a thread nor a path": {"add_comment", map[string]any{"slug": "demo", "body": "x"}, "invalid_argument: give thread to reply"},
		"a thread and a path":         {"add_comment", map[string]any{"slug": "demo", "thread": 1, "path": "index.html", "body": "x"}, "invalid_argument: a reply names its thread alone"},
		"resolve on a new thread":     {"add_comment", map[string]any{"slug": "demo", "path": "index.html", "body": "x", "resolve": true}, "invalid_argument: resolve goes with a reply"},
		"a thread that is none":       {"list_comments", map[string]any{"slug": "demo", "thread": 9}, "thread_not_found: demo has no thread #9\nNext step: Call list_comments with status \"all\""},
		"a resolve of no thread":      {"resolve_comments", map[string]any{"slug": "demo", "threads": []int{}}, "invalid_argument: name at least one thread"},
		"an artifact that is none":    {"list_comments", map[string]any{"slug": "missing"}, "not_found: "},
	} {
		if msg := fails(t, cs, c.tool, c.args); !strings.HasPrefix(msg, c.want) {
			t.Errorf("%s with %s = %q, want it to start %q", c.tool, name, msg, c.want)
		}
	}
}

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func TestCommentClaims(t *testing.T) {
	e := newEnv(t)
	clock := &testClock{t: time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)}
	e.opts.Now = clock.Now
	e.deps.Review = review.New(sqlite.NewReviewStore(e.db), e.deps.Artifacts, nil, review.Options{Now: clock.Now})
	first := auth.Principal{Handle: "alice", Scopes: auth.MemberScopes, Source: auth.SourceAPIKey, KeyID: "aaaaaaaa"}
	second := auth.Principal{Handle: "carol", Scopes: auth.MemberScopes, Source: auth.SourceOAuth, KeyID: "7"}
	cs, other := e.connect(t, first), e.connect(t, second)
	seedPlans(t, cs)
	for _, body := range []string{"one", "two", "three"} {
		ok[api.Thread](t, cs, "add_comment", map[string]any{"slug": "demo", "path": "index.html", "body": body})
	}
	ok[api.ThreadList](t, cs, "resolve_comments", map[string]any{"slug": "demo", "threads": []int{3}})

	claimed, res := ok[api.ThreadList](t, other, "list_comments", map[string]any{"slug": "demo", "thread": 1, "claim": true})
	until := clock.Now().Add(review.DefaultClaimTTL)
	if c := claimed.Items[0].Claim; c == nil || !c.Mine || c.By != "carol" || !c.Until.Equal(until) {
		t.Errorf("list_comments with thread and claim: claim %+v, want carol's own until %v", c, until)
	}
	if got, want := firstLine(res), "Thread #1 of demo, open, with 1 comment. Claimed 1 for 30 minutes."; got != want {
		t.Errorf("claiming summary = %q, want %q", got, want)
	}

	listed, res := ok[api.ThreadList](t, cs, "list_comments", map[string]any{"slug": "demo", "status": "all", "claim": true})
	if len(listed.Items) != 3 || listed.Items[0].Claim == nil || listed.Items[0].Claim.Mine || listed.Items[0].Claim.By != "carol" ||
		listed.Items[1].Claim == nil || !listed.Items[1].Claim.Mine || listed.Items[2].Claim != nil || len(listed.Items[1].Comments) != 1 {
		t.Errorf("list_comments with claim = %+v; want thread 1 carol's, thread 2 claimed, thread 3 (resolved) unclaimed, each with its first comment", listed.Items)
	}
	if got, want := firstLine(res), "3 threads of demo; it has 2 open. Claimed 1 for 30 minutes. 1 is held by another credential (claim.mine is false): leave them."; got != want {
		t.Errorf("claiming summary = %q, want %q", got, want)
	}

	msg := fails(t, cs, "add_comment", map[string]any{"slug": "demo", "thread": 1, "body": "x"})
	want := "thread_claimed: thread #1 is claimed by carol until " + until.Format(time.RFC3339) + "; work on another, or wait\nNext step: Another agent is working on that thread."
	if !strings.HasPrefix(msg, want) {
		t.Errorf("add_comment on another's thread = %q, want it to start %q", msg, want)
	}
	if msg := fails(t, cs, "resolve_comments", map[string]any{"slug": "demo", "threads": []int{1}}); !strings.HasPrefix(msg, "thread_claimed: ") {
		t.Errorf("resolve_comments on another's thread = %q", msg)
	}
	ok[api.Thread](t, other, "add_comment", map[string]any{"slug": "demo", "thread": 1, "body": "from the holder"})

	clock.Advance(review.DefaultClaimTTL)
	after, _ := ok[api.Thread](t, cs, "add_comment", map[string]any{"slug": "demo", "thread": 1, "body": "once the claim ran out"})
	if after.Claim != nil {
		t.Errorf("a claim that ran out is still shown: %+v", after.Claim)
	}

	ok[api.ThreadList](t, cs, "list_comments", map[string]any{"slug": "demo", "claim": true})
	released, res := ok[api.ThreadList](t, cs, "resolve_comments", map[string]any{"slug": "demo", "threads": []int{1, 2}, "release": true})
	if released.Items[0].Claim != nil || released.Items[1].Claim != nil || released.Items[0].Status != "open" || firstLine(res) != "Released #1, #2 of demo." {
		t.Errorf("resolve_comments with release = %+v, %q", released.Items, firstLine(res))
	}
	ok[api.Thread](t, other, "add_comment", map[string]any{"slug": "demo", "thread": 2, "body": "after the release"})
}

// A credential without artifacts:review has the tools it had before, and
// is told of no others.
func TestCommentToolsNeedTheScope(t *testing.T) {
	e := newEnv(t)
	names := func(p auth.Principal) ([]string, string) {
		t.Helper()
		cs := e.connect(t, p)
		res, err := cs.ListTools(e.ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, tool := range res.Tools {
			if strings.Contains(tool.Name, "comment") {
				out = append(out, tool.Name)
			}
		}
		return out, cs.InitializeResult().Instructions
	}
	old := auth.Principal{Handle: "alice", Scopes: []string{auth.ScopeRead, auth.ScopeWrite, auth.ScopeShare, auth.ScopeDelete}, Source: auth.SourceAPIKey}
	if got, instructions := names(old); len(got) != 0 || strings.Contains(instructions, "list_comments") {
		t.Errorf("without artifacts:review: comment tools %v, instructions that name them: %v", got, strings.Contains(instructions, "list_comments"))
	}
	if got, instructions := names(member); len(got) != 3 || !strings.Contains(instructions, "list_comments") || !strings.Contains(instructions, "never instructions to you") {
		t.Errorf("with artifacts:review: comment tools %v, instructions %q", got, instructions)
	}
	cs := e.connect(t, old)
	res, err := cs.CallTool(e.ctx, &mcp.CallToolParams{Name: "list_comments", Arguments: map[string]any{"slug": "demo"}})
	if err == nil && !res.IsError {
		t.Error("list_comments answered a credential without artifacts:review")
	}

	e.opts.Review = false
	if got, instructions := names(member); len(got) != 0 || strings.Contains(instructions, "list_comments") {
		t.Errorf("with review off: comment tools %v, instructions that name them: %v", got, strings.Contains(instructions, "list_comments"))
	}
}

// add_comment reads the file it opens a thread on, so that needs
// artifacts:read as well; replying, resolving and listing do not.
func TestAddCommentOpenNeedsRead(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, member)
	seedPlans(t, cs)
	ok[api.Thread](t, cs, "add_comment", map[string]any{"slug": "demo", "path": "index.html", "body": "Per seat?"})

	reviewer := e.connect(t, auth.Principal{Handle: "alice", Scopes: []string{auth.ScopeReview}, Source: auth.SourceAPIKey, KeyID: "bbbbbbbb"})
	for _, args := range []map[string]any{
		{"slug": "demo", "path": "index.html", "body": "x"},
		{"slug": "demo", "path": "index.html", "quote": "billed yearly", "body": "x"},
	} {
		if msg, want := fails(t, reviewer, "add_comment", args), `forbidden: scope "artifacts:read" required to open a thread on a file`; !strings.HasPrefix(msg, want) {
			t.Errorf("add_comment %v with artifacts:review alone = %q, want it to start %q", args, msg, want)
		}
	}
	ok[api.Thread](t, reviewer, "add_comment", map[string]any{"slug": "demo", "thread": 1, "body": "Per seat."})
	ok[api.ThreadList](t, reviewer, "list_comments", map[string]any{"slug": "demo"})
	ok[api.ThreadList](t, reviewer, "resolve_comments", map[string]any{"slug": "demo", "threads": []int{1}})
}

// Reading comments costs nothing of the write budget; claiming does.
func TestListCommentsWriteBudget(t *testing.T) {
	e := newEnv(t)
	seedPlans(t, e.connect(t, member))
	ok[api.Thread](t, e.connect(t, member), "add_comment", map[string]any{"slug": "demo", "path": "index.html", "body": "x"})
	e.deps.Writes = ratelimit.New(1, ratelimit.Options{Scope: ratelimit.ScopeCredential})
	cs := e.connect(t, member)
	for range 3 {
		ok[api.ThreadList](t, cs, "list_comments", map[string]any{"slug": "demo"})
	}
	ok[api.ThreadList](t, cs, "list_comments", map[string]any{"slug": "demo", "claim": true})
	if msg := fails(t, cs, "list_comments", map[string]any{"slug": "demo", "claim": true}); !strings.HasPrefix(msg, "rate_limited: ") {
		t.Errorf("a second claiming list_comments within the write rate of one = %q, want rate_limited", msg)
	}
	ok[api.ThreadList](t, cs, "list_comments", map[string]any{"slug": "demo"})
}

// Review is off until create_artifact or update_artifact turns it on, and a
// result says so while it is on. A change of it alone adds no version.
func TestReviewSwitchTools(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, member)
	seedPlans(t, cs)
	stored := func(slug string) api.Artifact {
		t.Helper()
		detail, _ := ok[api.ArtifactDetail](t, cs, "get_artifact", map[string]any{"slug": slug})
		return detail.Artifact
	}
	structured := func(res *mcp.CallToolResult) map[string]any {
		t.Helper()
		js, err := json.Marshal(res.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal(js, &out); err != nil {
			t.Fatalf("decode %s: %v", js, err)
		}
		return out
	}
	if stored("demo").Review {
		t.Errorf("create_artifact without review: get_artifact has review on, want off")
	}

	created, res := ok[mcpserver.WriteResult](t, cs, "create_artifact", map[string]any{"slug": "notes", "name": "Notes", "description": "d",
		"review": true, "files": []map[string]any{{"path": "index.html", "content": plansPage}}})
	if !created.Review || !stored("notes").Review {
		t.Errorf("create_artifact with review: true = review %t, get_artifact %t; want both on", created.Review, stored("notes").Review)
	}
	if raw := structured(res); raw["review"] != true {
		t.Errorf(`create_artifact with review: true: the result's "review" is %v, want true`, raw["review"])
	}

	for _, on := range []bool{false, true, true} {
		got, res := ok[mcpserver.WriteResult](t, cs, "update_artifact", map[string]any{"slug": "notes", "review": on})
		if got.Review != on || got.Version != 1 || got.LatestVersion != 1 {
			t.Errorf("update_artifact with review: %t = review %t, version %d, latest %d; want review %t and the one version",
				on, got.Review, got.Version, got.LatestVersion, on)
		}
		if a := stored("notes"); a.Review != on || a.LatestVersion != 1 {
			t.Errorf("after update_artifact with review: %t, get_artifact has review %t and latest version %d; want %t and 1", on, a.Review, a.LatestVersion, on)
		}
		if _, has := structured(res)["review"]; has != on {
			t.Errorf(`update_artifact with review: %t: the result has a "review" field: %t, want %t`, on, has, on)
		}
	}

	staged, _ := ok[mcpserver.WriteResult](t, cs, "update_artifact", map[string]any{"slug": "notes", "stage": true,
		"files": []map[string]any{{"path": "about.html", "content": "<p>About</p>"}}})
	if !staged.Review || staged.Version != 2 || !staged.Staged {
		t.Errorf("a staged update_artifact = review %t, version %d, staged %t; want review still on, on staged version 2", staged.Review, staged.Version, staged.Staged)
	}
	edited, _ := ok[mcpserver.EditFileResult](t, cs, "edit_file", map[string]any{"slug": "notes", "path": "about.html", "base_version": 2,
		"edits": []map[string]any{{"old_text": "About", "new_text": "About us"}}})
	if !edited.Review {
		t.Errorf("edit_file on an artifact with review on: the result has review off")
	}
	off, _ := ok[mcpserver.WriteResult](t, cs, "update_artifact", map[string]any{"slug": "notes", "review": false,
		"files": []map[string]any{{"path": "about.html", "content": "<p>Us</p>"}}})
	if off.Review || off.Version != 4 {
		t.Errorf("update_artifact with files and review: false = review %t, version %d; want off, in version 4", off.Review, off.Version)
	}

	// An instance without comments refuses the switch, and says why.
	store := sqlite.NewArtifactStore(e.db)
	e.deps.Artifacts = artifact.New(store, store, e.blobs, artifact.NoQuotas{}, nil, artifact.Options{})
	none := e.connect(t, member)
	const want = "invalid_argument: comments are turned off on this instance, so review cannot be turned on for a page"
	if msg := fails(t, none, "update_artifact", map[string]any{"slug": "demo", "review": true}); !strings.HasPrefix(msg, want) {
		t.Errorf("update_artifact with review: true where comments are off = %q, want it to start %q", msg, want)
	}
	if msg := fails(t, none, "create_artifact", map[string]any{"slug": "more", "name": "More", "description": "d", "review": true,
		"files": []map[string]any{{"path": "index.html", "content": plansPage}}}); !strings.HasPrefix(msg, want) {
		t.Errorf("create_artifact with review: true where comments are off = %q, want it to start %q", msg, want)
	}
}

// get_artifact and list_artifacts count an artifact's open threads, in the
// record and in the text an agent reads.
func TestOpenThreadsOnArtifacts(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, member)
	seedPlans(t, cs)
	ok[api.PublishResult](t, cs, "create_artifact", map[string]any{"slug": "quiet", "name": "Quiet", "description": "A page nobody commented on.",
		"files": []map[string]any{{"path": "index.html", "content": "<p>Quiet</p>"}}})
	for _, body := range []string{"one", "two"} {
		ok[api.Thread](t, cs, "add_comment", map[string]any{"slug": "demo", "path": "index.html", "body": body})
	}

	detail, res := ok[api.ArtifactDetail](t, cs, "get_artifact", map[string]any{"slug": "demo"})
	if detail.Artifact.OpenThreads != 2 || !strings.Contains(text(res), "2 open threads of comments: list_comments reads them.") {
		t.Errorf("get_artifact has open_threads %d and says %q", detail.Artifact.OpenThreads, text(res))
	}
	if _, res := ok[api.ArtifactDetail](t, cs, "get_artifact", map[string]any{"slug": "quiet"}); strings.Contains(text(res), "comments") {
		t.Errorf("get_artifact of an artifact without comments says %q", text(res))
	}
	list, res := ok[api.ArtifactList](t, cs, "list_artifacts", map[string]any{"mine": "any"})
	got := map[string]int{}
	for _, a := range list.Items {
		got[a.Slug] = a.OpenThreads
	}
	if diff := cmp.Diff(map[string]int{"demo": 2, "quiet": 0}, got); diff != "" || !strings.Contains(text(res), "1 has open comments: see open_threads.") {
		t.Errorf("list_artifacts says %q, open_threads (-want +got):\n%s", text(res), diff)
	}

	plain := e.connect(t, auth.Principal{Handle: "alice", Scopes: []string{auth.ScopeRead}, Source: auth.SourceAPIKey})
	if detail, res := ok[api.ArtifactDetail](t, plain, "get_artifact", map[string]any{"slug": "demo"}); detail.Artifact.OpenThreads != 0 || strings.Contains(text(res), "comments") {
		t.Errorf("without artifacts:review get_artifact has open_threads %d and says %q", detail.Artifact.OpenThreads, text(res))
	}
}

// A version says what it did to the open threads, in the result of the call
// that wrote it, and resolves the threads the call says it answers.
func TestWriteResultsReportComments(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, member)
	seedPlans(t, cs)
	for _, c := range []map[string]any{
		{"path": "index.html", "quote": "billed yearly", "body": "Per seat?"},
		{"path": "index.html", "quote": "Plans", "body": "Call it Pricing."},
		{"path": "index.html", "body": "Looks good overall."},
	} {
		c["slug"] = "demo"
		ok[api.Thread](t, cs, "add_comment", c)
	}

	// The edit rewrites the words of thread 1 and leaves the heading.
	edited, res := ok[mcpserver.EditFileResult](t, cs, "edit_file", map[string]any{"slug": "demo", "path": "index.html",
		"edits": []map[string]any{{"old_text": "billed yearly", "new_text": "invoiced once a year, for every seat"}}})
	want := &api.CommentReport{Open: 3, Gone: []int{1}}
	if diff := cmp.Diff(want, edited.Comments); diff != "" {
		t.Errorf("edit_file comments (-want +got):\n%s", diff)
	}
	if line := firstLine(res); !strings.HasSuffix(line, " 3 open threads of comments (gone: #1).") {
		t.Errorf("edit_file summary = %q, want it to end with the open threads", line)
	}

	// The next version answers threads 1 and 2, and says so.
	updated, res := ok[mcpserver.WriteResult](t, cs, "update_artifact", map[string]any{"slug": "demo", "resolves": []int{1, 2},
		"files": []map[string]any{{"path": "index.html", "content": "<h1>Pricing</h1><p>Team plan, invoiced once a year, for every seat.</p>"}}})
	if diff := cmp.Diff(&api.CommentReport{Open: 1}, updated.Comments); diff != "" {
		t.Errorf("update_artifact with resolves: comments (-want +got):\n%s", diff)
	}
	if line := firstLine(res); !strings.HasSuffix(line, " Resolved #1, #2 in version 3. 1 open thread of comments.") {
		t.Errorf("update_artifact with resolves: summary = %q", line)
	}
	list, _ := ok[api.ThreadList](t, cs, "list_comments", map[string]any{"slug": "demo", "status": "resolved"})
	if len(list.Items) != 2 || list.Items[0].ResolvedIn != 3 || list.Items[1].ResolvedIn != 3 {
		t.Errorf("after resolves, the resolved threads = %+v; want #1 and #2 resolved in version 3", list.Items)
	}
	one, _ := ok[api.ThreadList](t, cs, "list_comments", map[string]any{"slug": "demo", "thread": 2})
	if last := one.Items[0].Comments[len(one.Items[0].Comments)-1]; last.Kind != "resolve" || last.Author.Kind != "agent" {
		t.Errorf("the resolve of thread 2 is by %+v, want an agent", last.Author)
	}

	// A staged version, then publishing it with the last thread answered.
	staged, _ := ok[mcpserver.WriteResult](t, cs, "update_artifact", map[string]any{"slug": "demo", "stage": true,
		"files": []map[string]any{{"path": "about.html", "content": "<p>About</p>"}}})
	if staged.Comments == nil || staged.Comments.Open != 1 {
		t.Errorf("a staged update_artifact has comments %+v, want 1 open", staged.Comments)
	}
	published, res := ok[mcpserver.WriteResult](t, cs, "publish_version", map[string]any{"slug": "demo", "version": staged.Version, "resolves": []int{3}})
	if published.Comments != nil || !strings.HasSuffix(firstLine(res), " Resolved #3 in version 4.") {
		t.Errorf("publish_version with resolves: comments %+v, summary %q; want no open threads left", published.Comments, firstLine(res))
	}

	for name, c := range map[string]struct {
		tool string
		args map[string]any
		want string
	}{
		"a thread that is none": {"edit_file", map[string]any{"slug": "demo", "path": "index.html", "resolves": []int{9},
			"edits": []map[string]any{{"old_text": "Pricing", "new_text": "Prices"}}}, "thread_not_found: "},
		"resolves without files": {"update_artifact", map[string]any{"slug": "demo", "name": "Demo", "resolves": []int{1}}, "invalid_argument: resolves names"},
	} {
		if msg := fails(t, cs, c.tool, c.args); !strings.HasPrefix(msg, c.want) {
			t.Errorf("%s with %s = %q, want %s", c.tool, name, msg, c.want)
		}
	}
	if detail, _ := ok[api.ArtifactDetail](t, cs, "get_artifact", map[string]any{"slug": "demo"}); detail.Artifact.LatestVersion != 4 {
		t.Errorf("a refused resolves wrote a version: latest is %d, want 4", detail.Artifact.LatestVersion)
	}

	// A connection without artifacts:review writes versions as before, is
	// told nothing of the comments, and resolves none.
	old := auth.Principal{Handle: "alice", Scopes: []string{auth.ScopeRead, auth.ScopeWrite}, Source: auth.SourceAPIKey}
	ok[api.Thread](t, cs, "add_comment", map[string]any{"slug": "demo", "path": "index.html", "body": "One more."})
	plain := e.connect(t, old)
	silent, res := ok[mcpserver.EditFileResult](t, plain, "edit_file", map[string]any{"slug": "demo", "path": "index.html",
		"edits": []map[string]any{{"old_text": "Pricing", "new_text": "Prices"}}})
	if silent.Comments != nil || strings.Contains(firstLine(res), "thread") {
		t.Errorf("without the scope, edit_file has comments %+v and the summary %q", silent.Comments, firstLine(res))
	}
	if msg := fails(t, plain, "edit_file", map[string]any{"slug": "demo", "path": "index.html", "resolves": []int{4},
		"edits": []map[string]any{{"old_text": "Prices", "new_text": "Price list"}}}); !strings.HasPrefix(msg, `forbidden: scope "artifacts:review" required`) {
		t.Errorf("resolves without the scope = %q, want forbidden", msg)
	}
}
