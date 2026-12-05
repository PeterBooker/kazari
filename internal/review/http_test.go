package review_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/review"
)

func TestComments(t *testing.T) {
	e := newSurface(t, true)
	e.create(e.alice, "demo", func(r *artifact.CreateBody) {
		r.Files = []artifact.FileBody{{Path: "index.html", Content: "<h1>Plans</h1><p>Team plan, billed yearly.</p>"}}
	})
	bob := e.member("bob", nil)
	comments := e.u("/v1/artifacts/demo/comments")
	var opened review.ThreadView
	e.call(http.MethodPost, comments, bob, review.CommentBody{Path: "index.html", Quote: "billed yearly", Body: "Per seat?"}, http.StatusCreated, &opened)
	want := review.ThreadView{
		Slug: "demo", Number: 1, Status: "open", Version: 1, Path: "index.html",
		Anchor:    review.AnchorView{Kind: "text", Quote: &review.Quote{Exact: "billed yearly", Prefix: "Plans Team plan,", Suffix: "."}},
		Placement: &review.PlacementView{Version: 1, State: "bound"},
		Comments: []review.CommentView{{ID: opened.Comments[0].ID, Kind: "comment", Body: "Per seat?", CreatedAt: t0,
			Author: review.AuthorView{Kind: "member", Name: "bob", Handle: "bob"}}},
		CommentCount: 1, CreatedAt: t0,
	}
	if diff := cmp.Diff(want, opened); diff != "" {
		t.Errorf("POST comments with a path and a quote (-want +got):\n%s", diff)
	}

	var replied review.ThreadView
	e.call(http.MethodPost, comments, e.alice, review.CommentBody{Thread: 1, Body: "Per seat.", Agent: true}, http.StatusCreated, &replied)
	if len(replied.Comments) != 2 || replied.Comments[1].Author != (review.AuthorView{Kind: "agent", Name: "alice", Handle: "alice"}) {
		t.Errorf("POST comments with a thread and agent = %+v, want a second comment by an agent of alice", replied.Comments)
	}
	var whole review.ThreadView
	e.call(http.MethodPost, comments, bob, review.CommentBody{Path: "index.html", Body: "Looks good."}, http.StatusCreated, &whole)
	if whole.Number != 2 || whole.Anchor.Kind != "page" {
		t.Errorf("POST comments with a path alone = #%d on a %s anchor, want #2 on the page", whole.Number, whole.Anchor.Kind)
	}

	var got review.ThreadView
	e.call(http.MethodGet, comments+"/1", bob, nil, http.StatusOK, &got)
	if diff := cmp.Diff(replied, got); diff != "" {
		t.Errorf("GET comments/1 differs from the reply's result (-reply +got):\n%s", diff)
	}

	var list review.ThreadList
	e.call(http.MethodGet, comments, bob, nil, http.StatusOK, &list)
	if len(list.Items) != 2 || len(list.Items[0].Comments) != 1 || list.Items[0].CommentCount != 2 || list.OpenThreads == nil || *list.OpenThreads != 2 {
		t.Errorf("GET comments = %+v; want two threads, each with its first comment, and an open count of 2", list)
	}
	e.call(http.MethodGet, comments+"?limit=1", bob, nil, http.StatusOK, &list)
	if len(list.Items) != 1 || list.NextCursor == "" {
		t.Errorf("GET comments?limit=1 = %d threads, next %q; want one and a cursor", len(list.Items), list.NextCursor)
	}
	e.call(http.MethodGet, comments+"?limit=1&cursor="+list.NextCursor, bob, nil, http.StatusOK, &list)
	if len(list.Items) != 1 || list.Items[0].Number != 2 || list.NextCursor != "" {
		t.Errorf("the second page = %+v, want thread 2 and no cursor", list)
	}

	var resolved review.ThreadList
	e.call(http.MethodPost, comments+"/resolve", bob, review.ResolveBody{Threads: []int{2}}, http.StatusOK, &resolved)
	if len(resolved.Items) != 1 || resolved.Items[0].Status != "resolved" || resolved.Items[0].ResolvedIn != 1 {
		t.Errorf("POST comments/resolve = %+v, want thread 2 resolved in version 1", resolved.Items)
	}
	e.call(http.MethodGet, comments, bob, nil, http.StatusOK, &list)
	if len(list.Items) != 1 || *list.OpenThreads != 1 {
		t.Errorf("after a resolve, GET comments lists %d threads with an open count of %d, want 1 and 1", len(list.Items), *list.OpenThreads)
	}
	e.call(http.MethodGet, comments+"?status=resolved&path=index.html&version=1", bob, nil, http.StatusOK, &list)
	if len(list.Items) != 1 || list.Items[0].Number != 2 || *list.OpenThreads != 1 {
		t.Errorf("GET comments?status=resolved = %+v, want thread 2 and an open count still 1", list)
	}
	e.call(http.MethodPost, comments+"/resolve", bob, review.ResolveBody{Threads: []int{2}, Reopen: true}, http.StatusOK, &resolved)
	if resolved.Items[0].Status != "open" {
		t.Errorf("POST comments/resolve with reopen left thread 2 %s", resolved.Items[0].Status)
	}

	for name, c := range map[string]struct {
		method, url string
		body        any
		status      int
		code        string
	}{
		"a quote the file does not hold": {http.MethodPost, comments, review.CommentBody{Path: "index.html", Quote: "billed weekly", Body: "x"}, 409, errcode.AnchorMismatch},
		"neither a thread nor a path":    {http.MethodPost, comments, review.CommentBody{Body: "x"}, 422, errcode.InvalidArgument},
		"a thread and a path":            {http.MethodPost, comments, review.CommentBody{Thread: 1, Path: "index.html", Body: "x"}, 422, errcode.InvalidArgument},
		"resolve on a new thread":        {http.MethodPost, comments, review.CommentBody{Path: "index.html", Body: "x", Resolve: true}, 422, errcode.InvalidArgument},
		"no body":                        {http.MethodPost, comments, review.CommentBody{Thread: 1}, 422, errcode.InvalidArgument},
		"a reply to no thread":           {http.MethodPost, comments, review.CommentBody{Thread: 9, Body: "x"}, 404, errcode.ThreadNotFound},
		"a thread that is none":          {http.MethodGet, comments + "/9", nil, 404, errcode.ThreadNotFound},
		"a thread number that is none":   {http.MethodGet, comments + "/first", nil, 422, errcode.InvalidArgument},
		"a status that is none":          {http.MethodGet, comments + "?status=closed", nil, 422, errcode.InvalidArgument},
		"an artifact that is none":       {http.MethodGet, e.u("/v1/artifacts/missing/comments"), nil, 404, errcode.NotFound},
		"a resolve of no threads":        {http.MethodPost, comments + "/resolve", review.ResolveBody{}, 422, errcode.InvalidArgument},
		"a file the version lacks":       {http.MethodPost, comments, review.CommentBody{Path: "about.html", Body: "x"}, 404, errcode.FileNotFound},
	} {
		e.apiErr(e.jsonReq(c.method, c.url, bob, c.body), c.status, c.code)
		if t.Failed() {
			t.Fatalf("the request with %s", name)
		}
	}
}

