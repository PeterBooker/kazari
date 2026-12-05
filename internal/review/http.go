package review

import (
	"context"
	"net/http"
	"strconv"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/httpx"
)

// rest serves the comment routes of the user API; with review off they answer review_disabled.
type rest struct{ s *Service }

func (h rest) routes() []httpx.Route {
	route := func(pattern string, write bool, fn httpx.HandlerFunc) httpx.Route {
		return httpx.Route{Pattern: pattern, Scope: auth.ScopeReview, Write: write, Handler: fn}
	}
	return []httpx.Route{
		route("GET /v1/artifacts/{slug}/comments", false, h.listComments),
		route("GET /v1/artifacts/{slug}/comments/{number}", false, h.getThread),
		route("POST /v1/artifacts/{slug}/comments", true, h.addComment),
		route("POST /v1/artifacts/{slug}/comments/resolve", true, h.resolveComments),
		route("POST /v1/artifacts/{slug}/comments/claim", true, h.claimComments),
		route("GET /v1/comments", false, h.inbox),
	}
}

func (h rest) listComments(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	version, err := httpx.QueryInt(r, "version")
	if err != nil {
		return err
	}
	limit, err := httpx.QueryInt(r, "limit")
	if err != nil {
		return err
	}
	q, slug := r.URL.Query(), r.PathValue("slug")
	actor := ActorOf(p, false)
	page, err := h.s.List(r.Context(), actor, Query{
		Slug: slug, Status: q.Get("status"), Version: version, Path: q.Get("path"), Cursor: q.Get("cursor"), Limit: limit,
	})
	if err != nil {
		return err
	}
	counts, err := h.s.OpenCounts(r.Context(), []string{slug})
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, ThreadList{Items: Views(page.Threads, actor, h.s.now()), NextCursor: page.NextCursor,
		OpenThreads: new(counts[slug])})
	return nil
}

func (h rest) getThread(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	number, err := strconv.Atoi(r.PathValue("number"))
	if err != nil || number < 1 {
		return httpx.Invalid("the thread must be a positive thread number")
	}
	actor := ActorOf(p, false)
	t, err := h.s.Thread(r.Context(), actor, r.PathValue("slug"), number)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, t.View(actor, h.s.now()))
	return nil
}

func (h rest) addComment(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var req CommentBody
	if err := httpx.DecodeJSON(w, r, httpx.JSONLimit, &req, false); err != nil {
		return err
	}
	actor, slug := ActorOf(p, req.Agent), r.PathValue("slug")
	var (
		t   *Thread
		err error
	)
	switch {
	case req.Thread < 0:
		return httpx.Invalid("thread must be a positive thread number")
	case req.Thread > 0:
		if req.Path != "" || req.Quote != "" {
			return httpx.Invalid("a reply names its thread alone: leave path and quote out")
		}
		t, err = h.s.Reply(r.Context(), actor, ReplyRequest{Slug: slug, Thread: req.Thread, Body: req.Body,
			Resolve: req.Resolve, Version: req.Version, Key: req.IdempotencyKey})
	case req.Path == "":
		return httpx.Invalid("name the thread to reply to, or the path of the file to open a thread on")
	case req.Resolve:
		return httpx.Invalid("resolve goes with a reply to a thread")
	case !p.HasScope(auth.ScopeRead):
		return Errorf(ErrForbidden, "scope %q required to open a thread on a file", auth.ScopeRead)
	default:
		t, err = h.s.Open(r.Context(), actor, OpenRequest{Slug: slug, Version: req.Version, Path: req.Path,
			Quote: req.Quote, Body: req.Body, Key: req.IdempotencyKey})
	}
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, t.View(actor, h.s.now()))
	return nil
}

func (h rest) resolveComments(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var req ResolveBody
	if err := httpx.DecodeJSON(w, r, httpx.JSONLimit, &req, false); err != nil {
		return err
	}
	actor := ActorOf(p, req.Agent)
	ts, err := h.s.Resolve(r.Context(), actor, ResolveRequest{Slug: r.PathValue("slug"), Threads: req.Threads,
		Reopen: req.Reopen, Release: req.Release, Version: req.Version})
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, ThreadList{Items: Views(ts, actor, h.s.now())})
	return nil
}

func (h rest) claimComments(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var req ClaimBody
	if err := httpx.DecodeJSON(w, r, httpx.JSONLimit, &req, false); err != nil {
		return err
	}
	actor := ActorOf(p, true)
	ts, err := h.s.Claim(r.Context(), actor, r.PathValue("slug"), req.Threads)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, ThreadList{Items: Views(ts, actor, h.s.now())})
	return nil
}

func (h rest) inbox(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	limit, err := httpx.QueryInt(r, "limit")
	if err != nil {
		return err
	}
	actor := ActorOf(p, false)
	page, err := h.s.Inbox(r.Context(), actor, r.URL.Query().Get("cursor"), limit)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, ThreadList{Items: Views(page.Threads, actor, h.s.now()), NextCursor: page.NextCursor})
	return nil
}

// APIHooks is the comment layer on the REST artifact routes, as httpapi.Comments.
type APIHooks struct{ Service *Service }

// Answering runs before the version is written.
func (h APIHooks) Answering(ctx context.Context, p auth.Principal, slug string, threads []int) error {
	if len(threads) == 0 {
		return nil
	}
	if !p.HasScope(auth.ScopeReview) {
		return Errorf(ErrForbidden, "scope %q required to resolve threads", auth.ScopeReview)
	}
	return h.Service.Resolvable(ctx, ActorOf(p, false), slug, threads)
}

// Answered tells a credential that may not read comments nothing of them.
func (h APIHooks) Answered(ctx context.Context, p auth.Principal, slug string, version int, threads []int) (*artifact.CommentReport, error) {
	if !p.HasScope(auth.ScopeReview) || !h.Service.Enabled() {
		return nil, nil
	}
	if len(threads) > 0 {
		if _, err := h.Service.Resolve(ctx, ActorOf(p, false), ResolveRequest{Slug: slug, Threads: threads, Version: version}); err != nil {
			return nil, err
		}
	}
	report, err := h.Service.Report(ctx, slug, version)
	if err != nil {
		return nil, err
	}
	return report.View(), nil
}

func (h APIHooks) Count(ctx context.Context, p auth.Principal, items []artifact.View) error {
	if !p.HasScope(auth.ScopeReview) {
		return nil
	}
	return h.Service.count(ctx, items)
}

// count sets each artifact's open thread count.
func (s *Service) count(ctx context.Context, items []artifact.View) error {
	if len(items) == 0 {
		return nil
	}
	slugs := make([]string, len(items))
	for i, a := range items {
		slugs[i] = a.Slug
	}
	counts, err := s.OpenCounts(ctx, slugs)
	if err != nil {
		return err
	}
	setOpenThreads(items, counts)
	return nil
}

func setOpenThreads(items []artifact.View, counts map[string]int) {
	for i := range items {
		items[i].OpenThreads = counts[items[i].Slug]
	}
}
