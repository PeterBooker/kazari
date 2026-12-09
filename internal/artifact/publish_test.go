package artifact_test

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/textedit"
)

func TestUpdateAfterRollback(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	e.create(t, alice, "demo", "index.html", "v1", "a.txt", "a1")
	if _, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Files: files("index.html", "v2")}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Publish(e.ctx, alice, "demo", 1); err != nil {
		t.Fatal(err)
	}

	_, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Files: files("b.txt", "b")})
	if !errors.Is(err, artifact.ErrPublishedNotLatest) {
		t.Fatalf("Update after a rollback without base_version: err = %v, want published_not_latest", err)
	}
	a, v, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", BaseVersion: 1, Files: files("b.txt", "b")})
	if err != nil {
		t.Fatal(err)
	}
	if v.Number != 3 || a.PublishedVersion != 3 {
		t.Fatalf("Update on base 1 = version %d, published %d; want 3, 3", v.Number, a.PublishedVersion)
	}
	if got := e.read(t, alice, "demo", "index.html", 3); got != "v1" {
		t.Errorf("Update on base 1: index.html = %q, want the published %q", got, "v1")
	}

	if _, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", BaseVersion: 9, Files: files("c.txt", "c")}); !errors.Is(err, artifact.ErrVersionNotFound) {
		t.Errorf("Update on base 9: err = %v, want version_not_found", err)
	}
	if _, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Name: new("Demo")}); err != nil {
		t.Errorf("Update of a field after a rollback: err = %v, want nil", err)
	}
}

func TestUpdateUnchanged(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	e.create(t, alice, "demo", "index.html", "v1")

	a, v, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Name: new("Demo"), Files: files("index.html", "v1")})
	if err != nil {
		t.Fatal(err)
	}
	if !v.Unchanged || v.Number != 1 || a.LatestVersion != 1 {
		t.Errorf("Update with the same files = version %d (unchanged %v), latest %d; want version 1, unchanged, latest 1", v.Number, v.Unchanged, a.LatestVersion)
	}
	if a.Name != "Demo" {
		t.Errorf("Update with the same files: name = %q, want the new %q", a.Name, "Demo")
	}
	if _, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Files: []artifact.FileInput{del("nope.html")}}); !errors.Is(err, artifact.ErrFileNotFound) {
		t.Errorf("Update deleting a missing file: err = %v, want file_not_found", err)
	}
}

