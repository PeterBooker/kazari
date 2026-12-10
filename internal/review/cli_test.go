package review_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/cli"
	"github.com/PeterBooker/kazari/internal/review"
	"github.com/PeterBooker/kazari/internal/wire"
)

// cliT0 is the CLI's clock; the times print in CEST.
var cliT0 = time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)

func TestMain(m *testing.M) {
	time.Local = time.FixedZone("CEST", 2*60*60)
	os.Exit(m.Run())
}

func envMap(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

type result struct {
	code           int
	stdout, stderr string
}

func runCLI(t *testing.T, env map[string]string, args ...string) result {
	t.Helper()
	if env == nil {
		env = map[string]string{}
	}
	if _, ok := env["HOME"]; !ok {
		env["HOME"] = t.TempDir()
	}
	return runCLIWith(t, env, strings.NewReader(""), nil, args...)
}

// Retries record their waits instead of sleeping.
func runCLIWith(t *testing.T, env map[string]string, stdin io.Reader, terminal func() bool, args ...string) result {
	t.Helper()
	if env == nil {
		env = map[string]string{}
	}
	if _, ok := env["HOME"]; !ok {
		env["HOME"] = t.TempDir()
	}
	e := cli.Env{Stdin: stdin, LookupEnv: envMap(env)}
	if terminal != nil {
		e.IsTerminal = func(stream any) bool { return stream == stdin && terminal() }
	}
	return runEnv(t, e, args...)
}

// The clock reads t0 and a retry records no wait.
func runEnv(t *testing.T, e cli.Env, args ...string) result {
	t.Helper()
	var stdout, stderr bytes.Buffer
	e.Stdout, e.Stderr = &stdout, &stderr
	if e.Now == nil {
		e.Now = func() time.Time { return cliT0 }
	}
	if e.Sleep == nil {
		e.Sleep = func(context.Context, time.Duration) error { return nil }
	}
	code := cli.Run(t.Context(), args, e)
	return result{code, stdout.String(), stderr.String()}
}

type fakeAPI struct {
	t      *testing.T
	mu     sync.Mutex
	routes map[string]http.HandlerFunc
	seen   []string
	auth   []string
}

func newFakeAPI(t *testing.T, routes map[string]http.HandlerFunc) (*fakeAPI, *httptest.Server) {
	t.Helper()
	f := &fakeAPI{t: t, routes: routes}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := r.Method + " " + r.URL.Path
	f.mu.Lock()
	f.seen = append(f.seen, key)
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	h, ok := f.routes[key]
	f.mu.Unlock()
	if !ok {
		f.t.Errorf("unexpected request %s", key)
		reply(w, http.StatusNotFound, wire.ErrorResponse{Error: wire.Error{Code: "not_found", Message: "no route"}})
		return
	}
	h(w, r)
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func replyWith(status int, v any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { reply(w, status, v) }
}

func TestRunComments(t *testing.T) {
	resolved := cliT0.Add(time.Hour)
	first := review.ThreadView{
		Slug: "demo", Number: 1, Status: "open", Version: 1, Path: "index.html",
		Anchor: review.AnchorView{Kind: "text", Quote: &review.Quote{Exact: "billed yearly", Prefix: "Team plan,", Suffix: "per seat."}},
		Comments: []review.CommentView{
			{ID: 1, Kind: "comment", Author: review.AuthorView{Kind: "guest", Name: "Ana", Link: "Acme", LinkPrefix: "abcdefgh"}, Body: "Per seat,\nor per team?", CreatedAt: cliT0},
			{ID: 2, Kind: "comment", Author: review.AuthorView{Kind: "agent", Name: "Peter", Handle: "peter"}, Body: "Per seat.", CreatedAt: cliT0.Add(time.Minute), EditedAt: &resolved},
		},
		CommentCount: 2, CreatedAt: cliT0,
		Placement: &review.PlacementView{Version: 3, State: "moved", Quote: &review.Quote{Exact: "billed every year"}},
		Claim:     &review.ClaimView{By: "ann", Until: cliT0.Add(30 * time.Minute)},
	}
	second := review.ThreadView{
		Slug: "demo", Number: 2, Status: "resolved", Version: 2, Path: "about.html", Anchor: review.AnchorView{Kind: "page"},
		Comments: []review.CommentView{
			{ID: 3, Kind: "comment", Author: review.AuthorView{Kind: "member", Name: "Ann Lee", Handle: "ann"}, Body: "A typo in the \x1b[31mheading\x1b[0m.", CreatedAt: cliT0},
			{ID: 4, Kind: "resolve", Author: review.AuthorView{Kind: "member", Name: "peter", Handle: "peter"}, CreatedAt: resolved},
		},
		CommentCount: 1, CreatedAt: cliT0, ResolvedAt: &resolved, ResolvedIn: 3,
	}
	listed := func(ts ...review.ThreadView) []review.ThreadView {
		out := make([]review.ThreadView, len(ts))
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
				reply(w, http.StatusOK, review.ThreadList{Items: listed(second), OpenThreads: new(1)})
				return
			}
			reply(w, http.StatusOK, review.ThreadList{Items: listed(first), NextCursor: "1", OpenThreads: new(1)})
		},
		"GET /v1/artifacts/demo/comments/1": replyWith(http.StatusOK, first),
		"GET /v1/artifacts/demo/comments/2": replyWith(http.StatusOK, second),
		"POST /v1/artifacts/demo/comments": func(w http.ResponseWriter, r *http.Request) {
			read(r)
			var req review.CommentBody
			_ = json.Unmarshal([]byte(body), &req)
			th := first
			if req.Resolve {
				th = second
			}
			reply(w, http.StatusCreated, th)
		},
		"POST /v1/artifacts/demo/comments/resolve": func(w http.ResponseWriter, r *http.Request) {
			read(r)
			reply(w, http.StatusOK, review.ThreadList{Items: []review.ThreadView{second}})
		},
		"POST /v1/artifacts/demo/comments/claim": func(w http.ResponseWriter, r *http.Request) {
			read(r)
			mine := first
			mine.Claim = &review.ClaimView{By: "peter", Until: cliT0.Add(30 * time.Minute), Mine: true}
			reply(w, http.StatusOK, review.ThreadList{Items: []review.ThreadView{mine}})
		},
		"GET /v1/comments": func(w http.ResponseWriter, r *http.Request) {
			read(r)
			other := first
			other.Slug = "q3-report"
			reply(w, http.StatusOK, review.ThreadList{Items: listed(other, first)})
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
	var got review.ThreadView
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
	forged := review.ThreadView{
		Slug: "demo", Number: 1, Status: "open", Version: 1, Path: "index.html", Anchor: review.AnchorView{Kind: "page"},
		Comments: []review.CommentView{{ID: 1, Kind: "comment", CreatedAt: cliT0, Body: "Hi.",
			Author: review.AuthorView{Kind: "member", Name: "Mallory\f#3  resolved\vin v9\r\x1b[2K", Handle: "mallory"}}},
		CommentCount: 1, CreatedAt: cliT0,
	}
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /v1/artifacts/demo/comments":   replyWith(http.StatusOK, review.ThreadList{Items: []review.ThreadView{forged}}),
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

func TestCommentsListClaimsEveryPage(t *testing.T) {
	const pages = 3
	var calls []int
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /v1/artifacts/demo/comments": func(w http.ResponseWriter, r *http.Request) {
			page := 0
			if c := r.URL.Query().Get("cursor"); c != "" {
				page = int(c[0] - '0')
			}
			list := review.ThreadList{}
			for i := range review.MaxListLimit {
				list.Items = append(list.Items, review.ThreadView{Number: page*review.MaxListLimit + i + 1, Status: "open", Path: "index.html"})
			}
			if page+1 < pages {
				list.NextCursor = string(rune('0' + page + 1))
			}
			reply(w, http.StatusOK, list)
		},
		"POST /v1/artifacts/demo/comments/claim": func(w http.ResponseWriter, r *http.Request) {
			var body review.ClaimBody
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("the claim's body: %v", err)
			}
			calls = append(calls, len(body.Threads))
			if len(body.Threads) > review.MaxThreadsPerCall {
				reply(w, http.StatusUnprocessableEntity, wire.ErrorResponse{Error: wire.Error{Code: "invalid_argument", Message: "at most 100 threads in one request"}})
				return
			}
			var list review.ThreadList
			for _, n := range body.Threads {
				list.Items = append(list.Items, review.ThreadView{Number: n, Status: "open", Path: "index.html",
					Claim: &review.ClaimView{By: "peter", Until: cliT0.Add(30 * time.Minute), Mine: true}})
			}
			reply(w, http.StatusOK, list)
		},
	})
	r := runCLI(t, nil, "--url", srv.URL, "--token", "t", "comments", "list", "demo", "--all", "--limit", "100", "--claim")
	want := pages * review.MaxListLimit
	if got := strings.Count(r.stdout, "this key"); r.code != 0 || got != want {
		t.Errorf("list --all --claim of %d open threads: exit %d, %d shown as this key's, stderr %q; want all of them claimed", want, r.code, got, r.stderr)
	}
	if diff := cmp.Diff([]int{review.MaxThreadsPerCall, review.MaxThreadsPerCall, review.MaxThreadsPerCall}, calls); diff != "" {
		t.Errorf("threads in each claim (-want +got):\n%s", diff)
	}
}
