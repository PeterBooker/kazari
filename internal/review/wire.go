package review

import (
	"time"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
)

// ThreadView is a thread as the REST API and the MCP tools return it. Number names it
// within its artifact.
type ThreadView struct {
	Slug   string `json:"slug"`
	Number int    `json:"number"`
	Status string `json:"status"`
	// Version and Path are where the thread was written: the version shown
	// and the file behind the page.
	Version   int            `json:"version"`
	Path      string         `json:"path"`
	Anchor    AnchorView     `json:"anchor"`
	Placement *PlacementView `json:"placement,omitempty"`
	// Comments are oldest first: every one, or in a listing the first.
	// CommentCount counts those a person can read.
	Comments     []CommentView `json:"comments"`
	CommentCount int           `json:"comment_count"`
	CreatedAt    time.Time     `json:"created_at"`
	ResolvedAt   *time.Time    `json:"resolved_at,omitempty"`
	ResolvedIn   int           `json:"resolved_in,omitempty"`
	Claim        *ClaimView    `json:"claim,omitempty"`
}

// AnchorView is what a thread points at. Kind is text (Quote is set), element,
// point (a spot of Element, as fractions of its box) or page.
type AnchorView struct {
	Kind     string    `json:"kind"`
	Hash     string    `json:"hash,omitempty"`
	Quote    *Quote    `json:"quote,omitempty"`
	Element  *Element  `json:"element,omitempty"`
	Point    *Point    `json:"point,omitempty"`
	Viewport *Viewport `json:"viewport,omitempty"`
}

// PlacementView is where a version left a thread's anchor. State is bound (as
// written), moved (similar text, in Quote), gone or unknown (the stored
// file never held it, so only a browser can say).
type PlacementView struct {
	Version int    `json:"version"`
	State   string `json:"state"`
	Quote   *Quote `json:"quote,omitempty"`
}

// CommentView is one row of a thread. Kind is comment, resolve or reopen; the
// last two have no body.
type CommentView struct {
	ID        int64      `json:"id"`
	Kind      string     `json:"kind"`
	Author    AuthorView `json:"author"`
	Body      string     `json:"body,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	EditedAt  *time.Time `json:"edited_at,omitempty"`
	Deleted   bool       `json:"deleted,omitempty"`
}

// AuthorView is who wrote a comment. Kind is member, agent (written
// with the credential of the user Handle names) or guest (someone outside
// the instance, who typed Name on the share link that Link labels).
type AuthorView struct {
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Handle     string `json:"handle,omitempty"`
	Link       string `json:"link,omitempty"`
	LinkPrefix string `json:"link_prefix,omitempty"`
}

// ClaimView is a credential working on a thread until a time. Mine is whether
// it is the credential of this request.
type ClaimView struct {
	By    string    `json:"by"`
	Until time.Time `json:"until"`
	Mine  bool      `json:"mine"`
}

// ThreadList is one page of threads. OpenThreads counts the artifact's open
// threads, whatever the filter; a listing across artifacts leaves it out.
type ThreadList struct {
	Items       []ThreadView `json:"items"`
	NextCursor  string       `json:"next_cursor,omitempty"`
	OpenThreads *int         `json:"open_threads,omitempty"`
}

// CommentBody is POST /artifacts/{slug}/comments: a reply to Thread, or
// a new thread on Path, at Quote when it is set and on the whole file
// otherwise. Version is the version a new thread is about (0 for the
// published one), or the one a resolving reply names.
type CommentBody struct {
	Thread  int    `json:"thread,omitempty"`
	Path    string `json:"path,omitempty"`
	Quote   string `json:"quote,omitempty"`
	Version int    `json:"version,omitempty"`
	Body    string `json:"body"`
	Resolve bool   `json:"resolve,omitempty"`
	// Agent marks the comment as written by an agent with this credential,
	// not by its person.
	Agent          bool   `json:"agent,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

// ResolveBody is POST /artifacts/{slug}/comments/resolve: resolve the
// threads, or reopen them, or release the claims on them. Version is the
// version that answers them, 0 for the latest.
type ResolveBody struct {
	Threads []int `json:"threads"`
	Reopen  bool  `json:"reopen,omitempty"`
	Release bool  `json:"release,omitempty"`
	Version int   `json:"version,omitempty"`
	Agent   bool  `json:"agent,omitempty"`
}

type ClaimBody struct {
	Threads []int `json:"threads"`
}

// ActorOf is who a request's principal writes as: an agent with its credential, or its person.
func ActorOf(p auth.Principal, agent bool) Actor {
	kind := AuthorMember
	if agent {
		kind = AuthorAgent
	}
	return Actor{Actor: artifact.ActorOf(p), Kind: kind}
}

// View marks the asking actor's own claim; a claim expired before now is left out.
func (t *Thread) View(actor Actor, now time.Time) ThreadView {
	out := ThreadView{
		Slug: t.Slug, Number: t.Number, Status: t.Status(), Version: t.Version, Path: t.Path, Anchor: t.Anchor.View(),
		Comments: make([]CommentView, 0, len(t.Comments)), CommentCount: t.CommentCount,
		CreatedAt: t.CreatedAt, ResolvedAt: t.ResolvedAt, ResolvedIn: t.ResolvedIn,
	}
	if p := t.Placement; p != nil {
		out.Placement = &PlacementView{Version: p.Version, State: p.State}
		if p.State == Moved && p.Anchor.Quote != nil {
			out.Placement.Quote = new(*p.Anchor.Quote)
		}
	}
	for _, c := range t.Comments {
		out.Comments = append(out.Comments, CommentView{
			ID: c.ID, Kind: c.Kind, Body: c.Body, CreatedAt: c.CreatedAt, EditedAt: c.EditedAt, Deleted: c.DeletedAt != nil,
			Author: AuthorView{Kind: c.Author.Kind, Name: c.Author.Name, Handle: c.Author.Handle,
				Link: c.Author.Link, LinkPrefix: c.Author.LinkPrefix},
		})
	}
	if c := t.Claim; c.Held(now) {
		out.Claim = &ClaimView{By: c.Handle, Until: c.Until, Mine: c.Credential != "" && c.Credential == actor.Credential}
	}
	return out
}

// View copies the parts, so the view shares nothing with the anchor.
func (a Anchor) View() AnchorView {
	out := AnchorView{Kind: a.Kind, Hash: a.Hash}
	if a.Quote != nil {
		out.Quote = new(*a.Quote)
	}
	if a.Element != nil {
		out.Element = new(*a.Element)
	}
	if a.Point != nil {
		out.Point = new(*a.Point)
	}
	if a.Viewport != nil {
		out.Viewport = new(*a.Viewport)
	}
	return out
}

func Views(ts []Thread, actor Actor, now time.Time) []ThreadView {
	out := make([]ThreadView, 0, len(ts))
	for i := range ts {
		out = append(out, ts[i].View(actor, now))
	}
	return out
}

// View is nil for an artifact with no open threads.
func (r Report) View() *api.CommentReport {
	if r.Open == 0 {
		return nil
	}
	return &api.CommentReport{Open: r.Open, Moved: r.Moved, Gone: r.Gone, Unknown: r.Unknown}
}
