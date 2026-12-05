package artifact_test

import (
	"errors"
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/audit"
)

// resolved is Published.Review of slug's published version and of its
// version 1.
func (e *env) resolved(t *testing.T, slug string) (published, version bool) {
	t.Helper()
	p, err := e.svc.ResolvePublished(e.ctx, slug)
	if err != nil {
		t.Fatalf("ResolvePublished(%s): %v", slug, err)
	}
	v, err := e.svc.ResolveVersion(e.ctx, slug, 1)
	if err != nil {
		t.Fatalf("ResolveVersion(%s, 1): %v", slug, err)
	}
	return p.Review, v.Review
}

func TestReviewSwitch(t *testing.T) {
	e := newEnv(t, artifact.Options{Review: true})
	alice := e.user(t, "alice")

	a, _, err := e.svc.Create(e.ctx, alice, artifact.CreateRequest{Slug: "demo", Review: true, Files: files("index.html", "one")})
	if err != nil {
		t.Fatalf("Create with Review: %v", err)
	}
	if !a.Review {
		t.Error("Create with Review returned an artifact with review off")
	}
	if got, _, err := e.svc.Get(e.ctx, alice, "demo"); err != nil || !got.Review {
		t.Errorf("Get(demo) after Create with Review = %+v, %v; want review on", got, err)
	}
	if p, v := e.resolved(t, "demo"); !p || !v {
		t.Errorf("after Create with Review: ResolvePublished.Review = %t, ResolveVersion.Review = %t; want both on", p, v)
	}
	if plain := e.create(t, alice, "plain"); plain.Review {
		t.Error("Create without Review returned an artifact with review on")
	}
	if p, v := e.resolved(t, "plain"); p || v {
		t.Errorf("after Create without Review: ResolvePublished.Review = %t, ResolveVersion.Review = %t; want both off", p, v)
	}

	// The switch is a field, as the name is: a change of it adds no version.
	e.clock.Advance(time.Hour)
	events := len(e.rec.Events)
	a, v, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Review: new(false)})
	if err != nil {
		t.Fatalf("Update with only Review: %v", err)
	}
	if v != nil {
		t.Errorf("Update with only Review returned version %+v, want none", v)
	}
	if a.Review || a.LatestVersion != 1 || a.VersionCount != 1 || !a.UpdatedAt.Equal(e.clock.Now()) {
		t.Errorf("Update with only Review = review %t, latest %d of %d versions, updated %v; want off, 1 of 1, updated now",
			a.Review, a.LatestVersion, a.VersionCount, a.UpdatedAt)
	}
	if p, v := e.resolved(t, "demo"); p || v {
		t.Errorf("after turning review off: ResolvePublished.Review = %t, ResolveVersion.Review = %t; want both off", p, v)
	}
	if got := e.actions()[events:]; len(got) != 1 || got[0] != audit.ArtifactUpdate {
		t.Errorf("Update with only Review recorded %v, want one %s", got, audit.ArtifactUpdate)
	}
	a, v, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Review: new(true)})
	if err != nil || v != nil || !a.Review || a.LatestVersion != 1 {
		t.Errorf("Update turning review on = %+v, version %+v, %v; want review on and no version", a, v, err)
	}

	// Other changes leave it as it is.
	a, _, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Name: new("Demo")})
	if err != nil || !a.Review {
		t.Errorf("Update of the name = %+v, %v; want review still on", a, err)
	}
	a, v, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Files: files("index.html", "two")})
	if err != nil || v == nil || v.Number != 2 || !a.Review {
		t.Errorf("Update with files = %+v, version %+v, %v; want version 2 and review still on", a, v, err)
	}

	// With files it travels with the version, and with files that change
	// nothing it is still applied.
	a, v, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Review: new(false), Files: files("index.html", "three")})
	if err != nil || v == nil || v.Number != 3 || a.Review {
		t.Errorf("Update with files and Review off = %+v, version %+v, %v; want version 3 and review off", a, v, err)
	}
	a, v, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Review: new(true), Files: files("index.html", "three")})
	if err != nil || v == nil || !v.Unchanged || v.Number != 3 || !a.Review || a.LatestVersion != 3 {
		t.Errorf("Update with the same files and Review on = %+v, version %+v, %v; want version 3 unchanged and review on", a, v, err)
	}
}

func TestReviewNeedsComments(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")

	_, _, err := e.svc.Create(e.ctx, alice, artifact.CreateRequest{Slug: "demo", Review: true, Files: files("index.html", "one")})
	wantErr(t, "Create with Review on an instance without comments", err, artifact.ErrInvalidArgument)
	_, _, err = e.svc.Get(e.ctx, alice, "demo")
	wantErr(t, "Get after the refused Create", err, artifact.ErrNotFound)

	e.create(t, alice, "demo")
	for _, tt := range []struct {
		name string
		req  artifact.UpdateRequest
	}{
		{"only Review", artifact.UpdateRequest{Slug: "demo", Review: new(true)}},
		{"Review and a name", artifact.UpdateRequest{Slug: "demo", Review: new(true), Name: new("Demo")}},
		{"Review and files", artifact.UpdateRequest{Slug: "demo", Review: new(true), Files: files("index.html", "two")}},
		{"Review and a visibility", artifact.UpdateRequest{Slug: "demo", Review: new(true), Visibility: ptr(artifact.Members)}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, _, err := e.svc.Update(e.ctx, alice, tt.req); !errors.Is(err, artifact.ErrInvalidArgument) {
				t.Errorf("Update with %s on an instance without comments: err = %v, want ErrInvalidArgument", tt.name, err)
			}
			got, _, err := e.svc.Get(e.ctx, alice, "demo")
			if err != nil {
				t.Fatalf("Get(demo): %v", err)
			}
			if got.Review || got.Name != "" || got.LatestVersion != 1 || got.Visibility != artifact.Public {
				t.Errorf("the refused Update left review %t, name %q, latest version %d, visibility %s; want nothing changed",
					got.Review, got.Name, got.LatestVersion, got.Visibility)
			}
		})
	}

	// Off is what the page already is, so asking for it is not refused.
	a, v, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Review: new(false)})
	if err != nil || v != nil || a.Review {
		t.Errorf("Update with Review off on an instance without comments = %+v, version %+v, %v; want review off and no error", a, v, err)
	}
}

func TestImportWithReview(t *testing.T) {
	e := newEnv(t, artifact.Options{Pages: &fakePages{}, Review: true})
	ana := e.user(t, "ana")
	a, _, _, err := e.svc.Import(e.ctx, ana, artifact.ImportRequest{URL: "https://example.test/", Slug: "copy", Review: true})
	if err != nil || !a.Review {
		t.Errorf("Import with Review = %+v, %v; want review on", a, err)
	}
	a, _, _, err = e.svc.Import(e.ctx, ana, artifact.ImportRequest{URL: "https://example.test/", Slug: "plain"})
	if err != nil || a.Review {
		t.Errorf("Import without Review = %+v, %v; want review off", a, err)
	}

	off := newEnv(t, artifact.Options{Pages: &fakePages{}})
	bo := off.user(t, "bo")
	_, _, _, err = off.svc.Import(off.ctx, bo, artifact.ImportRequest{URL: "https://example.test/", Slug: "copy", Review: true})
	wantErr(t, "Import with Review on an instance without comments", err, artifact.ErrInvalidArgument)
}