// Files that match the latest version add none. Where a new version would
// have been published, the latest is: the page serves what the update sent.
func TestUpdateUnchangedPublishesLatest(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	const (
		current    = "version 2 published"
		rolledBack = "rolled back to version 1"
		staged     = "version 2 staged"
	)
	update, publish := audit.ArtifactUpdate, audit.ArtifactPublish
	cases := []struct {
		name      string
		state     string
		offline   bool
		req       artifact.UpdateRequest
		err       error
		unchanged bool
		staged    bool
		published int
		audit     []string
	}{
		{name: "published", state: current, unchanged: true, published: 2},
		{name: "published, stage", state: current, req: artifact.UpdateRequest{Stage: true}, unchanged: true, published: 2},
		{name: "published, stage and name", state: current, req: artifact.UpdateRequest{Stage: true, Name: new("Demo")},
			unchanged: true, published: 2, audit: []string{update}},
		{name: "unpublished", state: current, offline: true, unchanged: true, published: 2},
		{name: "rolled back", state: rolledBack, err: artifact.ErrPublishedNotLatest, published: 1},
		{name: "rolled back, on the latest", state: rolledBack, req: artifact.UpdateRequest{BaseVersion: 2},
			published: 2, audit: []string{publish}},
		{name: "rolled back, on the published", state: rolledBack, req: artifact.UpdateRequest{BaseVersion: 1},
			published: 2, audit: []string{publish}},
		{name: "rolled back, on the latest with name", state: rolledBack, req: artifact.UpdateRequest{BaseVersion: 2, Name: new("Demo")},
			published: 2, audit: []string{update, publish}},
		{name: "rolled back, stage", state: rolledBack, req: artifact.UpdateRequest{Stage: true}, unchanged: true, published: 1},
		{name: "rolled back, stage and name", state: rolledBack, req: artifact.UpdateRequest{Stage: true, Name: new("Demo")},
			unchanged: true, published: 1, audit: []string{update}},
		{name: "rolled back and unpublished, on the latest", state: rolledBack, offline: true,
			req: artifact.UpdateRequest{BaseVersion: 2}, published: 2, audit: []string{publish}},
		{name: "staged", state: staged, err: artifact.ErrPublishedNotLatest, staged: true, published: 1},
		{name: "staged, on the latest", state: staged, req: artifact.UpdateRequest{BaseVersion: 2},
			published: 2, audit: []string{publish}},
		{name: "staged, on the published", state: staged, req: artifact.UpdateRequest{BaseVersion: 1},
			published: 2, audit: []string{publish}},
		{name: "staged, stage", state: staged, req: artifact.UpdateRequest{Stage: true}, unchanged: true, staged: true, published: 1},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			slug := fmt.Sprintf("demo-%d", i)
			e.create(t, alice, slug, "index.html", "one")
			if _, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: slug, Stage: c.state == staged,
				Files: files("index.html", "two")}); err != nil {
				t.Fatal(err)
			}
			if c.state == rolledBack {
				if _, err := e.svc.Publish(e.ctx, alice, slug, 1); err != nil {
					t.Fatal(err)
				}
			}
			if c.offline {
				if _, err := e.svc.SetVisibility(e.ctx, alice, slug, artifact.Unpublished); err != nil {
					t.Fatal(err)
				}
			}
			before := len(e.rec.Events)

			req := c.req
			req.Slug, req.Files = slug, files("index.html", "two")
			_, v, err := e.svc.Update(e.ctx, alice, req)
			if !errors.Is(err, c.err) {
				t.Fatalf("Update with the latest version's files: err = %v, want %v", err, c.err)
			}
			if err == nil && (v.Number != 2 || v.Unchanged != c.unchanged) {
				t.Errorf("Update with the latest version's files = version %d (unchanged %t), want version 2 (unchanged %t)",
					v.Number, v.Unchanged, c.unchanged)
			}
			a, vs, err := e.svc.Get(e.ctx, alice, slug)
			if err != nil {
				t.Fatal(err)
			}
			if a.PublishedVersion != c.published || a.LatestVersion != 2 || vs[0].Staged != c.staged {
				t.Errorf("after Update with the latest version's files: published %d, latest %d (staged %t); want %d, 2 (staged %t)",
					a.PublishedVersion, a.LatestVersion, vs[0].Staged, c.published, c.staged)
			}
			if got, want := e.read(t, alice, slug, "index.html", 0), []string{"one", "two"}[c.published-1]; got != want {
				t.Errorf("after Update with the latest version's files: the page is %q, want %q", got, want)
			}
			if (a.UnpublishedAt != nil) != c.offline {
				t.Errorf("after Update with the latest version's files: unpublished %t, want %t", a.UnpublishedAt != nil, c.offline)
			}
			if c.req.Name != nil && a.Name != *c.req.Name {
				t.Errorf("after Update with the latest version's files: name = %q, want %q", a.Name, *c.req.Name)
			}
			if diff := cmp.Diff(c.audit, e.actions()[before:], cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("audit actions of Update with the latest version's files (-want +got):\n%s", diff)
			}
		})
	}
}

// duringRead runs hook when the content is first read: a change by someone
// else between an update's first read of the artifact and its write.
type duringRead struct {
	io.Reader
	hook func()
}

func (r *duringRead) Read(p []byte) (int, error) {
	if hook := r.hook; hook != nil {
		r.hook = nil
		hook()
	}
	return r.Reader.Read(p)
}