func TestCommentClaims(t *testing.T) {
	e := newSurface(t, true)
	e.create(e.alice, "demo")
	bob := e.member("bob", nil)
	comments := e.u("/v1/artifacts/demo/comments")
	for i := range 2 {
		e.call(http.MethodPost, comments, e.alice, review.CommentBody{Path: "index.html", Body: fmt.Sprintf("thread %d", i+1)}, http.StatusCreated, nil)
	}

	var claimed review.ThreadList
	e.call(http.MethodPost, comments+"/claim", bob, review.ClaimBody{Threads: []int{1}}, http.StatusOK, &claimed)
	want := &review.ClaimView{By: "bob", Until: t0.Add(review.DefaultClaimTTL), Mine: true}
	if diff := cmp.Diff(want, claimed.Items[0].Claim); diff != "" {
		t.Errorf("POST comments/claim: the claim (-want +got):\n%s", diff)
	}
	var seen review.ThreadView
	e.call(http.MethodGet, comments+"/1", e.alice, nil, http.StatusOK, &seen)
	if seen.Claim == nil || seen.Claim.Mine || seen.Claim.By != "bob" {
		t.Errorf("another credential sees the claim as %+v, want bob's and not its own", seen.Claim)
	}

	got := e.apiErr(e.jsonReq(http.MethodPost, comments, e.alice, review.CommentBody{Thread: 1, Body: "x"}), http.StatusConflict, errcode.ThreadClaimed)
	if wantMsg := "thread #1 is claimed by bob until " + t0.Add(review.DefaultClaimTTL).Format(time.RFC3339) + "; work on another, or wait"; got.Message != wantMsg {
		t.Errorf("thread_claimed message = %q, want %q", got.Message, wantMsg)
	}
	e.apiErr(e.jsonReq(http.MethodPost, comments+"/resolve", e.alice, review.ResolveBody{Threads: []int{1}}), http.StatusConflict, errcode.ThreadClaimed)
	e.call(http.MethodPost, comments, e.alice, review.CommentBody{Thread: 2, Body: "not claimed"}, http.StatusCreated, nil)

	var released review.ThreadList
	e.call(http.MethodPost, comments+"/resolve", bob, review.ResolveBody{Threads: []int{1}, Release: true}, http.StatusOK, &released)
	if released.Items[0].Claim != nil || released.Items[0].Status != "open" {
		t.Errorf("POST comments/resolve with release = %+v, want thread 1 open and unclaimed", released.Items[0])
	}
	e.call(http.MethodPost, comments, e.alice, review.CommentBody{Thread: 1, Body: "after the release"}, http.StatusCreated, nil)
}

