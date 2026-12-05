package present

import (
	"testing"

	"github.com/PeterBooker/kazari/internal/artifact"
)

func TestLinks(t *testing.T) {
	l := Links{URL: func(sub string) string { return "https://" + sub + ".art.test/" }}
	a := &artifact.Artifact{Slug: "demo", PublishedVersion: 2, LatestVersion: 3}
	got := l.Artifact(a)
	if got.URL != "https://demo.art.test/" || got.Metadata == nil {
		t.Errorf("Artifact = %+v", got)
	}
	v := l.Version("demo", artifact.Version{Number: 3})
	if v.URL != "https://demo--v3.art.test/" {
		t.Errorf("Version URL = %q", v.URL)
	}
	if r := l.Result(a, 0); r.Version != 2 {
		t.Errorf("Result version = %d, want published 2", r.Version)
	}
	if (Links{}).ArtifactURL("x") != "" {
		t.Error("nil URL func should yield empty URL")
	}
}
