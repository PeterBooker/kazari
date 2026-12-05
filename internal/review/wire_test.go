package review_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/review"
)

func day(n int) time.Time { return time.Date(2026, 11, n, 12, 0, 0, 0, time.UTC) }

func unsetFields(v any) []string {
	rv := reflect.Indirect(reflect.ValueOf(v))
	var out []string
	walkUnset(rv, rv.Type().Name(), &out)
	slices.Sort(out)
	return slices.Compact(out)
}

func walkUnset(v reflect.Value, path string, out *[]string) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			walkUnset(v.Elem(), path, out)
		}
	case reflect.Slice:
		for i := range v.Len() {
			walkUnset(v.Index(i), path, out)
		}
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			return
		}
		for i := range v.NumField() {
			name := path + "." + v.Type().Field(i).Name
			if strings.HasSuffix(name, ".OpenThreads") {
				continue
			}
			if v.Field(i).IsZero() {
				*out = append(*out, name)
				continue
			}
			walkUnset(v.Field(i), name, out)
		}
	}
}

// A wire field still zero after conversion must be named in unset, so a field forgotten in its conversion fails.
func TestViews(t *testing.T) {
	quote := review.Quote{Exact: "billed yearly", Prefix: "Team plan,", Suffix: "per seat"}
	thread := &review.Thread{
		Slug: "demo", Number: 3, Version: 4, Path: "pricing.html", CreatedAt: day(1), ResolvedAt: new(day(3)), ResolvedIn: 5,
		Anchor: review.Anchor{Version: 4, Path: "pricing.html", Hash: "#annual", Kind: review.AnchorText, Quote: &quote,
			Element:  &review.Element{Selector: "#plans h3", Tag: "h3", ID: "team", Text: "Team"},
			Point:    &review.Point{X: 0.25, Y: 0.5},
			Viewport: &review.Viewport{Width: 1440, Height: 900, DPR: 2}},
		Claim: &review.Claim{Credential: "api_key:kzk_ab12", Handle: "ana", Until: day(9)},
		Comments: []review.Comment{{ID: 41, Thread: 3, Kind: review.KindComment, Body: "Per seat?", Key: "k1", CreatedAt: day(1),
			EditedAt: new(day(2)), DeletedAt: new(day(2)),
			Author: review.Author{Kind: review.AuthorGuest, Name: "Ben", Handle: "ben", Credential: "oauth:7", GuestID: 9, LinkPrefix: "ab2cd3ef", Link: "Acme"}}},
		CommentCount: 1,
		Placement:    &review.Placement{Version: 5, State: review.Moved, Anchor: review.Anchor{Kind: review.AnchorText, Quote: &review.Quote{Exact: "billed every year", Prefix: "Team plan,", Suffix: "per seat"}}},
	}
	wantThread := review.ThreadView{
		Slug: "demo", Number: 3, Status: "resolved", Version: 4, Path: "pricing.html", CreatedAt: day(1), ResolvedAt: new(day(3)), ResolvedIn: 5,
		Anchor: review.AnchorView{Kind: "text", Hash: "#annual", Quote: &review.Quote{Exact: "billed yearly", Prefix: "Team plan,", Suffix: "per seat"},
			Element:  &review.Element{Selector: "#plans h3", Tag: "h3", ID: "team", Text: "Team"},
			Point:    &review.Point{X: 0.25, Y: 0.5},
			Viewport: &review.Viewport{Width: 1440, Height: 900, DPR: 2}},
		Claim: &review.ClaimView{By: "ana", Until: day(9), Mine: true},
		Comments: []review.CommentView{{ID: 41, Kind: "comment", Body: "Per seat?", CreatedAt: day(1), EditedAt: new(day(2)), Deleted: true,
			Author: review.AuthorView{Kind: "guest", Name: "Ben", Handle: "ben", Link: "Acme", LinkPrefix: "ab2cd3ef"}}},
		CommentCount: 1,
		Placement:    &review.PlacementView{Version: 5, State: "moved", Quote: &review.Quote{Exact: "billed every year", Prefix: "Team plan,", Suffix: "per seat"}},
	}
	reviewer := review.ActorOf(auth.Principal{Handle: "ana", Source: auth.SourceAPIKey, KeyID: "kzk_ab12"}, true)

	tests := []struct {
		name  string
		got   any
		want  any
		unset []string
	}{
		{
			name: "CommentReport",
			got:  review.Report{Open: 4, Moved: []int{1}, Gone: []int{2}, Unknown: []int{3}}.View(),
			want: &artifact.CommentReport{Open: 4, Moved: []int{1}, Gone: []int{2}, Unknown: []int{3}},
		},
		{name: "Thread", got: thread.View(reviewer, day(8)), want: wantThread},
		{name: "Threads", got: review.Views([]review.Thread{*thread}, reviewer, day(8)), want: []review.ThreadView{wantThread}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if diff := cmp.Diff(tt.want, tt.got); diff != "" {
				t.Errorf("%s (-want +got):\n%s", tt.name, diff)
			}
			if diff := cmp.Diff(tt.unset, unsetFields(tt.got)); diff != "" {
				t.Errorf("%s leaves fields unset (-want +got):\n%s", tt.name, diff)
			}
		})
	}
}

func TestCommentReportOfNoThreads(t *testing.T) {
	if got := (review.Report{}).View(); got != nil {
		t.Errorf("View of a report without open threads = %+v, want nil", got)
	}
}

func TestOpenThreads(t *testing.T) {
	items := []artifact.View{{Slug: "demo"}, {Slug: "quiet"}, {Slug: "other", OpenThreads: 9}}
	review.SetOpenThreads(items, map[string]int{"demo": 3, "elsewhere": 5})
	if items[0].OpenThreads != 3 || items[1].OpenThreads != 0 || items[2].OpenThreads != 0 {
		t.Errorf("SetOpenThreads set %d, %d and %d; want 3, 0 and 0", items[0].OpenThreads, items[1].OpenThreads, items[2].OpenThreads)
	}
}