func TestCommentsInbox(t *testing.T) {
	e := newSurface(t, true)
	bob := e.member("bob", nil)
	e.create(e.alice, "mine")
	e.create(bob, "bobs")
	for _, slug := range []string{"mine", "bobs", "mine"} {
		e.call(http.MethodPost, e.u("/v1/artifacts/"+slug+"/comments"), bob, review.CommentBody{Path: "index.html", Body: "on " + slug}, http.StatusCreated, nil)
	}
	var inbox review.ThreadList
	e.call(http.MethodGet, e.u("/v1/comments"), e.alice, nil, http.StatusOK, &inbox)
	if len(inbox.Items) != 2 || inbox.Items[0].Slug != "mine" || inbox.Items[0].Number != 2 || inbox.Items[1].Number != 1 || inbox.OpenThreads != nil {
		t.Errorf("GET /v1/comments for alice = %+v; want her two threads, the newer first, and no count", inbox)
	}
	e.call(http.MethodGet, e.u("/v1/comments?limit=1"), e.alice, nil, http.StatusOK, &inbox)
	if len(inbox.Items) != 1 || inbox.NextCursor == "" {
		t.Errorf("GET /v1/comments?limit=1 = %d threads, next %q", len(inbox.Items), inbox.NextCursor)
	}
	e.call(http.MethodGet, e.u("/v1/comments"), bob, nil, http.StatusOK, &inbox)
	if len(inbox.Items) != 1 || inbox.Items[0].Slug != "bobs" {
		t.Errorf("GET /v1/comments for bob = %+v, want the thread on his artifact", inbox.Items)
	}
}

func TestOpenThreadsOnArtifacts(t *testing.T) {
	e := newSurface(t, true)
	bob := e.member("bob", nil)
	old := e.member("old", []string{auth.ScopeRead})
	e.create(e.alice, "busy")
	e.create(e.alice, "quiet")
	for _, body := range []string{"one", "two", "three"} {
		e.call(http.MethodPost, e.u("/v1/artifacts/busy/comments"), bob, review.CommentBody{Path: "index.html", Body: body}, http.StatusCreated, nil)
	}
	e.call(http.MethodPost, e.u("/v1/artifacts/busy/comments/resolve"), bob, review.ResolveBody{Threads: []int{2}}, http.StatusOK, nil)

	counts := func(l artifact.List) map[string]int {
		out := map[string]int{}
		for _, a := range l.Items {
			out[a.Slug] = a.OpenThreads
		}
		return out
	}
	want := map[string]int{"busy": 2, "quiet": 0}
	var detail artifact.Detail
	e.call(http.MethodGet, e.u("/v1/artifacts/busy"), bob, nil, http.StatusOK, &detail)
	if detail.Artifact.OpenThreads != 2 {
		t.Errorf("GET artifact has open_threads %d, want 2", detail.Artifact.OpenThreads)
	}
	var list artifact.List
	e.call(http.MethodGet, e.u("/v1/artifacts?mine=any"), e.alice, nil, http.StatusOK, &list)
	if diff := cmp.Diff(want, counts(list)); diff != "" {
		t.Errorf("open_threads of GET /v1/artifacts (-want +got):\n%s", diff)
	}
	list = artifact.List{}
	e.call(http.MethodGet, e.a("/v1/artifacts"), e.admin("root"), nil, http.StatusOK, &list)
	if diff := cmp.Diff(want, counts(list)); diff != "" {
		t.Errorf("open_threads of the admin API's list (-want +got):\n%s", diff)
	}

	detail = artifact.Detail{}
	e.call(http.MethodGet, e.u("/v1/artifacts/busy"), old, nil, http.StatusOK, &detail)
	if detail.Artifact.OpenThreads != 0 {
		t.Errorf("GET artifact without artifacts:review has open_threads %d, want it left out", detail.Artifact.OpenThreads)
	}
}

