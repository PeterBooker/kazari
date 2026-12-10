package site

import (
	"bytes"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

type conditional struct {
	header http.Header
	// named: its If-None-Match names the ETag, in a form noneMatch reads.
	named bool
}

// conditionals returns every combination of the precondition and range fields
// for an answer under etag. The last two forms of If-None-Match are the ones
// net/http does not read as noneMatch does: it takes the first line only, and
// stops at a tag it cannot read.
func conditionals(etag string) []conditional {
	const other = `"other"`
	date := func(year int) string { return time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC).Format(http.TimeFormat) }
	fields := []struct {
		name   string
		values [][]string
	}{
		{"If-None-Match", [][]string{nil, {etag}, {"W/" + etag}, {other + ", " + etag}, {"*"}, {other}, {other, etag}, {`"a b", ` + etag}}},
		{"If-Match", [][]string{nil, {etag}, {other}}},
		{"If-Unmodified-Since", [][]string{nil, {date(2000)}}},
		{"If-Modified-Since", [][]string{nil, {date(2100)}}},
		{"If-Range", [][]string{nil, {etag}, {other}}},
		{"Range", [][]string{nil, {"bytes=0-3"}, {"bytes=999999-"}}},
	}
	all := []conditional{{header: http.Header{}}}
	for _, f := range fields {
		var next []conditional
		for _, c := range all {
			for _, v := range f.values {
				n := conditional{header: c.header.Clone(), named: c.named}
				if v != nil {
					n.header[f.name] = v
				}
				if f.name == "If-None-Match" {
					n.named = v != nil && (len(v) > 1 || v[0] != other)
				}
				next = append(next, n)
			}
		}
		all = next
	}
	return all
}

// served is what http.ServeContent answers a request carrying cond with, for
// the representation a GET with no precondition was sent as page.
func served(method string, cond http.Header, page *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/", nil)
	maps.Copy(r.Header, cond)
	rec := httptest.NewRecorder()
	maps.Copy(rec.Header(), page.Result().Header)
	// ServeContent adds both to a 200 itself.
	rec.Header().Del("Accept-Ranges")
	rec.Header().Del("Content-Length")
	http.ServeContent(rec, r, "", time.Time{}, bytes.NewReader(page.Body.Bytes()))
	return rec
}

// A request with preconditions is answered as http.ServeContent answers it for
// the file's bytes, whether or not the handler gave it the file. Where the body
// is made from the file, the handler answers a named ETag itself, ahead of the
// other fields, and sends the 404 page whatever the request holds.
func TestConditionalRequests(t *testing.T) {
	fx := newFixture(t)
	fx.addMembers(t)
	fx.addCompressed(t)
	fx.add(t, "own", 50, 1, nil, headersFiles())
	fx.add(t, "notes", 51, 1, nil, []testFile{
		{"long.md", "text/markdown; charset=utf-8", "# Long\n\n" + strings.Repeat("A paragraph of text that repeats.\n\n", 200)},
	})
	fx.add(t, "plans", 52, 1, nil, []testFile{
		{"index.html", "text/html", "<!doctype html><html><body><h1>Plans</h1></body></html>"},
		{"notes.md", "text/markdown; charset=utf-8", "# Notes\n\nSome *text*.\n"},
		{"404.html", "text/html", "<body>plans 404</body>"},
	})
	fx.res.latest["plans"].Review = true
	v := &fakeViews{}
	h := fx.handler(Options{Gate: &fakeGate{allow: true}, Reviews: noReviews{}, Views: v, DefaultCSP: testCSP, URL: testURL})

	type answer struct {
		Status int
		Header http.Header
		Body   string
	}
	sent := func(rec *httptest.ResponseRecorder) answer {
		return answer{rec.Code, rec.Result().Header, rec.Body.String()}
	}
	tests := []struct {
		name, host, path string
		header           http.Header
		status           int
		// etag is the stored file's where the answer has none.
		etag string
		// page: every request for it is offered as a view.
		page bool
		// validates: the handler answers a named ETag itself, before any other
		// field is read.
		validates bool
		// content: ServeContent is given the body, so the other fields apply.
		content bool
	}{
		{name: "a page", host: "demo.art.test", path: "/", status: 200, page: true, content: true},
		{name: "an asset", host: "demo.art.test", path: "/big.txt", status: 200, content: true},
		{name: "an asset a coding could carry", host: "compressed.art.test", path: "/style.css", status: 200, content: true},
		{name: "a version host", host: "demo--v2.art.test", path: "/app.js", status: 200, content: true},
		{name: "a gated page", host: "team.art.test", path: "/", status: 200, page: true, content: true},
		{name: "a page with headers of its own", host: "own.art.test", path: "/", status: 200, page: true, content: true},
		{name: "a Markdown page", host: "notes.art.test", path: "/long.md", header: browser, status: 200, page: true, validates: true, content: true},
		{name: "a page with the comment layer", host: "plans.art.test", path: "/", status: 200, page: true, validates: true},
		{name: "a Markdown page with the comment layer", host: "plans.art.test", path: "/notes.md", header: browser, status: 200, page: true, validates: true},
		{name: "the 404 page", host: "custom.art.test", path: "/missing", status: 404, etag: `"` + fx.hash("custom", 1, "404.html") + `"`},
		{name: "the 404 page with the comment layer", host: "plans.art.test", path: "/missing", status: 404, etag: `"` + fx.hash("plans", 1, "404.html") + `"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page := do(t, h, http.MethodGet, tt.host, tt.path, tt.header)
			if page.Code != tt.status {
				t.Fatalf("GET %s%s = %d, want %d", tt.host, tt.path, page.Code, tt.status)
			}
			etag := page.Header().Get("ETag")
			if (etag == "") != (tt.etag != "") {
				t.Fatalf("GET %s%s: ETag %q, want one only on a file that was found", tt.host, tt.path, etag)
			}
			if etag == "" {
				etag = tt.etag
			}
			differ := 0
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				bare := do(t, h, method, tt.host, tt.path, tt.header)
				v.take()
				conds := conditionals(etag)
				for _, c := range conds {
					hd := http.Header{}
					maps.Copy(hd, tt.header)
					maps.Copy(hd, c.header)
					var want *httptest.ResponseRecorder
					switch {
					case tt.validates && c.named:
						want = served(method, http.Header{"If-None-Match": {etag}}, page)
					case tt.content:
						want = served(method, c.header, page)
					default:
						want = bare
					}
					got := do(t, h, method, tt.host, tt.path, hd)
					if diff := cmp.Diff(sent(want), sent(got)); diff != "" {
						t.Errorf("%s %s%s with %v (-want +got):\n%s", method, tt.host, tt.path, c.header, diff)
						if differ++; differ == 5 {
							t.Fatalf("%s%s: stopped at 5 answers that differ", tt.host, tt.path)
						}
					}
				}
				want := 0
				if tt.page {
					want = len(conds)
				}
				if n := len(v.take()); n != want {
					t.Errorf("%d %s requests for %s%s offered %d views, want %d", len(conds), method, tt.host, tt.path, n, want)
				}
			}
		})
	}
	checkClosed(t, fx)
}
