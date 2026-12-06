package dashboard_test

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/dashboard"
	"github.com/PeterBooker/kazari/internal/publisher"
	"github.com/PeterBooker/kazari/internal/user"
)

func publisherForm(repository, handle, slugs string) url.Values {
	return url.Values{"issuer": {"github"}, "repository": {repository}, "handle": {handle}, "slugs": {slugs},
		"scopes": {auth.ScopeRead, auth.ScopeWrite}}
}

func TestPublishersAdd(t *testing.T) {
	e := newEnv(t, nil)
	e.person("boss", user.RoleAdmin)
	e.person("ci", "")
	b := e.signedIn("boss")

	r := b.get("/publishers")
	strictMarkup(t, "the publishers page with none", r.body)
	for _, want := range []string{`aria-current="page">Publishers`, "No repository publishes from CI yet", `href="/publishers/new"`,
		`href="https://kazari.io/docs/identity/#publishing-from-ci-without-a-stored-key"`} {
		if !strings.Contains(r.body, want) {
			t.Errorf("the publishers page with none lacks %q", want)
		}
	}

	r = b.get("/publishers/new")
	strictMarkup(t, "the publisher form", r.body)
	for _, want := range []string{`action="/publishers/new"`, `<option value="ci">ci</option>`, `<option value="boss">boss</option>`,
		`name="scopes" value="artifacts:read" checked`, `name="scopes" value="artifacts:write" checked`,
		`name="scopes" value="artifacts:delete">`, "From 5m to 24h", `placeholder="1h"`} {
		if !strings.Contains(r.body, want) {
			t.Errorf("the publisher form lacks %q", want)
		}
	}
	if strings.Contains(r.body, `value="`+auth.ScopeAdmin+`"`) {
		t.Error("the publisher form offers the admin scope")
	}

	form := publisherForm(" acme/site ", "ci", "site-pr-* site")
	form["scopes"] = append(form["scopes"], auth.ScopeShare)
	form.Set("ttl", "30m")
	r = b.post("/publishers/new", form)
	if r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/publishers" {
		t.Fatalf("POST /publishers/new = %d to %q, want 303 to /publishers: %s", r.StatusCode, r.Header.Get("Location"), r.body)
	}
	all, err := e.pubs.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 {
		t.Fatalf("List() after the form = %d publishers, want 1", len(all))
	}
	got := all[0]
	want := publisher.Publisher{ID: got.ID, Issuer: publisher.GitHubIssuer, Repository: "acme/site", Handle: "ci",
		Slugs: []string{"site-pr-*", "site"}, Scopes: []string{auth.ScopeRead, auth.ScopeWrite, auth.ScopeShare},
		TTL: 30 * time.Minute, CreatedBy: "boss", CreatedAt: t0}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("the added publisher (-want +got):\n%s", diff)
	}
	if ev := e.events(audit.PublisherCreate); len(ev) != 1 || ev[0].Actor != "boss" {
		t.Errorf("publisher.create events = %+v, want one by boss", ev)
	}

	r = b.get("/publishers")
	strictMarkup(t, "the publishers page", r.body)
	for _, want := range []string{"The publisher is added", `<span class="mono">acme/site</span>`, "GitHub Actions",
		`href="/people/ci"`, "site-pr-*, site", "Create and update pages", "30m", "by <span class=\"mono\">boss</span>", "never",
		`href="/publishers/` + strconv.FormatInt(got.ID, 10) + `/remove"`} {
		if !strings.Contains(r.body, want) {
			t.Errorf("the publishers page lacks %q", want)
		}
	}
}

func TestPublishersAddOtherIssuer(t *testing.T) {
	e := newEnv(t, nil)
	e.person("boss", user.RoleAdmin)
	b := e.signedIn("boss")
	b.get("/publishers/new")
	form := publisherForm("acme/web/site", "boss", "web-*")
	form.Set("issuer", "other")
	form.Set("issuer_url", "https://gitlab.example.com")
	if r := b.post("/publishers/new", form); r.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /publishers/new with another issuer = %d: %s", r.StatusCode, r.body)
	}
	all, err := e.pubs.List(context.Background())
	if err != nil || len(all) != 1 || all[0].Issuer != "https://gitlab.example.com" {
		t.Fatalf("List() = %+v, %v, want the publisher at https://gitlab.example.com", all, err)
	}
	if r := b.get("/publishers"); !strings.Contains(r.body, "https://gitlab.example.com") {
		t.Errorf("the publishers page does not name the issuer: %s", r.body)
	}
}