// An update whose files match the latest version is checked against the
// artifact as it is when written, as one that adds a version is.
func TestUpdateUnchangedSeesConcurrentChange(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	rollback := func(slug string) error {
		_, err := e.svc.Publish(e.ctx, alice, slug, 1)
		return err
	}
	add := func(slug string) error {
		_, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: slug, BaseVersion: 2, Files: files("index.html", "three")})
		return err
	}
	cases := []struct {
		name       string
		rolledBack bool
		req        artifact.UpdateRequest
		meanwhile  func(slug string) error
		err        error
		version    int
		unchanged  bool
		published  int
		latest     int
		page       string
	}{
		{name: "rolled back meanwhile", meanwhile: rollback, err: artifact.ErrPublishedNotLatest,
			published: 1, latest: 2, page: "one"},
		{name: "rolled back meanwhile, stage", req: artifact.UpdateRequest{Stage: true}, meanwhile: rollback,
			version: 2, unchanged: true, published: 1, latest: 2, page: "one"},
		{name: "version added meanwhile, expected version", rolledBack: true,
			req: artifact.UpdateRequest{BaseVersion: 2, ExpectedVersion: 2}, meanwhile: add, err: artifact.ErrVersionConflict,
			published: 3, latest: 3, page: "three"},
		{name: "version added meanwhile", rolledBack: true, req: artifact.UpdateRequest{BaseVersion: 2}, meanwhile: add,
			version: 4, published: 4, latest: 4, page: "two"},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			slug := fmt.Sprintf("demo-%d", i)
			e.create(t, alice, slug, "index.html", "one")
			if _, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: slug, Files: files("index.html", "two")}); err != nil {
				t.Fatal(err)
			}
			if c.rolledBack {
				if err := rollback(slug); err != nil {
					t.Fatal(err)
				}
			}

			req := c.req
			req.Slug = slug
			req.Files = []artifact.FileInput{{Path: "index.html", Content: &duringRead{Reader: strings.NewReader("two"), hook: func() {
				if err := c.meanwhile(slug); err != nil {
					t.Errorf("the change during the read: %v", err)
				}
			}}}}
			_, v, err := e.svc.Update(e.ctx, alice, req)
			if !errors.Is(err, c.err) {
				t.Fatalf("Update with the latest version's files: err = %v, want %v", err, c.err)
			}
			if err == nil && (v.Number != c.version || v.Unchanged != c.unchanged) {
				t.Errorf("Update with the latest version's files = version %d (unchanged %t), want version %d (unchanged %t)",
					v.Number, v.Unchanged, c.version, c.unchanged)
			}
			a, _, err := e.svc.Get(e.ctx, alice, slug)
			if err != nil {
				t.Fatal(err)
			}
			if a.PublishedVersion != c.published || a.LatestVersion != c.latest {
				t.Errorf("after Update with the latest version's files: published %d, latest %d; want %d, %d",
					a.PublishedVersion, a.LatestVersion, c.published, c.latest)
			}
			if got := e.read(t, alice, slug, "index.html", 0); got != c.page {
				t.Errorf("after Update with the latest version's files: the page is %q, want %q", got, c.page)
			}
		})
	}
}

// An update that publishes the latest version ends a grace period, as one
// that adds a version does; one that changes nothing leaves it.
func TestUpdateUnchangedClearsStale(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	cases := []struct {
		name       string
		rolledBack bool
		req        artifact.UpdateRequest
		stale      bool
	}{
		{name: "publishes", rolledBack: true, req: artifact.UpdateRequest{BaseVersion: 2}},
		{name: "publishes, keep stale", rolledBack: true, req: artifact.UpdateRequest{BaseVersion: 2, KeepStale: true}, stale: true},
		{name: "unchanged", stale: true},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			slug := fmt.Sprintf("demo-%d", i)
			e.create(t, alice, slug, "index.html", "one")
			if _, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: slug, Files: files("index.html", "two")}); err != nil {
				t.Fatal(err)
			}
			if c.rolledBack {
				if _, err := e.svc.Publish(e.ctx, alice, slug, 1); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := e.svc.MarkStale(e.ctx, alice, slug, time.Hour); err != nil {
				t.Fatal(err)
			}

			req := c.req
			req.Slug, req.Files = slug, files("index.html", "two")
			a, _, err := e.svc.Update(e.ctx, alice, req)
			if err != nil {
				t.Fatal(err)
			}
			if stale := a.StaleAt != nil && a.ExpiresAt != nil; stale != c.stale || a.PublishedVersion != 2 {
				t.Errorf("Update with the latest version's files of a stale artifact: stale %t, published %d; want stale %t, published 2",
					stale, a.PublishedVersion, c.stale)
			}
		})
	}
}

// An edit that turns the published file into the latest version's is that
// update too.
func TestEditUnchangedPublishesLatest(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	cases := []struct {
		name      string
		stage     bool
		unchanged bool
		published int
	}{
		{name: "publishes", published: 2},
		{name: "stage", stage: true, unchanged: true, published: 1},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			slug := fmt.Sprintf("demo-%d", i)
			e.create(t, alice, slug, "index.html", "one")
			if _, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: slug, Files: files("index.html", "two")}); err != nil {
				t.Fatal(err)
			}
			if _, err := e.svc.Publish(e.ctx, alice, slug, 1); err != nil {
				t.Fatal(err)
			}

			a, v, _, err := e.svc.Edit(e.ctx, alice, artifact.EditRequest{Slug: slug, Path: "index.html", BaseVersion: 1, Stage: c.stage,
				Edits: []textedit.Edit{{OldText: "one", NewText: "two"}}})
			if err != nil {
				t.Fatal(err)
			}
			if v.Number != 2 || v.Unchanged != c.unchanged || a.PublishedVersion != c.published || a.LatestVersion != 2 {
				t.Errorf("Edit of version 1 into version 2's text = version %d (unchanged %t), published %d, latest %d; "+
					"want version 2 (unchanged %t), published %d, latest 2",
					v.Number, v.Unchanged, a.PublishedVersion, a.LatestVersion, c.unchanged, c.published)
			}
		})
	}
}

