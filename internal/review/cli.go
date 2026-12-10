package review

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/PeterBooker/kazari/internal/apiclient"
	"github.com/PeterBooker/kazari/internal/clix"
)

// Commands are review's client commands; the kazari command embeds them among its own.
type Commands struct {
	Comments CommentsCmd `cmd:"" help:"Read and answer the comments on an artifact: list, show, add, resolve, inbox."`
}

type CommentsCmd struct {
	List    CommentsListCmd    `cmd:"" help:"List an artifact's threads, the open ones unless --status says otherwise."`
	Show    CommentsShowCmd    `cmd:"" help:"Show one thread with every comment."`
	Add     CommentsAddCmd     `cmd:"" help:"Reply to a thread, or open one on a file."`
	Resolve CommentsResolveCmd `cmd:"" help:"Resolve threads, or reopen them with --reopen."`
	Inbox   CommentsInboxCmd   `cmd:"" help:"List the open threads on the artifacts you own, created or updated, newest activity first."`
}

type CommentsListCmd struct {
	Slug    string `arg:"" help:"Artifact slug."`
	Status  string `help:"Which threads: open, resolved or all (default: open)." placeholder:"STATUS" enum:",open,resolved,all" default:""`
	Version int    `help:"Only threads written on this version." placeholder:"N"`
	Path    string `help:"Only threads on this file." placeholder:"PATH"`
	Limit   int    `help:"Threads in one page, at most 100 (default: 20)." placeholder:"N"`
	Cursor  string `help:"Continue a listing from the cursor its last page printed." placeholder:"CURSOR"`
	All     bool   `help:"Print every page."`
	Claim   bool   `help:"Claim the open threads listed for this key, so another key's reply or resolve is refused until the claim runs out."`
}

func (c *CommentsListCmd) Run(r *clix.IO, cl clix.UserAPI) error {
	p := CommentParams{Status: c.Status, Version: c.Version, Path: c.Path, Cursor: c.Cursor, Limit: c.Limit}
	list, err := Client{cl.Client}.ListComments(r.Ctx, c.Slug, p)
	if err != nil {
		return r.NearSlug(err, cl, c.Slug)
	}
	for c.All && list.NextCursor != "" {
		p.Cursor = list.NextCursor
		next, err := Client{cl.Client}.ListComments(r.Ctx, c.Slug, p)
		if err != nil {
			return err
		}
		list.Items, list.NextCursor = append(list.Items, next.Items...), next.NextCursor
	}
	if c.Claim {
		if err := claimListed(r, cl, c.Slug, list); err != nil {
			return err
		}
	}
	return r.Emit(list, func(w io.Writer) error {
		if err := threadTable(w, list.Items, false); err != nil {
			return err
		}
		if list.OpenThreads != nil {
			fmt.Fprintf(r.Stderr, "%s has %s\n", c.Slug, clix.Count(*list.OpenThreads, "open thread"))
		}
		if list.NextCursor != "" {
			fmt.Fprintf(r.Stderr, "more: --cursor %s\n", list.NextCursor)
		}
		return nil
	})
}

func claimListed(r *clix.IO, cl clix.UserAPI, slug string, list *ThreadList) error {
	var open []int
	for _, t := range list.Items {
		if t.Status == "open" {
			open = append(open, t.Number)
		}
	}
	if len(open) == 0 {
		return nil
	}
	byNumber := map[int]ThreadView{}
	for part := range slices.Chunk(open, MaxThreadsPerCall) {
		claimed, err := Client{cl.Client}.ClaimComments(r.Ctx, slug, part)
		if err != nil {
			return err
		}
		for _, t := range claimed.Items {
			byNumber[t.Number] = t
		}
	}
	for i, t := range list.Items {
		if c, ok := byNumber[t.Number]; ok {
			list.Items[i] = c
		}
	}
	return nil
}

