package mcpserver

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/present"
	"github.com/PeterBooker/kazari/internal/review"
)

// ListCommentsInput is the input of list_comments.
type ListCommentsInput struct {
	Slug    string `json:"slug" jsonschema:"artifact whose comments to read"`
	Status  string `json:"status,omitempty" jsonschema:"open (default), resolved or all"`
	Version int    `json:"version,omitempty" jsonschema:"only threads written on this version"`
	Path    string `json:"path,omitempty" jsonschema:"only threads on this file"`
	Thread  int    `json:"thread,omitempty" jsonschema:"one thread by its number, with every comment"`
	Claim   bool   `json:"claim,omitempty" jsonschema:"claim the open threads returned, before working on them"`
	Cursor  string `json:"cursor,omitempty" jsonschema:"next_cursor of the page before"`
	Limit   int    `json:"limit,omitempty" jsonschema:"threads in a page; default 20, at most 100"`
}

// AddCommentInput is the input of add_comment.
type AddCommentInput struct {
	Slug           string `json:"slug" jsonschema:"artifact to comment on"`
	Body           string `json:"body" jsonschema:"the comment, plain text"`
	Thread         int    `json:"thread,omitempty" jsonschema:"number of the thread to reply to"`
	Path           string `json:"path,omitempty" jsonschema:"file to open a new thread on, e.g. index.html"`
	Quote          string `json:"quote,omitempty" jsonschema:"with path: words of the page the thread is about, as a reader sees them"`
	Version        int    `json:"version,omitempty" jsonschema:"with path: the version the thread is about, default the published one; with resolve: the version that answers it, default the latest"`
	Resolve        bool   `json:"resolve,omitempty" jsonschema:"with thread: also resolve it"`
	IdempotencyKey string `json:"idempotency_key,omitempty" jsonschema:"a repeat of the call with the same key writes nothing more"`
}

// ResolveCommentsInput is the input of resolve_comments.
type ResolveCommentsInput struct {
	Slug    string `json:"slug" jsonschema:"artifact the threads belong to"`
	Threads []int  `json:"threads" jsonschema:"numbers of the threads"`
	Reopen  bool   `json:"reopen,omitempty" jsonschema:"open the threads again instead"`
	Release bool   `json:"release,omitempty" jsonschema:"give up your claims on the threads and change nothing else"`
	Version int    `json:"version,omitempty" jsonschema:"the version that answers the threads; default the latest"`
}

// commentTools are the tools of an instance that keeps comments.
var commentTools = []string{"list_comments", "add_comment", "resolve_comments"}