func TestUpdateDefaultLabel(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	e.create(t, alice, "demo", "index.html", "v1", "old.css", "x")

	_, v, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo",
		Files: append(files("index.html", "v2", "logo.png", "png"), del("old.css"))})
	if err != nil {
		t.Fatal(err)
	}
	if want := "~index.html +logo.png -old.css"; v.Label != want {
		t.Errorf("default label = %q, want %q", v.Label, want)
	}
	_, v, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Label: "mine", Files: files("index.html", "v3")})
	if err != nil {
		t.Fatal(err)
	}
	if v.Label != "mine" {
		t.Errorf("given label = %q, want %q", v.Label, "mine")
	}
}

// Edits to several files in one update make one version, built on the base
// version's text of each file.
func TestUpdateWithEdits(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	e.create(t, alice, "demo", "index.html", page, "style.css", "body { color: red; }", "logo.png", "\x89PNG\x00")

	_, v, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", ExpectedVersion: 1, Files: []artifact.FileInput{
		{Path: "index.html", Edits: []textedit.Edit{{OldText: "Q3", NewText: "Q4"}}},
		{Path: "/style.css", Edits: []textedit.Edit{{OldText: "red", NewText: "blue"}}},
		{Path: "about.html", Content: strings.NewReader("<p>about</p>")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if v.Number != 2 {
		t.Fatalf("Update with edits = version %d, want 2", v.Number)
	}
	if got := e.read(t, alice, "demo", "index.html", 2); got != strings.Replace(page, "Q3", "Q4", 1) {
		t.Errorf("index.html = %q", got)
	}
	if got := e.read(t, alice, "demo", "style.css", 2); got != "body { color: blue; }" {
		t.Errorf("style.css = %q", got)
	}
	var paths []string
	for _, fe := range v.Edited {
		paths = append(paths, fe.Path)
		if len(fe.Outcomes) != 1 || fe.Outcomes[0].Match != textedit.MatchExact {
			t.Errorf("outcomes of %s = %+v", fe.Path, fe.Outcomes)
		}
	}
	if diff := cmp.Diff([]string{"index.html", "style.css"}, paths); diff != "" {
		t.Errorf("edited paths (-want +got):\n%s", diff)
	}

	cases := []struct {
		name string
		in   artifact.FileInput
		want *artifact.Error
	}{
		{"missing file", artifact.FileInput{Path: "nope.html", Edits: []textedit.Edit{{OldText: "a", NewText: "b"}}}, artifact.ErrFileNotFound},
		{"binary file", artifact.FileInput{Path: "logo.png", Edits: []textedit.Edit{{OldText: "PNG", NewText: "GIF"}}}, artifact.ErrInvalidArgument},
		{"text not found", artifact.FileInput{Path: "index.html", Edits: []textedit.Edit{{OldText: "Q3", NewText: "Q1"}}}, textedit.ErrNotFound},
		{"edits and content", artifact.FileInput{Path: "index.html", Content: strings.NewReader("x"),
			Edits: []textedit.Edit{{OldText: "Q4", NewText: "Q1"}}}, artifact.ErrInvalidArgument},
	}
	for _, c := range cases {
		_, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Files: []artifact.FileInput{c.in}})
		if !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %s", c.name, err, c.want.Code)
		}
	}
	if _, _, err := e.svc.Create(e.ctx, alice, artifact.CreateRequest{Slug: "fresh", Files: []artifact.FileInput{
		{Path: "index.html", Edits: []textedit.Edit{{OldText: "a", NewText: "b"}}}}}); !errors.Is(err, artifact.ErrInvalidArgument) {
		t.Errorf("Create with edits: err = %v, want invalid_argument", err)
	}
}