func TestCommentsNeedTheReviewScope(t *testing.T) {
	e := newSurface(t, true)
	e.create(e.alice, "demo")
	old := e.member("old", []string{auth.ScopeRead, auth.ScopeWrite, auth.ScopeShare, auth.ScopeDelete})
	comments := e.u("/v1/artifacts/demo/comments")
	for _, c := range []struct {
		method, url string
		body        any
	}{
		{http.MethodGet, comments, nil},
		{http.MethodGet, comments + "/1", nil},
		{http.MethodPost, comments, review.CommentBody{Path: "index.html", Body: "x"}},
		{http.MethodPost, comments + "/resolve", review.ResolveBody{Threads: []int{1}}},
		{http.MethodPost, comments + "/claim", review.ClaimBody{Threads: []int{1}}},
		{http.MethodGet, e.u("/v1/comments"), nil},
	} {
		if got := e.apiErr(e.jsonReq(c.method, c.url, old, c.body), http.StatusForbidden, errcode.Forbidden); got.Message != `scope "artifacts:review" required` {
			t.Errorf("%s %s without the scope: message %q", c.method, c.url, got.Message)
		}
	}
	e.call(http.MethodGet, e.u("/v1/artifacts/demo"), old, nil, http.StatusOK, nil)

	// Opening a thread reads the file, so it also needs artifacts:read.
	reviewer := e.member("reviewer", []string{auth.ScopeReview})
	e.call(http.MethodPost, comments, e.alice, review.CommentBody{Path: "index.html", Body: "by the owner"}, http.StatusCreated, nil)
	for _, req := range []review.CommentBody{{Path: "index.html", Body: "with the scope alone"}, {Path: "index.html", Quote: "h", Body: "x"}} {
		got := e.apiErr(e.jsonReq(http.MethodPost, comments, reviewer, req), http.StatusForbidden, errcode.Forbidden)
		if want := `scope "artifacts:read" required to open a thread on a file`; got.Message != want {
			t.Errorf("POST comments %+v with artifacts:review alone: message %q, want %q", req, got.Message, want)
		}
	}
	e.call(http.MethodPost, comments, reviewer, review.CommentBody{Thread: 1, Body: "a reply"}, http.StatusCreated, nil)
	e.call(http.MethodPost, comments+"/resolve", reviewer, review.ResolveBody{Threads: []int{1}}, http.StatusOK, nil)
	e.call(http.MethodGet, comments, reviewer, nil, http.StatusOK, nil)
	reader := e.member("reader", []string{auth.ScopeRead, auth.ScopeReview})
	e.call(http.MethodPost, comments, reader, review.CommentBody{Path: "index.html", Body: "with both scopes"}, http.StatusCreated, nil)
}

func TestCommentsWithReviewOff(t *testing.T) {
	e := newSurface(t, false)
	e.create(e.alice, "demo")
	e.apiErr(e.jsonReq(http.MethodGet, e.u("/v1/artifacts/demo/comments"), e.alice, nil), http.StatusNotFound, errcode.ReviewDisabled)
	e.apiErr(e.jsonReq(http.MethodPost, e.u("/v1/artifacts/demo/comments"), e.alice, review.CommentBody{Path: "index.html", Body: "x"}),
		http.StatusNotFound, errcode.ReviewDisabled)
	e.apiErr(e.jsonReq(http.MethodGet, e.u("/v1/comments"), e.alice, nil), http.StatusNotFound, errcode.ReviewDisabled)
}