func TestPublishersAddRefused(t *testing.T) {
	e := newEnv(t, nil)
	e.person("boss", user.RoleAdmin)
	if _, err := e.pubs.Add(asAdmin(), publisher.AddRequest{Issuer: "github", Repository: "acme/taken", Handle: "boss", Slugs: []string{"taken"}}); err != nil {
		t.Fatal(err)
	}
	b := e.signedIn("boss")
	b.get("/publishers/new")
	tests := []struct {
		name   string
		change func(url.Values)
		// errors are the fields marked, form a refusal of the whole form.
		errors []string
		form   string
	}{
		{name: "empty", change: func(v url.Values) {
			v.Del("repository")
			v.Del("handle")
			v.Del("slugs")
			v.Del("scopes")
		}, errors: []string{"repository", "handle", "slugs", "scopes"}},
		{name: "another issuer without its address", change: func(v url.Values) { v.Set("issuer", "other") }, errors: []string{"issuer"}},
		{name: "an issuer the form does not offer", change: func(v url.Values) { v.Set("issuer", "https://idp.example") }, errors: []string{"issuer"}},
		{name: "a slug pattern", change: func(v url.Values) { v.Set("slugs", "*") }, errors: []string{"slugs"}},
		{name: "a lifetime", change: func(v url.Values) { v.Set("ttl", "soon") }, errors: []string{"ttl"}},
		{name: "a repository taken", change: func(v url.Values) { v.Set("repository", "acme/taken") }, errors: []string{"repository"}},
		{name: "a lifetime too long", change: func(v url.Values) { v.Set("ttl", "48h") }, form: "key lasts from 5m to 24h."},
		{name: "a repository without an owner", change: func(v url.Values) { v.Set("repository", "site") }, form: "must be an owner and a name"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			form := publisherForm("acme/site", "boss", "site-*")
			tt.change(form)
			r := b.post("/publishers/new", form)
			if r.StatusCode != http.StatusUnprocessableEntity {
				t.Fatalf("POST /publishers/new = %d, want 422: %s", r.StatusCode, r.body)
			}
			strictMarkup(t, "the refused publisher form", r.body)
			if !strings.Contains(r.body, "No publisher was added") {
				t.Errorf("the refused form does not say nothing was added")
			}
			for _, field := range []string{"issuer", "repository", "handle", "slugs", "scopes", "ttl"} {
				marked := strings.Contains(r.body, `id="publisher-`+field+`-err"`)
				if want := slices.Contains(tt.errors, field); marked != want {
					t.Errorf("the field %s is marked: %v, want %v", field, marked, want)
				}
			}
			if tt.form != "" && !strings.Contains(r.body, tt.form) {
				t.Errorf("the refused form lacks %q", tt.form)
			}
			if form.Get("repository") != "" && !strings.Contains(r.body, `value="`+form.Get("repository")+`"`) {
				t.Errorf("the refused form forgot the repository %q", form.Get("repository"))
			}
		})
	}
	if all, err := e.pubs.List(context.Background()); err != nil || len(all) != 1 {
		t.Errorf("List() after the refusals = %d publishers, %v, want the one there before", len(all), err)
	}
}

func TestPublishersRemove(t *testing.T) {
	e := newEnv(t, nil)
	e.person("boss", user.RoleAdmin)
	e.person("ci", "")
	p, err := e.pubs.Add(asAdmin(), publisher.AddRequest{Issuer: "gitlab", Repository: "acme/web/site", Handle: "ci", Slugs: []string{"web-*"}, TTL: 2 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	b := e.signedIn("boss")
	path := "/publishers/" + strconv.FormatInt(p.ID, 10) + "/remove"

	r := b.get(path)
	strictMarkup(t, "the remove confirmation", r.body)
	for _, want := range []string{`aria-current="page">Publishers`, `<a href="/publishers">Publishers</a>`, "acme/web/site", "GitLab.com",
		"at most 2h after they were issued", "the page of ci", `action="` + path + `"`, "Remove the publisher", `href="/publishers">Cancel`} {
		if !strings.Contains(r.body, want) {
			t.Errorf("the remove confirmation lacks %q", want)
		}
	}

	r = b.post(path, nil)
	if r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/publishers" {
		t.Fatalf("POST %s = %d to %q, want 303 to /publishers", path, r.StatusCode, r.Header.Get("Location"))
	}
	if all, err := e.pubs.List(context.Background()); err != nil || len(all) != 0 {
		t.Errorf("List() after the removal = %+v, %v, want none", all, err)
	}
	if ev := e.events(audit.PublisherDelete); len(ev) != 1 || ev[0].Actor != "boss" {
		t.Errorf("publisher.delete events = %+v, want one by boss", ev)
	}
	if r := b.get("/publishers"); !strings.Contains(r.body, "The publisher is removed") {
		t.Errorf("the publishers page after the removal lacks its confirmation")
	}

	for _, missing := range []string{path, "/publishers/not-a-number/remove"} {
		if r := b.navigate(missing); r.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", missing, r.StatusCode)
		}
		if r := b.post(missing, nil); r.StatusCode != http.StatusNotFound {
			t.Errorf("POST %s = %d, want 404", missing, r.StatusCode)
		}
	}
}

func TestPublishersOff(t *testing.T) {
	e := newEnv(t, func(d *dashboard.Deps, _ *dashboard.Options) { d.Publishers = nil })
	e.person("boss", user.RoleAdmin)
	b := e.signedIn("boss")
	if r := b.get("/"); strings.Contains(r.body, `href="/publishers"`) {
		t.Error("the navigation offers Publishers without the service")
	}
	if r := b.navigate("/publishers"); r.StatusCode != http.StatusNotFound {
		t.Errorf("GET /publishers without the service = %d, want 404", r.StatusCode)
	}
}
