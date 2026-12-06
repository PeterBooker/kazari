package views_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/gate"
	"github.com/PeterBooker/kazari/internal/units"
	"github.com/PeterBooker/kazari/internal/user"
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
		Scope: views.ScopeInstance, From: "2026-10-23", To: "2026-10-24",
		Days: []views.DayView{
			{Day: "2026-10-23"},
			{Day: "2026-10-24", Totals: views.Totals{Views: 2, Visitors: 2, MemberViews: 1}, InstanceVisitors: new(int64(2))},
		},
		Totals:   views.SummaryTotals{Totals: views.Totals{Views: 2, Visitors: 2, MemberViews: 1}, InstanceVisitors: new(int64(2))},
		Previous: &views.Totals{},
		Top:      []views.ArtifactTotals{{Slug: "demo", Totals: views.Totals{Views: 2, Visitors: 2, MemberViews: 1}}},
	}
	if diff := cmp.Diff(wantSum, sum); diff != "" {
		t.Errorf("GET /v1/views?days=2 (-want +got):\n%s", diff)
	}

	var art views.ReportView
	s.call(s.a("/v1/artifacts/demo/views?days=1"), adminToken, http.StatusOK, &art)
	wantArt := views.ReportView{
		Slug: "demo", From: "2026-10-24", To: "2026-10-24",
		Days:      []views.DayView{{Day: "2026-10-24", Totals: views.Totals{Views: 2, Visitors: 2, MemberViews: 1}}},
		Totals:    views.Totals{Views: 2, Visitors: 2, MemberViews: 1},
		Previous:  &views.Totals{},
		Files:     []views.FileViews{{Path: "index.html", Views: 2}},
		Links:     []views.LinkView{},
		Versions:  []views.VersionViews{{Version: 1, Views: 2}},
		Referrers: []views.ReferrerViews{},
		Readers:   []views.Reader{{Handle: "bob", FirstAt: surfaceT0, LastAt: surfaceT0, Views: 1}},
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
	s.apiErr(s.u("/v1/views"), s.alice, http.StatusNotFound, errcode.NotFound)
	s.apiErr(s.u("/v1/artifacts/demo/views"), s.alice, http.StatusNotFound, errcode.NotFound)
	s.apiErr(s.a("/v1/views"), adminToken, http.StatusNotFound, errcode.NotFound)
	s.apiErr(s.a("/v1/artifacts/demo/views"), adminToken, http.StatusNotFound, errcode.NotFound)
	if n := len(s.jobs.Jobs()); n != 0 {
		t.Errorf("Register with analytics off added %d jobs, want none", n)
	}
}

// A member sees the pages they own; the instance and who opened a page are for admins.
func TestUserRoutes(t *testing.T) {
	s := newSurface(t, &views.Config{Enabled: true, Readers: true})
	bob := s.member("bob")
	boss := s.admin("boss")
	ordinary := s.key("boss", user.RoleAdmin, auth.MemberScopes)
	noRead := s.key("alice", user.RoleMember, []string{auth.ScopeWrite})
	s.create("alice", "demo")
	s.create("bob", "bobs")
	s.view("demo", gate.Access{Via: gate.ViaMember, Handle: "bob"}, "192.0.2.1")
	s.view("bobs", gate.Access{Via: gate.ViaPublic}, "192.0.2.2")
	s.view("bobs", gate.Access{Via: gate.ViaPublic}, "192.0.2.3")
	s.flush()

	top := func(v views.SummaryView) []string {
		var out []string
		for _, a := range v.Top {
			out = append(out, a.Slug)
		}
		return out
	}
	var sum views.SummaryView
	s.call(s.u("/v1/views?days=1"), s.alice, http.StatusOK, &sum)
	if sum.Scope != views.ScopeMine || sum.Totals.Views != 1 || !slices.Equal(top(sum), []string{"demo"}) {
		t.Errorf("GET /v1/views as alice = scope %s, %d views, top %v; want mine, 1 and demo", sum.Scope, sum.Totals.Views, top(sum))
	}
	s.call(s.u("/v1/views?days=1&scope=instance"), boss, http.StatusOK, &sum)
	if sum.Scope != views.ScopeInstance || sum.Totals.Views != 3 || !slices.Equal(top(sum), []string{"bobs", "demo"}) {
		t.Errorf("GET /v1/views?scope=instance as an admin = scope %s, %d views, top %v; want instance, 3 and both", sum.Scope, sum.Totals.Views, top(sum))
	}
	s.apiErr(s.u("/v1/views?scope=instance"), s.alice, http.StatusForbidden, errcode.Forbidden)
	s.apiErr(s.u("/v1/views?scope=instance"), ordinary, http.StatusForbidden, errcode.Forbidden)
	s.apiErr(s.u("/v1/views?scope=everything"), s.alice, http.StatusUnprocessableEntity, errcode.InvalidArgument)
	s.apiErr(s.u("/v1/views"), noRead, http.StatusForbidden, errcode.Forbidden)

	var rep views.ReportView
	s.call(s.u("/v1/artifacts/demo/views?days=1"), s.alice, http.StatusOK, &rep)
	if rep.Totals.Views != 1 || rep.Readers != nil {
		t.Errorf("GET /v1/artifacts/demo/views as its owner = %d views, readers %+v; want 1 and none", rep.Totals.Views, rep.Readers)
	}
	s.call(s.u("/v1/artifacts/demo/views?days=1"), boss, http.StatusOK, &rep)
	if len(rep.Readers) != 1 || rep.Readers[0].Handle != "bob" {
		t.Errorf("GET /v1/artifacts/demo/views as an admin = readers %+v, want bob", rep.Readers)
	}
	s.apiErr(s.u("/v1/artifacts/demo/views"), bob, http.StatusForbidden, errcode.Forbidden)
	s.apiErr(s.u("/v1/artifacts/missing/views"), s.alice, http.StatusNotFound, errcode.NotFound)
}
