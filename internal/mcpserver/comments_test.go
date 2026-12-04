package mcpserver_test

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/PeterBooker/kazari/internal/api"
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

// The review address comes back with the page's own: of the published
// version, or of a version while it is staged.
func TestReviewURLInResults(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, member)
	seedPlans(t, cs)
	created, _ := ok[mcpserver.WriteResult](t, cs, "update_artifact", map[string]any{"slug": "demo", "stage": true,
		"files": []map[string]any{{"path": "about.html", "content": "<p>About</p>"}}})
	if created.ReviewURL != "https://demo--v2--review.art.test/" {
		t.Errorf("a staged update_artifact has review_url %q, want the review address of version 2", created.ReviewURL)
	}
	detail, _ := ok[api.ArtifactDetail](t, cs, "get_artifact", map[string]any{"slug": "demo"})
	if detail.Artifact.ReviewURL != "https://demo--review.art.test/" {
		t.Errorf("get_artifact has review_url %q, want the review address", detail.Artifact.ReviewURL)
	}

	e.deps.Links.Review = false
	off, _ := ok[api.ArtifactDetail](t, e.connect(t, member), "get_artifact", map[string]any{"slug": "demo"})
	if off.Artifact.ReviewURL != "" {
		t.Errorf("on an instance without comments get_artifact has review_url %q, want none", off.Artifact.ReviewURL)
	}
}
