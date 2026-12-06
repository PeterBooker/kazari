package views_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/cli"
	"github.com/PeterBooker/kazari/internal/views"
)

// cliT0 is the CLI's clock; the times print in CEST.
var cliT0 = time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)

func TestMain(m *testing.M) {
	time.Local = time.FixedZone("CEST", 2*60*60)
	os.Exit(m.Run())
}

type result struct {
	code           int
	stdout, stderr string
}

func runCLI(t *testing.T, args ...string) result {
	t.Helper()
	var stdout, stderr bytes.Buffer
	home := t.TempDir()
	code := cli.Run(t.Context(), args, cli.Env{
		Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: &stderr,
		LookupEnv: func(k string) (string, bool) {
			if k == "HOME" {
				return home, true
			}
			return "", false
		},
		Now:   func() time.Time { return cliT0 },
		Sleep: func(context.Context, time.Duration) error { return nil },
	})
	return result{code, stdout.String(), stderr.String()}
}

// fakeAPI answers each "METHOD /path" with its value as JSON and keeps the last query.
func fakeAPI(t *testing.T, routes map[string]any) (*httptest.Server, *string) {
	t.Helper()
	var query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v, ok := routes[r.Method+" "+r.URL.Path]
		if !ok {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		query = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}))
	t.Cleanup(srv.Close)
	return srv, &query
}

func TestRunAdminViews(t *testing.T) {
	srv, query := fakeAPI(t, map[string]any{
		"GET /v1/views": views.SummaryView{From: "2026-09-30", To: "2026-10-01",
			Days:   []views.DayView{{Day: "2026-09-30"}, {Day: "2026-10-01", Totals: views.Totals{Views: 3, Visitors: 2, MemberViews: 1}}},
			Totals: views.SummaryTotals{Totals: views.Totals{Views: 3, Visitors: 2, MemberViews: 1}},
			Top:    []views.ArtifactTotals{{Slug: "demo", Totals: views.Totals{Views: 3, Visitors: 2, MemberViews: 1}}}},
		"GET /v1/artifacts/demo/views": views.ReportView{Slug: "demo", From: "2026-10-01", To: "2026-10-01",
			Days:    []views.DayView{{Day: "2026-10-01", Totals: views.Totals{Views: 3, Visitors: 2, MemberViews: 1, LinkViews: 1}}},
			Totals:  views.Totals{Views: 3, Visitors: 2, MemberViews: 1, LinkViews: 1},
			Files:   []views.FileViews{{Path: "index.html", Views: 3}},
			Readers: []views.Reader{{Handle: "bob", Name: "Bob B", FirstAt: cliT0, LastAt: cliT0, Views: 1}}},
	})
	tests := []struct {
		args      []string
		wantQuery string
		wantOut   string
	}{
		{args: []string{"views", "--days", "2"}, wantQuery: "days=2&scope=instance",
			wantOut: "2026-09-30 to 2026-10-01: 3 views, 2 daily visitors, 1 by members, 0 by share link\n\n" +
				"SLUG  VIEWS  VISITORS  MEMBERS  SHARE LINKS\n" +
				"demo  3      2         1        0\n\n" +
				"DAY         VIEWS  VISITORS\n" +
				"2026-10-01  3      2\n"},
		{args: []string{"views", "demo", "--days", "1"}, wantQuery: "days=1",
			wantOut: "demo, 2026-10-01 to 2026-10-01: 3 views, 2 daily visitors, 1 by members, 1 by share link\n\n" +
				"FILE        VIEWS\n" +
				"index.html  3\n\n" +
				"DAY         VIEWS  VISITORS\n" +
				"2026-10-01  3      2\n\n" +
				"READER  NAME   VIEWS  FIRST OPENED               LAST OPENED\n" +
				"bob     Bob B  1      2026-10-01T14:00:00+02:00  2026-10-01T14:00:00+02:00\n"},
		{args: []string{"views"}, wantQuery: "scope=instance",
			wantOut: "2026-09-30 to 2026-10-01: 3 views, 2 daily visitors, 1 by members, 0 by share link\n\n" +
				"SLUG  VIEWS  VISITORS  MEMBERS  SHARE LINKS\n" +
				"demo  3      2         1        0\n\n" +
				"DAY         VIEWS  VISITORS\n" +
				"2026-10-01  3      2\n"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			*query = ""
			r := runCLI(t, append([]string{"--admin-url", srv.URL, "--admin-token", "adm", "admin"}, tt.args...)...)
			if r.code != 0 {
				t.Fatalf("admin %s: %+v", strings.Join(tt.args, " "), r)
			}
			if diff := cmp.Diff(tt.wantOut, r.stdout); diff != "" {
				t.Errorf("admin %s stdout (-want +got):\n%s", strings.Join(tt.args, " "), diff)
			}
			if *query != tt.wantQuery {
				t.Errorf("admin %s sent query %q, want %q", strings.Join(tt.args, " "), *query, tt.wantQuery)
			}
		})
	}
}

