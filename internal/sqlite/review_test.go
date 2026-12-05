package sqlite_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/review"
	"github.com/PeterBooker/kazari/internal/review/storetest"
	"github.com/PeterBooker/kazari/internal/sqlite"
)

func TestReviewStoreConformance(t *testing.T) {
	storetest.Run(t, func(t *testing.T) storetest.Stores {
		t.Helper()
		db := openArtifactTestDB(t)
		arts := sqlite.NewArtifactStore(db)
		return storetest.Stores{
			Review: sqlite.NewReviewStore(db), Artifacts: arts, Links: arts,
			User: func(handle string) {
				t.Helper()
				if _, err := db.ExecContext(t.Context(),
					`INSERT INTO user (handle, role, quota_bytes, created_at) VALUES (?, 'member', 0, 0)`, handle); err != nil {
					t.Fatalf("create user %s: %v", handle, err)
				}
			},
		}
	})
}

// No store method deletes a share link by itself, so the conformance suite
// cannot say what its guests do then: the schema does. They go with the
// link, the guests who came by no link stay, and a comment outlives the
// guest who wrote it.
func TestDeletedShareLinkTakesItsGuests(t *testing.T) {
	ctx := t.Context()
	db := openArtifactTestDB(t)
	arts, reviews := sqlite.NewArtifactStore(db), sqlite.NewReviewStore(db)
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
