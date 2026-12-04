package httpapi

import (
	"net/http"
	"strconv"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/present"
	"github.com/PeterBooker/kazari/internal/review"
)

func (h *userAPI) listComments(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	version, err := queryInt(r, "version")
	if err != nil {
		return err
	}
	limit, err := queryInt(r, "limit")
	if err != nil {
		return err
	}
	q, slug := r.URL.Query(), r.PathValue("slug")
	actor := present.ReviewActor(p, false)
	page, err := h.d.Review.List(r.Context(), actor, review.Query{
		Slug: slug, Status: q.Get("status"), Version: version, Path: q.Get("path"), Cursor: q.Get("cursor"), Limit: limit,
	})
	if err != nil {
		return err
	}
	counts, err := h.d.Review.OpenCounts(r.Context(), []string{slug})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, api.ThreadList{Items: present.Threads(page.Threads, actor, h.o.Now()), NextCursor: page.NextCursor,
		OpenThreads: new(counts[slug])})
	return nil
}

func (h *userAPI) getThread(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	number, err := strconv.Atoi(r.PathValue("number"))
	if err != nil || number < 1 {
		return invalid("the thread must be a positive thread number")
	}
	actor := present.ReviewActor(p, false)
	t, err := h.d.Review.Thread(r.Context(), actor, r.PathValue("slug"), number)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, present.Thread(t, actor, h.o.Now()))
	return nil
}

func (h *userAPI) addComment(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var req api.CommentRequest
	if err := decodeJSON(w, r, jsonLimit, &req, false); err != nil {
		return err
	}
	actor, slug := present.ReviewActor(p, req.Agent), r.PathValue("slug")
	var (
		t   *review.Thread
		err error
	)
	switch {
	case req.Thread < 0:
		return invalid("thread must be a positive thread number")
	case req.Thread > 0:
		if req.Path != "" || req.Quote != "" {
			return invalid("a reply names its thread alone: leave path and quote out")
		}
		t, err = h.d.Review.Reply(r.Context(), actor, review.ReplyRequest{Slug: slug, Thread: req.Thread, Body: req.Body,
			Resolve: req.Resolve, Version: req.Version, Key: req.IdempotencyKey})
	case req.Path == "":
		return invalid("name the thread to reply to, or the path of the file to open a thread on")
	case req.Resolve:
		return invalid("resolve goes with a reply to a thread")
	default:
		t, err = h.d.Review.Open(r.Context(), actor, review.OpenRequest{Slug: slug, Version: req.Version, Path: req.Path,
			Quote: req.Quote, Body: req.Body, Key: req.IdempotencyKey})
	}
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, present.Thread(t, actor, h.o.Now()))
	return nil
}

func (h *userAPI) resolveComments(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var req api.ResolveRequest
	if err := decodeJSON(w, r, jsonLimit, &req, false); err != nil {
		return err
	}
	actor := present.ReviewActor(p, req.Agent)
	ts, err := h.d.Review.Resolve(r.Context(), actor, review.ResolveRequest{Slug: r.PathValue("slug"), Threads: req.Threads,
		Reopen: req.Reopen, Release: req.Release, Version: req.Version})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, api.ThreadList{Items: present.Threads(ts, actor, h.o.Now())})
	return nil
}

func (h *userAPI) claimComments(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var req api.ClaimRequest
	if err := decodeJSON(w, r, jsonLimit, &req, false); err != nil {
		return err
	}
	actor := present.ReviewActor(p, true)
	ts, err := h.d.Review.Claim(r.Context(), actor, r.PathValue("slug"), req.Threads)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, api.ThreadList{Items: present.Threads(ts, actor, h.o.Now())})
	return nil
}

func (h *userAPI) inbox(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	limit, err := queryInt(r, "limit")
	if err != nil {
		return err
	}
	actor := present.ReviewActor(p, false)
	page, err := h.d.Review.Inbox(r.Context(), actor, r.URL.Query().Get("cursor"), limit)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, api.ThreadList{Items: present.Threads(page.Threads, actor, h.o.Now()), NextCursor: page.NextCursor})
	return nil
}
