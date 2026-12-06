package views_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/gate"
	"github.com/PeterBooker/kazari/internal/units"
	"github.com/PeterBooker/kazari/internal/views"
)

func TestAdminRoutes(t *testing.T) {
	s := newSurface(t, &views.Config{Enabled: true, Readers: true})
	s.member("bob")
	s.create("alice", "demo")
	s.create("alice", "quiet")
	s.view("demo", gate.Access{Via: gate.ViaPublic}, "192.0.2.1")
	s.view("demo", gate.Access{Via: gate.ViaMember, Handle: "bob"}, "192.0.2.2")
	s.flush()

	var sum views.SummaryView
	s.call(s.a("/v1/views?days=2"), adminToken, http.StatusOK, &sum)
	wantSum := views.SummaryView{
		From: "2026-10-23", To: "2026-10-24",
		Days: []views.DayView{
			{Day: "2026-10-23"},
			{Day: "2026-10-24", Totals: views.Totals{Views: 2, Visitors: 2, MemberViews: 1}},
		},
		Totals: views.Totals{Views: 2, Visitors: 2, MemberViews: 1},
		Top:    []views.ArtifactTotals{{Slug: "demo", Totals: views.Totals{Views: 2, Visitors: 2, MemberViews: 1}}},
	}
	if diff := cmp.Diff(wantSum, sum); diff != "" {
		t.Errorf("GET /v1/views?days=2 (-want +got):\n%s", diff)
	}

	var art views.ReportView
	s.call(s.a("/v1/artifacts/demo/views?days=1"), adminToken, http.StatusOK, &art)
	wantArt := views.ReportView{
		Slug: "demo", From: "2026-10-24", To: "2026-10-24",
		Days:    []views.DayView{{Day: "2026-10-24", Totals: views.Totals{Views: 2, Visitors: 2, MemberViews: 1}}},
		Totals:  views.Totals{Views: 2, Visitors: 2, MemberViews: 1},
		Files:   []views.FileViews{{Path: "index.html", Views: 2}},
		Readers: []views.Reader{{Handle: "bob", FirstAt: surfaceT0, LastAt: surfaceT0, Views: 1}},
	}
	if diff := cmp.Diff(wantArt, art); diff != "" {
		t.Errorf("GET /v1/artifacts/demo/views (-want +got):\n%s", diff)
	}

	s.call(s.a("/v1/artifacts/quiet/views"), adminToken, http.StatusOK, &art)
	if len(art.Days) != views.DefaultDays || art.Totals != (views.Totals{}) || len(art.Files) != 0 || len(art.Readers) != 0 {
		t.Errorf("GET /v1/artifacts/quiet/views = %d days, totals %+v, files %v, readers %v; want %d empty days",
			len(art.Days), art.Totals, art.Files, art.Readers, views.DefaultDays)
	}

	s.apiErr(s.a("/v1/artifacts/missing/views"), adminToken, http.StatusNotFound, errcode.NotFound)
	for _, q := range []string{"?days=0", "?days=367", "?days=x"} {
		s.apiErr(s.a("/v1/views"+q), adminToken, http.StatusUnprocessableEntity, errcode.InvalidArgument)
	}
	s.apiErr(s.a("/v1/views"), s.alice, http.StatusForbidden, errcode.Forbidden)
}

func TestAdminRoutesShortRetention(t *testing.T) {
	s := newSurface(t, &views.Config{Enabled: true, Retention: units.Duration(7 * 24 * time.Hour)})
	var sum views.SummaryView
	s.call(s.a("/v1/views"), adminToken, http.StatusOK, &sum)
	if len(sum.Days) != 7 || sum.From != "2026-10-18" {
		t.Errorf("GET /v1/views with a 7-day retention = %d days from %s, want 7 from 2026-10-18", len(sum.Days), sum.From)
	}
}

func TestRoutesAnalyticsOff(t *testing.T) {
	s := newSurface(t, nil)
	s.create("alice", "demo")
	s.apiErr(s.a("/v1/views"), adminToken, http.StatusNotFound, errcode.NotFound)
	s.apiErr(s.a("/v1/artifacts/demo/views"), adminToken, http.StatusNotFound, errcode.NotFound)
	if n := len(s.jobs.Jobs()); n != 0 {
		t.Errorf("Register with analytics off added %d jobs, want none", n)
	}
}