// A conflict says whether the edits still apply to the newer version, and
// the number to resend with, so the caller need not read again.
func TestEditConflictSaysWhetherEditsApply(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	e.create(t, alice, "demo", "index.html", page)
	if _, _, _, err := e.svc.Edit(e.ctx, alice, artifact.EditRequest{Slug: "demo", Path: "index.html",
		Edits: []textedit.Edit{{OldText: "Revenue grew.", NewText: "Revenue doubled."}}}); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		edits []textedit.Edit
		want  string
	}{
		{"still applies", []textedit.Edit{{OldText: "Costs fell.", NewText: "Costs held."}},
			"latest version is 2, expected 1; every edit still applies to version 2 as sent: resend the same edits with expected_version 2"},
		{"no longer applies", []textedit.Edit{{OldText: "Revenue grew.", NewText: "Revenue fell."}},
			"latest version is 2, expected 1; the edits no longer apply as sent to version 2: read index.html again and redo them"},
	}
	for _, c := range cases {
		_, _, _, err := e.svc.Edit(e.ctx, alice, artifact.EditRequest{Slug: "demo", Path: "index.html", ExpectedVersion: 1, Edits: c.edits})
		ae, ok := errors.AsType[*artifact.Error](err)
		if !ok || ae.Code != artifact.ErrVersionConflict.Code || ae.Message != c.want {
			t.Errorf("%s: err = %v, want version_conflict: %s", c.name, err, c.want)
		}
	}
}

// Where the instance ignores kazari.csp, setting it is refused rather than
// accepted and ignored; removing it and other keys still work.
func TestCSPOverrideRefusedWhenOff(t *testing.T) {
	csp := map[string]string{artifact.MetaCSP: "frame-src https://www.youtube.com"}
	for _, allow := range []bool{false, true} {
		e := newEnv(t, artifact.Options{AllowCSPOverride: allow})
		alice := e.user(t, "alice")
		_, _, err := e.svc.Create(e.ctx, alice, artifact.CreateRequest{Slug: "demo", Metadata: csp, Files: files("index.html", "x")})
		if allow != (err == nil) || !allow && !errors.Is(err, artifact.ErrInvalidMetadata) {
			t.Errorf("Create with kazari.csp, overrides %v: err = %v", allow, err)
		}
		e.create(t, alice, "plain", "index.html", "x")
		_, _, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "plain",
			Metadata: map[string]*string{artifact.MetaCSP: new("frame-src https://www.youtube.com")}})
		if allow != (err == nil) || !allow && !errors.Is(err, artifact.ErrInvalidMetadata) {
			t.Errorf("Update with kazari.csp, overrides %v: err = %v", allow, err)
		}
		if _, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "plain",
			Metadata: map[string]*string{artifact.MetaCSP: nil, "team": new("web")}}); err != nil {
			t.Errorf("Update removing kazari.csp, overrides %v: err = %v", allow, err)
		}
	}
}

func TestStagedVersion(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	e.create(t, alice, "demo", "index.html", "v1")

	a, v, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Stage: true, Files: files("index.html", "v2")})
	if err != nil {
		t.Fatal(err)
	}
	if !v.Staged || v.Number != 2 || a.PublishedVersion != 1 || a.LatestVersion != 2 {
		t.Fatalf("staged Update = version %d (staged %t), published %d, latest %d; want 2, staged, 1, 2",
			v.Number, v.Staged, a.PublishedVersion, a.LatestVersion)
	}
	if got := e.rec.Events[len(e.rec.Events)-1].Details["staged"]; got != "true" {
		t.Errorf("staged Update audit detail staged = %q, want %q", got, "true")
	}

	_, v, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Stage: true, Files: files("a.txt", "a")})
	if err != nil {
		t.Fatalf("second staged Update without base_version: %v", err)
	}
	if got := e.read(t, alice, "demo", "index.html", v.Number); !v.Staged || got != "v2" {
		t.Errorf("second staged Update = version %d (staged %t) with index.html %q; want staged, built on the staged %q",
			v.Number, v.Staged, got, "v2")
	}
	_, v, _, err = e.svc.Edit(e.ctx, alice, artifact.EditRequest{Slug: "demo", Path: "index.html", Stage: true,
		Edits: []textedit.Edit{{OldText: "v2", NewText: "v4"}}})
	if err != nil {
		t.Fatalf("staged Edit without base_version: %v", err)
	}
	if !v.Staged || v.Number != 4 {
		t.Errorf("staged Edit = version %d (staged %t), want 4, staged", v.Number, v.Staged)
	}

	_, _, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Files: files("b.txt", "b")})
	wantErr(t, "publishing Update over a staged version without base_version", err, artifact.ErrPublishedNotLatest)
	_, _, _, err = e.svc.Edit(e.ctx, alice, artifact.EditRequest{Slug: "demo", Path: "index.html",
		Edits: []textedit.Edit{{OldText: "v4", NewText: "v5"}}})
	wantErr(t, "publishing Edit over a staged version without base_version", err, artifact.ErrPublishedNotLatest)

	a, err = e.svc.Publish(e.ctx, alice, "demo", 4)
	if err != nil {
		t.Fatal(err)
	}
	_, vs, err := e.svc.Get(e.ctx, alice, "demo")
	if err != nil {
		t.Fatal(err)
	}
	var staged []int
	for _, v := range vs {
		if v.Staged {
			staged = append(staged, v.Number)
		}
	}
	if a.PublishedVersion != 4 || !cmp.Equal(staged, []int{3, 2}) {
		t.Errorf("after publishing version 4: published %d, staged %v; want 4 and [3 2]", a.PublishedVersion, staged)
	}
}

