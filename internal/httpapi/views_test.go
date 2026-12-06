package httpapi_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/gate"
	"github.com/PeterBooker/kazari/internal/units"
	"github.com/PeterBooker/kazari/internal/views"
)

func (e *env) view(slug string, a gate.Access, ip string) {
	e.t.Helper()
	p, err := e.art.ResolvePublished(e.ctx, slug)
	if err != nil {
		e.t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "https://"+slug+".art.test/", nil)
	r.Header.Set("Sec-Fetch-Dest", "document")
	r.Header.Set("User-Agent", "Firefox")
	e.views.Record(r, views.Hit{ArtifactID: p.ArtifactID, Path: "index.html", Access: a, IP: ip, UA: "Firefox"})
}

func TestAdminViews(t *testing.T) {
	e := newEnv(t, config{})
	e.member("bob", nil)
	e.create(e.alice, "demo")
	e.create(e.alice, "quiet")
	e.view("demo", gate.Access{Via: gate.ViaPublic}, "192.0.2.1")
	e.view("demo", gate.Access{Via: gate.ViaMember, Handle: "bob"}, "192.0.2.2")
	if err := e.views.Flush(e.ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	var sum views.SummaryView
	e.call(http.MethodGet, e.a("/v1/views?days=2"), adminToken, nil, http.StatusOK, &sum)
	wantSum := views.SummaryView{
		From: "2026-10-23", To: "2026-10-24",
		Days: []views.DayView{
			{Day: "2026-10-23"},
			{Day: "2026-10-24", Views: 2, Visitors: 2, MemberViews: 1},
		},
		Totals: views.Totals{Views: 2, Visitors: 2, MemberViews: 1},
		Top:    []views.ArtifactTotals{{Slug: "demo", Views: 2, Visitors: 2, MemberViews: 1}},
	}
	if diff := cmp.Diff(wantSum, sum); diff != "" {
		t.Errorf("GET /v1/views?days=2 (-want +got):\n%s", diff)
	}

	var art views.ReportView
	e.call(http.MethodGet, e.a("/v1/artifacts/demo/views?days=1"), adminToken, nil, http.StatusOK, &art)
	wantArt := views.ReportView{
		Slug: "demo", From: "2026-10-24", To: "2026-10-24",
		Days:    []views.DayView{{Day: "2026-10-24", Views: 2, Visitors: 2, MemberViews: 1}},
		Totals:  views.Totals{Views: 2, Visitors: 2, MemberViews: 1},
		Files:   []views.FileViews{{Path: "index.html", Views: 2}},
		Readers: []views.Reader{{Handle: "bob", FirstAt: t0, LastAt: t0, Views: 1}},
	}
	if diff := cmp.Diff(wantArt, art); diff != "" {
		t.Errorf("GET /v1/artifacts/demo/views (-want +got):\n%s", diff)
	}

	e.call(http.MethodGet, e.a("/v1/artifacts/quiet/views"), adminToken, nil, http.StatusOK, &art)
	if len(art.Days) != views.DefaultDays || art.Totals != (views.Totals{}) || len(art.Files) != 0 || len(art.Readers) != 0 {
		t.Errorf("GET /v1/artifacts/quiet/views = %d days, totals %+v, files %v, readers %v; want 30 empty days",
			len(art.Days), art.Totals, art.Files, art.Readers)
	}

	e.apiErr(e.send(req{method: http.MethodGet, url: e.a("/v1/artifacts/missing/views"), token: adminToken}), 404, errcode.NotFound)
	for _, q := range []string{"?days=0", "?days=367", "?days=x"} {
		e.apiErr(e.send(req{method: http.MethodGet, url: e.a("/v1/views" + q), token: adminToken}), 422, errcode.InvalidArgument)
	}
	e.apiErr(e.send(req{method: http.MethodGet, url: e.a("/v1/views"), token: e.alice}), 403, errcode.Forbidden)
}

func TestAdminViewsShortRetention(t *testing.T) {
	e := newEnv(t, config{analytics: views.Config{Retention: units.Duration(7 * 24 * time.Hour)}})
	var sum views.SummaryView
	e.call(http.MethodGet, e.a("/v1/views"), adminToken, nil, http.StatusOK, &sum)
	if len(sum.Days) != 7 || sum.From != "2026-10-18" {
		t.Errorf("GET /v1/views with a 7-day retention = %d days from %s, want 7 from 2026-10-18", len(sum.Days), sum.From)
	}
}

func TestAdminViewsOff(t *testing.T) {
	e := newEnv(t, config{noViews: true})
	e.create(e.alice, "demo")
	e.apiErr(e.send(req{method: http.MethodGet, url: e.a("/v1/views"), token: adminToken}), 404, errcode.NotFound)
	e.apiErr(e.send(req{method: http.MethodGet, url: e.a("/v1/artifacts/demo/views"), token: adminToken}), 404, errcode.NotFound)
}