// addCommentTools adds the comment tools, for a credential with
// artifacts:review on an instance that keeps comments.
func (b *builder) addCommentTools(s *mcp.Server, p auth.Principal) {
	if b.d.Review == nil || !b.o.Review {
		return
	}
	// What an MCP client writes is an agent's, with the credential of its
	// person.
	actor := present.ReviewActor(p, true)
	svc := b.d.Review

	registerCharged(b, s, p, &mcp.Tool{Name: "list_comments", Annotations: annotations("List comments", false, false, true)},
		auth.ScopeReview, func(in ListCommentsInput) bool { return in.Claim },
		func(ctx context.Context, _ *mcp.CallToolRequest, in ListCommentsInput) (api.ThreadList, string, error) {
			var page review.Page
			if in.Thread != 0 {
				t, err := svc.Thread(ctx, actor, in.Slug, in.Thread)
				if err != nil {
					return api.ThreadList{}, "", err
				}
				page.Threads = []review.Thread{*t}
			} else {
				var err error
				page, err = svc.List(ctx, actor, review.Query{Slug: in.Slug, Status: in.Status, Version: in.Version, Path: in.Path,
					Cursor: in.Cursor, Limit: in.Limit})
				if err != nil {
					return api.ThreadList{}, "", err
				}
			}
			claimed := ""
			if in.Claim {
				var err error
				if page.Threads, claimed, err = b.claim(ctx, actor, in.Slug, page.Threads); err != nil {
					return api.ThreadList{}, "", err
				}
			}
			counts, err := svc.OpenCounts(ctx, []string{in.Slug})
			if err != nil {
				return api.ThreadList{}, "", err
			}
			out := api.ThreadList{Items: present.Threads(page.Threads, actor, b.o.Now()), NextCursor: page.NextCursor,
				OpenThreads: new(counts[in.Slug])}
			line := fmt.Sprintf("%s of %s; it has %d open.", countNoun(len(out.Items), "thread"), in.Slug, counts[in.Slug])
			if in.Thread != 0 {
				line = fmt.Sprintf("Thread #%d of %s, %s, with %s.", in.Thread, in.Slug, out.Items[0].Status,
					countNoun(out.Items[0].CommentCount, "comment"))
			}
			if out.NextCursor != "" {
				line += fmt.Sprintf(" More with cursor %q.", out.NextCursor)
			}
			return out, line + claimed, nil
		})

	register(b, s, p, &mcp.Tool{Name: "add_comment", Annotations: annotations("Add comment", false, false, false)},
		auth.ScopeReview, func(ctx context.Context, _ *mcp.CallToolRequest, in AddCommentInput) (api.Thread, string, error) {
			var (
				t    *review.Thread
				err  error
				verb = "Replied to"
			)
			switch {
			case in.Thread < 0:
				return api.Thread{}, "", review.Errorf(review.ErrInvalid, "thread is a thread's number, 1 or more")
			case in.Thread > 0 && (in.Path != "" || in.Quote != ""):
				return api.Thread{}, "", review.Errorf(review.ErrInvalid, "a reply names its thread alone: leave path and quote out")
			case in.Thread > 0:
				t, err = svc.Reply(ctx, actor, review.ReplyRequest{Slug: in.Slug, Thread: in.Thread, Body: in.Body, Resolve: in.Resolve,
					Version: in.Version, Key: in.IdempotencyKey})
				if in.Resolve {
					verb = "Replied to and resolved"
				}
			case in.Path == "":
				return api.Thread{}, "", review.Errorf(review.ErrInvalid, "give thread to reply to a thread, or path to open one on a file")
			case in.Resolve:
				return api.Thread{}, "", review.Errorf(review.ErrInvalid, "resolve goes with a reply to a thread")
			case !p.HasScope(auth.ScopeRead):
				return api.Thread{}, "", review.Errorf(review.ErrForbidden, "scope %q required to open a thread on a file", auth.ScopeRead)
			default:
				t, err = svc.Open(ctx, actor, review.OpenRequest{Slug: in.Slug, Version: in.Version, Path: in.Path, Quote: in.Quote,
					Body: in.Body, Key: in.IdempotencyKey})
				verb = "Opened"
			}
			if err != nil {
				return api.Thread{}, "", err
			}
			out := present.Thread(t, actor, b.o.Now())
			return out, fmt.Sprintf("%s thread #%d of %s, on %s of version %d.", verb, out.Number, in.Slug, out.Path, out.Version), nil
		})

	register(b, s, p, &mcp.Tool{Name: "resolve_comments", Annotations: annotations("Resolve comments", false, false, true)},
		auth.ScopeReview, func(ctx context.Context, _ *mcp.CallToolRequest, in ResolveCommentsInput) (api.ThreadList, string, error) {
			ts, err := svc.Resolve(ctx, actor, review.ResolveRequest{Slug: in.Slug, Threads: in.Threads, Reopen: in.Reopen,
				Release: in.Release, Version: in.Version})
			if err != nil {
				return api.ThreadList{}, "", err
			}
			out := api.ThreadList{Items: present.Threads(ts, actor, b.o.Now())}
			names := make([]string, len(ts))
			for i, t := range ts {
				names[i] = "#" + strconv.Itoa(t.Number)
			}
			verb := "Resolved"
			switch {
			case in.Release:
				verb = "Released"
			case in.Reopen:
				verb = "Reopened"
			}
			line := fmt.Sprintf("%s %s of %s.", verb, strings.Join(names, ", "), in.Slug)
			if verb == "Resolved" && len(ts) > 0 {
				line = fmt.Sprintf("%s %s of %s in version %d.", verb, strings.Join(names, ", "), in.Slug, ts[0].ResolvedIn)
			}
			return out, line, nil
		})
}

