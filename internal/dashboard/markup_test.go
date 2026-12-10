package dashboard_test

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/backup"
	"github.com/PeterBooker/kazari/internal/dashboard"
	"github.com/PeterBooker/kazari/internal/preflight"
	"github.com/PeterBooker/kazari/internal/publisher"
	"github.com/PeterBooker/kazari/internal/user"
)

// hostileValues are names that would run or break out of an attribute if written as is.
const (
	hostileValue = `<script>alert(1)</script>`
	hostileBreak = `"><img src=x onerror=alert(1)>`
)

var (
	reScriptTag    = regexp.MustCompile(`(?i)<script\b[^>]*>`)
	reInlineScript = regexp.MustCompile(`(?is)<script[^>]*>(.*?)</script>`)
	reMeter        = regexp.MustCompile(`<meter\b[^>]*>`)
	reSort         = regexp.MustCompile(`data-sort="([^"]*)"`)
	reTable        = regexp.MustCompile(`(?s)<table\b.*?</table>`)
	reHead         = regexp.MustCompile(`(?s)<th\b([^>]*)>`)
	reRow          = regexp.MustCompile(`(?s)<tbody>.*?</tbody>`)
	reTR           = regexp.MustCompile(`(?s)<tr\b[^>]*>(.*?)</tr>`)
	reCell         = regexp.MustCompile(`(?s)<td\b([^>]*)>(.*?)</td>`)
	reTag          = regexp.MustCompile(`<[^>]+>`)
	reBareNumber   = regexp.MustCompile(`^-?[0-9][0-9,]*(\.[0-9]+)?$`)
	reForeignAsset = regexp.MustCompile(`(?i)<(?:link|script|img|source|iframe)[^>]+(?:href|src)="(?:https?:)?//`)
)

// strictMarkup fails unless body is a dashboard page the strict policy lets run: the theme's stylesheet, nothing inline,
// every asset from this origin, no hostile value unescaped, table cells labelled for the narrow layout, meters named,
// sortable headers of a kind the theme's script knows, over cells it can read.
func strictMarkup(t *testing.T, what, body string) {
	t.Helper()
	lower := strings.ToLower(body)
	for _, bad := range []string{" style=", "<style", "javascript:", " onclick="} {
		if strings.Contains(lower, bad) {
			t.Errorf("%s holds %q", what, bad)
		}
	}
	for _, tag := range reScriptTag.FindAllString(body, -1) {
		if !strings.Contains(tag, ` src="/assets/`) {
			t.Errorf("%s has a script that is not the theme's own: %s", what, tag)
		}
	}
	for _, m := range reInlineScript.FindAllStringSubmatch(body, -1) {
		if strings.TrimSpace(m[1]) != "" {
			t.Errorf("%s has an inline script: %q", what, m[1])
		}
	}
	if m := reForeignAsset.FindString(body); m != "" {
		t.Errorf("%s loads an asset from another origin: %s", what, m)
	}
	if !strings.Contains(body, `<link rel="stylesheet" href="/assets/theme.`) {
		t.Errorf("%s does not load the theme's stylesheet", what)
	}
	if strings.Contains(body, hostileValue) || strings.Contains(body, hostileBreak) || strings.Contains(lower, "<img src=x") {
		t.Errorf("%s shows a hostile value unescaped", what)
	}
	if strings.Contains(body, "<td>") || strings.Contains(body, `<td class="num">`) {
		t.Errorf("%s has a table cell without a data-label", what)
	}
	for _, m := range reSort.FindAllStringSubmatch(body, -1) {
		if m[1] != "text" && m[1] != "number" && m[1] != "time" {
			t.Errorf("%s sorts a column as %q, want text, number or time", what, m[1])
		}
	}
	sortableCells(t, what, body)
	for _, tag := range reMeter.FindAllString(body, -1) {
		if !strings.Contains(tag, ` aria-label="`) {
			t.Errorf("%s has a meter without a name: %s", what, tag)
		}
	}
}

var (
	reAnchor = regexp.MustCompile(`<a\b[^>]*\shref="([^"]*)"`)
	reForm   = regexp.MustCompile(`<form\b[^>]*>`)
	reAttr   = regexp.MustCompile(`\s(method|action)="([^"]*)"`)
)

var (
	reOpenTag     = regexp.MustCompile(`<[a-z][^>]*>`)
	reDescribedBy = regexp.MustCompile(` aria-describedby="([^"]*)"`)
)

