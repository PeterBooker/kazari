package audit_test

import (
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/wire/wiretest"
)

func TestPageView(t *testing.T) {
	at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	got := audit.Page{NextCursor: "next", Events: []audit.Event{{ID: 5, At: at, Actor: "ana", Action: "artifact.create", Slug: "demo",
		Subject: "ben", Details: map[string]string{"version": "1"}}}}.View()
	want := audit.PageView{NextCursor: "next", Events: []audit.EventView{{At: at, Actor: "ana", Action: "artifact.create", Slug: "demo",
		Subject: "ben", Details: map[string]string{"version": "1"}}}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Page.View() (-want +got):\n%s", diff)
	}
	if unset := wiretest.Unset(got); len(unset) != 0 {
		t.Errorf("Page.View() leaves %v unset", unset)
	}
	if empty := (audit.Page{}).View(); empty.Events == nil {
		t.Errorf("Page{}.View().Events = nil, want an empty list")
	}
}