// Members write paths and names, so their line breaks must not fake rows.
func TestRunAdminViewsCellsStayOnOneLine(t *testing.T) {
	report := views.ReportView{Slug: "demo", From: "2026-10-01", To: "2026-10-01",
		Files:   []views.FileViews{{Path: "a\tb\nc.html", Views: 3}},
		Readers: []views.Reader{{Handle: "bob", Name: "Bob\nB\tX", FirstAt: cliT0, LastAt: cliT0, Views: 1}}}
	srv, _ := fakeAPI(t, map[string]any{"GET /v1/artifacts/demo/views": report})
	r := runCLI(t, "--admin-url", srv.URL, "--admin-token", "adm", "admin", "views", "demo")
	want := "demo, 2026-10-01 to 2026-10-01: 0 views, 0 daily visitors, 0 by members, 0 by share link\n\n" +
		"FILE        VIEWS\n" +
		"a b c.html  3\n\n" +
		"READER  NAME     VIEWS  FIRST OPENED               LAST OPENED\n" +
		"bob     Bob B X  1      2026-10-01T14:00:00+02:00  2026-10-01T14:00:00+02:00\n"
	if r.code != 0 || r.stdout != want {
		t.Errorf("admin views demo with a tab and a newline in a path and a name: %+v\nwant stdout\n%s", r, want)
	}
}

func TestRunViews(t *testing.T) {
	srv, query := fakeAPI(t, map[string]any{
		"GET /v1/views": views.SummaryView{Scope: views.ScopeMine, From: "2026-10-01", To: "2026-10-01",
			Days:   []views.DayView{{Day: "2026-10-01", Totals: views.Totals{Views: 2, Visitors: 1}}},
			Totals: views.SummaryTotals{Totals: views.Totals{Views: 2, Visitors: 1}},
			Top:    []views.ArtifactTotals{{Slug: "demo", Totals: views.Totals{Views: 2, Visitors: 1}}}},
		"GET /v1/artifacts/demo/views": views.ReportView{Slug: "demo", From: "2026-10-01", To: "2026-10-01",
			Days:      []views.DayView{{Day: "2026-10-01", Totals: views.Totals{Views: 2, Visitors: 1}}},
			Totals:    views.Totals{Views: 2, Visitors: 1},
			Files:     []views.FileViews{{Path: "index.html", Views: 2}},
			Links:     []views.LinkView{{Prefix: "ab2cd3ef", Label: "Acme", Views: 1, Visitors: 1, FirstDay: "2026-10-01", LastDay: "2026-10-01"}},
			Versions:  []views.VersionViews{{Version: 2, Views: 2}},
			Referrers: []views.ReferrerViews{{Host: "example.org", Views: 1}}},
	})
	summary := "2026-10-01 to 2026-10-01: 2 views, 1 daily visitors, 0 by members, 0 by share link\n\n" +
		"SLUG  VIEWS  VISITORS  MEMBERS  SHARE LINKS\n" +
		"demo  2      1         0        0\n\n" +
		"DAY         VIEWS  VISITORS\n" +
		"2026-10-01  2      1\n"
	tests := []struct {
		args      []string
		wantQuery string
		wantOut   string
	}{
		{args: []string{"views"}, wantOut: summary},
		{args: []string{"views", "--instance", "--days", "7"}, wantQuery: "days=7&scope=instance", wantOut: summary},
		{args: []string{"views", "demo"}, wantOut: "demo, 2026-10-01 to 2026-10-01: 2 views, 1 daily visitors, 0 by members, 0 by share link\n\n" +
			"FILE        VIEWS\n" +
			"index.html  2\n\n" +
			"DAY         VIEWS  VISITORS\n" +
			"2026-10-01  2      1\n\n" +
			"SHARE LINK  LABEL  VIEWS  VISITORS  FIRST OPENED  LAST OPENED\n" +
			"ab2cd3ef    Acme   1      1         2026-10-01    2026-10-01\n\n" +
			"VERSION  VIEWS\n" +
			"2        2\n\n" +
			"FROM         VIEWS\n" +
			"example.org  1\n"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			*query = ""
			r := runCLI(t, append([]string{"--url", srv.URL, "--token", "kzk_t"}, tt.args...)...)
			if r.code != 0 {
				t.Fatalf("%s: %+v", strings.Join(tt.args, " "), r)
			}
			if diff := cmp.Diff(tt.wantOut, r.stdout); diff != "" {
				t.Errorf("%s stdout (-want +got):\n%s", strings.Join(tt.args, " "), diff)
			}
			if *query != tt.wantQuery {
				t.Errorf("%s sent query %q, want %q", strings.Join(tt.args, " "), *query, tt.wantQuery)
			}
		})
	}
	if r := runCLI(t, "--url", srv.URL, "--token", "kzk_t", "views", "demo", "--instance"); r.code != 2 {
		t.Errorf("views demo --instance = %+v, want a usage error", r)
	}
}