// The artifact's slug comes first in a listing across artifacts.
func threadTable(w io.Writer, threads []ThreadView, slugs bool) error {
	tw := clix.NewTable(w)
	head := []any{"THREAD", "STATE", "VERSION", "PATH", "ON", "BY", "COMMENTS", "CLAIM", "FIRST COMMENT"}
	if slugs {
		head = append([]any{"SLUG"}, head...)
	}
	tw.Row(head...)
	for _, t := range threads {
		by, first := "-", "-"
		if len(t.Comments) > 0 {
			by, first = authorName(t.Comments[0].Author), clip(commentBody(t.Comments[0]), 60)
		}
		claim := "-"
		if t.Claim != nil {
			claim = t.Claim.By
			if t.Claim.Mine {
				claim = "this key"
			}
		}
		row := []any{"#" + strconv.Itoa(t.Number), threadState(t), "v" + strconv.Itoa(t.Version), t.Path, clip(anchorWords(t.Anchor), 40),
			by, t.CommentCount, claim, first}
		if slugs {
			row = append([]any{t.Slug}, row...)
		}
		tw.Row(row...)
	}
	return tw.Flush()
}

// threadState is the status, and for an open thread whose anchor the newest version
// lacks as written, what became of it.
func threadState(t ThreadView) string {
	if t.Status != "open" {
		if t.ResolvedIn > 0 {
			return t.Status + " in v" + strconv.Itoa(t.ResolvedIn)
		}
		return t.Status
	}
	if p := t.Placement; p != nil && p.State != "bound" {
		return t.Status + ", " + p.State + " in v" + strconv.Itoa(p.Version)
	}
	return t.Status
}

func anchorWords(a AnchorView) string {
	switch {
	case a.Quote != nil:
		return strconv.Quote(a.Quote.Exact)
	case a.Element != nil && a.Element.ID != "":
		return "<" + a.Element.Tag + " id=" + a.Element.ID + ">"
	case a.Element != nil && a.Element.Text != "":
		return "<" + a.Element.Tag + "> " + strconv.Quote(a.Element.Text)
	case a.Element != nil:
		return "<" + a.Element.Tag + ">"
	}
	return "the page"
}

func authorName(a AuthorView) string {
	name := clix.OneLine(a.Name)
	switch a.Kind {
	case "agent":
		return "agent, via " + clix.OneLine(a.Handle)
	case "guest":
		if a.Link != "" {
			return name + " (guest, " + clix.OneLine(a.Link) + ")"
		}
		return name + " (guest)"
	}
	if a.Handle != "" && a.Name != a.Handle {
		return name + " (member, " + clix.OneLine(a.Handle) + ")"
	}
	return name + " (member)"
}