// claim claims the open threads for the actor and returns the threads as
// they are afterwards, with a sentence on how it went.
func (b *builder) claim(ctx context.Context, actor review.Actor, slug string, threads []review.Thread) ([]review.Thread, string, error) {
	var open []int
	for _, t := range threads {
		if t.ResolvedAt == nil {
			open = append(open, t.Number)
		}
	}
	if len(open) == 0 {
		return threads, " Nothing to claim.", nil
	}
	claimed, err := b.d.Review.Claim(ctx, actor, slug, open)
	if err != nil {
		return nil, "", err
	}
	byNumber := make(map[int]review.Thread, len(claimed))
	mine, others := 0, 0
	for _, t := range claimed {
		byNumber[t.Number] = t
		switch {
		case t.Claim != nil && t.Claim.Credential == actor.Credential:
			mine++
		case t.Claim.Held(b.o.Now()):
			others++
		}
	}
	for i, t := range threads {
		// A listing carries the first comment of each thread; a claim
		// returns them all.
		if c, ok := byNumber[t.Number]; ok {
			if len(t.Comments) < len(c.Comments) {
				c.Comments = c.Comments[:len(t.Comments)]
			}
			threads[i] = c
		}
	}
	line := fmt.Sprintf(" Claimed %d for %d minutes.", mine, int(b.o.ClaimTTL.Minutes()))
	if others > 0 {
		line += fmt.Sprintf(" %s held by another credential (claim.mine is false): leave them.", countNoun(others, "is", "are"))
	}
	return threads, line, nil
}

// countNoun is "1 thread" or "3 threads"; with a plural given, "1 is" or
// "3 are".
func countNoun(n int, singular string, plural ...string) string {
	word := singular + "s"
	if len(plural) > 0 {
		word = plural[0]
	}
	if n == 1 {
		word = singular
	}
	return strconv.Itoa(n) + " " + word
}

// answering checks, before a version is written, that p may resolve the
// threads a call says the version answers.
func (b *builder) answering(ctx context.Context, p auth.Principal, slug string, threads []int) error {
	if len(threads) == 0 {
		return nil
	}
	if b.d.Review == nil || !b.o.Review {
		return review.ErrDisabled
	}
	if err := requireScope(p, auth.ScopeReview); err != nil {
		return err
	}
	return b.d.Review.Resolvable(ctx, present.ReviewActor(p, true), slug, threads)
}

// reviewed resolves the threads the version of res answers, puts in res
// what that version did to the artifact's open threads, and returns the
// sentences the summary adds. A connection that may not read comments is
// told nothing of them.
func (b *builder) reviewed(ctx context.Context, p auth.Principal, res *WriteResult, threads []int) (string, error) {
	if b.d.Review == nil || !b.o.Review || !p.HasScope(auth.ScopeReview) {
		return "", nil
	}
	said := ""
	if len(threads) > 0 {
		ts, err := b.d.Review.Resolve(ctx, present.ReviewActor(p, true), review.ResolveRequest{Slug: res.Slug, Threads: threads, Version: res.Version})
		if err != nil {
			return "", err
		}
		said = fmt.Sprintf(" Resolved %s in version %d.", threadNumbers(numbersOf(ts)), res.Version)
	}
	report, err := b.d.Review.Report(ctx, res.Slug, res.Version)
	if err != nil {
		return "", err
	}
	if res.Comments = present.CommentReport(report); res.Comments == nil {
		return said, nil
	}
	said += " " + countNoun(report.Open, "open thread") + " of comments"
	var parts []string
	for _, part := range []struct {
		state   string
		threads []int
	}{{"moved", report.Moved}, {"gone", report.Gone}, {"unknown", report.Unknown}} {
		if len(part.threads) > 0 {
			parts = append(parts, part.state+": "+threadNumbers(part.threads))
		}
	}
	if len(parts) > 0 {
		said += " (" + strings.Join(parts, "; ") + ")"
	}
	return said + ".", nil
}

func numbersOf(ts []review.Thread) []int {
	out := make([]int, len(ts))
	for i, t := range ts {
		out[i] = t.Number
	}
	return out
}

// threadNumbers is "#2, #4".
func threadNumbers(numbers []int) string {
	names := make([]string, len(numbers))
	for i, n := range numbers {
		names[i] = "#" + strconv.Itoa(n)
	}
	return strings.Join(names, ", ")
}

// counted puts the count of open comment threads in each artifact, for a
// connection that may read comments.
func (b *builder) counted(ctx context.Context, p auth.Principal, items []api.Artifact) error {
	if b.d.Review == nil || !b.o.Review || !p.HasScope(auth.ScopeReview) || len(items) == 0 {
		return nil
	}
	slugs := make([]string, len(items))
	for i, a := range items {
		slugs[i] = a.Slug
	}
	counts, err := b.d.Review.OpenCounts(ctx, slugs)
	if err != nil {
		return err
	}
	present.OpenThreads(items, counts)
	return nil
}
