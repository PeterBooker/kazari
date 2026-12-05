package update_test

import (
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/update"
	"github.com/PeterBooker/kazari/internal/wire/wiretest"
)

func TestResultView(t *testing.T) {
	if got := (update.Result{}).View(); got != nil {
		t.Errorf("Result{}.View() before any answer = %+v, want nil", got)
	}
	at := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	got := update.Result{Latest: "0.8.0", Newer: true, CheckedAt: at}.View()
	if got == nil || *got != (update.ResultView{Latest: "0.8.0", Newer: true, CheckedAt: at}) {
		t.Errorf("Result.View() = %+v", got)
	}
	if unset := wiretest.Unset(got); len(unset) != 0 {
		t.Errorf("Result.View() leaves %v unset", unset)
	}
}
