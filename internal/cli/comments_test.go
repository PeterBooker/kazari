package cli_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/api"
)

func TestRunComments(t *testing.T) {
	resolved := t0.Add(time.Hour)
	first := api.Thread{
		Slug: "demo", Number: 1, Status: "open", Version: 1, Path: "index.html",
		Anchor: api.Anchor{Kind: "text", Quote: &api.AnchorQuote{Exact: "billed yearly", Prefix: "Team plan,", Suffix: "per seat."}},
		Comments: []api.Comment{
			{ID: 1, Kind: "comment", Author: api.CommentAuthor{Kind: "guest", Name: "Ana", Link: "Acme", LinkPrefix: "abcdefgh"}, Body: "Per seat,\nor per team?", CreatedAt: t0},
			{ID: 2, Kind: "comment", Author: api.CommentAuthor{Kind: "agent", Name: "Peter", Handle: "peter"}, Body: "Per seat.", CreatedAt: t0.Add(time.Minute), EditedAt: &resolved},
		},
		CommentCount: 2, CreatedAt: t0,
		Placement: &api.Placement{Version: 3, State: "moved", Quote: &api.AnchorQuote{Exact: "billed every year"}},
		Claim:     &api.Claim{By: "ann", Until: t0.Add(30 * time.Minute)},
	}
	second := api.Thread{
		Slug: "demo", Number: 2, Status: "resolved", Version: 2, Path: "about.html", Anchor: api.Anchor{Kind: "page"},
		Comments: []api.Comment{
			{ID: 3, Kind: "comment", Author: api.CommentAuthor{Kind: "member", Name: "Ann Lee", Handle: "ann"}, Body: "A typo in the \x1b[31mheading\x1b[0m.", CreatedAt: t0},
			{ID: 4, Kind: "resolve", Author: api.CommentAuthor{Kind: "member", Name: "peter", Handle: "peter"}, CreatedAt: resolved},
		},
		CommentCount: 1, CreatedAt: t0, ResolvedAt: &resolved, ResolvedIn: 3,
	}
	listed := func(ts ...api.Thread) []api.Thread {
		out := make([]api.Thread, len(ts))
		for i, th := range ts {
			th.Comments = th.Comments[:1]
			out[i] = th
		}
		return out
	}
	var (
		query string
		body  string
	)
	read := func(r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		query, body = r.URL.RawQuery, strings.TrimSpace(string(b))
	}
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /v1/artifacts/demo/comments": func(w http.ResponseWriter, r *http.Request) {
			read(r)
			if r.URL.Query().Get("cursor") == "1" {
				reply(w, http.StatusOK, api.ThreadList{Items: listed(second), OpenThreads: new(1)})
				return
			}
			reply(w, http.StatusOK, api.ThreadList{Items: listed(first), NextCursor: "1", OpenThreads: new(1)})
		},
		"GET /v1/artifacts/demo/comments/1": replyWith(http.StatusOK, first),
		"GET /v1/artifacts/demo/comments/2": replyWith(http.StatusOK, second),
		"POST /v1/artifacts/demo/comments": func(w http.ResponseWriter, r *http.Request) {
			read(r)
			var req api.CommentRequest
			_ = json.Unmarshal([]byte(body), &req)
			th := first
			if req.Resolve {
				th = second
			}
			reply(w, http.StatusCreated, th)
		},
		"POST /v1/artifacts/demo/comments/resolve": func(w http.ResponseWriter, r *http.Request) {
			read(r)
			reply(w, http.StatusOK, api.ThreadList{Items: []api.Thread{second}})
		},
		"POST /v1/artifacts/demo/comments/claim": func(w http.ResponseWriter, r *http.Request) {
			read(r)
			mine := first
			mine.Claim = &api.Claim{By: "peter", Until: t0.Add(30 * time.Minute), Mine: true}
			reply(w, http.StatusOK, api.ThreadList{Items: []api.Thread{mine}})
		},
		"GET /v1/comments": func(w http.ResponseWriter, r *http.Request) {
			read(r)
			other := first
			other.Slug = "q3-report"
			reply(w, http.StatusOK, api.ThreadList{Items: listed(other, first)})
		},
	})
	run := func(args ...string) result {
		t.Helper()
		return runCLI(t, nil, append([]string{"--url", srv.URL, "--token", "t"}, args...)...)
	}

	r := run("comments", "list", "demo", "--status", "all", "--version", "1", "--path", "index.html", "--limit", "1")
	want := "THREAD  STATE              VERSION  PATH        ON               BY                 COMMENTS  CLAIM  FIRST COMMENT\n" +
		"#1      open, moved in v3  v1       index.html  \"billed yearly\"  Ana (guest, Acme)  2         ann    Per seat, or per team?\n"
	if r.code != 0 {
		t.Fatalf("list: %+v", r)
	}
	if diff := cmp.Diff(want, r.stdout); diff != "" {
		t.Errorf("list (-want +got):\n%s", diff)
	}
	if query != "limit=1&path=index.html&status=all&version=1" {
		t.Errorf("list query = %q", query)
	}
	if !strings.Contains(r.stderr, "demo has 1 open thread\n") || !strings.Contains(r.stderr, "more: --cursor 1\n") {
		t.Errorf("list stderr = %q, want the open count and the cursor", r.stderr)
	}

	r = run("comments", "list", "demo", "--all")
	want = "THREAD  STATE              VERSION  PATH        ON               BY                     COMMENTS  CLAIM  FIRST COMMENT\n" +
		"#1      open, moved in v3  v1       index.html  \"billed yearly\"  Ana (guest, Acme)      2         ann    Per seat, or per team?\n" +
		"#2      resolved in v3     v2       about.html  the page         Ann Lee (member, ann)  1         -      A typo in the �[31mheading�[0m.\n"
	if diff := cmp.Diff(want, r.stdout); r.code != 0 || diff != "" {
		t.Errorf("list --all: code %d (-want +got):\n%s", r.code, diff)
	}

	r = run("comments", "list", "demo", "--claim")
	if r.code != 0 || body != `{"threads":[1]}` || !strings.Contains(r.stdout, "this key") {
		t.Errorf("list --claim: %+v, claim body %s; want thread 1 claimed and shown as this key's", r, body)
	}

	r = run("comments", "show", "demo", "1")
	want = "demo #1  open, moved in v3\n" +
		"on \"billed yearly\" in index.html, version 1\n" +
		"between \"Team plan,\" and \"per seat.\"\n" +
		"in version 3 the text reads \"billed every year\"\n" +
		"claimed by ann until 2026-10-01T14:30:00+02:00\n" +
		"\nAna (guest, Acme)  2026-10-01T14:00:00+02:00\n" +
		"  Per seat,\n  or per team?\n" +
		"\nagent, via peter  2026-10-01T14:01:00+02:00  (edited)\n" +
		"  Per seat.\n"
	if diff := cmp.Diff(want, r.stdout); r.code != 0 || diff != "" {
		t.Errorf("show: code %d (-want +got):\n%s", r.code, diff)
	}
	r = run("comments", "show", "demo", "2")
	if r.code != 0 || !strings.Contains(r.stdout, "\npeter (member) resolved the thread  2026-10-01T15:00:00+02:00\n") || strings.Contains(r.stdout, "\x1b") {
		t.Errorf("show of a resolved thread: %+v; want the resolve as a line and no escape sequence", r)
	}
	r = run("--json", "comments", "show", "demo", "1")
	var got api.Thread
	if err := json.Unmarshal([]byte(r.stdout), &got); err != nil || got.Number != 1 || len(got.Comments) != 2 {
		t.Errorf("show --json = %q, %v; want the thread as JSON", r.stdout, err)
	}

	r = run("comments", "add", "demo", "--path", "index.html", "--quote", "billed yearly", "--version", "2", "-m", "Per seat?", "--idempotency-key", "k1")
	if r.code != 0 || r.stdout != "opened thread #1 of demo\n" ||
		body != `{"path":"index.html","quote":"billed yearly","version":2,"body":"Per seat?","idempotency_key":"k1"}` {
		t.Errorf("add --path: %+v, body %s", r, body)
	}
	r = run("comments", "add", "demo", "--thread", "2", "--body", "Fixed.", "--resolve", "--agent")
	if r.code != 0 || r.stdout != "commented on and resolved thread #2 of demo\n" || body != `{"thread":2,"body":"Fixed.","resolve":true,"agent":true}` {
		t.Errorf("add --thread --resolve: %+v, body %s", r, body)
	}
	r = runCLIWith(t, nil, strings.NewReader("From stdin,\non two lines.\n"), nil, "--url", srv.URL, "--token", "t", "comments", "add", "demo", "--thread", "1", "-m", "-")
	if r.code != 0 || r.stdout != "commented on thread #1 of demo\n" || body != `{"thread":1,"body":"From stdin,\non two lines.\n"}` {
		t.Errorf("add -m -: %+v, body %s", r, body)
	}
	for name, args := range map[string][]string{
		"neither a thread nor a path": {"comments", "add", "demo", "-m", "x"},
		"a thread and a path":         {"comments", "add", "demo", "--thread", "1", "--path", "index.html", "-m", "x"},
		"a quote with a thread":       {"comments", "add", "demo", "--thread", "1", "--quote", "x", "-m", "x"},
		"resolve with a path":         {"comments", "add", "demo", "--path", "index.html", "--resolve", "-m", "x"},
		"no body":                     {"comments", "add", "demo", "--thread", "1"},
		"reopen with release":         {"comments", "resolve", "demo", "1", "--reopen", "--release"},
		"a status that is none":       {"comments", "list", "demo", "--status", "closed"},
	} {
		if r := run(args...); r.code != 2 {
			t.Errorf("%s: code %d, want 2: %+v", name, r.code, r)
		}
	}

	r = run("comments", "resolve", "demo", "2", "3", "--version", "3")
	if r.code != 0 || r.stdout != "resolved thread #2 of demo in version 3\n" || body != `{"threads":[2,3],"version":3}` {
		t.Errorf("resolve: %+v, body %s", r, body)
	}
	if r := run("comments", "resolve", "demo", "2", "--reopen"); r.code != 0 || r.stdout != "reopened thread #2 of demo\n" || body != `{"threads":[2],"reopen":true}` {
		t.Errorf("resolve --reopen: %+v, body %s", r, body)
	}
	if r := run("comments", "resolve", "demo", "2", "--release", "--agent"); r.code != 0 || r.stdout != "released thread #2 of demo\n" ||
		body != `{"threads":[2],"release":true,"agent":true}` {
		t.Errorf("resolve --release: %+v, body %s", r, body)
	}

	r = run("comments", "inbox", "--limit", "5")
	want = "SLUG       THREAD  STATE              VERSION  PATH        ON               BY                 COMMENTS  CLAIM  FIRST COMMENT\n" +
		"q3-report  #1      open, moved in v3  v1       index.html  \"billed yearly\"  Ana (guest, Acme)  2         ann    Per seat, or per team?\n" +
		"demo       #1      open, moved in v3  v1       index.html  \"billed yearly\"  Ana (guest, Acme)  2         ann    Per seat, or per team?\n"
	if diff := cmp.Diff(want, r.stdout); r.code != 0 || diff != "" || query != "limit=5" {
		t.Errorf("inbox: code %d, query %q (-want +got):\n%s", r.code, query, diff)
	}
}

