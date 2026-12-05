package cli

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/apiclient"
)

// CommentsCmd reads and answers the comments on an artifact.
type CommentsCmd struct {
	List    CommentsListCmd    `cmd:"" help:"List an artifact's threads, the open ones unless --status says otherwise."`
	Show    CommentsShowCmd    `cmd:"" help:"Show one thread with every comment."`
	Add     CommentsAddCmd     `cmd:"" help:"Reply to a thread, or open one on a file."`
	Resolve CommentsResolveCmd `cmd:"" help:"Resolve threads, or reopen them with --reopen."`
	Inbox   CommentsInboxCmd   `cmd:"" help:"List the open threads on the artifacts you own, created or updated, newest activity first."`
}

// CommentsListCmd lists threads.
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

func (c *CommentsListCmd) Run(r *runner, cl userAPI) error {
	p := apiclient.CommentParams{Status: c.Status, Version: c.Version, Path: c.Path, Cursor: c.Cursor, Limit: c.Limit}
	list, err := cl.ListComments(r.ctx, c.Slug, p)
	if err != nil {
		return r.nearSlug(err, cl, c.Slug)
	}
	for c.All && list.NextCursor != "" {
		p.Cursor = list.NextCursor
		next, err := cl.ListComments(r.ctx, c.Slug, p)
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
	return r.emit(list, func(w io.Writer) error {
		if err := threadTable(w, list.Items, false); err != nil {
			return err
		}
		if list.OpenThreads != nil {
			fmt.Fprintf(r.stderr, "%s has %s\n", c.Slug, countThreads(*list.OpenThreads))
		}
		if list.NextCursor != "" {
			fmt.Fprintf(r.stderr, "more: --cursor %s\n", list.NextCursor)
		}
		return nil
	})
}

// claimListed claims the open threads of list and puts them in its place,
// as they are afterwards.
func claimListed(r *runner, cl userAPI, slug string, list *api.ThreadList) error {
	var open []int
	for _, t := range list.Items {
		if t.Status == "open" {
			open = append(open, t.Number)
		}
	}
	if len(open) == 0 {
		return nil
	}
	claimed, err := cl.ClaimComments(r.ctx, slug, open)
	if err != nil {
		return err
	}
	byNumber := map[int]api.Thread{}
	for _, t := range claimed.Items {
		byNumber[t.Number] = t
	}
	for i, t := range list.Items {
		if c, ok := byNumber[t.Number]; ok {
			list.Items[i] = c
		}
	}
	return nil
}

func countThreads(n int) string {
	if n == 1 {
		return "1 open thread"
	}
	return strconv.Itoa(n) + " open threads"
}

// threadTable prints one line a thread, with the artifact's slug first in a
// listing across artifacts.
func threadTable(w io.Writer, threads []api.Thread, slugs bool) error {
	tw := newTable(w)
	head := []any{"THREAD", "STATE", "VERSION", "PATH", "ON", "BY", "COMMENTS", "CLAIM", "FIRST COMMENT"}
	if slugs {
		head = append([]any{"SLUG"}, head...)
	}
	tw.row(head...)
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
		tw.row(row...)
	}
	return tw.flush()
}

