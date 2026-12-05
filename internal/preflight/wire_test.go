package preflight_test

import (
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/preflight"
	"github.com/PeterBooker/kazari/internal/wire/wiretest"
)

func TestReportView(t *testing.T) {
	at := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	ok := preflight.Report{At: at, Findings: []preflight.Finding{
		{Check: "config", Status: preflight.OK, Detail: "valid"}, {Check: "disk", Status: preflight.Warn, Detail: "low"}}}.View()
	want := preflight.ReportView{Ready: true, CheckedAt: at, Checks: []preflight.FindingView{
		{Check: "config", Status: "ok", Detail: "valid"}, {Check: "disk", Status: "warn", Detail: "low"}}}
	if diff := cmp.Diff(want, ok); diff != "" {
		t.Errorf("Report.View() (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{"ReportView.Update"}, wiretest.Unset(ok)); diff != "" {
		t.Errorf("Report.View() leaves fields unset (-want +got):\n%s", diff)
	}
	failed := preflight.Report{At: at, Findings: []preflight.Finding{{Check: "dns", Status: preflight.Fail, Detail: "missing"}}}.View()
	if failed.Ready {
		t.Errorf("Report.View() with a failed check = %+v, want not ready", failed)
	}
	if empty := (preflight.Report{}).View(); !empty.Ready || empty.Checks == nil {
		t.Errorf("Report{}.View() = %+v, want ready with an empty list", empty)
	}
}
