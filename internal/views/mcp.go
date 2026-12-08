package views

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/mcpx"
)

// recentDays is the stretch whose share of the range get_views gives in place of a day series.
const recentDays = 7

type GetViewsInput struct {
	Slug  string `json:"slug,omitempty" jsonschema:"one artifact; without it, the pages you own"`
	Days  int    `json:"days,omitempty" jsonschema:"days back, today included; default 30, or the retention where it is shorter"`
	Scope string `json:"scope,omitempty" jsonschema:"without slug: mine (default), or instance for every page (admins)"`
}

// Digest is get_views' answer: a range in a few numbers, without the day series, which costs too many tokens.
type Digest struct {
	Slug  string `json:"slug,omitempty"`
	Scope Scope  `json:"scope,omitempty"`
	From  string `json:"from"`
	To    string `json:"to"`
	// Totals' visitors are daily visitors added up; InstanceVisitors counts each person once a day,
	// UniqueVisitors once a calendar month.
	Totals           Totals      `json:"totals"`
	InstanceVisitors *int64      `json:"instance_visitors,omitempty"`
	UniqueVisitors   *int64      `json:"unique_visitors,omitempty"`
	Previous         *Totals     `json:"previous,omitempty"`
	Busiest          *DayBusiest `json:"busiest_day,omitempty"`
	// RecentShare is the percentage of the range's views in its last 7 days.
	RecentShare int              `json:"last_7_days_pct"`
	Top         []ArtifactTotals `json:"top,omitempty"`
	Files       []FileViews      `json:"files,omitempty"`
	Links       []LinkView       `json:"links,omitempty"`
	Versions    []VersionViews   `json:"versions,omitempty"`
	Referrers   []ReferrerViews  `json:"referrers,omitempty"`
	Readers     []Reader         `json:"readers,omitempty"`
}

type DayBusiest struct {
	Day   string `json:"day"`
	Views int64  `json:"views"`
}

// mcpTools are what views offers an MCP client while analytics is on.
type mcpTools struct{ s *Service }

func (m mcpTools) register(tools *mcpx.Registry) {
	tools.AddTools(mcpx.Define(mcp.Tool{Name: "get_views", Annotations: mcpx.Annotations("Get views", true, false, true)},
		fmt.Sprintf("How often pages were opened in a browser: views and daily visitors over the last days (default %d, "+
			"or the retention), against the as many days before, the busiest day and the share of the last %d days. "+
			"Without slug: the pages you own and the most viewed of them, or with scope \"instance\" every page (admins). "+
			"With slug: one page you own (or any, for an admin), with its most viewed files, the share links it was "+
			"opened through with the first and last day, the versions viewed and the sites that sent readers; admins "+
			"also get the members who opened it. A visitor is counted once a day on each page, so daily visitors "+
			"add up across days and pages. Bots, link previews and agents are not counted.", DefaultDays, recentDays),
		auth.ScopeRead, never[GetViewsInput], m.getViews))
	tools.AddInstructions(func(p auth.Principal) string {
		if !p.HasScope(auth.ScopeRead) {
			return ""
		}
		return "\nWhen the user asks whether anyone opened a page, whether a client opened the link they were sent, or " +
			"how a page is doing, call get_views."
	})
	tools.AddSkill("## Page views\n\n`get_views` says how often pages were opened in a browser. Use it when the user " +
		"asks whether anyone opened a page, whether a client opened the share link they were sent, or how a page is " +
		"doing.\n\n" +
		"- **Without `slug`** it covers the pages the user owns, with the most viewed; `scope: \"instance\"` covers " +
		"every page, for an admin.\n" +
		"- **With `slug`** it covers one page the user owns: its files, the share links it was opened through (each " +
		"with `first_day` and `last_day`), the versions viewed, and the sites that sent readers when the instance " +
		"keeps them.\n" +
		"- `previous` is the as many days before the range, for the trend; it is left out where the instance no " +
		"longer keeps them.\n" +
		"- Visitors are counted once a day on each page, so `visitors` adds up across days and pages; " +
		"`instance_visitors` counts each person once a day. `unique_visitors`, where the instance keeps it, " +
		"counts each person once a calendar month: quote it when asked how many people opened a page.\n\n")
}

func never[In any](In) bool { return false }

func (m mcpTools) getViews(p auth.Principal) mcpx.Handler[GetViewsInput, Digest] {
	actor := artifact.ActorOf(p)
	return func(ctx context.Context, _ *mcp.CallToolRequest, in GetViewsInput) (Digest, string, error) {
		days := in.Days
		if days == 0 {
			days = m.s.DefaultRange()
		}
		if in.Slug != "" {
			if in.Scope != "" {
				return Digest{}, "", artifact.Errorf(artifact.ErrInvalidArgument, "scope goes without slug")
			}
			r, err := m.s.Report(ctx, actor, in.Slug, days)
			if err != nil {
				return Digest{}, "", err
			}
			v := r.View()
			d := digest(v.From, v.To, r.Days, r.Totals, r.Previous)
			d.Slug, d.Files, d.Versions, d.Referrers, d.Readers = r.Slug, v.Files, v.Versions, v.Referrers, v.Readers
			d.Links, d.UniqueVisitors = v.Links, r.UniqueVisitors
			return d, fmt.Sprintf("%s: %s from %s to %s.", r.Slug, line(r.Totals), d.From, d.To), nil
		}
		scope, err := ParseScope(in.Scope)
		if err != nil {
			return Digest{}, "", err
		}
		s, err := m.s.Summary(ctx, actor, scope, days)
		if err != nil {
			return Digest{}, "", err
		}
		v := s.View()
		d := digest(v.From, v.To, s.Days, s.Totals, s.Previous)
		d.Scope, d.InstanceVisitors, d.UniqueVisitors, d.Top = s.Scope, s.InstanceVisitors, s.UniqueVisitors, s.Top
		what := "Your pages"
		if scope == ScopeInstance {
			what = "Every page"
		}
		return d, fmt.Sprintf("%s: %s from %s to %s.", what, line(s.Totals), d.From, d.To), nil
	}
}

func digest(from, to string, days []DayTotals, t Totals, previous *Totals) Digest {
	d := Digest{From: from, To: to, Totals: t, Previous: previous}
	var recent int64
	for i, day := range days {
		if day.Views > 0 && (d.Busiest == nil || day.Views > d.Busiest.Views) {
			d.Busiest = &DayBusiest{Day: day.Day.Format(dateLayout), Views: day.Views}
		}
		if i >= len(days)-recentDays {
			recent += day.Views
		}
	}
	if t.Views > 0 {
		d.RecentShare = int(recent * 100 / t.Views)
	}
	return d
}

func line(t Totals) string {
	return fmt.Sprintf("%s by %s", mcpx.CountNoun(int(t.Views), "view"), mcpx.CountNoun(int(t.Visitors), "daily visitor"))
}
