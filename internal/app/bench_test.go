package app_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/PeterBooker/kazari/internal/apiclient"
	"github.com/PeterBooker/kazari/internal/app"
	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/user"
)

type discardSpans struct{}

func (discardSpans) ExportSpans(context.Context, []sdktrace.ReadOnlySpan) error { return nil }
func (discardSpans) Shutdown(context.Context) error                             { return nil }

func BenchmarkSiteServe(b *testing.B) {
	for _, bc := range []struct {
		name  string
		ratio *float64
	}{
		{"off", nil},
		{"traced-1pct", new(0.01)},
		{"traced-100pct", new(1.0)},
	} {
		b.Run(bc.name, func(b *testing.B) {
			cfg := testConfig(b)
			opts := app.Options{}
			if bc.ratio != nil {
				cfg.Telemetry.Traces.SiteSampleRatio = bc.ratio
				opts.SpanExporter = discardSpans{}
			}
			benchSite(b, startWith(b, cfg, opts), 1, siteRequest{})
		})
	}
	for _, n := range []int{200, 2000} {
		b.Run("files-"+strconv.Itoa(n), func(b *testing.B) {
			benchSite(b, startWith(b, testConfig(b), app.Options{}), n, siteRequest{})
		})
	}
	for _, bc := range []struct {
		name string
		open func(br *browser, api *apiclient.Client, key string)
	}{
		{"members", func(br *browser, _ *apiclient.Client, key string) {
			br.signInWithKey(br.follow(br.get("http://bench.localhost/"), "navigation without access"), key)
		}},
		{"share-link", func(br *browser, api *apiclient.Client, _ string) {
			link, err := api.CreateShareLink(context.Background(), "bench", artifact.ShareLinkBody{ExpiresIn: "2d"})
			if err != nil {
				br.t.Fatal(err)
			}
			br.follow(br.get(link.URL), "share link")
		}},
	} {
		b.Run(bc.name, func(b *testing.B) {
			benchSite(b, startWith(b, testConfig(b), app.Options{}), 1, siteRequest{open: bc.open})
		})
	}
	// The cases above send no request headers. A browser names the codings it
	// reads, and on a repeat view the ETag it holds.
	const codings = "gzip, deflate, br, zstd"
	b.Run("encoded", func(b *testing.B) {
		benchSite(b, startWith(b, testConfig(b), app.Options{}), 1, siteRequest{codings: codings})
	})
	b.Run("not-modified", func(b *testing.B) {
		benchSite(b, startWith(b, testConfig(b), app.Options{}), 1, siteRequest{codings: codings, repeat: true})
	})
}

// siteRequest is how benchSite asks for the file: accepting codings ("" sends
// no Accept-Encoding), with repeat under the ETag of a first answer, and with
// open a members page to the browser open gave access, so every request
// carries its view cookie.
type siteRequest struct {
	codings string
	repeat  bool
	open    func(br *browser, api *apiclient.Client, key string)
}

// benchSite requests one file of an artifact of that many.
func benchSite(b *testing.B, in *instance, files int, sr siteRequest) {
	b.Helper()
	hc := client(in.app.Addrs().HTTP)
	ctx := context.Background()
	admin := apiclient.New("http://admin.localhost", adminToken, apiclient.Options{HTTP: hc})
	if _, err := admin.CreateUser(ctx, user.CreateBody{Handle: "peter"}); err != nil {
		b.Fatal(err)
	}
	issued, err := admin.IssueKey(ctx, "peter", user.IssueKeyBody{})
	if err != nil {
		b.Fatal(err)
	}
	page := "<!doctype html><title>Bench</title>" + strings.Repeat("x", 5<<10)
	userAPI := apiclient.New("http://api.localhost", issued.Key, apiclient.Options{HTTP: hc})
	content := map[string]string{"index.html": page}
	target := "index.html"
	for i := 1; i < files; i++ {
		target = fmt.Sprintf("css/%04d.css", i)
		content[target] = fmt.Sprintf("body{order:%d}", i)
	}
	manifest := artifact.CreateManifest{Slug: "bench"}
	if sr.open != nil {
		manifest.Visibility = "members"
	}
	if _, err := userAPI.CreateBundle(ctx, manifest, bundle(b, content)); err != nil {
		b.Fatal(err)
	}

	h := in.app.Handler()
	req := httptest.NewRequest(http.MethodGet, "http://bench.localhost/"+target, nil)
	if sr.open != nil {
		br := newBrowser(b, in.app.Addrs().HTTP)
		sr.open(br, userAPI, issued.Key)
		for _, c := range br.hc.Jar.Cookies(req.URL) {
			req.AddCookie(c)
		}
	}
	want := http.StatusOK
	if sr.codings != "" {
		req.Header.Set("Accept-Encoding", sr.codings)
		// The first answer compresses the file; the loop is given the cached one.
		first := httptest.NewRecorder()
		h.ServeHTTP(first, req)
		if first.Code != http.StatusOK || first.Header().Get("Content-Encoding") == "" {
			b.Fatalf("GET /%s accepting %q: status %d, encoding %q, want 200 in one of them",
				target, sr.codings, first.Code, first.Header().Get("Content-Encoding"))
		}
		if sr.repeat {
			req.Header.Set("If-None-Match", first.Header().Get("ETag"))
			want = http.StatusNotModified
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			b.Fatalf("status %d, want %d", rec.Code, want)
		}
	}
}

// BenchmarkAPIGet reads one artifact over the REST API with an API key: the
// chain, the key's lookup and one read.
func BenchmarkAPIGet(b *testing.B) {
	cfg := testConfig(b)
	in := startWith(b, cfg, app.Options{})
	hc := client(in.app.Addrs().HTTP)
	ctx := context.Background()
	admin := apiclient.New("http://admin.localhost", adminToken, apiclient.Options{HTTP: hc})
	if _, err := admin.CreateUser(ctx, user.CreateBody{Handle: "peter"}); err != nil {
		b.Fatal(err)
	}
	issued, err := admin.IssueKey(ctx, "peter", user.IssueKeyBody{})
	if err != nil {
		b.Fatal(err)
	}
	userAPI := apiclient.New("http://api.localhost", issued.Key, apiclient.Options{HTTP: hc})
	content := map[string]string{"index.html": "<!doctype html><title>Bench</title>"}
	if _, err := userAPI.CreateBundle(ctx, artifact.CreateManifest{Slug: "bench"}, bundle(b, content)); err != nil {
		b.Fatal(err)
	}

	h := in.app.Handler()
	req := httptest.NewRequest(http.MethodGet, "http://api.localhost/v1/artifacts/bench", nil)
	req.Header.Set("Authorization", "Bearer "+issued.Key)
	// The limit per address would refuse one client asking this often.
	ips := make([][]string, 1<<14)
	for i := range ips {
		ips[i] = []string{fmt.Sprintf("10.1.%d.%d", i>>8, i&0xff)}
	}
	ipHeader := http.CanonicalHeaderKey(cfg.Listen.ClientIPHeader)
	b.ReportAllocs()
	n := 0
	for b.Loop() {
		req.Header[ipHeader] = ips[n%len(ips)]
		n++
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("GET /v1/artifacts/bench: status %d", rec.Code)
		}
	}
}
