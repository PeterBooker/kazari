package scheduler_test

import (
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/scheduler"
	"github.com/PeterBooker/kazari/internal/wire/wiretest"
)

func TestJobStatusView(t *testing.T) {
	last, next := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC), time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	got := scheduler.JobStatus{Name: "gc", Every: 90 * time.Minute, LastRun: &last, LastError: "disk full", NextRun: &next, Running: true}.View()
	want := scheduler.JobStatusView{Name: "gc", Every: "1h30m0s", LastRun: &last, LastError: "disk full", NextRun: &next, Running: true}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("JobStatus.View() (-want +got):\n%s", diff)
	}
	if unset := wiretest.Unset(got); len(unset) != 0 {
		t.Errorf("JobStatus.View() leaves %v unset", unset)
	}
}