func TestCommentsAuthorStaysInItsCell(t *testing.T) {
	forged := api.Thread{
		Slug: "demo", Number: 1, Status: "open", Version: 1, Path: "index.html", Anchor: api.Anchor{Kind: "page"},
		Comments: []api.Comment{{ID: 1, Kind: "comment", CreatedAt: t0, Body: "Hi.",
			Author: api.CommentAuthor{Kind: "member", Name: "Mallory\f#3  resolved\vin v9\r\x1b[2K", Handle: "mallory"}}},
		CommentCount: 1, CreatedAt: t0,
	}
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /v1/artifacts/demo/comments":   replyWith(http.StatusOK, api.ThreadList{Items: []api.Thread{forged}}),
		"GET /v1/artifacts/demo/comments/1": replyWith(http.StatusOK, forged),
	})

	r := runCLI(t, nil, "--url", srv.URL, "--token", "t", "comments", "list", "demo")
	want := "THREAD  STATE  VERSION  PATH        ON        BY                                                 COMMENTS  CLAIM  FIRST COMMENT\n" +
		"#1      open   v1       index.html  the page  Mallory #3  resolved in v9 �[2K (member, mallory)  1         -      Hi.\n"
	if diff := cmp.Diff(want, r.stdout); r.code != 0 || diff != "" {
		t.Errorf("comments list with controls in the author's name: code %d (-want +got):\n%s", r.code, diff)
	}

	r = runCLI(t, nil, "--url", srv.URL, "--token", "t", "comments", "show", "demo", "1")
	if line := "\nMallory #3  resolved in v9 �[2K (member, mallory)  2026-10-01T14:00:00+02:00\n"; r.code != 0 || !strings.Contains(r.stdout, line) {
		t.Errorf("comments show with controls in the author's name = %q, want the line %q", r.stdout, line)
	}
}
