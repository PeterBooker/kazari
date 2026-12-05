package review_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/review"
	"github.com/PeterBooker/kazari/internal/sqlite"
)

// stores are the queries under test and the artifact store over the same
// fresh database, which holds what a thread belongs to.
type stores struct {
	Review    *review.Store
	Artifacts *sqlite.ArtifactStore
	Links     *sqlite.ArtifactStore
	User      func(handle string)
}

func openDB(t *testing.T) *sqlite.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kazari.db")
	emptyDB.Copy(t, path)
	db, err := sqlite.Open(t.Context(), path, sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func openStores(t *testing.T) stores {
	t.Helper()
	db := openDB(t)
	arts := sqlite.NewArtifactStore(db)
	return stores{Review: review.NewStore(db.DB), Artifacts: arts, Links: arts, User: func(handle string) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(),
			`INSERT INTO user (handle, role, quota_bytes, created_at) VALUES (?, 'member', 0, 0)`, handle); err != nil {
			t.Fatalf("create user %s: %v", handle, err)
		}
	}}
}

func TestStore(t *testing.T) {
	for _, tt := range []struct {
		name string
		fn   func(t *testing.T, h *harness)
	}{
		{"CreateThread", testCreateThread},
		{"CreateThreadErrors", testCreateThreadErrors},
		{"OpenLimit", testOpenLimit},
		{"UpdateAnchor", testUpdateAnchor},
		{"GuestNameWithoutAComment", testGuestNameWithoutAComment},
		{"Threads", testThreads},
		{"ThreadsPagination", testThreadsPagination},
		{"Inbox", testInbox},
		{"UpdateThread", testUpdateThread},
		{"UpdateThreadErrors", testUpdateThreadErrors},
		{"Claim", testClaim},
		{"Placements", testPlacements},
		{"SetPlacements", testSetPlacements},
		{"Seen", testSeen},
		{"Activity", testActivity},
		{"CommentThread", testCommentThread},
		{"KeyedComment", testKeyedComment},
		{"OpenCounts", testOpenCounts},
		{"Guests", testGuests},
		{"GuestsWithoutALink", testGuestsWithoutALink},
		{"GuestLimits", testGuestLimits},
		{"GuestComments", testGuestComments},
		{"GuestsGoWithTheArtifact", testGuestsGoWithTheArtifact},
		{"CommentIDsNeverRepeat", testCommentIDsNeverRepeat},
		{"PurgeRemovesThreads", testPurgeRemovesThreads},
		{"DeletedVersionKeepsThreads", testDeletedVersionKeepsThreads},
	} {
		t.Run(tt.name, func(t *testing.T) {
			st := openStores(t)
			h := &harness{stores: st, ctx: t.Context()}
			h.User("alice")
			h.User("bob")
			h.artifact(t, "demo", "alice")
			tt.fn(t, h)
		})
	}
}

var t0 = time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)

func at(d time.Duration) time.Time { return t0.Add(d) }

// cmpOpts lets a store return nil or empty slices interchangeably.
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

// open adds a thread on index.html of version 1 by author and returns it as
// the store reads it back.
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

func testCreateThread(t *testing.T, h *harness) {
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

func testCreateThreadErrors(t *testing.T, h *harness) {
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

func testOpenLimit(t *testing.T, h *harness) {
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

func testUpdateAnchor(t *testing.T, h *harness) {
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

func testGuestNameWithoutAComment(t *testing.T, h *harness) {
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

func testThreads(t *testing.T, h *harness) {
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

func testThreadsPagination(t *testing.T, h *harness) {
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

func testInbox(t *testing.T, h *harness) {
	h.User("carol")
	h.artifact(t, "other", "bob")
	h.artifact(t, "third", "carol")
	h.artifact(t, "binned", "alice")
	// Alice owns demo and binned, and updated other.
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
	// A reply makes the oldest thread the newest.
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
		// Each page holds one thread the slugs match, and the last says so.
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

func testUpdateThread(t *testing.T, h *harness) {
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

func testUpdateThreadErrors(t *testing.T, h *harness) {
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

func testClaim(t *testing.T, h *harness) {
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

func testPlacements(t *testing.T, h *harness) {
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

func testSetPlacements(t *testing.T, h *harness) {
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

	// Placing again replaces what the version held.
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

func testSeen(t *testing.T, h *harness) {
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

func testActivity(t *testing.T, h *harness) {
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

func testCommentThread(t *testing.T, h *harness) {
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

func testKeyedComment(t *testing.T, h *harness) {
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

func testOpenCounts(t *testing.T, h *harness) {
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

func testGuests(t *testing.T, h *harness) {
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

	// A revoked link's guests and comments stay.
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

func testGuestsWithoutALink(t *testing.T, h *harness) {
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

	// Revoking the artifact's links takes nothing from a guest who has none.
	if err := h.Links.RevokeShareLink(h.ctx, "demo", "aaaaaaaa", at(time.Hour)); err != nil {
		t.Fatalf("RevokeShareLink(demo, aaaaaaaa): %v", err)
	}
	if got, err := h.Review.Guest(h.ctx, "demo", "cookie-dee"); err != nil || got.ID != dee.ID {
		t.Errorf("Guest without a link, after the artifact's link was revoked = %+v, %v; want the guest", got, err)
	}
}

// A share link takes max guests in all, and an artifact max guests without a
// link in a day.
func testGuestLimits(t *testing.T, h *harness) {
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

func testGuestComments(t *testing.T, h *harness) {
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

// A guest belongs to the artifact row, as a share link does: both kinds go
// with the tombstone, and a later artifact with the slug starts with none.
func testGuestsGoWithTheArtifact(t *testing.T, h *harness) {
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

// A comment's id is a cursor over everything that happens, so a later row
// never takes the id of one that is gone.
func testCommentIDsNeverRepeat(t *testing.T, h *harness) {
	h.artifact(t, "other", "bob")
	last := h.open(t, "other", memberAuthor("bob"), "to be purged", at(0)).Comments[0].ID
	if err := h.Artifacts.Purge(h.ctx, "other", at(time.Hour), nil); err != nil {
		t.Fatal(err)
	}
	if next := h.open(t, "demo", memberAuthor("alice"), "after", at(2*time.Hour)).Comments[0].ID; next <= last {
		t.Errorf("after the comment %d was purged the next is %d, want a greater id", last, next)
	}
}

func testPurgeRemovesThreads(t *testing.T, h *harness) {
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

func testDeletedVersionKeepsThreads(t *testing.T, h *harness) {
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

// No store method deletes a share link by itself, so TestStore
// cannot say what its guests do then: the schema does. They go with the
// link, the guests who came by no link stay, and a comment outlives the
// guest who wrote it.
func TestDeletedShareLinkTakesItsGuests(t *testing.T) {
	ctx := t.Context()
	db := openDB(t)
	arts, reviews := sqlite.NewArtifactStore(db), review.NewStore(db.DB)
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
