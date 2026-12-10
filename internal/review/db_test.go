package review_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/review"
)

type stores struct {
	Review    *review.Store
	Artifacts *artifact.Store
	Links     *artifact.Store
	User      func(handle string)
}

func openDB(t *testing.T) *db.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kazari.db")
	emptyDB.Copy(t, path)
	db, err := db.Open(t.Context(), path, db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func openStores(t *testing.T) stores {
	t.Helper()
	db := openDB(t)
	arts, err := artifact.NewStore(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	return stores{Review: review.NewStore(db), Artifacts: arts, Links: arts, User: func(handle string) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(),
			`INSERT INTO user (handle, role, quota_bytes, created_at) VALUES (?, 'member', 0, 0)`, handle); err != nil {
			t.Fatalf("create user %s: %v", handle, err)
		}
	}}
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{stores: openStores(t), ctx: t.Context()}
	h.User("alice")
	h.User("bob")
	h.artifact(t, "demo", "alice")
	return h
}

var t0 = time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)

func at(d time.Duration) time.Time { return t0.Add(d) }

var cmpOpts = []cmp.Option{cmpopts.EquateEmpty()}

type harness struct {
	stores
	ctx context.Context
}

func (h *harness) artifact(t *testing.T, slug, owner string) {
	t.Helper()
	a := &artifact.Artifact{Slug: slug, OwnerHandle: owner, Visibility: artifact.Public, Metadata: map[string]string{},
		CreatedAt: at(0), UpdatedAt: at(0)}
	if err := h.Artifacts.Create(h.ctx, a, version(owner), 0); err != nil {
		t.Fatalf("Create(%s): %v", slug, err)
	}
}

func version(by string) *artifact.Version {
	const hash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	return &artifact.Version{CreatedBy: by, CreatedAt: at(0),
		Files: []artifact.File{{Path: "index.html", Hash: hash, ContentType: "text/html; charset=utf-8"}}}
}

func memberAuthor(handle string) review.Author {
	return review.Author{Kind: review.AuthorMember, Handle: handle}
}

func agentAuthor(handle, credential string) review.Author {
	return review.Author{Kind: review.AuthorAgent, Handle: handle, Credential: credential}
}

func textAnchor(version int, path, exact string) review.Anchor {
	return review.Anchor{Version: version, Path: path, Kind: review.AnchorText,
		Quote:   &review.Quote{Exact: exact, Prefix: "before ", Suffix: " after"},
		Element: &review.Element{Selector: "main > p", Tag: "p", Text: "before " + exact + " after"}}
}

func (h *harness) open(t *testing.T, slug string, by review.Author, body string, when time.Time) *review.Thread {
	t.Helper()
	th := &review.Thread{Version: 1, Path: "index.html", Anchor: textAnchor(1, "index.html", body), CreatedAt: when}
	c := &review.Comment{Kind: review.KindComment, Author: by, Body: body, CreatedAt: when}
	if err := h.Review.CreateThread(h.ctx, slug, th, c, review.Bound, 0); err != nil {
		t.Fatalf("CreateThread(%s, %q): %v", slug, body, err)
	}
	return h.thread(t, slug, th.Number)
}

func (h *harness) thread(t *testing.T, slug string, number int) *review.Thread {
	t.Helper()
	th, err := h.Review.Thread(h.ctx, slug, number)
	if err != nil {
		t.Fatalf("Thread(%s, %d): %v", slug, number, err)
	}
	return th
}