func commentBody(c CommentView) string {
	if c.Deleted {
		return "(deleted)"
	}
	return c.Body
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

type CommentsShowCmd struct {
	Slug   string `arg:"" help:"Artifact slug."`
	Thread int    `arg:"" help:"The thread's number."`
}

func (c *CommentsShowCmd) Run(r *clix.IO, cl clix.UserAPI) error {
	t, err := Client{cl.Client}.Thread(r.Ctx, c.Slug, c.Thread)
	if err != nil {
		return r.NearSlug(err, cl, c.Slug)
	}
	return r.Emit(t, func(w io.Writer) error { return printThread(w, t) })
}

// Comment text is other people's, so it goes through termSafe.
func printThread(w io.Writer, t *ThreadView) error {
	w = clix.TermSafe(w)
	fmt.Fprintf(w, "%s #%d  %s\n", t.Slug, t.Number, threadState(*t))
	fmt.Fprintf(w, "on %s in %s, version %d\n", anchorWords(t.Anchor), t.Path, t.Version)
	if q := t.Anchor.Quote; q != nil && (q.Prefix != "" || q.Suffix != "") {
		fmt.Fprintf(w, "between %q and %q\n", q.Prefix, q.Suffix)
	}
	if p := t.Placement; p != nil && p.State == "moved" && p.Quote != nil {
		fmt.Fprintf(w, "in version %d the text reads %q\n", p.Version, p.Quote.Exact)
	}
	if c := t.Claim; c != nil {
		who := c.By
		if c.Mine {
			who = "this key"
		}
		fmt.Fprintf(w, "claimed by %s until %s\n", who, clix.FmtTime(c.Until))
	}
	for _, c := range t.Comments {
		switch c.Kind {
		case "resolve":
			fmt.Fprintf(w, "\n%s resolved the thread  %s\n", authorName(c.Author), clix.FmtTime(c.CreatedAt))
		case "reopen":
			fmt.Fprintf(w, "\n%s reopened the thread  %s\n", authorName(c.Author), clix.FmtTime(c.CreatedAt))
		default:
			edited := ""
			if c.EditedAt != nil {
				edited = "  (edited)"
			}
			fmt.Fprintf(w, "\n%s  %s%s\n", authorName(c.Author), clix.FmtTime(c.CreatedAt), edited)
			for line := range strings.Lines(commentBody(c)) {
				fmt.Fprintf(w, "  %s\n", strings.TrimRight(line, "\r\n"))
			}
		}
	}
	return nil
}

type CommentsAddCmd struct {
	Slug    string `arg:"" help:"Artifact slug."`
	Thread  int    `help:"Reply to this thread." placeholder:"N" xor:"where"`
	Path    string `help:"Open a thread on this file: on the whole file, or at --quote." placeholder:"PATH" xor:"where"`
	Quote   string `help:"With --path, the words of the page the comment is about, as the page shows them." placeholder:"TEXT"`
	Version int    `help:"With --path, the version the comment is about (default: the published one); with --resolve, the version that answers the thread (default: the latest)." placeholder:"N"`
	Body    string `short:"m" help:"The comment; - reads it from stdin." placeholder:"TEXT" required:""`
	Resolve bool   `help:"With --thread, also resolve the thread."`
	Agent   bool   `help:"Mark the comment as written by an agent with this key, not by you."`
	Key     string `name:"idempotency-key" help:"Makes a repeat of the command return the comment the first run wrote." placeholder:"KEY"`
}

func (c *CommentsAddCmd) Run(r *clix.IO, cl clix.UserAPI) error {
	switch {
	case c.Thread == 0 && c.Path == "":
		return clix.Usagef("comments add: name the thread to reply to with --thread, or the file to open a thread on with --path")
	case c.Thread != 0 && c.Quote != "":
		return clix.Usagef("comments add: --quote goes with --path")
	case c.Thread == 0 && c.Resolve:
		return clix.Usagef("comments add: --resolve goes with --thread")
	}
	body := c.Body
	if body == "-" {
		b, err := io.ReadAll(r.Stdin)
		if err != nil {
			return fmt.Errorf("comments add: read the comment: %w", err)
		}
		body = string(b)
	}
	t, err := Client{cl.Client}.AddComment(r.Ctx, c.Slug, CommentBody{Thread: c.Thread, Path: c.Path, Quote: c.Quote, Version: c.Version,
		Body: body, Resolve: c.Resolve, Agent: c.Agent, IdempotencyKey: c.Key})
	if err != nil {
		return r.NearSlug(err, cl, c.Slug)
	}
	return r.Emit(t, func(w io.Writer) error {
		verb := "commented on"
		switch {
		case c.Thread == 0:
			verb = "opened"
		case t.Status == "resolved":
			verb = "commented on and resolved"
		}
		fmt.Fprintf(w, "%s thread #%d of %s\n", verb, t.Number, c.Slug)
		return nil
	})
}

type CommentsResolveCmd struct {
	Slug    string `arg:"" help:"Artifact slug."`
	Threads []int  `arg:"" help:"The threads' numbers."`
	Reopen  bool   `help:"Open the threads again." xor:"what"`
	Release bool   `help:"Give up this key's claims on the threads and change nothing else." xor:"what"`
	Version int    `help:"The version that answers the threads (default: the latest)." placeholder:"N"`
	Agent   bool   `help:"Mark the change as made by an agent with this key, not by you."`
}

func (c *CommentsResolveCmd) Run(r *clix.IO, cl clix.UserAPI) error {
	list, err := Client{cl.Client}.ResolveComments(r.Ctx, c.Slug, ResolveBody{Threads: c.Threads, Reopen: c.Reopen, Release: c.Release,
		Version: c.Version, Agent: c.Agent})
	if err != nil {
		return r.NearSlug(err, cl, c.Slug)
	}
	return r.Emit(list, func(w io.Writer) error {
		for _, t := range list.Items {
			switch {
			case c.Release:
				fmt.Fprintf(w, "released thread #%d of %s\n", t.Number, c.Slug)
			case c.Reopen:
				fmt.Fprintf(w, "reopened thread #%d of %s\n", t.Number, c.Slug)
			default:
				fmt.Fprintf(w, "resolved thread #%d of %s in version %d\n", t.Number, c.Slug, t.ResolvedIn)
			}
		}
		return nil
	})
}

type CommentsInboxCmd struct {
	Limit  int    `help:"Threads in one page, at most 100 (default: 20)." placeholder:"N"`
	Cursor string `help:"Continue a listing from the cursor its last page printed." placeholder:"CURSOR"`
	All    bool   `help:"Print every page."`
}

func (c *CommentsInboxCmd) Run(r *clix.IO, cl clix.UserAPI) error {
	list, err := Client{cl.Client}.Inbox(r.Ctx, c.Cursor, c.Limit)
	if err != nil {
		return err
	}
	for c.All && list.NextCursor != "" {
		next, err := Client{cl.Client}.Inbox(r.Ctx, list.NextCursor, c.Limit)
		if err != nil {
			return err
		}
		list.Items, list.NextCursor = append(list.Items, next.Items...), next.NextCursor
	}
	return r.Emit(list, func(w io.Writer) error {
		if err := threadTable(w, list.Items, true); err != nil {
			return err
		}
		if list.NextCursor != "" {
			fmt.Fprintf(r.Stderr, "more: --cursor %s\n", list.NextCursor)
		}
		return nil
	})
}

// Client is the comment routes of the user API, for a command or a test.
type Client struct{ *apiclient.Client }

type CommentParams struct {
	Status  string // open (the default) | resolved | all
	Version int    // threads written on this version; 0 for any
	Path    string // threads on this file
	Cursor  string
	Limit   int
}

func (p CommentParams) values() url.Values {
	q := url.Values{}
	set := func(k, v string) {
		if v != "" {
			q.Set(k, v)
		}
	}
	set("status", p.Status)
	set("path", p.Path)
	set("cursor", p.Cursor)
	if p.Version > 0 {
		q.Set("version", strconv.Itoa(p.Version))
	}
	if p.Limit > 0 {
		q.Set("limit", strconv.Itoa(p.Limit))
	}
	return q
}

func commentsPath(slug string) string { return "/artifacts/" + url.PathEscape(slug) + "/comments" }

func (c Client) ListComments(ctx context.Context, slug string, p CommentParams) (*ThreadList, error) {
	return apiclient.Call[ThreadList](ctx, c.Client, http.MethodGet, commentsPath(slug), p.values(), nil)
}

func (c Client) Thread(ctx context.Context, slug string, number int) (*ThreadView, error) {
	return apiclient.Call[ThreadView](ctx, c.Client, http.MethodGet, commentsPath(slug)+"/"+strconv.Itoa(number), nil, nil)
}

func (c Client) AddComment(ctx context.Context, slug string, req CommentBody) (*ThreadView, error) {
	return apiclient.Call[ThreadView](ctx, c.Client, http.MethodPost, commentsPath(slug), nil, req)
}

func (c Client) ResolveComments(ctx context.Context, slug string, req ResolveBody) (*ThreadList, error) {
	return apiclient.Call[ThreadList](ctx, c.Client, http.MethodPost, commentsPath(slug)+"/resolve", nil, req)
}

func (c Client) ClaimComments(ctx context.Context, slug string, threads []int) (*ThreadList, error) {
	return apiclient.Call[ThreadList](ctx, c.Client, http.MethodPost, commentsPath(slug)+"/claim", nil, ClaimBody{Threads: threads})
}

func (c Client) Inbox(ctx context.Context, cursor string, limit int) (*ThreadList, error) {
	q := url.Values{}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	return apiclient.Call[ThreadList](ctx, c.Client, http.MethodGet, "/comments", q, nil)
}
