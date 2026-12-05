package artifact_test

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/textedit"
)

const page = `<html>
  <body>
    <h1>Q3 report</h1>
    <p>Revenue grew.</p>
    <p>Costs fell.</p>
  </body>
</html>
`

func TestServiceEdit(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	alice := e.user(t, "alice")
	e.create(t, alice, "demo", "index.html", page, "app.js", "run()", "logo.png", "\x89PNG\x00")

	a, v, outs, err := e.svc.Edit(e.ctx, alice, artifact.EditRequest{
		Slug: "demo", Path: "index.html", Label: "q4",
		Edits: []textedit.Edit{{OldText: "Q3", NewText: "Q4"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if v.Number != 2 || a.LatestVersion != 2 || a.PublishedVersion != 2 || v.Label != "q4" || outs[0].StartLine != 3 {
		t.Fatalf("edit = artifact %+v version %+v outcomes %+v", a, v, outs)
	}
	if got := e.read(t, alice, "demo", "index.html", 2); got != strings.Replace(page, "Q3", "Q4", 1) {
		t.Errorf("v2 index.html = %q", got)
	}
	if got := e.read(t, alice, "demo", "app.js", 2); got != "run()" {
		t.Errorf("v2 app.js = %q, want it carried over", got)
	}

	cases := []struct {
		name string
		req  artifact.EditRequest
		want *artifact.Error
	}{
		{"stale expected version", artifact.EditRequest{Slug: "demo", Path: "index.html", ExpectedVersion: 1,
			Edits: []textedit.Edit{{OldText: "Q4", NewText: "Q1"}}}, artifact.ErrVersionConflict},
		{"binary file", artifact.EditRequest{Slug: "demo", Path: "logo.png",
			Edits: []textedit.Edit{{OldText: "PNG", NewText: "GIF"}}}, artifact.ErrInvalidArgument},
		{"missing file", artifact.EditRequest{Slug: "demo", Path: "nope.html",
			Edits: []textedit.Edit{{OldText: "a", NewText: "b"}}}, artifact.ErrFileNotFound},
		{"bad path", artifact.EditRequest{Slug: "demo", Path: "../x",
			Edits: []textedit.Edit{{OldText: "a", NewText: "b"}}}, artifact.ErrInvalidPath},
		{"missing artifact", artifact.EditRequest{Slug: "nope", Path: "index.html",
			Edits: []textedit.Edit{{OldText: "a", NewText: "b"}}}, artifact.ErrNotFound},
		{"text not found", artifact.EditRequest{Slug: "demo", Path: "index.html",
			Edits: []textedit.Edit{{OldText: "Q3", NewText: "Q1"}}}, textedit.ErrNotFound},
		{"unchanged", artifact.EditRequest{Slug: "demo", Path: "app.js",
			Edits: []textedit.Edit{{OldText: "run()", NewText: "x"}, {OldText: "x", NewText: "run()"}}}, artifact.ErrInvalidArgument},
	}
	for _, c := range cases {
		if _, _, _, err := e.svc.Edit(e.ctx, alice, c.req); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %s", c.name, err, c.want.Code)
		}
	}

	if _, err := e.svc.Publish(e.ctx, alice, "demo", 1); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := e.svc.Edit(e.ctx, alice, artifact.EditRequest{Slug: "demo", Path: "index.html", ExpectedVersion: 2,
		Edits: []textedit.Edit{{OldText: "Q4", NewText: "Q1"}}}); !errors.Is(err, artifact.ErrPublishedNotLatest) {
		t.Fatalf("edit after rollback without a base: err = %v, want published_not_latest", err)
	}
	_, v, _, err = e.svc.Edit(e.ctx, alice, artifact.EditRequest{Slug: "demo", Path: "index.html", ExpectedVersion: 2, BaseVersion: 2,
		Edits: []textedit.Edit{{OldText: "Q4", NewText: "Q1"}}})
	if err != nil || v.Number != 3 {
		t.Fatalf("edit after rollback on the latest = %v, %v", v, err)
	}
	if v.Label != "edit index.html (1 edit)" {
		t.Errorf("edit label = %q, want %q", v.Label, "edit index.html (1 edit)")
	}

	if err := e.svc.Delete(e.ctx, alice, "demo", false); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := e.svc.Edit(e.ctx, alice, artifact.EditRequest{Slug: "demo", Path: "index.html",
		Edits: []textedit.Edit{{OldText: "Q1", NewText: "Q2"}}}); !errors.Is(err, artifact.ErrNotFound) {
		t.Errorf("edit of a deleted artifact: err = %v, want not_found", err)
	}
}

// countingStore counts the calls a service makes of these store methods.
type countingStore struct {
	mu    sync.Mutex
	calls map[string]int
}

var countedMethods = []string{"Get", "GetVersion", "Involved", "Usage", "AddVersion", "Update", "RecordBlobs", "Files"}

func countStore(svc *artifact.Service) *countingStore {
	c := &countingStore{calls: map[string]int{}}
	artifact.HookStore(svc, func(method string) func() {
		name := strings.TrimPrefix(method, "ArtifactStore.")
		if slices.Contains(countedMethods, name) {
			c.mu.Lock()
			c.calls[name]++
			c.mu.Unlock()
		}
		return nil
	})
	return c
}

func TestEditStoreCalls(t *testing.T) {
	e := newEnv(t, artifact.Options{})
	bob := e.user(t, "bob")
	e.create(t, bob, "demo", "index.html", page, "app.js", "run()")
	svc := e.service(t, e.blobs, artifact.NoQuotas{}, e.rec, artifact.Options{Now: e.clock.Now})
	cs := countStore(svc)
	if _, _, _, err := svc.Edit(e.ctx, bob, artifact.EditRequest{Slug: "demo", Path: "index.html",
		Edits: []textedit.Edit{{OldText: "Q3", NewText: "Q4"}}}); err != nil {
		t.Fatal(err)
	}
	// Row, actor and base before the transaction, the base again under the
	// blob hold, the reload after.
	want := map[string]int{"Get": 2, "Involved": 1, "GetVersion": 2, "AddVersion": 1, "RecordBlobs": 1}
	if diff := cmp.Diff(want, cs.calls); diff != "" {
		t.Errorf("store calls of one Edit (-want +got):\n%s", diff)
	}
}
