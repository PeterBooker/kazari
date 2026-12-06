package mcpserver_test

import (
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/config"
	"github.com/PeterBooker/kazari/internal/mcpserver"
	"github.com/PeterBooker/kazari/internal/mcpx"
	"github.com/PeterBooker/kazari/internal/review"
	"github.com/PeterBooker/kazari/internal/views"
)

var updateExample = flag.Bool("update", false, "rewrite examples/kazari/SKILL.md and the golden files in testdata")

const examplePath = "../../examples/kazari/SKILL.md"

// exampleOptions mirrors internal/app's options for config.Default() with placeholder hosts.
// exampleTools are review's and views', on the default configuration.
func exampleTools() *mcpx.Registry {
	tools := reviewTools(review.New(nil, nil, nil, review.Options{Config: config.Default().Review}))
	addViews(tools, views.New(nil, nil, views.Options{Config: config.Default().Analytics}))
	return tools
}

func exampleOptions() mcpserver.Options {
	cfg := config.Default()
	return mcpserver.Options{
		InlineGuidanceBytes: int64(cfg.Limits.InlineGuidanceBytes),
		MaxVersionBytes:     int64(cfg.Limits.MaxVersionBytes),
		MaxFileBytes:        int64(cfg.Limits.MaxFileBytes),
		MaxFiles:            cfg.Limits.MaxFiles,
		MaxChunkBytes:       int64(cfg.Limits.MaxChunkBytes),
		CSP:                 cfg.Serve.CSP,
		AllowCSPOverride:    cfg.Serve.AllowCSPOverride,
		ReservedSlugs:       cfg.Serve.ReservedSlugs,
		APIBaseURL:          "https://api.<base>/v1",
		MCPURL:              "https://mcp.<base>/",
		DefaultVisibility:   cfg.Serve.DefaultVisibility,
		MaxShareLinkTTL:     cfg.Serve.ShareLinkMaxTTL.Std(),
		Lifecycle:           cfg.Lifecycle,
		Fetch:               cfg.Fetch,
		Review:              cfg.Review.Enabled,
	}
}

// TestExampleSkill keeps examples/kazari/SKILL.md equal to the default skill; refresh with
// go test ./internal/mcpserver -run TestExampleSkill -update.
func TestExampleSkill(t *testing.T) {
	want := mcpserver.Skill(artifact.Links{}, exampleOptions(), exampleTools())
	path := filepath.FromSlash(examplePath)
	if *updateExample {
		if err := os.WriteFile(path, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("%s differs from the generated skill; run go test ./internal/mcpserver -run TestExampleSkill -update", examplePath)
	}
}