// checkFocus reports a page that takes the admin anywhere but to what a refusal marked: the first
// field marked invalid or, with none marked, an alert. A page that refused nothing focuses nothing,
// so its confirmation stays in view.
func checkFocus(body string) error {
	var invalid string
	var focused []string
	for _, tag := range reOpenTag.FindAllString(body, -1) {
		if invalid == "" && strings.Contains(tag, ` aria-invalid="true"`) {
			invalid = tag
		}
		if strings.Contains(tag, " autofocus") {
			focused = append(focused, tag)
		}
	}
	switch {
	case len(focused) > 1:
		return fmt.Errorf("%d elements carry autofocus, want one at most: %q", len(focused), focused)
	case invalid != "" && (len(focused) == 0 || focused[0] != invalid):
		return fmt.Errorf("autofocus is on %q, want it on the first invalid field %s", focused, invalid)
	case invalid == "" && len(focused) == 1 && !strings.Contains(focused[0], ` role="alert"`):
		return fmt.Errorf("autofocus is on %s, which is neither an invalid field nor an alert", focused[0])
	case invalid != "" && !describedByError(body, invalid):
		return fmt.Errorf("the focused field %s is not described by its error, so a screen reader names the field and not what is wrong", invalid)
	}
	return nil
}

func describedByError(body, tag string) bool {
	m := reDescribedBy.FindStringSubmatch(tag)
	if m == nil {
		return false
	}
	for id := range strings.FieldsSeq(m[1]) {
		if strings.Contains(body, `<p class="error" id="`+id+`">`) {
			return true
		}
	}
	return false
}

// focus is the opening tag of the element the page focuses as it loads, "" when none.
func focus(body string) string {
	for _, tag := range reOpenTag.FindAllString(body, -1) {
		if strings.Contains(tag, " autofocus") {
			return tag
		}
	}
	return ""
}

// alert is the opening tag of the notice with that title, "" unless the page announces one.
func alert(body, title string) string {
	re := regexp.MustCompile(`(<div class="notice tone-danger" role="alert"[^>]*>)\s*<p class="notice-title">(?:<svg.*?</svg>)?` + regexp.QuoteMeta(title) + `</p>`)
	if m := re.FindStringSubmatch(body); m != nil {
		return m[1]
	}
	return ""
}

func TestCheckFocus(t *testing.T) {
	const invalid, second, alert = `<input id="a" aria-invalid="true" aria-describedby="a-help a-err">`, `<input id="b" aria-invalid="true">`, `<div role="alert">`
	const why = `<p class="error" id="a-err">`
	focused := func(tag string) string { return strings.Replace(tag, ">", " autofocus>", 1) }
	tests := []struct {
		name, body string
		ok         bool
	}{
		{"nothing refused", `<input id="a">`, true},
		{"the first invalid field", focused(invalid) + why + second, true},
		{"an alert with no field marked", focused(alert) + `<input id="a">`, true},
		{"no focus on a refusal", invalid + why, false},
		{"the second invalid field", invalid + why + focused(second), false},
		{"two fields", focused(invalid) + why + focused(second), false},
		{"an alert above a marked field", focused(alert) + invalid + why, false},
		{"a field its error does not describe", focused(invalid), false},
		{"a field nothing is wrong with", `<input id="a" autofocus>`, false},
	}
	for _, tt := range tests {
		if err := checkFocus(tt.body); (err == nil) != tt.ok {
			t.Errorf("checkFocus(%s) = %v, want ok %t", tt.name, err, tt.ok)
		}
	}
}

type target struct{ method, path string }

func targets(body string) []target {
	var out []target
	add := func(method, raw string) {
		raw = html.UnescapeString(raw)
		if raw == "" || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
			return
		}
		if u, err := url.Parse(raw); err == nil {
			u.Fragment = ""
			out = append(out, target{method, u.String()})
		}
	}
	for _, m := range reAnchor.FindAllStringSubmatch(body, -1) {
		add(http.MethodGet, m[1])
	}
	for _, tag := range reForm.FindAllString(body, -1) {
		method, action := http.MethodGet, ""
		for _, a := range reAttr.FindAllStringSubmatch(tag, -1) {
			if a[1] == "method" {
				method = strings.ToUpper(a[2])
			} else {
				action = a[2]
			}
		}
		add(method, action)
	}
	return out
}