func TestWriteResultsReportComments(t *testing.T) {
	e := newSurface(t, true)
	e.create(e.alice, "demo", func(r *artifact.CreateBody) {
		r.Files = []artifact.FileBody{{Path: "index.html", Content: "<h1>Plans</h1><p>Team plan, billed yearly per seat.</p>"}}
	})
	comments := e.u("/v1/artifacts/demo/comments")
	for _, c := range []review.CommentBody{
		{Path: "index.html", Quote: "billed yearly per seat", Body: "Per seat?"},
		{Path: "index.html", Quote: "Plans", Body: "Call it Pricing."},
	} {
		e.call(http.MethodPost, comments, e.alice, c, http.StatusCreated, nil)
	}

	var edited artifact.EditResult
	e.call(http.MethodPost, e.u("/v1/artifacts/demo/edit"), e.alice, artifact.EditBody{Path: "index.html",
		Edits: []artifact.Edit{{OldText: "per seat", NewText: "per active seat"}}}, http.StatusOK, &edited)
	if diff := cmp.Diff(&artifact.CommentReport{Open: 2, Moved: []int{1}}, edited.Comments); diff != "" {
		t.Errorf("POST edit: comments (-want +got):\n%s", diff)
	}
	var thread review.ThreadView
	e.call(http.MethodGet, comments+"/1", e.alice, nil, http.StatusOK, &thread)
	if p := thread.Placement; p == nil || p.Version != 2 || p.State != "moved" || p.Quote == nil || p.Quote.Exact != "billed yearly per active seat" {
		t.Errorf("thread 1 after the edit is placed %+v, want moved in version 2 with the words as they read now", p)
	}

	var updated artifact.PublishResult
	e.call(http.MethodPut, e.u("/v1/artifacts/demo"), e.alice, artifact.UpdateBody{Resolves: []int{2},
		Files: []artifact.FileBody{{Path: "index.html", Content: "<h1>Pricing</h1><p>Team plan, billed yearly per active seat.</p>"}}}, http.StatusOK, &updated)
	if diff := cmp.Diff(&artifact.CommentReport{Open: 1}, updated.Comments); diff != "" {
		t.Errorf("PUT with resolves: comments (-want +got):\n%s", diff)
	}
	e.call(http.MethodGet, comments+"/2", e.alice, nil, http.StatusOK, &thread)
	if thread.Status != "resolved" || thread.ResolvedIn != 3 {
		t.Errorf("thread 2 after resolves = %s in version %d, want resolved in version 3", thread.Status, thread.ResolvedIn)
	}

	var published artifact.PublishResult
	e.call(http.MethodPost, e.u("/v1/artifacts/demo/publish"), e.alice, artifact.PublishBody{Version: 3, Resolves: []int{1}}, http.StatusOK, &published)
	if published.Comments != nil {
		t.Errorf("POST publish with the last thread resolved: comments %+v, want none", published.Comments)
	}

	e.apiErr(e.jsonReq(http.MethodPut, e.u("/v1/artifacts/demo"), e.alice, artifact.UpdateBody{Resolves: []int{9},
		Files: []artifact.FileBody{{Path: "index.html", Content: "changed"}}}), http.StatusNotFound, errcode.ThreadNotFound)
	e.apiErr(e.jsonReq(http.MethodPatch, e.u("/v1/artifacts/demo"), e.alice, map[string]any{"name": "Demo", "resolves": []int{1}}),
		http.StatusUnprocessableEntity, errcode.InvalidArgument)
	var detail artifact.Detail
	e.call(http.MethodGet, e.u("/v1/artifacts/demo"), e.alice, nil, http.StatusOK, &detail)
	if detail.Artifact.LatestVersion != 3 {
		t.Errorf("a refused resolves wrote a version: latest is %d, want 3", detail.Artifact.LatestVersion)
	}

	writer := e.member("writer", []string{auth.ScopeRead, auth.ScopeWrite})
	e.call(http.MethodPost, comments, e.alice, review.CommentBody{Path: "index.html", Body: "One more."}, http.StatusCreated, nil)
	var silent artifact.EditResult
	e.call(http.MethodPost, e.u("/v1/artifacts/demo/edit"), writer, artifact.EditBody{Path: "index.html",
		Edits: []artifact.Edit{{OldText: "Pricing", NewText: "Prices"}}}, http.StatusOK, &silent)
	if silent.Comments != nil {
		t.Errorf("without artifacts:review, POST edit has comments %+v, want none", silent.Comments)
	}
	if got := e.apiErr(e.jsonReq(http.MethodPost, e.u("/v1/artifacts/demo/edit"), writer, artifact.EditBody{Path: "index.html", Resolves: []int{3},
		Edits: []artifact.Edit{{OldText: "Prices", NewText: "Price list"}}}), http.StatusForbidden, errcode.Forbidden); !strings.Contains(got.Message, "artifacts:review") {
		t.Errorf("resolves without the scope: %q, want the scope named", got.Message)
	}
}
