package artifact_test

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/audit"
)

func TestMembersVisibility(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	e.create(t, alice, "demo")

	a, err := e.svc.SetVisibility(e.ctx, alice, "demo", "members")
	if err != nil {
		t.Fatal(err)
	}
	if a.Visibility != artifact.Members || !a.Visibility.Gated() {
		t.Fatalf("members: %+v", a)
	}
	p, err := e.svc.ResolveVersion(e.ctx, "demo", 1)
	if err != nil {
		t.Fatal(err)
	}
	if p.Visibility != artifact.Members || !p.Servable() {
		t.Fatalf("a pinned version of a members artifact resolves as %+v", p)
	}
	for _, v := range []artifact.Visibility{artifact.Public, artifact.Unlisted} {
		if v.Gated() {
			t.Errorf("%s is gated", v)
		}
	}
}

// A private artifact is the owner's and the admins' alone: another member,
// even one who changed it before, neither reads, lists nor changes it, and no
// share link opens it. Its links come back when it is members again.
func TestPrivateVisibility(t *testing.T) {
	e := newEnv(t, artifact.Options{WritePolicy: artifact.WriteShared})
	alice, bob := e.user(t, "alice"), e.user(t, "bob")
	root := artifact.Actor{Handle: "root", Admin: true}
	e.create(t, alice, "demo")
	if _, _, err := e.svc.Update(e.ctx, bob, artifact.UpdateRequest{Slug: "demo", Name: new("by bob")}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SetVisibility(e.ctx, alice, "demo", "members"); err != nil {
		t.Fatal(err)
	}
	_, token, err := e.shares.Create(e.ctx, alice, "demo", artifact.LinkRequest{Label: "client"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SetVisibility(e.ctx, alice, "demo", "private"); err != nil {
		t.Fatal(err)
	}

	p, err := e.svc.ResolvePublished(e.ctx, "demo")
	if err != nil || p.Owner != "alice" || !p.Gated() {
		t.Fatalf("ResolvePublished(private demo) = %+v, %v; want gated with owner alice", p, err)
	}
	for _, who := range []artifact.Actor{alice, root} {
		if _, _, err := e.svc.Get(e.ctx, who, "demo"); err != nil {
			t.Errorf("Get(private demo) as %s: %v", who.Handle, err)
		}
	}
	_, _, err = e.svc.Get(e.ctx, bob, "demo")
	wantErr(t, "Get(private demo) as another member who changed it", err, artifact.ErrNotFound)
	_, _, err = e.svc.Update(e.ctx, bob, artifact.UpdateRequest{Slug: "demo", Name: new("bob again")})
	wantErr(t, "Update(private demo) as another member", err, artifact.ErrNotFound)
	for _, mine := range []string{"", "any"} {
		page, err := e.svc.List(e.ctx, bob, artifact.ListQuery{Mine: mine})
		if err != nil || len(page.Items) != 0 {
			t.Errorf("List(mine %q) as bob = %+v, %v; want nothing", mine, page.Items, err)
		}
	}
	if page, err := e.svc.List(e.ctx, alice, artifact.ListQuery{}); err != nil || len(page.Items) != 1 {
		t.Errorf("List as the owner = %+v, %v; want demo", page.Items, err)
	}

	_, err = e.shares.CheckShareLink(e.ctx, "demo", token)
	wantErr(t, "CheckShareLink on a private artifact", err, artifact.ErrLinkNotFound)
	_, _, err = e.shares.Create(e.ctx, alice, "demo", artifact.LinkRequest{})
	wantErr(t, "a share link to a private artifact", err, artifact.ErrInvalidArgument)

	if _, err := e.svc.SetVisibility(e.ctx, alice, "demo", "members"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.shares.CheckShareLink(e.ctx, "demo", token); err != nil {
		t.Errorf("CheckShareLink once members again: %v", err)
	}
	if p, _ := e.svc.ResolvePublished(e.ctx, "demo"); p.Owner != "" {
		t.Errorf("ResolvePublished(members demo).Owner = %q, want none read", p.Owner)
	}
}

// An empty visibility on update is refused, not read as public: it would
// open a members page to everyone.
func TestUpdateEmptyVisibility(t *testing.T) {
	e := newEnv(t, artifact.Options{DefaultVisibility: artifact.Members})
	alice := e.user(t, "alice")
	e.create(t, alice, "demo")
	empty := artifact.Visibility("")
	_, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Visibility: &empty})
	wantErr(t, "empty visibility", err, artifact.ErrInvalidArgument)
	a, _, err := e.svc.Get(e.ctx, alice, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if a.Visibility != artifact.Members {
		t.Fatalf("visibility = %q, want members", a.Visibility)
	}
}

func TestDefaultVisibility(t *testing.T) {
	e := newEnv(t, artifact.Options{DefaultVisibility: artifact.Members})
	alice := e.user(t, "alice")
	if a := e.create(t, alice, "demo"); a.Visibility != artifact.Members {
		t.Fatalf("created without a visibility: %q, want members", a.Visibility)
	}
	a, _, err := e.svc.Create(e.ctx, alice, artifact.CreateRequest{
		Slug: "open", Visibility: artifact.Public, Files: files("index.html", "x"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if a.Visibility != artifact.Public {
		t.Fatalf("an explicit public became %q", a.Visibility)
	}
}

func TestShareLinks(t *testing.T) {
	e := newEnv(t, artifact.Options{MaxShareLinkTTL: 30 * 24 * time.Hour})
	alice := e.user(t, "alice")
	e.create(t, alice, "demo")
	e.create(t, alice, "other")

	l, token, err := e.shares.CreateShareLink(e.ctx, alice, "demo", "for the client", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if !artifact.IsLinkToken(token) || !strings.HasPrefix(token, artifact.LinkTokenPrefix+l.Prefix+"_") {
		t.Fatalf("token %q does not match prefix %q", token, l.Prefix)
	}
	if !l.ExpiresAt.Equal(start.Add(artifact.DefaultShareLinkTTL)) || l.Label != "for the client" || l.CreatedBy != "alice" {
		t.Fatalf("link = %+v", l)
	}
	ev := e.rec.Events[len(e.rec.Events)-1]
	if ev.Action != audit.ShareLinkCreate || ev.Slug != "demo" || ev.Details["prefix"] != l.Prefix {
		t.Fatalf("audit = %+v", ev)
	}
	if strings.Contains(strings.Join([]string{ev.Details["prefix"], ev.Details["expires_at"]}, " "), token) {
		t.Fatal("the audit trail holds the token")
	}

	got, cookie, err := e.shares.OpenShareLink(e.ctx, "demo", token)
	if err != nil {
		t.Fatal(err)
	}
	if got.Uses != 1 || got.LastUsedAt == nil || cookie != token {
		t.Fatalf("after one open: %+v, cookie %q; want one use and the token as the cookie", got, cookie)
	}
	for _, suffix := range []string{".proof", "."} {
		_, err = e.shares.CheckShareLink(e.ctx, "demo", token+suffix)
		wantErr(t, "CheckShareLink of a link without a password, with the proof "+strconv.Quote(suffix), err, artifact.ErrLinkNotFound)
	}
	for _, tc := range []struct{ name, slug, token string }{
		{"other artifact", "other", token},
		{"malformed", "demo", "kzs_short"},
		{"empty", "demo", ""},
		{"unknown", "demo", artifact.LinkTokenPrefix + l.Prefix + "_" + strings.Repeat("a", 52)},
	} {
		_, err := e.shares.CheckShareLink(e.ctx, tc.slug, tc.token)
		wantErr(t, tc.name, err, artifact.ErrLinkNotFound)
	}

	links, err := e.shares.ListShareLinks(e.ctx, alice, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 || links[0].Prefix != l.Prefix || links[0].Uses != 1 {
		t.Fatalf("ListShareLinks = %+v", links)
	}

	if err := e.shares.RevokeShareLink(e.ctx, alice, "demo", l.Prefix); err != nil {
		t.Fatal(err)
	}
	_, err = e.shares.CheckShareLink(e.ctx, "demo", token)
	wantErr(t, "revoked link", err, artifact.ErrLinkNotFound)
	wantErr(t, "revoke unknown", e.shares.RevokeShareLink(e.ctx, alice, "demo", "zzzzzzzz"), artifact.ErrLinkNotFound)

	// Expiry: a one-hour link stops at the hour.
	_, short, err := e.shares.CreateShareLink(e.ctx, alice, "demo", "", time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(time.Hour - time.Second)
	if _, err := e.shares.CheckShareLink(e.ctx, "demo", short); err != nil {
		t.Fatalf("before expiry: %v", err)
	}
	e.clock.Advance(time.Second)
	_, err = e.shares.CheckShareLink(e.ctx, "demo", short)
	wantErr(t, "expired link", err, artifact.ErrLinkNotFound)

	_, _, err = e.shares.CreateShareLink(e.ctx, alice, "demo", "", 31*24*time.Hour, "")
	wantErr(t, "beyond the maximum", err, artifact.ErrInvalidArgument)
	_, _, err = e.shares.CreateShareLink(e.ctx, alice, "demo", "bad\x00label", 0, "")
	wantErr(t, "control character in the label", err, artifact.ErrInvalidArgument)
	_, _, err = e.shares.CreateShareLink(e.ctx, alice, "missing", "", 0, "")
	wantErr(t, "unknown slug", err, artifact.ErrNotFound)
	_, _, err = e.shares.CreateShareLink(e.ctx, artifact.Actor{}, "demo", "", 0, "")
	wantErr(t, "anonymous", err, artifact.ErrForbidden)
}

// The default lifetime never exceeds the configured maximum.
func TestShareLinkDefaultCappedByMaximum(t *testing.T) {
	e := newEnv(t, artifact.Options{MaxShareLinkTTL: 24 * time.Hour})
	alice := e.user(t, "alice")
	e.create(t, alice, "demo")
	l, _, err := e.shares.CreateShareLink(e.ctx, alice, "demo", "", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if !l.ExpiresAt.Equal(start.Add(24 * time.Hour)) {
		t.Fatalf("ExpiresAt = %v, want a day", l.ExpiresAt)
	}
}

// Managing links needs the same rights as changing the artifact.
func TestShareLinkPolicy(t *testing.T) {
	e := newEnv(t, artifact.Options{WritePolicy: artifact.WriteOwner})
	alice := e.user(t, "alice")
	bob := e.user(t, "bob")
	e.create(t, alice, "demo")
	l, _, err := e.shares.CreateShareLink(e.ctx, alice, "demo", "", 0, "")
	if err != nil {
		t.Fatal(err)
	}

	_, _, err = e.shares.CreateShareLink(e.ctx, bob, "demo", "", 0, "")
	wantErr(t, "create by another member", err, artifact.ErrForbidden)
	_, err = e.shares.ListShareLinks(e.ctx, bob, "demo")
	wantErr(t, "list by another member", err, artifact.ErrForbidden)
	wantErr(t, "revoke by another member", e.shares.RevokeShareLink(e.ctx, bob, "demo", l.Prefix), artifact.ErrForbidden)

	admin := artifact.Actor{Handle: "root", Admin: true}
	if err := e.shares.RevokeShareLink(e.ctx, admin, "demo", l.Prefix); err != nil {
		t.Fatalf("admin revoke: %v", err)
	}

	// A deleted artifact's links cannot be managed until it is restored.
	if err := e.svc.Delete(e.ctx, alice, "demo", false); err != nil {
		t.Fatal(err)
	}
	_, err = e.shares.ListShareLinks(e.ctx, alice, "demo")
	wantErr(t, "list on a deleted artifact", err, artifact.ErrNotFound)
}

// Under the shared policy anyone may change a live artifact, but an
// offline one stays hidden from members who are not involved with it.
func TestShareLinkOfflineArtifact(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	bob := e.user(t, "bob")
	e.create(t, alice, "demo")
	if _, err := e.svc.SetVisibility(e.ctx, alice, "demo", artifact.Unpublished); err != nil {
		t.Fatal(err)
	}
	_, _, err := e.shares.CreateShareLink(e.ctx, bob, "demo", "", 0, "")
	wantErr(t, "stranger on an unpublished artifact", err, artifact.ErrNotFound)
	_, _, err = e.shares.CreateShareLink(e.ctx, alice, "demo", "", 0, "")
	wantErr(t, "owner on an unpublished artifact, which the link could not open", err, artifact.ErrInvalidArgument)
}

// Revoking a user's links ends them in the serving path, leaves other
// people's alone and records each one for its artifact.
func TestRevokeUserShareLinks(t *testing.T) {
	e := newEnv(t, artifact.Options{MaxShareLinkTTL: 30 * 24 * time.Hour})
	alice, bob := e.user(t, "alice"), e.user(t, "bob")
	e.create(t, alice, "demo")
	l, token, err := e.shares.CreateShareLink(e.ctx, bob, "demo", "", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	_, kept, err := e.shares.CreateShareLink(e.ctx, alice, "demo", "", 0, "")
	if err != nil {
		t.Fatal(err)
	}

	admin := artifact.Actor{Handle: "admin", Admin: true}
	if err := e.shares.RevokeUserShareLinks(e.ctx, admin, "bob"); err != nil {
		t.Fatal(err)
	}
	_, err = e.shares.CheckShareLink(e.ctx, "demo", token)
	wantErr(t, "a revoked user's link", err, artifact.ErrLinkNotFound)
	if _, err := e.shares.CheckShareLink(e.ctx, "demo", kept); err != nil {
		t.Fatalf("another user's link: %v", err)
	}
	ev := e.rec.Events[len(e.rec.Events)-1]
	if ev.Action != audit.ShareLinkRevoke || ev.Actor != "admin" || ev.Slug != "demo" ||
		ev.Details["prefix"] != l.Prefix || ev.Details["created_by"] != "bob" {
		t.Fatalf("audit = %+v", ev)
	}

	// Nothing is left, so a second run records nothing.
	n := len(e.rec.Events)
	if err := e.shares.RevokeUserShareLinks(e.ctx, admin, "bob"); err != nil {
		t.Fatal(err)
	}
	if len(e.rec.Events) != n {
		t.Fatalf("second run recorded %+v", e.rec.Events[n:])
	}
}

func TestShareLinkForCommentsAndVersions(t *testing.T) {
	e := newEnv(t, artifact.Options{Review: true})
	alice := e.user(t, "alice")
	e.create(t, alice, "demo")
	if _, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Stage: true, Files: files("index.html", "staged")}); err != nil {
		t.Fatal(err)
	}

	// The right to comment is for a page under review.
	_, _, err := e.shares.Create(e.ctx, alice, "demo", artifact.LinkRequest{Label: "Acme", Comment: true, Version: 2})
	wantErr(t, "Create with Comment while the artifact's review is off", err, artifact.ErrInvalidArgument)
	if links, err := e.shares.ListShareLinks(e.ctx, alice, "demo"); err != nil || len(links) != 0 {
		t.Errorf("ListShareLinks after the refused Create = %+v, %v; want none", links, err)
	}
	if _, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Review: new(true)}); err != nil {
		t.Fatalf("Update turning review on: %v", err)
	}

	l, token, err := e.shares.Create(e.ctx, alice, "demo", artifact.LinkRequest{Label: "Acme", Comment: true, Version: 2})
	if err != nil {
		t.Fatalf("Create with Comment and the staged version: %v", err)
	}
	if !l.MayComment || l.Version != 2 {
		t.Errorf("Create = %+v, want the right to comment and version 2", l)
	}
	ev := e.rec.Events[len(e.rec.Events)-1]
	if ev.Action != audit.ShareLinkCreate || ev.Details["comment"] != "true" || ev.Details["version"] != "2" {
		t.Errorf("audit = %+v, want comment true and version 2", ev)
	}
	for name, find := range map[string]func() (*artifact.ShareLink, error){
		"FindShareLink":  func() (*artifact.ShareLink, error) { return e.shares.FindShareLink(e.ctx, "demo", token) },
		"CheckShareLink": func() (*artifact.ShareLink, error) { return e.shares.CheckShareLink(e.ctx, "demo", token) },
	} {
		got, err := find()
		if err != nil || !got.MayComment || got.Version != 2 || got.Uses != 0 {
			t.Errorf("%s = %+v, %v; want the link with its right and version, and no use counted", name, got, err)
		}
	}
	if _, err := e.shares.FindShareLink(e.ctx, "demo", strings.Replace(token, l.Prefix, "zzzzzzzz", 1)); !errors.Is(err, artifact.ErrLinkNotFound) {
		t.Errorf("FindShareLink with another token = %v, want ErrLinkNotFound", err)
	}

	plain, _, err := e.shares.CreateShareLink(e.ctx, alice, "demo", "", 0, "")
	if err != nil || plain.MayComment || plain.Version != 0 {
		t.Errorf("CreateShareLink = %+v, %v; want a link without the right or a version", plain, err)
	}
	for name, req := range map[string]artifact.LinkRequest{"a version past the latest": {Version: 3}, "a negative version": {Version: -1}} {
		_, _, err := e.shares.Create(e.ctx, alice, "demo", req)
		wantErr(t, "Create with "+name, err, artifact.ErrVersionNotFound)
	}

	// Review on another artifact gives this one's links nothing.
	e.create(t, alice, "other")
	_, _, err = e.shares.Create(e.ctx, alice, "other", artifact.LinkRequest{Comment: true})
	wantErr(t, "Create with Comment for an artifact whose review is off, beside one whose review is on", err, artifact.ErrInvalidArgument)
	if _, _, err := e.shares.Create(e.ctx, alice, "other", artifact.LinkRequest{}); err != nil {
		t.Errorf("Create without Comment for the same artifact: %v", err)
	}

	// The link comments at the page's own address, so the length of the
	// slug no longer matters.
	long := strings.Repeat("a", artifact.SlugMaxLen)
	if _, _, err := e.svc.Create(e.ctx, alice, artifact.CreateRequest{Slug: long, Review: true, Files: files("index.html", "x")}); err != nil {
		t.Fatalf("Create(%s) with Review: %v", long, err)
	}
	if l, _, err := e.shares.Create(e.ctx, alice, long, artifact.LinkRequest{Comment: true}); err != nil || !l.MayComment {
		t.Errorf("Create with Comment for the longest slug = %+v, %v; want a link with the right", l, err)
	}

	off := newEnv(t, artifact.Options{})
	bob := off.user(t, "bob")
	off.create(t, bob, "demo")
	_, _, err = off.shares.Create(off.ctx, bob, "demo", artifact.LinkRequest{Comment: true})
	wantErr(t, "Create with Comment on an instance without review", err, artifact.ErrInvalidArgument)
}