// threadState is the thread's status, and for an open one whose anchor the
// newest version does not hold as written, what became of it.
func threadState(t api.Thread) string {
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

// anchorWords says what a thread points at.
func anchorWords(a api.Anchor) string {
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

// authorName says who wrote a comment, as what and, for a member, under
// which handle, on one line.
func authorName(a api.CommentAuthor) string {
	name := oneLine(a.Name)
	switch a.Kind {
	case "agent":
		return "agent, via " + oneLine(a.Handle)
	case "guest":
		if a.Link != "" {
			return name + " (guest, " + oneLine(a.Link) + ")"
		}
		return name + " (guest)"
	}
	if a.Handle != "" && a.Name != a.Handle {
		return name + " (member, " + oneLine(a.Handle) + ")"
	}
	return name + " (member)"
}

func commentBody(c api.Comment) string {
	if c.Deleted {
		return "(deleted)"
	}
	return c.Body
}

// clip cuts s to n characters, the last an ellipsis.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// CommentsShowCmd shows one thread.
type CommentsShowCmd struct {
	Slug   string `arg:"" help:"Artifact slug."`
	Thread int    `arg:"" help:"The thread's number."`
}

func (c *CommentsShowCmd) Run(r *runner, cl userAPI) error {
	t, err := cl.Thread(r.ctx, c.Slug, c.Thread)
	if err != nil {
		return r.nearSlug(err, cl, c.Slug)
	}
	return r.emit(t, func(w io.Writer) error { return printThread(w, t) })
}

// printThread writes a thread and its comments. Their text is other
// people's, so it goes through termSafe.
func printThread(w io.Writer, t *api.Thread) error {
	w = termSafe{w}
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
		fmt.Fprintf(w, "claimed by %s until %s\n", who, fmtTime(c.Until))
	}
	for _, c := range t.Comments {
		switch c.Kind {
		case "resolve":
			fmt.Fprintf(w, "\n%s resolved the thread  %s\n", authorName(c.Author), fmtTime(c.CreatedAt))
		case "reopen":
			fmt.Fprintf(w, "\n%s reopened the thread  %s\n", authorName(c.Author), fmtTime(c.CreatedAt))
		default:
			edited := ""
			if c.EditedAt != nil {
				edited = "  (edited)"
			}
			fmt.Fprintf(w, "\n%s  %s%s\n", authorName(c.Author), fmtTime(c.CreatedAt), edited)
			for line := range strings.Lines(commentBody(c)) {
				fmt.Fprintf(w, "  %s\n", strings.TrimRight(line, "\r\n"))
			}
		}
	}
	return nil
}

// CommentsAddCmd writes a comment.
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

func (c *CommentsAddCmd) Run(r *runner, cl userAPI) error {
	switch {
	case c.Thread == 0 && c.Path == "":
		return usagef("comments add: name the thread to reply to with --thread, or the file to open a thread on with --path")
	case c.Thread != 0 && c.Quote != "":
		return usagef("comments add: --quote goes with --path")
	case c.Thread == 0 && c.Resolve:
		return usagef("comments add: --resolve goes with --thread")
	}
	body := c.Body
	if body == "-" {
		b, err := io.ReadAll(r.stdin)
		if err != nil {
			return fmt.Errorf("comments add: read the comment: %w", err)
		}
		body = string(b)
	}
	t, err := cl.AddComment(r.ctx, c.Slug, api.CommentRequest{Thread: c.Thread, Path: c.Path, Quote: c.Quote, Version: c.Version,
		Body: body, Resolve: c.Resolve, Agent: c.Agent, IdempotencyKey: c.Key})
	if err != nil {
		return r.nearSlug(err, cl, c.Slug)
	}
	return r.emit(t, func(w io.Writer) error {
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

// CommentsResolveCmd resolves, reopens or releases threads.
type CommentsResolveCmd struct {
	Slug    string `arg:"" help:"Artifact slug."`
	Threads []int  `arg:"" help:"The threads' numbers."`
	Reopen  bool   `help:"Open the threads again." xor:"what"`
	Release bool   `help:"Give up this key's claims on the threads and change nothing else." xor:"what"`
	Version int    `help:"The version that answers the threads (default: the latest)." placeholder:"N"`
	Agent   bool   `help:"Mark the change as made by an agent with this key, not by you."`
}

func (c *CommentsResolveCmd) Run(r *runner, cl userAPI) error {
	list, err := cl.ResolveComments(r.ctx, c.Slug, api.ResolveRequest{Threads: c.Threads, Reopen: c.Reopen, Release: c.Release,
		Version: c.Version, Agent: c.Agent})
	if err != nil {
		return r.nearSlug(err, cl, c.Slug)
	}
	return r.emit(list, func(w io.Writer) error {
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

// CommentsInboxCmd lists the open threads on the caller's artifacts.
type CommentsInboxCmd struct {
	Limit  int    `help:"Threads in one page, at most 100 (default: 20)." placeholder:"N"`
	Cursor string `help:"Continue a listing from the cursor its last page printed." placeholder:"CURSOR"`
	All    bool   `help:"Print every page."`
}

func (c *CommentsInboxCmd) Run(r *runner, cl userAPI) error {
	list, err := cl.Inbox(r.ctx, c.Cursor, c.Limit)
	if err != nil {
		return err
	}
	for c.All && list.NextCursor != "" {
		next, err := cl.Inbox(r.ctx, list.NextCursor, c.Limit)
		if err != nil {
			return err
		}
		list.Items, list.NextCursor = append(list.Items, next.Items...), next.NextCursor
	}
	return r.emit(list, func(w io.Writer) error {
		if err := threadTable(w, list.Items, true); err != nil {
			return err
		}
		if list.NextCursor != "" {
			fmt.Fprintf(r.stderr, "more: --cursor %s\n", list.NextCursor)
		}
		return nil
	})
}
