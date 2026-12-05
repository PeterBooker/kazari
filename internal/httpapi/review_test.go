package httpapi_test

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/review"
)

func TestComments(t *testing.T) {
	e := newEnv(t, config{})
	e.create(e.alice, "demo", func(r *api.CreateArtifactRequest) {
		r.Files = []api.FileInput{{Path: "index.html", Content: "<h1>Plans</h1><p>Team plan, billed yearly.</p>"}}
	})
	bob := e.member("bob", nil)
	comments := e.u("/v1/artifacts/demo/comments")
	var opened api.Thread
	e.call(http.MethodPost, comments, bob, api.CommentRequest{Path: "index.html", Quote: "billed yearly", Body: "Per seat?"}, http.StatusCreated, &opened)
	want := api.Thread{
		Slug: "demo", Number: 1, Status: "open", Version: 1, Path: "index.html",
		Anchor:    api.Anchor{Kind: "text", Quote: &api.AnchorQuote{Exact: "billed yearly", Prefix: "Plans Team plan,", Suffix: "."}},
		Placement: &api.Placement{Version: 1, State: "bound"},
		Comments: []api.Comment{{ID: opened.Comments[0].ID, Kind: "comment", Body: "Per seat?", CreatedAt: t0,
			Author: api.CommentAuthor{Kind: "member", Name: "bob", Handle: "bob"}}},
		CommentCount: 1, CreatedAt: t0,
	}
	if diff := cmp.Diff(want, opened); diff != "" {
		t.Errorf("POST comments with a path and a quote (-want +got):\n%s", diff)
	}

	var replied api.Thread
	e.call(http.MethodPost, comments, e.alice, api.CommentRequest{Thread: 1, Body: "Per seat.", Agent: true}, http.StatusCreated, &replied)
	if len(replied.Comments) != 2 || replied.Comments[1].Author != (api.CommentAuthor{Kind: "agent", Name: "alice", Handle: "alice"}) {
		t.Errorf("POST comments with a thread and agent = %+v, want a second comment by an agent of alice", replied.Comments)
	}
	var whole api.Thread
	e.call(http.MethodPost, comments, bob, api.CommentRequest{Path: "index.html", Body: "Looks good."}, http.StatusCreated, &whole)
	if whole.Number != 2 || whole.Anchor.Kind != "page" {
		t.Errorf("POST comments with a path alone = #%d on a %s anchor, want #2 on the page", whole.Number, whole.Anchor.Kind)
	}

	var got api.Thread
	e.call(http.MethodGet, comments+"/1", bob, nil, http.StatusOK, &got)
	if diff := cmp.Diff(replied, got); diff != "" {
		t.Errorf("GET comments/1 differs from the reply's result (-reply +got):\n%s", diff)
	}

	var list api.ThreadList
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

	var resolved api.ThreadList
	e.call(http.MethodPost, comments+"/resolve", bob, api.ResolveRequest{Threads: []int{2}}, http.StatusOK, &resolved)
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
	e.call(http.MethodPost, comments+"/resolve", bob, api.ResolveRequest{Threads: []int{2}, Reopen: true}, http.StatusOK, &resolved)
	if resolved.Items[0].Status != "open" {
		t.Errorf("POST comments/resolve with reopen left thread 2 %s", resolved.Items[0].Status)
	}

	for name, c := range map[string]struct {
		method, url string
		body        any
		status      int
		code        string
	}{
		"a quote the file does not hold": {http.MethodPost, comments, api.CommentRequest{Path: "index.html", Quote: "billed weekly", Body: "x"}, 409, api.CodeAnchorMismatch},
		"neither a thread nor a path":    {http.MethodPost, comments, api.CommentRequest{Body: "x"}, 422, api.CodeInvalidArgument},
		"a thread and a path":            {http.MethodPost, comments, api.CommentRequest{Thread: 1, Path: "index.html", Body: "x"}, 422, api.CodeInvalidArgument},
		"resolve on a new thread":        {http.MethodPost, comments, api.CommentRequest{Path: "index.html", Body: "x", Resolve: true}, 422, api.CodeInvalidArgument},
		"no body":                        {http.MethodPost, comments, api.CommentRequest{Thread: 1}, 422, api.CodeInvalidArgument},
		"a reply to no thread":           {http.MethodPost, comments, api.CommentRequest{Thread: 9, Body: "x"}, 404, api.CodeThreadNotFound},
		"a thread that is none":          {http.MethodGet, comments + "/9", nil, 404, api.CodeThreadNotFound},
		"a thread number that is none":   {http.MethodGet, comments + "/first", nil, 422, api.CodeInvalidArgument},
		"a status that is none":          {http.MethodGet, comments + "?status=closed", nil, 422, api.CodeInvalidArgument},
		"an artifact that is none":       {http.MethodGet, e.u("/v1/artifacts/missing/comments"), nil, 404, api.CodeNotFound},
		"a resolve of no threads":        {http.MethodPost, comments + "/resolve", api.ResolveRequest{}, 422, api.CodeInvalidArgument},
		"a file the version lacks":       {http.MethodPost, comments, api.CommentRequest{Path: "about.html", Body: "x"}, 404, api.CodeFileNotFound},
	} {
		e.apiErr(e.jsonReq(c.method, c.url, bob, c.body), c.status, c.code)
		if t.Failed() {
			t.Fatalf("the request with %s", name)
		}
	}
}