func (h *harness) update(t *testing.T, slug string, number int, fn func(th *review.Thread)) {
	t.Helper()
	err := h.Review.UpdateThread(h.ctx, slug, number, 0, func(th *review.Thread) error {
		fn(th)
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateThread(%s, %d): %v", slug, number, err)
	}
}

func (h *harness) link(t *testing.T, slug, prefix, label string) {
	t.Helper()
	l := &artifact.ShareLink{Prefix: prefix, Label: label, CreatedBy: "alice", CreatedAt: at(0), ExpiresAt: at(24 * time.Hour)}
	if err := h.Links.CreateShareLink(h.ctx, slug, l, "hash-of-"+prefix, ""); err != nil {
		t.Fatalf("CreateShareLink(%s, %s): %v", slug, prefix, err)
	}
}

func (h *harness) guest(t *testing.T, slug, prefix, name, cookie string) *review.Guest {
	t.Helper()
	g := &review.Guest{Name: name}
	if err := h.Review.CreateGuest(h.ctx, slug, prefix, g, cookie, at(0), 0); err != nil {
		t.Fatalf("CreateGuest(%s, %s, %s): %v", slug, prefix, name, err)
	}
	return g
}

func guestAuthor(g *review.Guest) review.Author {
	return review.Author{Kind: review.AuthorGuest, GuestID: g.ID}
}

func numbers(threads []review.Thread) []int {
	out := make([]int, len(threads))
	for i, th := range threads {
		out[i] = th.Number
	}
	return out
}

func TestStoreCreateThread(t *testing.T) {
	h := newHarness(t)
	th := &review.Thread{Version: 1, Path: "index.html", Anchor: textAnchor(1, "index.html", "billed yearly"), CreatedAt: at(time.Minute)}
	c := &review.Comment{Kind: review.KindComment, Author: agentAuthor("alice", "api_key:abcd"), Body: "Is this per seat?",
		Key: "first", CreatedAt: at(time.Minute)}
	if err := h.Review.CreateThread(h.ctx, "demo", th, c, review.Bound, 0); err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	if th.Number != 1 || c.ID == 0 || c.Thread != 1 {
		t.Errorf("CreateThread set number %d, comment id %d of thread %d; want thread 1 and an id", th.Number, c.ID, c.Thread)
	}

	want := &review.Thread{
		Slug: "demo", Number: 1, Version: 1, Path: "index.html", Anchor: th.Anchor, CreatedAt: at(time.Minute),
		Comments: []review.Comment{{ID: c.ID, Thread: 1, Kind: review.KindComment, Body: "Is this per seat?", Key: "first",
			Author:    review.Author{Kind: review.AuthorAgent, Name: "alice", Handle: "alice", Credential: "api_key:abcd"},
			CreatedAt: at(time.Minute)}},
		CommentCount: 1,
		Placement:    &review.Placement{Version: 1, State: review.Bound, Anchor: th.Anchor},
	}
	if diff := cmp.Diff(want, h.thread(t, "demo", 1), cmpOpts...); diff != "" {
		t.Errorf("Thread(demo, 1) (-want +got):\n%s", diff)
	}

	second := h.open(t, "demo", memberAuthor("bob"), "second", at(2*time.Minute))
	if second.Number != 2 || second.Status() != review.StatusOpen || second.Starter().Handle != "bob" {
		t.Errorf("the second thread = #%d %s by %q, want #2 open by bob", second.Number, second.Status(), second.Starter().Handle)
	}

	h.artifact(t, "other", "bob")
	if first := h.open(t, "other", memberAuthor("bob"), "elsewhere", at(0)); first.Number != 1 {
		t.Errorf("the first thread of another artifact is #%d, want #1", first.Number)
	}
}

func TestStoreCreateThreadErrors(t *testing.T) {
	h := newHarness(t)
	th := func() *review.Thread {
		return &review.Thread{Version: 1, Path: "index.html", Anchor: review.PageAnchor(1, "index.html"), CreatedAt: at(0)}
	}
	c := func(by review.Author) *review.Comment {
		return &review.Comment{Kind: review.KindComment, Author: by, Body: "x", CreatedAt: at(0)}
	}
	wantErr(t, "CreateThread on a missing slug", h.Review.CreateThread(h.ctx, "missing", th(), c(memberAuthor("alice")), review.Bound, 0), artifact.ErrNotFound)
	wantErr(t, "CreateThread by an unknown user", h.Review.CreateThread(h.ctx, "demo", th(), c(memberAuthor("nobody")), review.Bound, 0), review.ErrInvalid)
	wantErr(t, "CreateThread by an unknown guest",
		h.Review.CreateThread(h.ctx, "demo", th(), c(review.Author{Kind: review.AuthorGuest, GuestID: 99}), review.Bound, 0), review.ErrInvalid)

	h.artifact(t, "other", "bob")
	h.link(t, "other", "aaaaaaaa", "client")
	g := h.guest(t, "other", "aaaaaaaa", "Ana", "cookie")
	wantErr(t, "CreateThread by the guest of another artifact",
		h.Review.CreateThread(h.ctx, "demo", th(), c(review.Author{Kind: review.AuthorGuest, GuestID: g.ID}), review.Bound, 0), review.ErrInvalid)
	g = h.guest(t, "other", "", "Dee", "cookie-dee")
	wantErr(t, "CreateThread by a guest without a link of another artifact",
		h.Review.CreateThread(h.ctx, "demo", th(), c(review.Author{Kind: review.AuthorGuest, GuestID: g.ID}), review.Bound, 0), review.ErrInvalid)

	page, err := h.Review.Threads(h.ctx, review.Query{Slug: "demo", Status: review.StatusAll})
	if err != nil || len(page.Threads) != 0 {
		t.Errorf("after refused creates, Threads = %v, %v; want none", numbers(page.Threads), err)
	}
	_, err = h.Review.Thread(h.ctx, "demo", 1)
	wantErr(t, "Thread without one", err, review.ErrThreadNotFound)
	_, err = h.Review.Thread(h.ctx, "missing", 1)
	wantErr(t, "Thread on a missing slug", err, artifact.ErrNotFound)
}

func TestStoreOpenLimit(t *testing.T) {
	h := newHarness(t)
	create := func(maxOpen int) error {
		th := &review.Thread{Version: 1, Path: "index.html", Anchor: review.PageAnchor(1, "index.html"), CreatedAt: at(0)}
		c := &review.Comment{Kind: review.KindComment, Author: memberAuthor("alice"), Body: "x", CreatedAt: at(0)}
		return h.Review.CreateThread(h.ctx, "demo", th, c, review.Bound, maxOpen)
	}
	for i := range 2 {
		if err := create(2); err != nil {
			t.Fatalf("CreateThread %d of 2: %v", i+1, err)
		}
	}
	wantErr(t, "a third open thread of two", create(2), review.ErrCommentLimit)
	if err := create(0); err != nil {
		t.Errorf("CreateThread without a limit: %v", err)
	}
	h.update(t, "demo", 1, func(th *review.Thread) { th.ResolvedAt, th.ResolvedIn = new(at(time.Hour)), 1 })
	h.update(t, "demo", 2, func(th *review.Thread) { th.ResolvedAt, th.ResolvedIn = new(at(time.Hour)), 1 })
	if err := create(2); err != nil {
		t.Errorf("CreateThread once two were resolved: %v", err)
	}
	if got := h.thread(t, "demo", 4).Number; got != 4 {
		t.Errorf("a refused create took a number: the next thread is #%d, want #4", got)
	}

	// Threads 3 and 4 are open: reopening 1 would make a third of two.
	reopen := func(maxOpen int) error {
		return h.Review.UpdateThread(h.ctx, "demo", 1, maxOpen, func(th *review.Thread) error {
			th.ResolvedAt, th.ResolvedIn = nil, 0
			th.Comments = append(th.Comments, review.Comment{Kind: review.KindReopen, Author: memberAuthor("alice"), CreatedAt: at(2 * time.Hour)})
			return nil
		})
	}
	wantErr(t, "UpdateThread reopening a third open thread of two", reopen(2), review.ErrCommentLimit)
	if th := h.thread(t, "demo", 1); th.Status() != review.StatusResolved || len(th.Comments) != 1 {
		t.Errorf("a refused reopen left #1 %s with %d rows, want resolved with 1", th.Status(), len(th.Comments))
	}
	err := h.Review.UpdateThread(h.ctx, "demo", 3, 2, func(th *review.Thread) error {
		th.Comments = append(th.Comments, review.Comment{Kind: review.KindComment, Author: memberAuthor("alice"), Body: "y", CreatedAt: at(2 * time.Hour)})
		return nil
	})
	if err != nil {
		t.Errorf("UpdateThread replying to an open thread at the limit: %v", err)
	}
	if err := reopen(3); err != nil {
		t.Errorf("UpdateThread reopening a third open thread of three: %v", err)
	}
}

func TestStoreUpdateAnchor(t *testing.T) {
	h := newHarness(t)
	th := h.open(t, "demo", memberAuthor("alice"), "the words", at(0))
	other := h.open(t, "demo", memberAuthor("alice"), "kept", at(0))
	placed := []review.Placed{{Thread: th.Number, State: review.Bound, Anchor: textAnchor(2, "index.html", "the words")}}
	if err := h.Review.SetPlacements(h.ctx, "demo", 2, placed); err != nil {
		t.Fatal(err)
	}
	h.update(t, "demo", th.Number, func(th *review.Thread) { th.Anchor = review.PageAnchor(1, "index.html") })

	if diff := cmp.Diff(review.PageAnchor(1, "index.html"), h.thread(t, "demo", th.Number).Anchor); diff != "" {
		t.Errorf("Thread(demo, %d).Anchor after UpdateThread changed it (-want +got):\n%s", th.Number, diff)
	}
	for _, want := range []review.Placement{
		{Version: 1, State: review.Bound, Anchor: review.PageAnchor(1, "index.html")},
		{Version: 2, State: review.Bound, Anchor: review.PageAnchor(2, "index.html")},
	} {
		page, err := h.Review.Threads(h.ctx, review.Query{Slug: "demo", At: want.Version})
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(&want, page.Threads[0].Placement); diff != "" {
			t.Errorf("Threads(demo, at %d), the placement of #%d (-want +got):\n%s", want.Version, th.Number, diff)
		}
	}
	if diff := cmp.Diff(other.Anchor, h.thread(t, "demo", other.Number).Anchor); diff != "" {
		t.Errorf("Thread(demo, %d).Anchor of another thread (-want +got):\n%s", other.Number, diff)
	}
}

func TestStoreGuestNameWithoutAComment(t *testing.T) {
	h := newHarness(t)
	g := h.guest(t, "demo", "", "Dee", "cookie-dee")
	gone := h.open(t, "demo", guestAuthor(g), "deleted", at(0))
	kept := h.open(t, "demo", guestAuthor(g), "kept", at(0))
	h.update(t, "demo", gone.Number, func(th *review.Thread) {
		th.Comments[0].Body, th.Comments[0].DeletedAt = "", new(at(time.Minute))
		th.Comments = append(th.Comments, review.Comment{Kind: review.KindResolve, Author: guestAuthor(g), CreatedAt: at(time.Minute)},
			review.Comment{Kind: review.KindReopen, Author: memberAuthor("alice"), CreatedAt: at(time.Minute)})
	})

	names := func(th *review.Thread) []string {
		var out []string
		for _, c := range th.Comments {
			out = append(out, c.Author.Name)
		}
		return out
	}
	if diff := cmp.Diff([]string{"", "", "alice"}, names(h.thread(t, "demo", gone.Number))); diff != "" {
		t.Errorf("Thread(demo, %d) without a comment to read, the names (-want +got):\n%s", gone.Number, diff)
	}
	if diff := cmp.Diff([]string{"Dee"}, names(h.thread(t, "demo", kept.Number))); diff != "" {
		t.Errorf("Thread(demo, %d), the names (-want +got):\n%s", kept.Number, diff)
	}
	page, err := h.Review.Threads(h.ctx, review.Query{Slug: "demo", Status: review.StatusAll})
	if err != nil {
		t.Fatal(err)
	}
	if got := page.Threads[0].Comments[0].Author.Name; got != "" {
		t.Errorf("Threads(demo) names the guest of #%d %q, want no name", gone.Number, got)
	}
}

func TestStoreThreads(t *testing.T) {
	h := newHarness(t)
	h.open(t, "demo", memberAuthor("alice"), "one", at(1*time.Minute))
	h.open(t, "demo", memberAuthor("bob"), "two", at(2*time.Minute))
	about := &review.Thread{Version: 2, Path: "about.html", Anchor: review.PageAnchor(2, "about.html"), CreatedAt: at(3 * time.Minute)}
	if err := h.Review.CreateThread(h.ctx, "demo", about,
		&review.Comment{Kind: review.KindComment, Author: memberAuthor("bob"), Body: "three", CreatedAt: at(3 * time.Minute)}, review.Bound, 0); err != nil {
		t.Fatal(err)
	}
	h.update(t, "demo", 2, func(th *review.Thread) {
		th.Comments = append(th.Comments,
			review.Comment{Kind: review.KindComment, Author: memberAuthor("alice"), Body: "a reply", CreatedAt: at(4 * time.Minute)},
			review.Comment{Kind: review.KindResolve, Author: memberAuthor("alice"), CreatedAt: at(4 * time.Minute)})
		th.ResolvedAt, th.ResolvedIn = new(at(4*time.Minute)), 2
	})

	for _, tt := range []struct {
		name string
		q    review.Query
		want []int
	}{
		{"open by default", review.Query{}, []int{1, 3}},
		{"open", review.Query{Status: review.StatusOpen}, []int{1, 3}},
		{"resolved", review.Query{Status: review.StatusResolved}, []int{2}},
		{"all", review.Query{Status: review.StatusAll}, []int{1, 2, 3}},
		{"a version", review.Query{Status: review.StatusAll, Version: 1}, []int{1, 2}},
		{"a path", review.Query{Status: review.StatusAll, Path: "about.html"}, []int{3}},
		{"a path and a version without threads", review.Query{Status: review.StatusAll, Path: "about.html", Version: 1}, nil},
		{"a version hidden", review.Query{Status: review.StatusAll, Hide: []int{2}}, []int{1, 2}},
		{"versions hidden", review.Query{Status: review.StatusAll, Hide: []int{1, 2, 9}}, nil},
	} {
		tt.q.Slug = "demo"
		page, err := h.Review.Threads(h.ctx, tt.q)
		if err != nil {
			t.Errorf("Threads(%s): %v", tt.name, err)
			continue
		}
		if diff := cmp.Diff(tt.want, numbers(page.Threads), cmpOpts...); diff != "" || page.NextCursor != "" {
			t.Errorf("Threads(%s), next %q (-want +got):\n%s", tt.name, page.NextCursor, diff)
		}
	}

	page, err := h.Review.Threads(h.ctx, review.Query{Slug: "demo", Status: review.StatusResolved})
	if err != nil {
		t.Fatal(err)
	}
	if th := page.Threads[0]; len(th.Comments) != 1 || th.Comments[0].Body != "two" || th.CommentCount != 2 || th.ResolvedIn != 2 {
		t.Errorf("a listed thread has %d comments, the first %q, count %d, resolved in %d; want the first alone, a count of 2 and version 2",
			len(th.Comments), th.Comments[0].Body, th.CommentCount, th.ResolvedIn)
	}
	page, err = h.Review.Threads(h.ctx, review.Query{Slug: "demo", Status: review.StatusResolved, Full: true})
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(h.thread(t, "demo", 2), &page.Threads[0], cmpOpts...); diff != "" {
		t.Errorf("a thread listed in full differs from Thread (-thread +listed):\n%s", diff)
	}

	_, err = h.Review.Threads(h.ctx, review.Query{Slug: "missing"})
	wantErr(t, "Threads on a missing slug", err, artifact.ErrNotFound)
	_, err = h.Review.Threads(h.ctx, review.Query{Slug: "demo", Cursor: "not-a-cursor"})
	wantErr(t, "Threads with a bad cursor", err, review.ErrInvalid)
}

func TestStoreThreadsPagination(t *testing.T) {
	h := newHarness(t)
	for i := range 5 {
		h.open(t, "demo", memberAuthor("alice"), fmt.Sprintf("thread %d", i+1), at(time.Duration(i)*time.Minute))
	}
	var got []int
	q := review.Query{Slug: "demo", Limit: 2}
	for pages := 0; ; pages++ {
		page, err := h.Review.Threads(h.ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, numbers(page.Threads)...)
		if page.NextCursor == "" {
			break
		}
		if len(page.Threads) != 2 || pages > 5 {
			t.Fatalf("page %d has %d threads and a next cursor, want 2", pages, len(page.Threads))
		}
		q.Cursor = page.NextCursor
	}
	if diff := cmp.Diff([]int{1, 2, 3, 4, 5}, got); diff != "" {
		t.Errorf("threads over pages of two (-want +got):\n%s", diff)
	}
}

func TestStoreInbox(t *testing.T) {
	h := newHarness(t)
	h.User("carol")
	h.artifact(t, "other", "bob")
	h.artifact(t, "third", "carol")
	h.artifact(t, "binned", "alice")
	if err := h.Artifacts.AddVersion(h.ctx, "other", version("alice"), 0, 0, func(*artifact.Artifact) error { return nil }); err != nil {
		t.Fatal(err)
	}

	h.open(t, "demo", memberAuthor("bob"), "demo one", at(1*time.Minute))
	h.open(t, "other", memberAuthor("carol"), "other one", at(2*time.Minute))
	h.open(t, "third", memberAuthor("alice"), "not hers to hear of", at(3*time.Minute))
	h.open(t, "demo", memberAuthor("bob"), "demo two", at(4*time.Minute))
	h.open(t, "demo", memberAuthor("bob"), "demo three, resolved", at(5*time.Minute))
	h.open(t, "binned", memberAuthor("bob"), "in the bin", at(6*time.Minute))
	h.update(t, "demo", 3, func(th *review.Thread) { th.ResolvedAt, th.ResolvedIn = new(at(7*time.Minute)), 1 })
	h.update(t, "demo", 1, func(th *review.Thread) {
		th.Comments = append(th.Comments, review.Comment{Kind: review.KindComment, Author: memberAuthor("alice"), Body: "a reply", CreatedAt: at(8 * time.Minute)})
	})
	if err := h.Artifacts.Update(h.ctx, "binned", "alice", func(a *artifact.Artifact) error {
		a.DeletedAt = new(at(9 * time.Minute))
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	type ref struct {
		Slug   string
		Number int
	}
	inboxOf := func(handle string, slugs []string, limit int) (got []ref, pages int) {
		t.Helper()
		cursor := ""
		for ; ; pages++ {
			page, err := h.Review.Inbox(h.ctx, handle, slugs, cursor, limit)
			if err != nil {
				t.Fatalf("Inbox(%s): %v", handle, err)
			}
			for _, th := range page.Threads {
				if len(th.Comments) != 1 || th.Status() != review.StatusOpen {
					t.Errorf("Inbox(%s) lists %s #%d with %d comments, %s; want its first comment and open", handle, th.Slug, th.Number, len(th.Comments), th.Status())
				}
				got = append(got, ref{th.Slug, th.Number})
			}
			if page.NextCursor == "" {
				return got, pages + 1
			}
			if pages > 10 {
				t.Fatalf("Inbox(%s) does not end", handle)
			}
			cursor = page.NextCursor
		}
	}
	inbox := func(handle string, limit int) []ref {
		t.Helper()
		got, _ := inboxOf(handle, nil, limit)
		return got
	}
	want := []ref{{"demo", 1}, {"demo", 2}, {"other", 1}}
	for _, limit := range []int{0, 1, 2} {
		if diff := cmp.Diff(want, inbox("alice", limit)); diff != "" {
			t.Errorf("Inbox(alice) in pages of %d (-want +got):\n%s", limit, diff)
		}
	}
	if diff := cmp.Diff([]ref{{"other", 1}}, inbox("bob", 0)); diff != "" {
		t.Errorf("Inbox(bob) (-want +got):\n%s", diff)
	}
	if got := inbox("nobody", 0); len(got) != 0 {
		t.Errorf("Inbox of an unknown user = %v, want nothing", got)
	}
	for _, tt := range []struct {
		name  string
		slugs []string
		want  []ref
	}{
		{"one slug", []string{"other"}, []ref{{"other", 1}}},
		{"a prefix", []string{"dem*"}, []ref{{"demo", 1}, {"demo", 2}}},
		{"a prefix that is no slug's", []string{"demo-*", "othe"}, nil},
	} {
		got, pages := inboxOf("alice", tt.slugs, 1)
		if diff := cmp.Diff(tt.want, got, cmpOpts...); diff != "" {
			t.Errorf("Inbox(alice) of %s (-want +got):\n%s", tt.name, diff)
		}
		if want := max(len(tt.want), 1); pages != want {
			t.Errorf("Inbox(alice) of %s in pages of 1 took %d pages, want %d", tt.name, pages, want)
		}
	}
	_, err := h.Review.Inbox(h.ctx, "alice", nil, "x", 0)
	wantErr(t, "Inbox with a bad cursor", err, review.ErrInvalid)
}

// The inbox of each way into scope, against the threads written here: the open ones of the
// artifacts out of the bin that the person owns or published to, the newest comment first.
func TestStoreInboxOfEachScope(t *testing.T) {
	h := newHarness(t)
	h.User("carol")
	h.User("dave")
	h.artifact(t, "other", "bob")
	h.artifact(t, "notes", "alice")
	h.artifact(t, "third", "bob")
	h.artifact(t, "binned", "bob")
	for _, v := range []struct{ slug, by string }{{"other", "alice"}, {"other", "bob"}, {"demo", "carol"}, {"binned", "carol"}} {
		if err := h.Artifacts.AddVersion(h.ctx, v.slug, version(v.by), 0, 0, func(*artifact.Artifact) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	scope := map[string][]string{"alice": {"demo", "notes", "other"}, "bob": {"other", "third"}, "carol": {"demo"}}

	type ref struct {
		Slug   string
		Number int
	}
	var (
		threads []ref
		// newest is the newest comment of each open thread.
		newest = map[ref]int64{}
	)
	slugs := []string{"demo", "other", "notes", "third", "binned"}
	for i := range 48 {
		when := at(time.Duration(i) * time.Minute)
		switch {
		case i%9 == 8:
			r := threads[i*5%len(threads)]
			if _, open := newest[r]; open {
				h.update(t, r.Slug, r.Number, func(th *review.Thread) {
					th.Comments = append(th.Comments, review.Comment{Kind: review.KindResolve, Author: memberAuthor("alice"), CreatedAt: when})
					th.ResolvedAt, th.ResolvedIn = new(when), 1
				})
				delete(newest, r)
			}
		case i%4 == 3:
			r := threads[i*7%len(threads)]
			c := review.Comment{Kind: review.KindComment, Author: memberAuthor("alice"), Body: "a reply", CreatedAt: when}
			if _, open := newest[r]; !open {
				c = review.Comment{Kind: review.KindReopen, Author: memberAuthor("alice"), CreatedAt: when}
			}
			h.update(t, r.Slug, r.Number, func(th *review.Thread) {
				th.Comments = append(th.Comments, c)
				th.ResolvedAt, th.ResolvedIn = nil, 0
			})
			th := h.thread(t, r.Slug, r.Number)
			newest[r] = th.Comments[len(th.Comments)-1].ID
		default:
			slug := slugs[i%len(slugs)]
			th := h.open(t, slug, memberAuthor("bob"), fmt.Sprintf("thread %d", i), when)
			r := ref{slug, th.Number}
			threads, newest[r] = append(threads, r), th.Comments[0].ID
		}
	}
	// A deleted comment is still its thread's newest.
	for _, slug := range []string{"demo", "other"} {
		i := slices.IndexFunc(threads, func(r ref) bool { _, open := newest[r]; return open && r.Slug == slug })
		r := threads[i]
		h.update(t, r.Slug, r.Number, func(th *review.Thread) {
			th.Comments = append(th.Comments, review.Comment{Kind: review.KindComment, Author: memberAuthor("bob"), Body: "taken back", CreatedAt: at(time.Hour)})
		})
		h.update(t, r.Slug, r.Number, func(th *review.Thread) { th.Comments[len(th.Comments)-1].DeletedAt = new(at(time.Hour)) })
		th := h.thread(t, r.Slug, r.Number)
		newest[r] = th.Comments[len(th.Comments)-1].ID
	}
	if err := h.Artifacts.Update(h.ctx, "binned", "bob", func(a *artifact.Artifact) error {
		a.DeletedAt = new(at(time.Hour))
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name, handle string
		slugs        []string
	}{
		{"an owner who published to another's artifact too", "alice", nil},
		{"an owner", "bob", nil},
		{"who published to an artifact and owns none", "carol", nil},
		{"who has no artifact", "dave", nil},
		{"an unknown user", "nobody", nil},
		{"slugs with a slug", "alice", []string{"other"}},
		{"slugs with a prefix", "alice", []string{"no*"}},
		{"slugs with a slug and a prefix", "alice", []string{"demo", "oth*"}},
		{"slugs of no artifact in scope", "alice", []string{"third", "bin*"}},
	} {
		var want []ref
		for r := range newest {
			if slices.Contains(scope[tt.handle], r.Slug) && artifact.MatchSlug(tt.slugs, r.Slug) {
				want = append(want, r)
			}
		}
		sort.Slice(want, func(i, j int) bool { return newest[want[i]] > newest[want[j]] })
		for _, limit := range []int{0, 1, 2, 7} {
			var got []ref
			pages, wantPages := 0, 1
			if limit > 0 {
				wantPages = max((len(want)+limit-1)/limit, 1)
			}
			for cursor := ""; ; {
				page, err := h.Review.Inbox(h.ctx, tt.handle, tt.slugs, cursor, limit)
				if err != nil {
					t.Fatalf("Inbox(%s, %v): %v", tt.handle, tt.slugs, err)
				}
				for _, th := range page.Threads {
					got = append(got, ref{th.Slug, th.Number})
				}
				pages++
				if cursor = page.NextCursor; cursor == "" || pages > len(threads) {
					break
				}
			}
			if diff := cmp.Diff(want, got, cmpOpts...); diff != "" {
				t.Errorf("Inbox of %s in pages of %d (-want +got):\n%s", tt.name, limit, diff)
			}
			if pages != wantPages {
				t.Errorf("Inbox of %s in pages of %d took %d pages, want %d", tt.name, limit, pages, wantPages)
			}
		}
	}
}

// The inbox is read by comment id down from the cursor, each comment's artifact tested before
// its thread, and past a window from a person's artifacts, the open threads of each by
// thread_open and the newest comment of each once, by comment_thread: from the threads, it
// reads every thread there is, whatever is theirs.
func TestInboxPlan(t *testing.T) {
	d := openDB(t)
	for _, tt := range []struct {
		name, query string
		want        []string
	}{
		{"by comment", review.InboxByCommentQuery,
			[]string{"c USING INTEGER PRIMARY KEY (rowid>? AND rowid<?)", "a USING INTEGER PRIMARY KEY (rowid=?)", "t USING INTEGER PRIMARY KEY (rowid=?)", "comment_thread (thread_id=? AND id>?)"}},
		{"by artifact", review.InboxByArtifactQuery,
			[]string{"artifact_owner (owner_id=?)", "artifact_actor_user (user_id=?)", "thread_open (artifact_id=?)", "comment_thread (thread_id=?)"}},
	} {
		rows, err := d.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+tt.query, "alice", 0, 1, "[]", 51)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		all := strings.Join(plan, "\n")
		// Each search once and in this order.
		at, missing := 0, []string{}
		for _, want := range tt.want {
			i := strings.Index(all[at:], want)
			if i < 0 || strings.Count(all, want) != 1 {
				missing = append(missing, want)
				continue
			}
			at += i
		}
		if len(missing) > 0 {
			t.Errorf("plan of the inbox %s =\n%s\nwant one search of each of %s, in order", tt.name, all, strings.Join(missing, ", "))
		}
	}
}

func TestStoreUpdateThread(t *testing.T) {
	h := newHarness(t)
	th := h.open(t, "demo", memberAuthor("alice"), "first", at(0))
	first := th.Comments[0].ID

	var reply review.Comment
	err := h.Review.UpdateThread(h.ctx, "demo", 1, 0, func(th *review.Thread) error {
		if len(th.Comments) != 1 || th.Comments[0].ID != first || th.Placement == nil {
			t.Errorf("UpdateThread gave fn %d comments and placement %v, want the thread as Thread returns it", len(th.Comments), th.Placement)
		}
		th.Comments[0].Body, th.Comments[0].EditedAt = "first, edited", new(at(time.Minute))
		th.Comments = append(th.Comments,
			review.Comment{Kind: review.KindComment, Author: agentAuthor("bob", "oauth:7"), Body: "second", CreatedAt: at(2 * time.Minute)},
			review.Comment{Kind: review.KindResolve, Author: agentAuthor("bob", "oauth:7"), CreatedAt: at(2 * time.Minute)})
		th.ResolvedAt, th.ResolvedIn = new(at(2*time.Minute)), 3
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateThread: %v", err)
	}
	got := h.thread(t, "demo", 1)
	if len(got.Comments) != 3 {
		t.Fatalf("after an update that appended two, the thread has %d comments", len(got.Comments))
	}
	reply = got.Comments[1]
	if got.Comments[0].Body != "first, edited" || !got.Comments[0].EditedAt.Equal(at(time.Minute)) ||
		reply.Body != "second" || reply.Author.Kind != review.AuthorAgent || reply.Author.Credential != "oauth:7" || reply.Thread != 1 ||
		got.Comments[2].Kind != review.KindResolve || !(got.Comments[0].ID < reply.ID && reply.ID < got.Comments[2].ID) {
		t.Errorf("after the update, comments = %+v", got.Comments)
	}
	if got.Status() != review.StatusResolved || got.ResolvedIn != 3 || got.CommentCount != 2 {
		t.Errorf("after the update: %s in version %d with %d comments; want resolved in 3 with 2", got.Status(), got.ResolvedIn, got.CommentCount)
	}

	h.update(t, "demo", 1, func(th *review.Thread) {
		th.Comments[1].Body, th.Comments[1].DeletedAt = "", new(at(3*time.Minute))
		th.ResolvedAt, th.ResolvedIn = nil, 0
		th.Comments = append(th.Comments, review.Comment{Kind: review.KindReopen, Author: memberAuthor("alice"), CreatedAt: at(3 * time.Minute)})
	})
	got = h.thread(t, "demo", 1)
	if got.Status() != review.StatusOpen || got.ResolvedIn != 0 || got.CommentCount != 1 || got.Comments[1].DeletedAt == nil ||
		got.Comments[1].Body != "" || len(got.Comments) != 4 {
		t.Errorf("after a delete and a reopen: %s, count %d, comments %+v", got.Status(), got.CommentCount, got.Comments)
	}
}

func TestStoreUpdateThreadErrors(t *testing.T) {
	h := newHarness(t)
	h.open(t, "demo", memberAuthor("alice"), "first", at(0))
	refused := errors.New("refused")
	err := h.Review.UpdateThread(h.ctx, "demo", 1, 0, func(th *review.Thread) error {
		th.ResolvedAt = new(at(time.Minute))
		th.Comments[0].Body = "changed"
		th.Comments = append(th.Comments, review.Comment{Kind: review.KindComment, Author: memberAuthor("bob"), Body: "x", CreatedAt: at(0)})
		return refused
	})
	if err != refused { //nolint:errorlint // the store returns fn's error as it is
		t.Errorf("UpdateThread with a refusing fn = %v, want fn's error as it is", err)
	}
	if got := h.thread(t, "demo", 1); got.Status() != review.StatusOpen || len(got.Comments) != 1 || got.Comments[0].Body != "first" {
		t.Errorf("a refused update wrote: %s, %+v", got.Status(), got.Comments)
	}

	err = h.Review.UpdateThread(h.ctx, "demo", 1, 0, func(th *review.Thread) error {
		th.Comments = append(th.Comments, review.Comment{Kind: review.KindComment, Author: memberAuthor("nobody"), Body: "x", CreatedAt: at(0)})
		th.ResolvedAt = new(at(time.Minute))
		return nil
	})
	wantErr(t, "UpdateThread appending a comment by an unknown user", err, review.ErrInvalid)
	if got := h.thread(t, "demo", 1); got.Status() != review.StatusOpen {
		t.Errorf("an update whose comment was refused left the thread %s", got.Status())
	}

	called := false
	note := func(*review.Thread) error { called = true; return nil }
	wantErr(t, "UpdateThread without the thread", h.Review.UpdateThread(h.ctx, "demo", 9, 0, note), review.ErrThreadNotFound)
	wantErr(t, "UpdateThread on a missing slug", h.Review.UpdateThread(h.ctx, "missing", 1, 0, note), artifact.ErrNotFound)
	if called {
		t.Error("UpdateThread called fn without a thread")
	}
}

func TestStoreClaim(t *testing.T) {
	h := newHarness(t)
	h.open(t, "demo", memberAuthor("alice"), "first", at(0))
	if c := h.thread(t, "demo", 1).Claim; c != nil {
		t.Fatalf("a new thread has the claim %+v", c)
	}
	want := &review.Claim{Credential: "api_key:abcd", Handle: "bob", Until: at(30 * time.Minute)}
	h.update(t, "demo", 1, func(th *review.Thread) { th.Claim = want })
	got := h.thread(t, "demo", 1)
	if diff := cmp.Diff(want, got.Claim); diff != "" {
		t.Errorf("the claim read back (-want +got):\n%s", diff)
	}
	if !got.Claim.Held(at(29*time.Minute)) || got.Claim.Held(at(30*time.Minute)) {
		t.Errorf("a claim until %v: held a minute before = %v, held then = %v; want true and false",
			got.Claim.Until, got.Claim.Held(at(29*time.Minute)), got.Claim.Held(at(30*time.Minute)))
	}
	page, err := h.Review.Threads(h.ctx, review.Query{Slug: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(want, page.Threads[0].Claim); diff != "" {
		t.Errorf("the claim in a listing (-want +got):\n%s", diff)
	}
	h.update(t, "demo", 1, func(th *review.Thread) { th.Claim = nil })
	if c := h.thread(t, "demo", 1).Claim; c != nil {
		t.Errorf("a released claim reads back as %+v", c)
	}
}

func TestStorePlacements(t *testing.T) {
	h := newHarness(t)
	th := &review.Thread{Version: 2, Path: "index.html", Anchor: textAnchor(2, "index.html", "words"), CreatedAt: at(0)}
	c := &review.Comment{Kind: review.KindComment, Author: memberAuthor("alice"), Body: "x", CreatedAt: at(0)}
	if err := h.Review.CreateThread(h.ctx, "demo", th, c, review.Unknown, 0); err != nil {
		t.Fatal(err)
	}
	want := &review.Placement{Version: 2, State: review.Unknown, Anchor: th.Anchor}
	for _, q := range []review.Query{{}, {At: 2}, {At: 7}} {
		q.Slug = "demo"
		page, err := h.Review.Threads(h.ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(want, page.Threads[0].Placement); diff != "" {
			t.Errorf("Threads(At: %d) placement (-want +got):\n%s", q.At, diff)
		}
	}
	page, err := h.Review.Threads(h.ctx, review.Query{Slug: "demo", At: 1})
	if err != nil {
		t.Fatal(err)
	}
	if p := page.Threads[0].Placement; p != nil {
		t.Errorf("Threads(At: 1) of a thread written on version 2 has the placement %+v, want none", p)
	}
}

func TestStoreSetPlacements(t *testing.T) {
	h := newHarness(t)
	for i := range 4 {
		h.open(t, "demo", memberAuthor("alice"), fmt.Sprintf("thread %d", i+1), at(0))
	}
	h.update(t, "demo", 4, func(th *review.Thread) { th.ResolvedAt, th.ResolvedIn = new(at(time.Minute)), 2 })
	moved := textAnchor(2, "index.html", "the words as they read now")
	placed := []review.Placed{
		{Thread: 1, State: review.Moved, Anchor: moved},
		{Thread: 2, State: review.Gone, Anchor: textAnchor(2, "index.html", "thread 2")},
		{Thread: 3, State: review.Bound, Anchor: textAnchor(2, "index.html", "thread 3")},
		{Thread: 4, State: review.Gone, Anchor: textAnchor(2, "index.html", "thread 4")},
		{Thread: 9, State: review.Gone, Anchor: textAnchor(2, "index.html", "no such thread")},
	}
	if err := h.Review.SetPlacements(h.ctx, "demo", 2, placed); err != nil {
		t.Fatalf("SetPlacements: %v", err)
	}
	wantErr(t, "SetPlacements on a missing slug", h.Review.SetPlacements(h.ctx, "missing", 2, placed), artifact.ErrNotFound)

	got := h.thread(t, "demo", 1)
	if diff := cmp.Diff(&review.Placement{Version: 2, State: review.Moved, Anchor: moved}, got.Placement); diff != "" {
		t.Errorf("the newest placement of thread 1 (-want +got):\n%s", diff)
	}
	page, err := h.Review.Threads(h.ctx, review.Query{Slug: "demo", At: 1})
	if err != nil {
		t.Fatal(err)
	}
	if p := page.Threads[0].Placement; p == nil || p.Version != 1 || p.State != review.Bound {
		t.Errorf("Threads(At: 1) placement of thread 1 = %+v, want the one of version 1", p)
	}

	report, err := h.Review.Report(h.ctx, "demo", 2)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(review.Report{Open: 3, Moved: []int{1}, Gone: []int{2}}, report, cmpOpts...); diff != "" {
		t.Errorf("Report(demo, 2), where a resolved thread is gone too (-want +got):\n%s", diff)
	}
	if report, err := h.Review.Report(h.ctx, "demo", 3); err != nil || report.Open != 3 || len(report.Moved)+len(report.Gone)+len(report.Unknown) != 0 {
		t.Errorf("Report of a version nothing was placed in = %+v, %v; want 3 open and no more", report, err)
	}

	if err := h.Review.SetPlacements(h.ctx, "demo", 2, []review.Placed{{Thread: 1, State: review.Unknown, Anchor: moved}}); err != nil {
		t.Fatal(err)
	}
	report, err = h.Review.Report(h.ctx, "demo", 2)
	if diff := cmp.Diff(review.Report{Open: 3, Gone: []int{2}, Unknown: []int{1}}, report, cmpOpts...); err != nil || diff != "" {
		t.Errorf("Report after placing thread 1 again, %v (-want +got):\n%s", err, diff)
	}
	_, err = h.Review.Report(h.ctx, "missing", 1)
	wantErr(t, "Report on a missing slug", err, artifact.ErrNotFound)
}

func TestStoreSeen(t *testing.T) {
	h := newHarness(t)
	h.artifact(t, "other", "bob")
	h.artifact(t, "quiet", "bob")
	h.open(t, "demo", memberAuthor("bob"), "one", at(0))
	h.open(t, "demo", memberAuthor("alice"), "alice's own", at(0))
	h.open(t, "other", memberAuthor("bob"), "elsewhere", at(0))
	all := []string{"demo", "other", "quiet", "missing"}
	unseen := func(handle string, slugs ...string) map[string][]int {
		t.Helper()
		got, err := h.Review.Unseen(h.ctx, handle, slugs)
		if err != nil {
			t.Fatalf("Unseen(%s): %v", handle, err)
		}
		return got
	}
	// What a member wrote themselves is not news to them.
	if diff := cmp.Diff(map[string][]int{"demo": {1}, "other": {1}}, unseen("alice", all...)); diff != "" {
		t.Errorf("Unseen before anything was seen (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(map[string][]int{"demo": {1}}, unseen("alice", "demo")); diff != "" {
		t.Errorf("Unseen of one artifact (-want +got):\n%s", diff)
	}
	if got := unseen("alice"); len(got) != 0 {
		t.Errorf("Unseen of no artifact = %v", got)
	}
	if err := h.Review.MarkSeen(h.ctx, "alice", "demo"); err != nil {
		t.Fatalf("MarkSeen: %v", err)
	}
	if diff := cmp.Diff(map[string][]int{"other": {1}}, unseen("alice", all...)); diff != "" {
		t.Errorf("Unseen after one artifact was seen (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(map[string][]int{"demo": {2}}, unseen("bob", all...)); diff != "" {
		t.Errorf("Unseen for another user (-want +got):\n%s", diff)
	}

	// A reply is news to everyone but its author, and an agent's with a
	// member's credential is news to that member too.
	h.update(t, "demo", 1, func(th *review.Thread) {
		th.Comments = append(th.Comments, review.Comment{Kind: review.KindComment, Author: memberAuthor("alice"), Body: "mine", CreatedAt: at(time.Minute)})
	})
	if got := unseen("alice", "demo"); len(got) != 0 {
		t.Errorf("Unseen after the user's own reply = %v, want nothing", got)
	}
	h.update(t, "demo", 2, func(th *review.Thread) {
		th.Comments = append(th.Comments, review.Comment{Kind: review.KindComment, Body: "done", CreatedAt: at(time.Minute),
			Author: review.Author{Kind: review.AuthorAgent, Handle: "alice", Credential: "api_key:aaaaaaaa"}})
	})
	if diff := cmp.Diff(map[string][]int{"demo": {2}}, unseen("alice", "demo")); diff != "" {
		t.Errorf("Unseen after an agent's reply with the user's key (-want +got):\n%s", diff)
	}
	if err := h.Review.MarkSeen(h.ctx, "alice", "demo"); err != nil {
		t.Fatal(err)
	}
	if got := unseen("alice", "demo"); len(got) != 0 {
		t.Errorf("Unseen after seeing again = %v, want nothing", got)
	}

	// A resolved thread is nobody's news.
	h.update(t, "other", 1, func(th *review.Thread) {
		th.Comments = append(th.Comments, review.Comment{Kind: review.KindResolve, Author: memberAuthor("bob"), CreatedAt: at(time.Minute)})
		th.ResolvedAt, th.ResolvedIn = new(at(time.Minute)), 1
	})
	if got := unseen("alice", all...); len(got) != 0 {
		t.Errorf("Unseen with the only unseen thread resolved = %v", got)
	}
	for _, c := range []struct{ handle, slug string }{{"nobody", "demo"}, {"alice", "missing"}, {"alice", "quiet"}} {
		if err := h.Review.MarkSeen(h.ctx, c.handle, c.slug); err != nil {
			t.Errorf("MarkSeen(%s, %s) = %v, want it passed over", c.handle, c.slug, err)
		}
	}
	if got := unseen("nobody", all...); len(got) != 0 {
		t.Errorf("Unseen for an unknown user = %v", got)
	}
}

func TestStoreActivity(t *testing.T) {
	h := newHarness(t)
	h.artifact(t, "other", "bob")
	const key = "api_key:aaaaaaaa"
	one := h.open(t, "demo", memberAuthor("bob"), "one", at(0))
	two := h.open(t, "demo", agentAuthor("alice", key), "two", at(time.Minute))
	else1 := h.open(t, "other", memberAuthor("alice"), "elsewhere", at(2*time.Minute))
	h.update(t, "demo", 1, func(th *review.Thread) {
		th.Comments = append(th.Comments, review.Comment{Kind: review.KindResolve, Author: memberAuthor("alice"), CreatedAt: at(3 * time.Minute)})
		th.ResolvedAt, th.ResolvedIn = new(at(3*time.Minute)), 1
	})
	h.update(t, "demo", 1, func(th *review.Thread) {
		th.Comments = append(th.Comments, review.Comment{Kind: review.KindReopen, Author: memberAuthor("bob"), CreatedAt: at(4 * time.Minute)})
		th.ResolvedAt, th.ResolvedIn = nil, 0
	})
	h.update(t, "demo", 2, func(th *review.Thread) {
		th.Comments = append(th.Comments, review.Comment{Kind: review.KindComment, Author: memberAuthor("bob"), Body: "gone", CreatedAt: at(5 * time.Minute)})
	})
	h.update(t, "demo", 2, func(th *review.Thread) { th.Comments[1].DeletedAt = new(at(6 * time.Minute)) })
	thread := h.thread(t, "demo", 1)
	resolve, reopen := thread.Comments[1].ID, thread.Comments[2].ID
	head := h.thread(t, "demo", 2).Comments[1].ID

	row := func(id int64, kind string, number int, by string, when time.Duration) review.Activity {
		return review.Activity{ID: id, Kind: kind, Slug: "demo", Thread: number, Version: 1, AuthorKind: by, CreatedAt: at(when)}
	}
	all := []review.Activity{
		row(one.Comments[0].ID, review.KindComment, 1, review.AuthorMember, 0),
		row(two.Comments[0].ID, review.KindComment, 2, review.AuthorAgent, time.Minute),
		row(resolve, review.KindResolve, 1, review.AuthorMember, 3*time.Minute),
		row(reopen, review.KindReopen, 1, review.AuthorMember, 4*time.Minute),
	}
	elsewhere := review.Activity{ID: else1.Comments[0].ID, Kind: review.KindComment, Slug: "other", Thread: 1, Version: 1,
		AuthorKind: review.AuthorMember, CreatedAt: at(2 * time.Minute)}
	for _, tt := range []struct {
		name string
		q    review.ActivityQuery
		want review.ActivityPage
	}{
		{"an owner's artifacts, without the deleted comment", review.ActivityQuery{Handle: "alice"}, review.ActivityPage{Rows: all, Head: head}},
		{"another owner's, whose head is their own newest row", review.ActivityQuery{Handle: "bob"},
			review.ActivityPage{Rows: []review.Activity{elsewhere}, Head: elsewhere.ID}},
		{"one artifact, whoever asks", review.ActivityQuery{Handle: "bob", Slug: "demo"}, review.ActivityPage{Rows: all, Head: head}},
		{"one kind", review.ActivityQuery{Handle: "alice", Kind: review.KindResolve}, review.ActivityPage{Rows: all[2:3], Head: head}},
		{"after a row", review.ActivityQuery{Handle: "alice", After: all[1].ID}, review.ActivityPage{Rows: all[2:], Head: head}},
		{"after the last row", review.ActivityQuery{Handle: "alice", After: head}, review.ActivityPage{Head: head}},
		{"not a credential's own", review.ActivityQuery{Handle: "alice", NotBy: key},
			review.ActivityPage{Rows: []review.Activity{all[0], all[2], all[3]}, Head: head}},
		{"a limit", review.ActivityQuery{Handle: "alice", Limit: 2}, review.ActivityPage{Rows: all[:2], More: true, Head: head}},
		{"a limit that fits", review.ActivityQuery{Handle: "alice", Limit: 4}, review.ActivityPage{Rows: all, Head: head}},
		{"since a time", review.ActivityQuery{Handle: "alice", Since: at(3 * time.Minute)},
			review.ActivityPage{Rows: all[2:], Skipped: true, Head: head}},
		{"since a time nothing is older than", review.ActivityQuery{Handle: "alice", After: all[1].ID, Since: at(3 * time.Minute)},
			review.ActivityPage{Rows: all[2:], Head: head}},
		{"slugs that match", review.ActivityQuery{Handle: "alice", Slugs: []string{"nothing", "de*"}}, review.ActivityPage{Rows: all, Head: head}},
		{"slugs that match none of the artifacts", review.ActivityQuery{Handle: "alice", Slugs: []string{"demo-*", "dem"}}, review.ActivityPage{}},
		{"slugs that miss, with a limit", review.ActivityQuery{Handle: "bob", Slugs: []string{"demo"}, Limit: 1}, review.ActivityPage{}},
		{"one artifact the slugs miss", review.ActivityQuery{Handle: "bob", Slug: "demo", Slugs: []string{"other"}}, review.ActivityPage{}},
		{"an unknown user", review.ActivityQuery{Handle: "nobody", Slug: "demo"}, review.ActivityPage{}},
		{"an unknown artifact", review.ActivityQuery{Handle: "alice", Slug: "missing"}, review.ActivityPage{}},
	} {
		got, err := h.Review.Activity(h.ctx, tt.q)
		if err != nil {
			t.Errorf("Activity, %s: %v", tt.name, err)
			continue
		}
		if diff := cmp.Diff(tt.want, got, cmpOpts...); diff != "" {
			t.Errorf("Activity, %s (-want +got):\n%s", tt.name, diff)
		}
	}

	if err := h.Artifacts.Update(h.ctx, "demo", "alice", func(a *artifact.Artifact) error {
		a.DeletedAt = new(at(time.Hour))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []review.ActivityQuery{{Handle: "alice"}, {Handle: "alice", Slug: "demo"}} {
		if got, err := h.Review.Activity(h.ctx, q); err != nil || len(got.Rows) != 0 {
			t.Errorf("Activity(%+v) with the artifact in the bin = %+v, %v; want nothing", q, got.Rows, err)
		}
	}
}

// Activity reads no rows when its head is not past the cursor, so the head's scope has to
// hold every row: each way a row comes into scope is the only one for some query here.
func TestStoreActivityFromEveryCursor(t *testing.T) {
	h := newHarness(t)
	h.User("carol")
	h.artifact(t, "other", "bob")
	h.artifact(t, "draft", "alice")
	h.artifact(t, "binned", "alice")
	if err := h.Artifacts.AddVersion(h.ctx, "other", version("carol"), 0, 0, func(*artifact.Artifact) error { return nil }); err != nil {
		t.Fatal(err)
	}
	const key = "api_key:aaaaaaaa"
	reply := func(slug string, number int, c review.Comment) int64 {
		t.Helper()
		h.update(t, slug, number, func(th *review.Thread) { th.Comments = append(th.Comments, c) })
		th := h.thread(t, slug, number)
		return th.Comments[len(th.Comments)-1].ID
	}
	demo1 := h.open(t, "demo", memberAuthor("bob"), "one", at(0)).Comments[0].ID
	other1 := h.open(t, "other", memberAuthor("alice"), "elsewhere", at(time.Minute)).Comments[0].ID
	draft1 := h.open(t, "draft", memberAuthor("bob"), "on the draft", at(2*time.Minute)).Comments[0].ID
	own := h.open(t, "demo", agentAuthor("alice", key), "the agent's own", at(3*time.Minute)).Comments[0].ID
	h.update(t, "demo", 1, func(th *review.Thread) { th.ResolvedAt, th.ResolvedIn = new(at(4*time.Minute)), 1 })
	resolve := reply("demo", 1, review.Comment{Kind: review.KindResolve, Author: memberAuthor("alice"), CreatedAt: at(4 * time.Minute)})
	reply("demo", 2, review.Comment{Kind: review.KindComment, Author: memberAuthor("bob"), Body: "gone", CreatedAt: at(5 * time.Minute)})
	h.update(t, "demo", 2, func(th *review.Thread) { th.Comments[1].DeletedAt = new(at(6 * time.Minute)) })
	other2 := reply("other", 1, review.Comment{Kind: review.KindComment, Author: memberAuthor("bob"), Body: "a reply", CreatedAt: at(7 * time.Minute)})
	last := h.open(t, "binned", memberAuthor("bob"), "in the bin", at(8*time.Minute)).Comments[0].ID
	if err := h.Artifacts.Update(h.ctx, "binned", "alice", func(a *artifact.Artifact) error {
		a.DeletedAt = new(at(9 * time.Minute))
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	after := func(ids []int64, cursor int64) []int64 {
		var out []int64
		for _, id := range ids {
			if id > cursor {
				out = append(out, id)
			}
		}
		return out
	}
	for _, tt := range []struct {
		name string
		q    review.ActivityQuery
		want []int64
		// older are the rows Since leaves out.
		older []int64
	}{
		{"an owner", review.ActivityQuery{Handle: "alice"}, []int64{demo1, draft1, own, resolve}, nil},
		{"an owner, one kind", review.ActivityQuery{Handle: "alice", Kind: review.KindResolve}, []int64{resolve}, nil},
		{"an owner, not a credential's own", review.ActivityQuery{Handle: "alice", NotBy: key}, []int64{demo1, draft1, resolve}, nil},
		{"an owner, since a time", review.ActivityQuery{Handle: "alice", Since: at(3 * time.Minute)}, []int64{own, resolve}, []int64{demo1, draft1}},
		{"an owner, slugs with a prefix", review.ActivityQuery{Handle: "alice", Slugs: []string{"dra*"}}, []int64{draft1}, nil},
		{"an owner, slugs with a slug", review.ActivityQuery{Handle: "alice", Slugs: []string{"draft"}}, []int64{draft1}, nil},
		{"who published a version, and owns nothing", review.ActivityQuery{Handle: "carol"}, []int64{other1, other2}, nil},
		{"another owner", review.ActivityQuery{Handle: "bob"}, []int64{other1, other2}, nil},
		{"one artifact, whoever asks", review.ActivityQuery{Handle: "carol", Slug: "demo"}, []int64{demo1, own, resolve}, nil},
		{"one artifact, slugs with a prefix", review.ActivityQuery{Handle: "bob", Slug: "demo", Slugs: []string{"de*"}}, []int64{demo1, own, resolve}, nil},
		{"one artifact, since a time", review.ActivityQuery{Handle: "carol", Slug: "demo", Since: at(4 * time.Minute)}, []int64{resolve}, []int64{demo1, own}},
	} {
		for _, limit := range []int{0, 1, 2} {
			for cursor := int64(0); cursor <= last+1; cursor++ {
				q := tt.q
				q.After, q.Limit = cursor, limit
				got, err := h.Review.Activity(h.ctx, q)
				if err != nil {
					t.Errorf("Activity, %s, after %d: %v", tt.name, cursor, err)
					continue
				}
				want := after(tt.want, cursor)
				more := limit > 0 && len(want) > limit
				if more {
					want = want[:limit]
				}
				var ids []int64
				for _, row := range got.Rows {
					ids = append(ids, row.ID)
				}
				if diff := cmp.Diff(want, ids, cmpOpts...); diff != "" {
					t.Errorf("Activity, %s, after %d with a limit of %d: the rows (-want +got):\n%s", tt.name, cursor, limit, diff)
				}
				if skipped := len(after(tt.older, cursor)) > 0; got.More != more || got.Skipped != skipped {
					t.Errorf("Activity, %s, after %d with a limit of %d: more %v and skipped %v, want %v and %v",
						tt.name, cursor, limit, got.More, got.Skipped, more, skipped)
				}
			}
		}
	}
}

// Activity against a model of it, over artifacts of every kind of scope and comments of
// every kind: scopes with a head among the newest comments and scopes without.
func TestStoreActivityOfManyArtifacts(t *testing.T) {
	d := openDB(t)
	s := review.NewStore(d)
	r := rand.New(rand.NewPCG(7, 7))
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := d.ExecContext(t.Context(), query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	handles := []string{"most", "half", "some", "one", "publisher", "none"}
	for i, h := range handles {
		exec(`INSERT INTO user (id, handle, role, quota_bytes, created_at) VALUES (?, ?, 'member', 0, 0)`, i+1, h)
	}
	type art struct {
		slug   string
		owner  int
		actors map[int]bool
		live   bool
	}
	type comment struct {
		review.Activity
		artifact   int
		credential string
		deleted    bool
	}
	owners := []int{1, 1, 1, 1, 1, 1, 1, 1, 2, 2, 2, 2, 3, 3, 4}
	keys := []string{"", "", "api_key:aaaa", "api_key:bbbb"}
	var (
		arts     = map[int]art{}
		threads  [][3]int // artifact, number, version
		comments []comment
	)
	for i := 1; i <= 60; i++ {
		a := art{slug: fmt.Sprintf("%s%d", []string{"ab-", "a-", "b-", "x"}[r.IntN(4)], i), owner: owners[r.IntN(len(owners))], actors: map[int]bool{}, live: true}
		var deleted, purged any
		switch r.IntN(10) {
		case 0:
			deleted, a.live = int64(5), false
		case 1:
			deleted, purged, a.live = int64(5), int64(6), false
		}
		exec(`INSERT INTO artifact (id, slug, owner_id, visibility, deleted_at, purged_at, created_at, updated_at) VALUES (?, ?, ?, 'members', ?, ?, 0, 0)`,
			i, a.slug, a.owner, deleted, purged)
		for u := 1; u <= 5; u++ {
			if r.IntN(8) == 0 || u == 5 && r.IntN(3) == 0 {
				a.actors[u] = true
				exec(`INSERT INTO artifact_actor (artifact_id, user_id, last_at) VALUES (?, ?, 0)`, i, u)
			}
		}
		arts[i] = a
		for n := 1; n <= r.IntN(4); n++ {
			threads = append(threads, [3]int{i, n, 1 + r.IntN(3)})
			exec(`INSERT INTO thread (id, artifact_id, number, version, path, created_at) VALUES (?, ?, ?, ?, '/', 0)`, len(threads), i, n, threads[len(threads)-1][2])
		}
	}
	for id := int64(1); id <= 300; id++ {
		th := r.IntN(len(threads))
		// Few times, and not in the order of the ids; the binned artifacts' comments are the
		// oldest, so a Since after them leaves out none of the rest.
		minute := 1 + r.IntN(11)
		if !arts[threads[th][0]].live {
			minute = 0
		}
		c := comment{
			ID: id, Kind: []string{review.KindComment, review.KindComment, review.KindResolve, review.KindReopen}[r.IntN(4)],
			Slug: arts[threads[th][0]].slug, Thread: threads[th][1], Version: threads[th][2],
			AuthorKind: []string{"member", "guest", "agent"}[r.IntN(3)],
			CreatedAt:  db.Time(db.Nanos(at(time.Duration(minute) * time.Minute))),
			artifact:   threads[th][0], credential: keys[r.IntN(len(keys))], deleted: r.IntN(8) == 0,
		}
		var deleted any
		if c.deleted {
			deleted = int64(9)
		}
		exec(`INSERT INTO comment (id, thread_id, artifact_id, kind, author_kind, credential, created_at, deleted_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			id, th+1, c.artifact, c.Kind, c.AuthorKind, c.credential, db.Nanos(c.CreatedAt), deleted)
		comments = append(comments, c)
	}

	want := func(q review.ActivityQuery) review.ActivityPage {
		user := slices.Index(handles, q.Handle) + 1
		var page review.ActivityPage
		for _, c := range comments {
			a := arts[c.artifact]
			if user == 0 || !artifact.MatchSlug(q.Slugs, a.slug) ||
				q.Slug != "" && a.slug != q.Slug || q.Slug == "" && a.owner != user && !a.actors[user] {
				continue
			}
			page.Head = c.ID
			if c.ID <= q.After || c.deleted || !a.live || q.Kind != "" && c.Kind != q.Kind || q.NotBy != "" && c.credential == q.NotBy {
				continue
			}
			if c.CreatedAt.Before(q.Since) {
				page.Skipped = true
				continue
			}
			if len(page.Rows) == q.Limit {
				page.More = true
				continue
			}
			page.Rows = append(page.Rows, c.Activity)
		}
		return page
	}
	patterns := [][]string{nil, nil, {"a*"}, {"ab-*", "x*"}, {"b-3", "x*"}, {"none"}}
	for _, handle := range append(handles, "nobody") {
		for _, slug := range []string{"", arts[1+r.IntN(len(arts))].slug} {
			for range 100 {
				q := review.ActivityQuery{
					Handle: handle, Slug: slug, After: r.Int64N(int64(len(comments)) + 2),
					Kind:  []string{"", "", review.KindComment, review.KindResolve}[r.IntN(4)],
					NotBy: keys[r.IntN(len(keys))], Slugs: patterns[r.IntN(len(patterns))],
					Limit: []int{1, 2, 5, 100}[r.IntN(4)],
				}
				if r.IntN(2) == 0 {
					q.Since = at(time.Duration(r.IntN(13)) * time.Minute)
				}
				got, err := s.Activity(t.Context(), q)
				if err != nil {
					t.Fatalf("Activity(%+v): %v", q, err)
				}
				if diff := cmp.Diff(want(q), got, cmpOpts...); diff != "" {
					t.Errorf("Activity(%+v) (-want +got):\n%s", q, diff)
				}
			}
		}
	}
}

// Activity reads no rows unless its head is past the cursor: with the threads, which only
// rows join, out of the way, a cursor at the head or ahead of it is still answered.
func TestStoreActivityAtTheHeadReadsNoRows(t *testing.T) {
	d := openDB(t)
	for _, q := range []string{
		`INSERT INTO user (id, handle, role, quota_bytes, created_at) VALUES (1, 'alice', 'member', 0, 0)`,
		`INSERT INTO artifact (id, slug, owner_id, visibility, created_at, updated_at) VALUES (1, 'demo', 1, 'members', 0, 0)`,
		`INSERT INTO thread (id, artifact_id, number, version, path, created_at) VALUES (1, 1, 1, 1, '/', 0)`,
		`INSERT INTO comment (id, thread_id, artifact_id, kind, author_kind, created_at) VALUES (1, 1, 1, 'comment', 'member', 0), (2, 1, 1, 'comment', 'member', 0)`,
		`ALTER TABLE thread RENAME TO thread_aside`,
	} {
		if _, err := d.ExecContext(t.Context(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	s := review.NewStore(d)
	for _, slug := range []string{"", "demo"} {
		for _, after := range []int64{2, 3} {
			page, err := s.Activity(t.Context(), review.ActivityQuery{Handle: "alice", Slug: slug, After: after, Since: at(0)})
			if err != nil || page.Head != 2 {
				t.Errorf("Activity of %q after %d = head %d, %v; want head 2 and no rows read", slug, after, page.Head, err)
			}
		}
		if _, err := s.Activity(t.Context(), review.ActivityQuery{Handle: "alice", Slug: slug, After: 1}); err == nil {
			t.Errorf("Activity of %q after 1 read its rows with the threads gone", slug)
		}
	}
}

func TestStoreCommentThread(t *testing.T) {
	h := newHarness(t)
	h.open(t, "demo", memberAuthor("alice"), "one", at(0))
	second := h.open(t, "demo", memberAuthor("alice"), "two", at(0))
	id := second.Comments[0].ID
	if n, err := h.Review.CommentThread(h.ctx, "demo", id); err != nil || n != 2 {
		t.Errorf("CommentThread(demo, %d) = %d, %v; want 2", id, n, err)
	}
	h.artifact(t, "other", "bob")
	_, err := h.Review.CommentThread(h.ctx, "other", id)
	wantErr(t, "CommentThread through another artifact", err, review.ErrCommentNotFound)
	_, err = h.Review.CommentThread(h.ctx, "demo", id+100)
	wantErr(t, "CommentThread of no comment", err, review.ErrCommentNotFound)
}

func TestStoreKeyedComment(t *testing.T) {
	h := newHarness(t)
	h.artifact(t, "other", "bob")
	keyed := func(slug, handle, key string) error {
		th := &review.Thread{Version: 1, Path: "index.html", Anchor: review.PageAnchor(1, "index.html"), CreatedAt: at(0)}
		c := &review.Comment{Kind: review.KindComment, Author: agentAuthor(handle, "api_key:abcd"), Body: "x", Key: key, CreatedAt: at(0)}
		return h.Review.CreateThread(h.ctx, slug, th, c, review.Bound, 0)
	}
	for _, k := range []struct{ slug, handle, key string }{
		{"demo", "alice", "k1"}, {"demo", "bob", "k1"}, {"other", "alice", "k1"}, {"demo", "alice", ""}, {"demo", "alice", ""},
	} {
		if err := keyed(k.slug, k.handle, k.key); err != nil {
			t.Fatalf("CreateThread(%s by %s with key %q): %v", k.slug, k.handle, k.key, err)
		}
	}
	wantErr(t, "a second comment with one user's key on one artifact", keyed("demo", "alice", "k1"), review.ErrInvalid)

	c, err := h.Review.KeyedComment(h.ctx, "demo", "bob", "k1")
	if err != nil || c.Thread != 2 || c.Author.Handle != "bob" {
		t.Errorf("KeyedComment(demo, bob, k1) = %+v, %v; want bob's comment in thread 2", c, err)
	}
	for _, k := range []struct{ slug, handle, key string }{{"demo", "alice", "k2"}, {"other", "bob", "k1"}, {"demo", "alice", ""}} {
		_, err := h.Review.KeyedComment(h.ctx, k.slug, k.handle, k.key)
		wantErr(t, fmt.Sprintf("KeyedComment(%s, %s, %q)", k.slug, k.handle, k.key), err, review.ErrCommentNotFound)
	}
}

func TestStoreOpenCounts(t *testing.T) {
	h := newHarness(t)
	h.artifact(t, "other", "bob")
	h.artifact(t, "quiet", "bob")
	h.open(t, "demo", memberAuthor("alice"), "one", at(0))
	h.open(t, "demo", memberAuthor("alice"), "two", at(0))
	h.open(t, "other", memberAuthor("alice"), "three", at(0))
	h.update(t, "demo", 1, func(th *review.Thread) { th.ResolvedAt, th.ResolvedIn = new(at(time.Minute)), 1 })

	got, err := h.Review.OpenCounts(h.ctx, []string{"demo", "other", "quiet", "missing"})
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(map[string]int{"demo": 1, "other": 1}, got); diff != "" {
		t.Errorf("OpenCounts (-want +got):\n%s", diff)
	}
	if got, err := h.Review.OpenCounts(h.ctx, nil); err != nil || len(got) != 0 {
		t.Errorf("OpenCounts of no slugs = %v, %v", got, err)
	}
}

func TestStoreGuests(t *testing.T) {
	h := newHarness(t)
	h.artifact(t, "other", "bob")
	h.link(t, "demo", "aaaaaaaa", "Acme, the client")
	h.link(t, "other", "bbbbbbbb", "")

	ana := h.guest(t, "demo", "aaaaaaaa", "Ana", "cookie-ana")
	ben := h.guest(t, "demo", "aaaaaaaa", "Ben", "cookie-ben")
	if ana.ID == 0 || ana.ID == ben.ID || ana.LinkPrefix != "aaaaaaaa" || ana.Link != "Acme, the client" {
		t.Errorf("CreateGuest set %+v and %+v; want two ids and the link's prefix and label", ana, ben)
	}
	wantErr(t, "CreateGuest on another artifact's link",
		h.Review.CreateGuest(h.ctx, "demo", "bbbbbbbb", &review.Guest{Name: "Cy"}, "cookie-cy", at(0), 0), artifact.ErrLinkNotFound)
	wantErr(t, "CreateGuest on a missing slug",
		h.Review.CreateGuest(h.ctx, "missing", "aaaaaaaa", &review.Guest{Name: "Cy"}, "cookie-cy", at(0), 0), artifact.ErrNotFound)
	wantErr(t, "a third guest on a link that takes two",
		h.Review.CreateGuest(h.ctx, "demo", "aaaaaaaa", &review.Guest{Name: "Cy"}, "cookie-cy", at(0), 2), review.ErrCommentLimit)
	if _, err := h.Review.Guest(h.ctx, "demo", "cookie-cy"); !errors.Is(err, review.ErrGuestNotFound) {
		t.Errorf("a refused guest was stored: Guest = %v, want ErrGuestNotFound", err)
	}

	got, err := h.Review.Guest(h.ctx, "demo", "cookie-ana")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(ana, got); diff != "" {
		t.Errorf("Guest(demo, cookie-ana) (-want +got):\n%s", diff)
	}
	_, err = h.Review.Guest(h.ctx, "other", "cookie-ana")
	wantErr(t, "Guest through another artifact", err, review.ErrGuestNotFound)
	_, err = h.Review.Guest(h.ctx, "demo", "cookie-nobody")
	wantErr(t, "Guest of no cookie", err, review.ErrGuestNotFound)

	th := h.open(t, "demo", review.Author{Kind: review.AuthorGuest, GuestID: ana.ID}, "from a guest", at(0))
	want := review.Author{Kind: review.AuthorGuest, Name: "Ana", GuestID: ana.ID, LinkPrefix: "aaaaaaaa", Link: "Acme, the client"}
	if diff := cmp.Diff(want, th.Starter()); diff != "" {
		t.Errorf("the author of a guest's comment (-want +got):\n%s", diff)
	}

	if err := h.Links.RevokeShareLink(h.ctx, "demo", "aaaaaaaa", at(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, err := h.Review.Guest(h.ctx, "demo", "cookie-ana"); err != nil || got.ID != ana.ID {
		t.Errorf("Guest of a revoked link = %+v, %v; want the guest", got, err)
	}
	if got := h.thread(t, "demo", 1).Starter(); got.Name != "Ana" {
		t.Errorf("after the link was revoked the comment is by %q, want Ana", got.Name)
	}
}

func TestStoreGuestsWithoutALink(t *testing.T) {
	h := newHarness(t)
	h.artifact(t, "other", "bob")
	h.link(t, "demo", "aaaaaaaa", "Acme")

	dee := h.guest(t, "demo", "", "Dee", "cookie-dee")
	eli := h.guest(t, "demo", "", "Eli", "cookie-eli")
	ana := h.guest(t, "demo", "aaaaaaaa", "Ana", "cookie-ana")
	if dee.ID == 0 || dee.ID == eli.ID || dee.ID == ana.ID {
		t.Errorf("CreateGuest set the ids %d and %d without a link and %d with one; want three ids", dee.ID, eli.ID, ana.ID)
	}
	if diff := cmp.Diff(&review.Guest{ID: dee.ID, Name: "Dee"}, dee); diff != "" {
		t.Errorf("CreateGuest(demo, \"\") set (-want +got):\n%s", diff)
	}
	wantErr(t, "CreateGuest without a link on a missing slug",
		h.Review.CreateGuest(h.ctx, "missing", "", &review.Guest{Name: "Cy"}, "cookie-cy", at(0), 0), artifact.ErrNotFound)

	for _, tt := range []struct {
		cookie string
		want   *review.Guest
	}{
		{"cookie-dee", dee},
		{"cookie-eli", eli},
		{"cookie-ana", ana},
	} {
		got, err := h.Review.Guest(h.ctx, "demo", tt.cookie)
		if err != nil {
			t.Errorf("Guest(demo, %s): %v", tt.cookie, err)
			continue
		}
		if diff := cmp.Diff(tt.want, got); diff != "" {
			t.Errorf("Guest(demo, %s) (-want +got):\n%s", tt.cookie, diff)
		}
	}
	_, err := h.Review.Guest(h.ctx, "other", "cookie-dee")
	wantErr(t, "Guest without a link, through another artifact", err, review.ErrGuestNotFound)

	th := h.open(t, "demo", guestAuthor(dee), "from a passer-by", at(0))
	want := review.Author{Kind: review.AuthorGuest, Name: "Dee", GuestID: dee.ID}
	if diff := cmp.Diff(want, th.Starter()); diff != "" {
		t.Errorf("the author of a comment by a guest without a link (-want +got):\n%s", diff)
	}
	h.update(t, "demo", th.Number, func(th *review.Thread) {
		th.Comments = append(th.Comments, review.Comment{Kind: review.KindComment, Author: guestAuthor(ana), Body: "a reply", CreatedAt: at(time.Minute)})
	})
	want = review.Author{Kind: review.AuthorGuest, Name: "Ana", GuestID: ana.ID, LinkPrefix: "aaaaaaaa", Link: "Acme"}
	if diff := cmp.Diff(want, h.thread(t, "demo", th.Number).Comments[1].Author); diff != "" {
		t.Errorf("the author of a link's guest's reply to it (-want +got):\n%s", diff)
	}

	if err := h.Links.RevokeShareLink(h.ctx, "demo", "aaaaaaaa", at(time.Hour)); err != nil {
		t.Fatalf("RevokeShareLink(demo, aaaaaaaa): %v", err)
	}
	if got, err := h.Review.Guest(h.ctx, "demo", "cookie-dee"); err != nil || got.ID != dee.ID {
		t.Errorf("Guest without a link, after the artifact's link was revoked = %+v, %v; want the guest", got, err)
	}
}

func TestStoreGuestLimits(t *testing.T) {
	h := newHarness(t)
	h.artifact(t, "other", "bob")
	h.link(t, "demo", "aaaaaaaa", "one")
	h.link(t, "demo", "bbbbbbbb", "two")

	for i, tt := range []struct {
		name         string
		slug, prefix string
		at           time.Duration
		max          int
		want         error
	}{
		{name: "the first guest of a link that takes two", slug: "demo", prefix: "aaaaaaaa", at: 0, max: 2},
		{name: "the second", slug: "demo", prefix: "aaaaaaaa", at: time.Hour, max: 2},
		{name: "a third, days later", slug: "demo", prefix: "aaaaaaaa", at: 72 * time.Hour, max: 2, want: review.ErrCommentLimit},
		{name: "the first of the artifact's other link", slug: "demo", prefix: "bbbbbbbb", at: 72 * time.Hour, max: 1},
		{name: "a third on the full link, without a limit", slug: "demo", prefix: "aaaaaaaa", at: 72 * time.Hour, max: 0},

		{name: "the first guest without a link, beside a full link", slug: "demo", at: 100 * time.Hour, max: 2},
		{name: "the second, an hour later", slug: "demo", at: 101 * time.Hour, max: 2},
		{name: "a third in the same day", slug: "demo", at: 102 * time.Hour, max: 2, want: review.ErrCommentLimit},
		{name: "one on another artifact", slug: "other", at: 102 * time.Hour, max: 1},
		{name: "one on a link, beside a full day", slug: "demo", prefix: "bbbbbbbb", at: 102 * time.Hour, max: 2},
		{name: "a third once the first is more than a day old", slug: "demo", at: 124*time.Hour + time.Minute, max: 2},
		{name: "a fourth while two are less than a day old", slug: "demo", at: 124*time.Hour + 2*time.Minute, max: 2, want: review.ErrCommentLimit},
		{name: "a fourth in the same day, without a limit", slug: "demo", at: 124*time.Hour + 2*time.Minute, max: 0},
		{name: "a fifth once only two are less than a day old, where three are taken", slug: "demo", at: 125*time.Hour + time.Minute, max: 3},
	} {
		cookie := fmt.Sprintf("cookie-%d", i)
		err := h.Review.CreateGuest(h.ctx, tt.slug, tt.prefix, &review.Guest{Name: "Guest"}, cookie, at(tt.at), tt.max)
		if !errors.Is(err, tt.want) {
			t.Errorf("%s: CreateGuest(%s, %q, at +%v, max %d) = %v, want %v", tt.name, tt.slug, tt.prefix, tt.at, tt.max, err, tt.want)
		}
		_, err = h.Review.Guest(h.ctx, tt.slug, cookie)
		if stored := err == nil; stored != (tt.want == nil) {
			t.Errorf("%s: Guest(%s, %s) = %v; stored %t, want %t", tt.name, tt.slug, cookie, err, stored, tt.want == nil)
		}
	}
}

func TestStoreGuestComments(t *testing.T) {
	h := newHarness(t)
	h.artifact(t, "other", "bob")
	h.artifact(t, "quiet", "bob")
	h.link(t, "demo", "aaaaaaaa", "one")
	h.link(t, "demo", "bbbbbbbb", "two")
	h.link(t, "quiet", "cccccccc", "three")
	ana := guestAuthor(h.guest(t, "demo", "aaaaaaaa", "Ana", "c1"))
	ben := guestAuthor(h.guest(t, "demo", "aaaaaaaa", "Ben", "c2"))
	cy := guestAuthor(h.guest(t, "demo", "bbbbbbbb", "Cy", "c3"))
	dee := guestAuthor(h.guest(t, "demo", "", "Dee", "c4"))
	eli := guestAuthor(h.guest(t, "demo", "", "Eli", "c5"))
	far := guestAuthor(h.guest(t, "other", "", "Far", "c6"))
	h.guest(t, "quiet", "", "Gus", "c7")

	h.open(t, "demo", ana, "early", at(0))
	h.open(t, "demo", ana, "later", at(2*time.Hour))
	h.open(t, "demo", cy, "through the other link", at(2*time.Hour))
	h.open(t, "demo", memberAuthor("alice"), "a member", at(2*time.Hour))
	h.open(t, "demo", dee, "without a link", at(time.Hour))
	h.open(t, "other", far, "without a link, elsewhere", at(time.Hour))
	h.update(t, "demo", 2, func(th *review.Thread) {
		th.Comments = append(th.Comments,
			review.Comment{Kind: review.KindComment, Author: ben, Body: "a reply", CreatedAt: at(3 * time.Hour)},
			review.Comment{Kind: review.KindResolve, Author: ana, CreatedAt: at(3 * time.Hour)})
		th.Comments[0].Body, th.Comments[0].DeletedAt = "", new(at(3*time.Hour))
	})
	h.update(t, "demo", 5, func(th *review.Thread) {
		th.Comments = append(th.Comments,
			review.Comment{Kind: review.KindComment, Author: eli, Body: "a reply", CreatedAt: at(3 * time.Hour)},
			review.Comment{Kind: review.KindResolve, Author: dee, CreatedAt: at(3 * time.Hour)})
		th.Comments[0].Body, th.Comments[0].DeletedAt = "", new(at(3*time.Hour))
	})

	for _, tt := range []struct {
		slug, prefix string
		since        time.Duration
		want         int
	}{
		{"demo", "aaaaaaaa", 0, 4},
		{"demo", "aaaaaaaa", time.Hour, 3},
		{"demo", "aaaaaaaa", 4 * time.Hour, 0},
		{"demo", "bbbbbbbb", 0, 1},
		{"demo", "zzzzzzzz", 0, 0},
		{"demo", "", 0, 3},
		{"demo", "", 2 * time.Hour, 2},
		{"demo", "", 4 * time.Hour, 0},
		{"other", "", 0, 1},
		{"other", "aaaaaaaa", 0, 0},
		{"quiet", "", 0, 0},
		{"quiet", "cccccccc", 0, 0},
		{"missing", "", 0, 0},
	} {
		if got, err := h.Review.GuestComments(h.ctx, tt.slug, tt.prefix, at(tt.since)); err != nil || got != tt.want {
			t.Errorf("GuestComments(%s, %q, since +%v) = %d, %v; want %d", tt.slug, tt.prefix, tt.since, got, err, tt.want)
		}
	}
}

func TestStoreGuestsGoWithTheArtifact(t *testing.T) {
	h := newHarness(t)
	h.link(t, "demo", "aaaaaaaa", "client")
	h.guest(t, "demo", "aaaaaaaa", "Ana", "cookie-ana")
	h.guest(t, "demo", "", "Dee", "cookie-dee")
	if err := h.Artifacts.Purge(h.ctx, "demo", at(time.Hour), nil); err != nil {
		t.Fatalf("Purge(demo): %v", err)
	}
	if err := h.Artifacts.DeleteTombstone(h.ctx, "demo"); err != nil {
		t.Fatalf("DeleteTombstone(demo): %v", err)
	}
	h.artifact(t, "demo", "bob")

	for _, cookie := range []string{"cookie-ana", "cookie-dee"} {
		_, err := h.Review.Guest(h.ctx, "demo", cookie)
		wantErr(t, "Guest("+cookie+") of the artifact that took the slug", err, review.ErrGuestNotFound)
	}
	err := h.Review.CreateGuest(h.ctx, "demo", "", &review.Guest{Name: "Eli"}, "cookie-eli", at(2*time.Hour), 1)
	if err != nil {
		t.Errorf("CreateGuest without a link, on the artifact that took the slug of one that had a guest, with max 1: %v", err)
	}
}

// A comment's id is a cursor over everything that happens, so a later row never reuses a gone id.
func TestStoreCommentIDsNeverRepeat(t *testing.T) {
	h := newHarness(t)
	h.artifact(t, "other", "bob")
	last := h.open(t, "other", memberAuthor("bob"), "to be purged", at(0)).Comments[0].ID
	if err := h.Artifacts.Purge(h.ctx, "other", at(time.Hour), nil); err != nil {
		t.Fatal(err)
	}
	if next := h.open(t, "demo", memberAuthor("alice"), "after", at(2*time.Hour)).Comments[0].ID; next <= last {
		t.Errorf("after the comment %d was purged the next is %d, want a greater id", last, next)
	}
}

func TestStorePurgeRemovesThreads(t *testing.T) {
	h := newHarness(t)
	h.link(t, "demo", "aaaaaaaa", "client")
	g := h.guest(t, "demo", "aaaaaaaa", "Ana", "cookie")
	h.open(t, "demo", review.Author{Kind: review.AuthorGuest, GuestID: g.ID}, "one", at(0))
	id := h.open(t, "demo", memberAuthor("alice"), "two", at(0)).Comments[0].ID

	if err := h.Artifacts.Update(h.ctx, "demo", "alice", func(a *artifact.Artifact) error {
		a.DeletedAt = new(at(time.Hour))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if page, err := h.Review.Threads(h.ctx, review.Query{Slug: "demo"}); err != nil || len(page.Threads) != 2 {
		t.Errorf("a soft-deleted artifact has %d threads, %v; want its 2", len(page.Threads), err)
	}

	if err := h.Artifacts.Purge(h.ctx, "demo", at(2*time.Hour), nil); err != nil {
		t.Fatal(err)
	}
	if page, err := h.Review.Threads(h.ctx, review.Query{Slug: "demo", Status: review.StatusAll}); err != nil || len(page.Threads) != 0 {
		t.Errorf("a purged artifact has %d threads, %v; want none", len(page.Threads), err)
	}
	_, err := h.Review.CommentThread(h.ctx, "demo", id)
	wantErr(t, "CommentThread after the purge", err, review.ErrCommentNotFound)
	if counts, err := h.Review.OpenCounts(h.ctx, []string{"demo"}); err != nil || len(counts) != 0 {
		t.Errorf("OpenCounts after the purge = %v, %v; want none", counts, err)
	}
}

func TestStoreDeletedVersionKeepsThreads(t *testing.T) {
	h := newHarness(t)
	for range 2 {
		if err := h.Artifacts.AddVersion(h.ctx, "demo", version("alice"), 0, 0, func(*artifact.Artifact) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	th := &review.Thread{Version: 2, Path: "index.html", Anchor: review.PageAnchor(2, "index.html"), CreatedAt: at(0)}
	c := &review.Comment{Kind: review.KindComment, Author: memberAuthor("alice"), Body: "on version 2", CreatedAt: at(0)}
	if err := h.Review.CreateThread(h.ctx, "demo", th, c, review.Bound, 0); err != nil {
		t.Fatal(err)
	}
	deleted, err := h.Artifacts.DeleteVersions(h.ctx, "demo", func(*artifact.Artifact, []artifact.Version) ([]int, error) { return []int{2}, nil })
	if err != nil || len(deleted) != 1 {
		t.Fatalf("DeleteVersions = %v, %v", deleted, err)
	}
	if got := h.thread(t, "demo", 1); got.Version != 2 || got.Placement == nil || got.Placement.Version != 2 {
		t.Errorf("after its version was deleted the thread is on version %d with placement %+v, want both to name version 2",
			got.Version, got.Placement)
	}
}

// No store method deletes a share link by itself, so this checks the schema:
// guests go with the link, guests without one stay, a comment outlives its guest.
func TestDeletedShareLinkTakesItsGuests(t *testing.T) {
	ctx := t.Context()
	db := openDB(t)
	arts, err := artifact.NewStore(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	reviews := review.NewStore(db)
	if _, err := db.ExecContext(ctx, `INSERT INTO user (handle, role, quota_bytes, created_at) VALUES ('alice', 'member', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	a := &artifact.Artifact{Slug: "demo", OwnerHandle: "alice", Visibility: artifact.Members, Review: true, CreatedAt: at, UpdatedAt: at}
	v := &artifact.Version{CreatedBy: "alice", CreatedAt: at, Files: []artifact.File{{Path: "index.html",
		Hash: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", ContentType: "text/html; charset=utf-8"}}}
	if err := arts.Create(ctx, a, v, 0); err != nil {
		t.Fatalf("Create(demo): %v", err)
	}
	for _, prefix := range []string{"aaaaaaaa", "bbbbbbbb"} {
		l := &artifact.ShareLink{Prefix: prefix, CreatedBy: "alice", CreatedAt: at, ExpiresAt: at.Add(time.Hour), MayComment: true}
		if err := arts.CreateShareLink(ctx, "demo", l, "hash-of-"+prefix, ""); err != nil {
			t.Fatalf("CreateShareLink(demo, %s): %v", prefix, err)
		}
	}
	guests := map[string]*review.Guest{}
	for cookie, prefix := range map[string]string{"cookie-ana": "aaaaaaaa", "cookie-ben": "bbbbbbbb", "cookie-dee": ""} {
		g := &review.Guest{Name: cookie}
		if err := reviews.CreateGuest(ctx, "demo", prefix, g, cookie, at, 0); err != nil {
			t.Fatalf("CreateGuest(demo, %q): %v", prefix, err)
		}
		guests[cookie] = g
	}
	th := &review.Thread{Version: 1, Path: "index.html", Anchor: review.PageAnchor(1, "index.html"), CreatedAt: at}
	c := &review.Comment{Kind: review.KindComment, Author: review.Author{Kind: review.AuthorGuest, GuestID: guests["cookie-ana"].ID}, Body: "from Ana", CreatedAt: at}
	if err := reviews.CreateThread(ctx, "demo", th, c, review.Bound, 0); err != nil {
		t.Fatalf("CreateThread(demo): %v", err)
	}

	if _, err := db.ExecContext(ctx, `DELETE FROM share_link WHERE prefix = 'aaaaaaaa'`); err != nil {
		t.Fatalf("deleting the share link: %v", err)
	}
	if _, err := reviews.Guest(ctx, "demo", "cookie-ana"); !errors.Is(err, review.ErrGuestNotFound) {
		t.Errorf("Guest(demo, cookie-ana) after its link was deleted: err = %v, want ErrGuestNotFound", err)
	}
	for _, cookie := range []string{"cookie-ben", "cookie-dee"} {
		got, err := reviews.Guest(ctx, "demo", cookie)
		if err != nil {
			t.Errorf("Guest(demo, %s) after another link was deleted: %v", cookie, err)
			continue
		}
		if diff := cmp.Diff(guests[cookie], got); diff != "" {
			t.Errorf("Guest(demo, %s) after another link was deleted (-want +got):\n%s", cookie, diff)
		}
	}
	got, err := reviews.Thread(ctx, "demo", th.Number)
	if err != nil {
		t.Fatalf("Thread(demo, %d) after its guest's link was deleted: %v", th.Number, err)
	}
	if diff := cmp.Diff(review.Author{Kind: review.AuthorGuest}, got.Starter()); diff != "" || got.Comments[0].Body != "from Ana" {
		t.Errorf("the comment %q of a guest whose link was deleted is by (-want +got):\n%s", got.Comments[0].Body, diff)
	}
	if n, err := reviews.GuestComments(ctx, "demo", "", at); err != nil || n != 0 {
		t.Errorf("GuestComments(demo, \"\") = %d, %v; want 0: a comment whose guest is gone is not one of a guest without a link", n, err)
	}
}

// A person's activity is read by comment id: its head down from the newest comment, else
// from the newest comment of each of their artifacts by comment_artifact, and its rows up from
// the cursor to the head. Each statement searches each index once.
func TestActivityPlans(t *testing.T) {
	d := openDB(t)
	args := func(more ...any) []any { return append([]any{0, "", "", "", "alice", "[]"}, more...) }
	for _, tt := range []struct {
		name, query string
		args        []any
		want        []string
	}{
		{"size of the scope", review.ScopeSizeQuery, []any{"alice"}, []string{"artifact_owner (owner_id=?)", "artifact_actor_user (user_id=?)"}},
		{"head near the newest", review.ActivityScopeHeadQuery, args(0), []string{"c USING INTEGER PRIMARY KEY (rowid>?)"}},
		{"rows by id", review.ActivityScopeRowsQuery, args(0, 0, 101), []string{"c USING INTEGER PRIMARY KEY (rowid>? AND rowid<?)"}},
		{"skipped by id", review.ActivityScopeSkippedQuery, args(0, 0), []string{"c USING INTEGER PRIMARY KEY (rowid>? AND rowid<?)"}},
		{"head of each artifact", review.ActivityHeadQuery, args(),
			[]string{"artifact_owner (owner_id=?)", "artifact_actor_user (user_id=?)", "comment_artifact (artifact_id=?)"}},
	} {
		rows, err := d.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+tt.query, tt.args...)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		all := strings.Join(plan, "\n")
		var missing []string
		for _, want := range tt.want {
			if strings.Count(all, want) != 1 {
				missing = append(missing, want)
			}
		}
		if len(missing) > 0 {
			t.Errorf("plan of the activity %s =\n%s\nwant one search of each of %s", tt.name, all, strings.Join(missing, ", "))
		}
	}
}