func TestStageNeedsFiles(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	e.create(t, alice, "demo", "index.html", "v1")

	_, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "demo", Stage: true, Name: new("Demo")})
	wantErr(t, "staged Update without files", err, artifact.ErrInvalidArgument)
	if a, _, _ := e.svc.Get(e.ctx, alice, "demo"); a.Name == "Demo" {
		t.Errorf("a refused staged Update changed the name to %q", a.Name)
	}
}

// Where the instance ignores kazari.frame_ancestors, setting it is refused
// rather than accepted and ignored; removing it and other keys still work.
func TestFrameAncestorsRefusedWhenOff(t *testing.T) {
	sites := map[string]string{artifact.MetaFrameAncestors: "https://intranet.example.com"}
	for _, allow := range []bool{false, true} {
		e := newEnv(t, artifact.Options{AllowEmbedding: allow})
		alice := e.user(t, "alice")
		_, _, err := e.svc.Create(e.ctx, alice, artifact.CreateRequest{Slug: "demo", Metadata: sites, Files: files("index.html", "x")})
		if allow != (err == nil) || !allow && !errors.Is(err, artifact.ErrInvalidMetadata) {
			t.Errorf("Create with kazari.frame_ancestors, embedding %v: err = %v", allow, err)
		}
		e.create(t, alice, "plain", "index.html", "x")
		_, _, err = e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "plain",
			Metadata: map[string]*string{artifact.MetaFrameAncestors: new("https://intranet.example.com")}})
		if allow != (err == nil) || !allow && !errors.Is(err, artifact.ErrInvalidMetadata) {
			t.Errorf("Update with kazari.frame_ancestors, embedding %v: err = %v", allow, err)
		}
		if _, _, err := e.svc.Update(e.ctx, alice, artifact.UpdateRequest{Slug: "plain",
			Metadata: map[string]*string{artifact.MetaFrameAncestors: nil, "team": new("web")}}); err != nil {
			t.Errorf("Update removing kazari.frame_ancestors, embedding %v: err = %v", allow, err)
		}
	}
	e := newEnv(t, artifact.Options{AllowEmbedding: true})
	_, _, err := e.svc.Create(e.ctx, e.user(t, "alice"), artifact.CreateRequest{Slug: "demo",
		Metadata: map[string]string{artifact.MetaFrameAncestors: "*"}, Files: files("index.html", "x")})
	if !errors.Is(err, artifact.ErrInvalidMetadata) {
		t.Errorf("Create with kazari.frame_ancestors of *: err = %v, want invalid_metadata", err)
	}
}

// A members page takes the key, since its visibility can change, and the
// publish says it has no effect yet.
func TestFrameAncestorsWarnOnAMembersPage(t *testing.T) {
	e := newEnv(t, artifact.Options{AllowEmbedding: true})
	alice := e.user(t, "alice")
	sites := map[string]string{artifact.MetaFrameAncestors: "https://intranet.example.com"}
	_, v, err := e.svc.Create(e.ctx, alice, artifact.CreateRequest{Slug: "team", Visibility: artifact.Members, Metadata: sites,
		Files: files("index.html", "x")})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"kazari.frame_ancestors has no effect while the page is members: a page that needs a sign-in opens in no frame on another site"}
	if diff := cmp.Diff(want, v.Warnings); diff != "" {
		t.Errorf("Create of a members page: warnings (-want +got):\n%s", diff)
	}
	_, v, err = e.svc.Create(e.ctx, alice, artifact.CreateRequest{Slug: "open", Metadata: sites, Files: files("index.html", "x")})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Warnings) != 0 {
		t.Errorf("Create of a public page: warnings = %q, want none", v.Warnings)
	}
}
