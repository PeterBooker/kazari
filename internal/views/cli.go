package views

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/PeterBooker/kazari/internal/apiclient"
	"github.com/PeterBooker/kazari/internal/clix"
)

// Commands are the views commands; the kazari command embeds them among its own.
type Commands struct {
	Views ViewsCmd `cmd:"" help:"Page views of the pages you own, of one of them, or of the whole instance with --instance (admins)."`
}

type ViewsCmd struct {
	Slug     string `arg:"" optional:"" help:"An artifact you own; without one, all of them."`
	Days     int    `help:"How many days back, today included (default: 30, or the retention where it is shorter)." placeholder:"N"`
	Instance bool   `help:"Every page of the instance; needs an admin's key with the admin scope."`
}

func (c *ViewsCmd) Run(r *clix.IO, cl clix.UserAPI) error {
	if c.Slug != "" && c.Instance {
		return clix.Usagef("--instance shows the whole instance: leave the slug out")
	}
	if c.Slug == "" {
		scope := ScopeMine
		if c.Instance {
			scope = ScopeInstance
		}
		s, err := Client{cl.Client}.Summary(r.Ctx, scope, c.Days)
		if err != nil {
			return err
		}
		return r.Emit(s, func(w io.Writer) error { return printSummary(w, s) })
	}
	a, err := Client{cl.Client}.Report(r.Ctx, c.Slug, c.Days)
	if err != nil {
		return r.NearSlug(err, cl, c.Slug)
	}
	return r.Emit(a, func(w io.Writer) error { return printReport(w, a) })
}

// AdminCommands are the views commands of kazari admin.
type AdminCommands struct {
	Views AdminViewsCmd `cmd:"" help:"Page views of the instance, or of one artifact with the members who opened it."`
}

type AdminViewsCmd struct {
	Slug string `arg:"" optional:"" help:"An artifact; without one, the whole instance."`
	Days int    `help:"How many days back, today included (default: 30, or the retention where it is shorter)." placeholder:"N"`
}

func (c *AdminViewsCmd) Run(r *clix.IO, cl clix.AdminAPI) error {
	if c.Slug == "" {
		s, err := Client{cl.Client}.Summary(r.Ctx, ScopeInstance, c.Days)
		if err != nil {
			return err
		}
		return r.Emit(s, func(w io.Writer) error { return printSummary(w, s) })
	}
	a, err := Client{cl.Client}.Report(r.Ctx, c.Slug, c.Days)
	if err != nil {
		return err
	}
	return r.Emit(a, func(w io.Writer) error { return printReport(w, a) })
}

func printSummary(w io.Writer, s *SummaryView) error {
	fmt.Fprintf(w, "%s to %s: %s\n", s.From, s.To, viewLine(s.Totals.Totals))
	if v := s.Totals.InstanceVisitors; v != nil {
		fmt.Fprintf(w, "%d visitors to the instance, each counted once a day\n", *v)
	}
	if v := s.Totals.UniqueVisitors; v != nil {
		fmt.Fprintf(w, "%d visitors to the instance, each counted once a calendar month\n", *v)
	}
	if len(s.Top) > 0 {
		fmt.Fprintln(w)
		tw := clix.NewTable(w)
		tw.Row("SLUG", "VIEWS", "VISITORS", "MEMBERS", "SHARE LINKS")
		for _, a := range s.Top {
			tw.Row(a.Slug, a.Views, a.Visitors, a.MemberViews, a.LinkViews)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	return printDays(w, s.Days)
}

func printReport(w io.Writer, a *ReportView) error {
	fmt.Fprintf(w, "%s, %s to %s: %s\n", a.Slug, a.From, a.To, viewLine(a.Totals))
	if v := a.UniqueVisitors; v != nil {
		fmt.Fprintf(w, "%d visitors, each counted once a calendar month\n", *v)
	}
	if len(a.Files) > 0 {
		fmt.Fprintln(w)
		tw := clix.NewTable(w)
		tw.Row("FILE", "VIEWS")
		for _, f := range a.Files {
			tw.Row(f.Path, f.Views)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	if err := printDays(w, a.Days); err != nil {
		return err
	}
	if len(a.Links) > 0 {
		fmt.Fprintln(w)
		tw := clix.NewTable(w)
		tw.Row("SHARE LINK", "LABEL", "VIEWS", "VISITORS", "FIRST OPENED", "LAST OPENED")
		for _, l := range a.Links {
			tw.Row(l.Prefix, dash(l.Label), l.Views, l.Visitors, l.FirstDay, l.LastDay)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	if len(a.Versions) > 0 {
		fmt.Fprintln(w)
		tw := clix.NewTable(w)
		tw.Row("VERSION", "VIEWS")
		for _, v := range a.Versions {
			tw.Row(v.Version, v.Views)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	if len(a.Referrers) > 0 {
		fmt.Fprintln(w)
		tw := clix.NewTable(w)
		tw.Row("FROM", "VIEWS")
		for _, r := range a.Referrers {
			tw.Row(r.Host, r.Views)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	if len(a.Readers) > 0 {
		fmt.Fprintln(w)
		tw := clix.NewTable(w)
		tw.Row("READER", "NAME", "VIEWS", "FIRST OPENED", "LAST OPENED")
		for _, rd := range a.Readers {
			tw.Row(rd.Handle, dash(rd.Name), rd.Views, clix.FmtTime(rd.FirstAt), clix.FmtTime(rd.LastAt))
		}
		return tw.Flush()
	}
	return nil
}

func viewLine(t Totals) string {
	return fmt.Sprintf("%d views, %d daily visitors, %d by members, %d by share link", t.Views, t.Visitors, t.MemberViews, t.LinkViews)
}

// Only days with views: a month of empty days says nothing.
func printDays(w io.Writer, days []DayView) error {
	if !slices.ContainsFunc(days, func(d DayView) bool { return d.Views > 0 }) {
		return nil
	}
	fmt.Fprintln(w)
	tw := clix.NewTable(w)
	tw.Row("DAY", "VIEWS", "VISITORS")
	for _, d := range days {
		if d.Views > 0 {
			tw.Row(d.Day, d.Views, d.Visitors)
		}
	}
	return tw.Flush()
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// Client is the views routes of the user or the admin API, for a command or a test.
type Client struct{ *apiclient.Client }

// Summary's days count today; 0 is the server's default range. The admin API's summary is always the instance's.
func (c Client) Summary(ctx context.Context, scope Scope, days int) (*SummaryView, error) {
	q := daysQuery(days)
	if scope == ScopeInstance {
		q.Set("scope", string(scope))
	}
	return apiclient.Call[SummaryView](ctx, c.Client, http.MethodGet, "/views", q, nil)
}

func (c Client) Report(ctx context.Context, slug string, days int) (*ReportView, error) {
	return apiclient.Call[ReportView](ctx, c.Client, http.MethodGet, "/artifacts/"+url.PathEscape(slug)+"/views", daysQuery(days), nil)
}

func daysQuery(days int) url.Values {
	q := url.Values{}
	if days > 0 {
		q.Set("days", strconv.Itoa(days))
	}
	return q
}
