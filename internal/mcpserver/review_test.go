package mcpserver_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/mcpserver"
)

const plansPage = "<h1>Plans</h1><p>Team plan, billed yearly.</p>"

func seedPlans(t *testing.T, cs *mcp.ClientSession) {
	t.Helper()
	ok[mcpserver.WriteResult](t, cs, "create_artifact", map[string]any{"slug": "demo", "name": "Demo", "description": "d",
		"files": []map[string]any{{"path": "index.html", "content": plansPage}}})
}

// Review is off until create_artifact or update_artifact turns it on; a change of it alone adds no version.
func TestReviewSwitchTools(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t, member)
	seedPlans(t, cs)
	stored := func(slug string) api.Artifact {
		t.Helper()
		detail, _ := ok[api.ArtifactDetail](t, cs, "get_artifact", map[string]any{"slug": slug})
		return detail.Artifact
	}
	structured := func(res *mcp.CallToolResult) map[string]any {
		t.Helper()
		js, err := json.Marshal(res.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal(js, &out); err != nil {
			t.Fatalf("decode %s: %v", js, err)
		}
		return out
	}
	if stored("demo").Review {
		t.Errorf("create_artifact without review: get_artifact has review on, want off")
	}

	created, res := ok[mcpserver.WriteResult](t, cs, "create_artifact", map[string]any{"slug": "notes", "name": "Notes", "description": "d",
		"review": true, "files": []map[string]any{{"path": "index.html", "content": plansPage}}})
	if !created.Review || !stored("notes").Review {
		t.Errorf("create_artifact with review: true = review %t, get_artifact %t; want both on", created.Review, stored("notes").Review)
	}
	if raw := structured(res); raw["review"] != true {
		t.Errorf(`create_artifact with review: true: the result's "review" is %v, want true`, raw["review"])
	}

	for _, on := range []bool{false, true, true} {
		got, res := ok[mcpserver.WriteResult](t, cs, "update_artifact", map[string]any{"slug": "notes", "review": on})
		if got.Review != on || got.Version != 1 || got.LatestVersion != 1 {
			t.Errorf("update_artifact with review: %t = review %t, version %d, latest %d; want review %t and the one version",
				on, got.Review, got.Version, got.LatestVersion, on)
		}
		if a := stored("notes"); a.Review != on || a.LatestVersion != 1 {
			t.Errorf("after update_artifact with review: %t, get_artifact has review %t and latest version %d; want %t and 1", on, a.Review, a.LatestVersion, on)
		}
		if _, has := structured(res)["review"]; has != on {
			t.Errorf(`update_artifact with review: %t: the result has a "review" field: %t, want %t`, on, has, on)
		}
	}

	staged, _ := ok[mcpserver.WriteResult](t, cs, "update_artifact", map[string]any{"slug": "notes", "stage": true,
		"files": []map[string]any{{"path": "about.html", "content": "<p>About</p>"}}})
	if !staged.Review || staged.Version != 2 || !staged.Staged {
		t.Errorf("a staged update_artifact = review %t, version %d, staged %t; want review still on, on staged version 2", staged.Review, staged.Version, staged.Staged)
	}
	edited, _ := ok[mcpserver.EditFileResult](t, cs, "edit_file", map[string]any{"slug": "notes", "path": "about.html", "base_version": 2,
		"edits": []map[string]any{{"old_text": "About", "new_text": "About us"}}})
	if !edited.Review {
		t.Errorf("edit_file on an artifact with review on: the result has review off")
	}
	off, _ := ok[mcpserver.WriteResult](t, cs, "update_artifact", map[string]any{"slug": "notes", "review": false,
		"files": []map[string]any{{"path": "about.html", "content": "<p>Us</p>"}}})
	if off.Review || off.Version != 4 {
		t.Errorf("update_artifact with files and review: false = review %t, version %d; want off, in version 4", off.Review, off.Version)
	}

	arts, err := artifact.New(e.db, e.blobs, artifact.NoQuotas{}, nil, artifact.Options{})
	if err != nil {
		t.Fatal(err)
	}
	e.deps.Artifacts = arts
	none := e.connect(t, member)
	const want = "invalid_argument: comments are turned off on this instance, so review cannot be turned on for a page"
	if msg := fails(t, none, "update_artifact", map[string]any{"slug": "demo", "review": true}); !strings.HasPrefix(msg, want) {
		t.Errorf("update_artifact with review: true where comments are off = %q, want it to start %q", msg, want)
	}
	if msg := fails(t, none, "create_artifact", map[string]any{"slug": "more", "name": "More", "description": "d", "review": true,
		"files": []map[string]any{{"path": "index.html", "content": plansPage}}}); !strings.HasPrefix(msg, want) {
		t.Errorf("create_artifact with review: true where comments are off = %q, want it to start %q", msg, want)
	}
}