func TestCommentClaims(t *testing.T) {
	e := newEnv(t, config{})
	e.create(e.alice, "demo")
	bob := e.member("bob", nil)
	comments := e.u("/v1/artifacts/demo/comments")
	for i := range 2 {
		e.call(http.MethodPost, comments, e.alice, api.CommentRequest{Path: "index.html", Body: fmt.Sprintf("thread %d", i+1)}, http.StatusCreated, nil)
	}

	var claimed api.ThreadList
	e.call(http.MethodPost, comments+"/claim", bob, api.ClaimRequest{Threads: []int{1}}, http.StatusOK, &claimed)
	want := &api.Claim{By: "bob", Until: t0.Add(review.DefaultClaimTTL), Mine: true}
	if diff := cmp.Diff(want, claimed.Items[0].Claim); diff != "" {
		t.Errorf("POST comments/claim: the claim (-want +got):\n%s", diff)
	}
	var seen api.Thread
	e.call(http.MethodGet, comments+"/1", e.alice, nil, http.StatusOK, &seen)
	if seen.Claim == nil || seen.Claim.Mine || seen.Claim.By != "bob" {
		t.Errorf("another credential sees the claim as %+v, want bob's and not its own", seen.Claim)
	}

	got := e.apiErr(e.jsonReq(http.MethodPost, comments, e.alice, api.CommentRequest{Thread: 1, Body: "x"}), http.StatusConflict, api.CodeThreadClaimed)
	if wantMsg := "thread #1 is claimed by bob until " + t0.Add(review.DefaultClaimTTL).Format(time.RFC3339) + "; work on another, or wait"; got.Message != wantMsg {
		t.Errorf("thread_claimed message = %q, want %q", got.Message, wantMsg)
	}
	e.apiErr(e.jsonReq(http.MethodPost, comments+"/resolve", e.alice, api.ResolveRequest{Threads: []int{1}}), http.StatusConflict, api.CodeThreadClaimed)
	e.call(http.MethodPost, comments, e.alice, api.CommentRequest{Thread: 2, Body: "not claimed"}, http.StatusCreated, nil)

	var released api.ThreadList
	e.call(http.MethodPost, comments+"/resolve", bob, api.ResolveRequest{Threads: []int{1}, Release: true}, http.StatusOK, &released)
	if released.Items[0].Claim != nil || released.Items[0].Status != "open" {
		t.Errorf("POST comments/resolve with release = %+v, want thread 1 open and unclaimed", released.Items[0])
	}
	e.call(http.MethodPost, comments, e.alice, api.CommentRequest{Thread: 1, Body: "after the release"}, http.StatusCreated, nil)
}

