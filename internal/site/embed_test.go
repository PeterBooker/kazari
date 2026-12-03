package site

import (
	"net/http"
	"testing"

	"github.com/PeterBooker/kazari/internal/artifact"
)

func TestFrameAncestors(t *testing.T) {
	const sites = "https://intranet.example.com https://*.example.org"
	const framed = "default-src 'self'; frame-ancestors https://intranet.example.com https://*.example.org"
	fx := newFixture(t)
	files := []testFile{{"index.html", "text/html", "index"}, {"404.html", "text/html", "not found"}}
	fx.add(t, "embed", 30, 1, map[string]string{artifact.MetaFrameAncestors: sites}, files)
	fx.add(t, "both", 31, 1, map[string]string{artifact.MetaFrameAncestors: sites, artifact.MetaCSP: "img-src https://i.example"}, files)
	fx.add(t, "members", 32, 1, map[string]string{artifact.MetaFrameAncestors: sites}, files)
	fx.res.latest["members"].Visibility = artifact.Members
	fx.add(t, "staged", 33, 1, map[string]string{artifact.MetaFrameAncestors: sites}, files)
	fx.res.latest["staged"].Staged = true

	tests := []struct {
		name   string
		opts   Options
		host   string
		target string
		status int
		want   string
	}{
		{"sites added", Options{DefaultCSP: testCSP, AllowEmbedding: true}, "embed.art.test", "/", 200, framed},
		{"on the version host", Options{DefaultCSP: testCSP, AllowEmbedding: true}, "embed--v1.art.test", "/", 200, framed},
		{"on the artifact's 404.html", Options{DefaultCSP: testCSP, AllowEmbedding: true}, "embed.art.test", "/x", 404, framed},
		{"beside kazari.csp", Options{DefaultCSP: testCSP, AllowEmbedding: true, AllowCSPOverride: true}, "both.art.test", "/", 200,
			framed + "; img-src 'self' https://i.example"},
		{"instance does not allow it", Options{DefaultCSP: testCSP}, "embed.art.test", "/", 200, testCSP},
		{"artifact without the key", Options{DefaultCSP: testCSP, AllowEmbedding: true}, "demo.art.test", "/", 200, testCSP},
		{"instance page", Options{DefaultCSP: testCSP, AllowEmbedding: true}, "nobody.art.test", "/", 404, testCSP},
		{"policy that frames everywhere already", Options{DefaultCSP: "default-src 'self'", AllowEmbedding: true}, "embed.art.test", "/", 200,
			"default-src 'self'"},
		{"no policy", Options{AllowEmbedding: true}, "embed.art.test", "/", 200, ""},
		{"members page", Options{DefaultCSP: testCSP, AllowEmbedding: true, Gate: &fakeGate{allow: true}}, "members.art.test", "/", 200, testCSP},
		{"staged version", Options{DefaultCSP: testCSP, AllowEmbedding: true, Gate: &fakeGate{allow: true}}, "staged.art.test", "/", 200, testCSP},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(t, fx.handler(tt.opts), http.MethodGet, tt.host, tt.target, nil)
			if rec.Code != tt.status {
				t.Fatalf("GET %s%s = %d, want %d", tt.host, tt.target, rec.Code, tt.status)
			}
			if got := rec.Header().Get("Content-Security-Policy"); got != tt.want {
				t.Errorf("GET %s%s Content-Security-Policy = %q, want %q", tt.host, tt.target, got, tt.want)
			}
		})
	}
}