// Every link and form leads to a route answering its method. Forms are sent without their token, which the guard
// refuses with 403 and which no route answers with 404.
func TestEveryLinkLeadsSomewhere(t *testing.T) {
	ready := &fakeReady{has: true, report: preflight.Report{At: t0, Findings: []preflight.Finding{
		{Check: "dns", Status: preflight.Fail, Detail: "the wildcard record is missing"},
	}}}
	e := newEnv(t, func(d *dashboard.Deps, _ *dashboard.Options) {
		d.Ready = ready
		d.Backup = fakeBackup{estimate: backup.Estimate{DatabaseBytes: 1 << 20}}
		d.Settings = func() map[string]any { return map[string]any{"base_domain": "art.test"} }
	})
	ctx := context.Background()
	e.person("boss", user.RoleAdmin)
	e.person("ana", "")
	if _, _, _, err := e.users.Invite(asAdmin(), user.InviteRequest{Handle: "ben"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.users.IssueLink(asAdmin(), "ana", user.PurposeReset, false); err != nil {
		t.Fatal(err)
	}
	if err := e.users.LinkIdentity(asAdmin(), "ana", "https://idp.example", "subject-1", "ana@idp.example"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.users.IssueKey(asAdmin(), user.IssueKeyRequest{Handle: "ana", Label: "laptop"}); err != nil {
		t.Fatal(err)
	}
	e.peopleConnectApp("ana", "Agent")
	e.publish("ana", "report")
	e.addVersion("ana", "report", "<h1>two</h1>")
	ana := artifact.Actor{Handle: "ana"}
	if _, _, err := e.shares.CreateShareLink(ctx, ana, "report", "for the board", time.Hour, ""); err != nil {
		t.Fatal(err)
	}
	e.publish("ana", "old")
	if err := e.artifacts.Delete(ctx, ana, "old", false); err != nil {
		t.Fatal(err)
	}
	e.publish("boss", "notes")
	if _, err := e.pubs.Add(asAdmin(), publisher.AddRequest{Issuer: "github", Repository: "acme/site", Handle: "ana", Slugs: []string{"site-*"}}); err != nil {
		t.Fatal(err)
	}

	b := e.signedIn("boss")
	start := []string{"/", "/people", "/people/ana", "/people/ben", "/pages", "/pages/report", "/pages/old", "/bin", "/publishers", "/activity", "/system"}
	seen := map[target]bool{}
	checked := 0
	check := func(from string, body string, follow bool) (next []string) {
		for _, tg := range targets(body) {
			if seen[tg] {
				continue
			}
			seen[tg] = true
			checked++
			switch tg.method {
			case http.MethodGet:
				r := b.navigate(tg.path)
				if r.StatusCode == http.StatusNotFound || r.StatusCode == http.StatusMethodNotAllowed {
					t.Errorf("%s links to %s, which answers %d", from, tg.path, r.StatusCode)
				}
				if follow && r.StatusCode == http.StatusOK && strings.HasPrefix(r.Header.Get("Content-Type"), "text/html") {
					next = append(next, tg.path)
				}
			case http.MethodPost:
				r := b.post(tg.path, url.Values{"form_token": {"not-the-token"}})
				if r.StatusCode != http.StatusForbidden {
					t.Errorf("%s posts to %s, which answers %d without the form's token, want the 403 of a route that is there", from, tg.path, r.StatusCode)
				}
			default:
				t.Errorf("%s has a form with the method %s", from, tg.method)
			}
		}
		return next
	}
	var second []string
	for _, path := range start {
		second = append(second, check(path, b.get(path).body, true)...)
	}
	for _, path := range second {
		check(path, b.get(path).body, false)
	}
	// Fewer means the walk has stopped reading the pages.
	if checked < 60 {
		t.Errorf("the walk checked %d links and forms", checked)
	}
	for _, want := range []target{
		{http.MethodGet, "/invites/new"}, {http.MethodGet, "/bin"}, {http.MethodGet, "/people/ana/handover"},
		{http.MethodPost, "/people/ana/handover"}, {http.MethodPost, "/people/ana/identities/unlink"},
		{http.MethodPost, "/system/backup"}, {http.MethodPost, "/session/signout"},
		{http.MethodGet, "/publishers/new"}, {http.MethodPost, "/publishers/new"}, {http.MethodPost, "/publishers/1/remove"},
	} {
		if !seen[want] {
			t.Errorf("the walk never met %s %s", want.method, want.path)
		}
	}
}

// sortableCells fails unless every cell under a time or number header holds what the theme's script sorts by: a
// data-value, a <time datetime>, a bare number, or words without a digit, such as "never", which sort last.
func sortableCells(t *testing.T, what, body string) {
	t.Helper()
	for _, table := range reTable.FindAllString(body, -1) {
		var kinds []string
		for _, th := range reHead.FindAllStringSubmatch(table, -1) {
			kind := ""
			if m := reSort.FindStringSubmatch(th[1]); m != nil {
				kind = m[1]
			}
			kinds = append(kinds, kind)
		}
		tbody := reRow.FindString(table)
		for _, tr := range reTR.FindAllStringSubmatch(tbody, -1) {
			for i, td := range reCell.FindAllStringSubmatch(tr[1], -1) {
				if i >= len(kinds) || (kinds[i] != "time" && kinds[i] != "number") || strings.Contains(td[1], ` data-value="`) {
					continue
				}
				text := strings.TrimSpace(reTag.ReplaceAllString(td[2], ""))
				if !strings.ContainsAny(text, "0123456789") {
					continue
				}
				if kinds[i] == "time" && strings.Contains(td[2], `<time datetime="`) {
					continue
				}
				if kinds[i] == "number" && reBareNumber.MatchString(text) {
					continue
				}
				t.Errorf("%s sorts a %s column over a cell it cannot read: %q", what, kinds[i], text)
			}
		}
	}
}