func TestCommentsInbox(t *testing.T) {
	e := newEnv(t, config{})
	bob := e.member("bob", nil)
	e.create(e.alice, "mine")
	e.create(bob, "bobs")
	for _, slug := range []string{"mine", "bobs", "mine"} {
		e.call(http.MethodPost, e.u("/v1/artifacts/"+slug+"/comments"), bob, api.CommentRequest{Path: "index.html", Body: "on " + slug}, http.StatusCreated, nil)
	}
	var inbox api.ThreadList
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

// An artifact says how many threads it has open, to a credential that may
// read comments.
func TestOpenThreadsOnArtifacts(t *testing.T) {
	e := newEnv(t, config{})
	bob := e.member("bob", nil)
	old := e.member("old", []string{auth.ScopeRead})
	e.create(e.alice, "busy")
	e.create(e.alice, "quiet")
	for _, body := range []string{"one", "two", "three"} {
		e.call(http.MethodPost, e.u("/v1/artifacts/busy/comments"), bob, api.CommentRequest{Path: "index.html", Body: body}, http.StatusCreated, nil)
	}
	e.call(http.MethodPost, e.u("/v1/artifacts/busy/comments/resolve"), bob, api.ResolveRequest{Threads: []int{2}}, http.StatusOK, nil)

	counts := func(l api.ArtifactList) map[string]int {
		out := map[string]int{}
		for _, a := range l.Items {
			out[a.Slug] = a.OpenThreads
		}
		return out
	}
	want := map[string]int{"busy": 2, "quiet": 0}
	var detail api.ArtifactDetail
	e.call(http.MethodGet, e.u("/v1/artifacts/busy"), bob, nil, http.StatusOK, &detail)
	if detail.Artifact.OpenThreads != 2 {
		t.Errorf("GET artifact has open_threads %d, want 2", detail.Artifact.OpenThreads)
	}
	var list api.ArtifactList
	e.call(http.MethodGet, e.u("/v1/artifacts?mine=any"), e.alice, nil, http.StatusOK, &list)
	if diff := cmp.Diff(want, counts(list)); diff != "" {
		t.Errorf("open_threads of GET /v1/artifacts (-want +got):\n%s", diff)
	}
	list = api.ArtifactList{}
	e.call(http.MethodGet, e.a("/v1/artifacts"), e.admin("root"), nil, http.StatusOK, &list)
	if diff := cmp.Diff(want, counts(list)); diff != "" {
		t.Errorf("open_threads of the admin API's list (-want +got):\n%s", diff)
	}

	detail = api.ArtifactDetail{}
	e.call(http.MethodGet, e.u("/v1/artifacts/busy"), old, nil, http.StatusOK, &detail)
	if detail.Artifact.OpenThreads != 0 {
		t.Errorf("GET artifact without artifacts:review has open_threads %d, want it left out", detail.Artifact.OpenThreads)
	}
}

// A key issued before review has no artifacts:review, and keeps every route
// it had.
func TestCommentsNeedTheReviewScope(t *testing.T) {
	e := newEnv(t, config{})
	e.create(e.alice, "demo")
	old := e.member("old", []string{auth.ScopeRead, auth.ScopeWrite, auth.ScopeShare, auth.ScopeDelete})
	comments := e.u("/v1/artifacts/demo/comments")
	for _, c := range []struct {
		method, url string
		body        any
	}{
		{http.MethodGet, comments, nil},
		{http.MethodGet, comments + "/1", nil},
		{http.MethodPost, comments, api.CommentRequest{Path: "index.html", Body: "x"}},
		{http.MethodPost, comments + "/resolve", api.ResolveRequest{Threads: []int{1}}},
		{http.MethodPost, comments + "/claim", api.ClaimRequest{Threads: []int{1}}},
		{http.MethodGet, e.u("/v1/comments"), nil},
	} {
		if got := e.apiErr(e.jsonReq(c.method, c.url, old, c.body), http.StatusForbidden, api.CodeForbidden); got.Message != `scope "artifacts:review" required` {
			t.Errorf("%s %s without the scope: message %q", c.method, c.url, got.Message)
		}
	}
	e.call(http.MethodGet, e.u("/v1/artifacts/demo"), old, nil, http.StatusOK, nil)

	// Opening a thread on a file reads the file, so it needs artifacts:read
	// as well; the rest of the comments need artifacts:review alone.
	reviewer := e.member("reviewer", []string{auth.ScopeReview})
	e.call(http.MethodPost, comments, e.alice, api.CommentRequest{Path: "index.html", Body: "by the owner"}, http.StatusCreated, nil)
	for _, req := range []api.CommentRequest{{Path: "index.html", Body: "with the scope alone"}, {Path: "index.html", Quote: "h", Body: "x"}} {
		got := e.apiErr(e.jsonReq(http.MethodPost, comments, reviewer, req), http.StatusForbidden, api.CodeForbidden)
		if want := `scope "artifacts:read" required to open a thread on a file`; got.Message != want {
			t.Errorf("POST comments %+v with artifacts:review alone: message %q, want %q", req, got.Message, want)
		}
	}
	e.call(http.MethodPost, comments, reviewer, api.CommentRequest{Thread: 1, Body: "a reply"}, http.StatusCreated, nil)
	e.call(http.MethodPost, comments+"/resolve", reviewer, api.ResolveRequest{Threads: []int{1}}, http.StatusOK, nil)
	e.call(http.MethodGet, comments, reviewer, nil, http.StatusOK, nil)
	reader := e.member("reader", []string{auth.ScopeRead, auth.ScopeReview})
	e.call(http.MethodPost, comments, reader, api.CommentRequest{Path: "index.html", Body: "with both scopes"}, http.StatusCreated, nil)
}

func TestCommentsWithReviewOff(t *testing.T) {
	e := newEnv(t, config{review: review.Options{Disabled: true}})
	e.create(e.alice, "demo")
	e.apiErr(e.jsonReq(http.MethodGet, e.u("/v1/artifacts/demo/comments"), e.alice, nil), http.StatusNotFound, api.CodeReviewDisabled)
	e.apiErr(e.jsonReq(http.MethodPost, e.u("/v1/artifacts/demo/comments"), e.alice, api.CommentRequest{Path: "index.html", Body: "x"}),
		http.StatusNotFound, api.CodeReviewDisabled)
	e.apiErr(e.jsonReq(http.MethodGet, e.u("/v1/comments"), e.alice, nil), http.StatusNotFound, api.CodeReviewDisabled)
}

// Review is a field of the artifact, off until a request turns it on, and a
// change of it alone adds no version.
func TestReviewSwitch(t *testing.T) {
	e := newEnv(t, config{})
	if res := e.create(e.alice, "plain"); res.Artifact.Review {
		t.Errorf("POST /v1/artifacts without review: the artifact has review on, want off")
	}
	raw, err := io.ReadAll(e.send(req{method: http.MethodGet, url: e.u("/v1/artifacts/plain"), token: e.alice}).Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"review":false`) {
		t.Errorf(`GET /v1/artifacts/plain = %s, want "review":false in it`, raw)
	}

	if res := e.create(e.alice, "demo", func(r *api.CreateArtifactRequest) { r.Review = true }); !res.Artifact.Review {
		t.Errorf(`POST /v1/artifacts with "review": true: the artifact has review off, want on`)
	}
	url := e.u("/v1/artifacts/demo")
	stored := func() api.Artifact {
		t.Helper()
		var d api.ArtifactDetail
		e.call(http.MethodGet, url, e.alice, nil, http.StatusOK, &d)
		return d.Artifact
	}
	if !stored().Review {
		t.Errorf("GET /v1/artifacts/demo after the create: review off, want on")
	}

	for _, c := range []struct {
		method string
		review bool
	}{
		{http.MethodPatch, false},
		{http.MethodPatch, true},
		{http.MethodPut, false},
		{http.MethodPut, true},
		{http.MethodPut, true},
	} {
		var res api.PublishResult
		e.call(c.method, url, e.alice, api.UpdateArtifactRequest{Review: &c.review}, http.StatusOK, &res)
		if res.Artifact.Review != c.review || res.Version != 1 || res.Artifact.LatestVersion != 1 {
			t.Errorf(`%s with "review": %t = review %t, version %d, latest %d; want review %t and version 1 still`,
				c.method, c.review, res.Artifact.Review, res.Version, res.Artifact.LatestVersion, c.review)
		}
		if got := stored(); got.Review != c.review || got.LatestVersion != 1 {
			t.Errorf(`after %s with "review": %t, GET has review %t and latest version %d; want %t and 1`,
				c.method, c.review, got.Review, got.LatestVersion, c.review)
		}
	}

	var res api.PublishResult
	e.call(http.MethodPatch, url, e.alice, api.UpdateArtifactRequest{Name: new("Demo")}, http.StatusOK, &res)
	if !res.Artifact.Review {
		t.Errorf("PATCH of the name alone turned review off")
	}
	e.call(http.MethodPut, url, e.alice, api.UpdateArtifactRequest{Review: new(false),
		Files: []api.FileInput{{Path: "index.html", Content: "<h1>second</h1>"}}}, http.StatusOK, &res)
	if res.Artifact.Review || res.Version != 2 {
		t.Errorf(`PUT with files and "review": false = review %t, version %d; want off and version 2`, res.Artifact.Review, res.Version)
	}

	body, ct := multipartBody(t, part{"manifest", []byte(`{"review":true}`)})
	e.expect(e.send(req{method: http.MethodPut, url: url, token: e.alice, body: body, contentType: ct}), http.StatusOK, &res)
	if !res.Artifact.Review || res.Artifact.LatestVersion != 2 {
		t.Errorf(`multipart PUT with a manifest of "review": true = review %t, latest %d; want on and 2`, res.Artifact.Review, res.Artifact.LatestVersion)
	}

	body, ct = multipartBody(t,
		part{"manifest", mustJSON(t, api.CreateManifest{Slug: "bundle", Review: true})},
		part{"bundle", tarGz(t, tarEntry{name: "index.html", body: "<h1>bundle</h1>"})},
	)
	e.expect(e.send(req{method: http.MethodPost, url: e.u("/v1/artifacts"), token: e.alice, body: body, contentType: ct}),
		http.StatusCreated, &res)
	if !res.Artifact.Review {
		t.Errorf(`multipart POST with "review": true in the manifest: the artifact has review off, want on`)
	}

	e.call(http.MethodPut, e.u("/v1/artifacts/absent?create=true"), e.alice, api.UpdateArtifactRequest{Review: new(true),
		Files: []api.FileInput{{Path: "index.html", Content: "<h1>absent</h1>"}}}, http.StatusCreated, &res)
	if !res.Artifact.Review {
		t.Errorf(`PUT ?create=true with "review": true: the artifact has review off, want on`)
	}

	// The switch is the artifact's content as its name is: artifacts:share
	// alone, which sets the visibility, does not flip it.
	sharer := e.member("sharer", []string{auth.ScopeRead, auth.ScopeShare})
	e.apiErr(e.jsonReq(http.MethodPatch, e.u("/v1/artifacts/plain"), sharer, api.UpdateArtifactRequest{Review: new(true)}),
		http.StatusForbidden, api.CodeForbidden)
}

// Where the instance keeps no comments, review cannot be turned on: the
// page would wait for a layer that never comes.
func TestReviewSwitchWithReviewOff(t *testing.T) {
	const want = "comments are turned off on this instance, so review cannot be turned on for a page"
	e := newEnv(t, config{review: review.Options{Disabled: true}})
	e.create(e.alice, "demo")
	url := e.u("/v1/artifacts/demo")
	files := []api.FileInput{{Path: "index.html", Content: "<h1>new</h1>"}}
	manifest, ct := multipartBody(t,
		part{"manifest", mustJSON(t, api.CreateManifest{Slug: "bundle", Review: true})},
		part{"bundle", tarGz(t, tarEntry{name: "index.html", body: "<h1>bundle</h1>"})},
	)
	for _, c := range []struct {
		name string
		resp *http.Response
	}{
		{"POST", e.jsonReq(http.MethodPost, e.u("/v1/artifacts"), e.alice, api.CreateArtifactRequest{Slug: "new", Review: true, Files: files})},
		{"multipart POST", e.send(req{method: http.MethodPost, url: e.u("/v1/artifacts"), token: e.alice, body: manifest, contentType: ct})},
		{"PATCH", e.jsonReq(http.MethodPatch, url, e.alice, api.UpdateArtifactRequest{Review: new(true)})},
		{"PUT", e.jsonReq(http.MethodPut, url, e.alice, api.UpdateArtifactRequest{Review: new(true)})},
		{"PUT with files", e.jsonReq(http.MethodPut, url, e.alice, api.UpdateArtifactRequest{Review: new(true), Files: files})},
		{"PUT ?create=true", e.jsonReq(http.MethodPut, e.u("/v1/artifacts/absent?create=true"), e.alice, api.UpdateArtifactRequest{Review: new(true), Files: files})},
	} {
		if got := e.apiErr(c.resp, http.StatusUnprocessableEntity, api.CodeInvalidArgument); got.Message != want {
			t.Errorf(`%s with "review": true: message %q, want %q`, c.name, got.Message, want)
		}
	}
	for _, slug := range []string{"new", "bundle", "absent"} {
		e.apiErr(e.jsonReq(http.MethodGet, e.u("/v1/artifacts/"+slug), e.alice, nil), http.StatusNotFound, api.CodeNotFound)
	}
	var res api.PublishResult
	e.call(http.MethodPatch, url, e.alice, api.UpdateArtifactRequest{Review: new(false)}, http.StatusOK, &res)
	if res.Artifact.Review || res.Artifact.LatestVersion != 1 {
		t.Errorf(`PATCH with "review": false = review %t, latest %d; want off and the one version, as the refused PUT with files left it`,
			res.Artifact.Review, res.Artifact.LatestVersion)
	}
}

func TestWriteResultsReportComments(t *testing.T) {
	e := newEnv(t, config{})
	e.create(e.alice, "demo", func(r *api.CreateArtifactRequest) {
		r.Files = []api.FileInput{{Path: "index.html", Content: "<h1>Plans</h1><p>Team plan, billed yearly per seat.</p>"}}
	})
	comments := e.u("/v1/artifacts/demo/comments")
	for _, c := range []api.CommentRequest{
		{Path: "index.html", Quote: "billed yearly per seat", Body: "Per seat?"},
		{Path: "index.html", Quote: "Plans", Body: "Call it Pricing."},
	} {
		e.call(http.MethodPost, comments, e.alice, c, http.StatusCreated, nil)
	}

	var edited api.EditResult
	e.call(http.MethodPost, e.u("/v1/artifacts/demo/edit"), e.alice, api.EditRequest{Path: "index.html",
		Edits: []api.Edit{{OldText: "per seat", NewText: "per active seat"}}}, http.StatusOK, &edited)
	if diff := cmp.Diff(&api.CommentReport{Open: 2, Moved: []int{1}}, edited.Comments); diff != "" {
		t.Errorf("POST edit: comments (-want +got):\n%s", diff)
	}
	var thread api.Thread
	e.call(http.MethodGet, comments+"/1", e.alice, nil, http.StatusOK, &thread)
	if p := thread.Placement; p == nil || p.Version != 2 || p.State != "moved" || p.Quote == nil || p.Quote.Exact != "billed yearly per active seat" {
		t.Errorf("thread 1 after the edit is placed %+v, want moved in version 2 with the words as they read now", p)
	}

	var updated api.PublishResult
	e.call(http.MethodPut, e.u("/v1/artifacts/demo"), e.alice, api.UpdateArtifactRequest{Resolves: []int{2},
		Files: []api.FileInput{{Path: "index.html", Content: "<h1>Pricing</h1><p>Team plan, billed yearly per active seat.</p>"}}}, http.StatusOK, &updated)
	if diff := cmp.Diff(&api.CommentReport{Open: 1}, updated.Comments); diff != "" {
		t.Errorf("PUT with resolves: comments (-want +got):\n%s", diff)
	}
	e.call(http.MethodGet, comments+"/2", e.alice, nil, http.StatusOK, &thread)
	if thread.Status != "resolved" || thread.ResolvedIn != 3 {
		t.Errorf("thread 2 after resolves = %s in version %d, want resolved in version 3", thread.Status, thread.ResolvedIn)
	}

	var published api.PublishResult
	e.call(http.MethodPost, e.u("/v1/artifacts/demo/publish"), e.alice, api.PublishRequest{Version: 3, Resolves: []int{1}}, http.StatusOK, &published)
	if published.Comments != nil {
		t.Errorf("POST publish with the last thread resolved: comments %+v, want none", published.Comments)
	}

	e.apiErr(e.jsonReq(http.MethodPut, e.u("/v1/artifacts/demo"), e.alice, api.UpdateArtifactRequest{Resolves: []int{9},
		Files: []api.FileInput{{Path: "index.html", Content: "changed"}}}), http.StatusNotFound, api.CodeThreadNotFound)
	e.apiErr(e.jsonReq(http.MethodPatch, e.u("/v1/artifacts/demo"), e.alice, map[string]any{"name": "Demo", "resolves": []int{1}}),
		http.StatusUnprocessableEntity, api.CodeInvalidArgument)
	var detail api.ArtifactDetail
	e.call(http.MethodGet, e.u("/v1/artifacts/demo"), e.alice, nil, http.StatusOK, &detail)
	if detail.Artifact.LatestVersion != 3 {
		t.Errorf("a refused resolves wrote a version: latest is %d, want 3", detail.Artifact.LatestVersion)
	}

	writer := e.member("writer", []string{auth.ScopeRead, auth.ScopeWrite})
	e.call(http.MethodPost, comments, e.alice, api.CommentRequest{Path: "index.html", Body: "One more."}, http.StatusCreated, nil)
	var silent api.EditResult
	e.call(http.MethodPost, e.u("/v1/artifacts/demo/edit"), writer, api.EditRequest{Path: "index.html",
		Edits: []api.Edit{{OldText: "Pricing", NewText: "Prices"}}}, http.StatusOK, &silent)
	if silent.Comments != nil {
		t.Errorf("without artifacts:review, POST edit has comments %+v, want none", silent.Comments)
	}
	if got := e.apiErr(e.jsonReq(http.MethodPost, e.u("/v1/artifacts/demo/edit"), writer, api.EditRequest{Path: "index.html", Resolves: []int{3},
		Edits: []api.Edit{{OldText: "Prices", NewText: "Price list"}}}), http.StatusForbidden, api.CodeForbidden); !strings.Contains(got.Message, "artifacts:review") {
		t.Errorf("resolves without the scope: %q, want the scope named", got.Message)
	}
}
