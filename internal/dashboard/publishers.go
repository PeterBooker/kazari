package dashboard

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/publisher"
	"github.com/PeterBooker/kazari/internal/user"
)

var publishersFlashes = map[string]string{
	"publishers-added":   "The publisher is added. The repository's next CI job can get a key.",
	"publishers-removed": "The publisher is removed. Its jobs get no new key.",
}

const docsPublishersURL = "https://kazari.io/docs/identity/#publishing-from-ci-without-a-stored-key"

func publishersPage(title string) page { return page{Title: title, Nav: "publishers"} }

func (s *server) publishersRoutes(mux *http.ServeMux) {
	if s.d.Publishers == nil {
		return
	}
	s.view(mux, "GET /publishers", s.publishersList)
	s.view(mux, "GET /publishers/new", s.publishersForm)
	s.action(mux, "POST /publishers/new", s.publishersAdd)
	s.view(mux, "GET /publishers/{id}/remove", s.publishersRemoveConfirm)
	s.action(mux, "POST /publishers/{id}/remove", s.publishersRemove)
}

type publisherRow struct {
	publisher.Publisher
}

func (p publisherRow) IssuerName() string { return issuerName(p.Issuer) }

func (p publisherRow) TTLWords() string { return publisher.FormatTTL(p.TTL) }

func issuerName(issuer string) string {
	switch issuer {
	case publisher.GitHubIssuer:
		return "GitHub Actions"
	case publisher.GitLabIssuer:
		return "GitLab.com"
	}
	return issuer
}

type publishersData struct {
	Rows []publisherRow
	Docs string
}

func (s *server) publishersList(w http.ResponseWriter, r *http.Request, c *request) error {
	all, err := s.d.Publishers.List(r.Context())
	if err != nil {
		return err
	}
	d := publishersData{Docs: docsPublishersURL}
	for _, p := range all {
		d.Rows = append(d.Rows, publisherRow{p})
	}
	return s.render(w, r, c, http.StatusOK, "publishers", publishersPage("Trusted publishers"), d)
}

// The issuer choices; "other" takes the address typed beside it.
const (
	issuerGitHub = "github"
	issuerGitLab = "gitlab"
	issuerOther  = "other"
)

type publisherForm struct {
	Issuer, IssuerURL, Repository, Handle, Slugs, TTL string
	Scopes                                            []peopleScope
	People                                            []user.User
	MinTTL, MaxTTL, DefaultTTL                        string
	// Errors is by field: issuer, repository, handle, slugs, scopes, ttl, or form for what belongs to no field.
	Errors map[string]string
}

func (s *server) newPublisherForm(r *http.Request) (publisherForm, error) {
	users, err := s.d.Users.ListUsers(r.Context())
	if err != nil {
		return publisherForm{}, err
	}
	f := publisherForm{
		Issuer: issuerGitHub, MinTTL: publisher.FormatTTL(publisher.MinTTL), MaxTTL: publisher.FormatTTL(publisher.MaxTTL),
		DefaultTTL: publisher.FormatTTL(publisher.DefaultTTL),
	}
	for _, u := range users {
		if u.DisabledAt == nil {
			f.People = append(f.People, u)
		}
	}
	for _, sc := range auth.MemberScopes {
		f.Scopes = append(f.Scopes, peopleScope{Name: sc, Description: peopleScopeNames[sc], Checked: sc == auth.ScopeRead || sc == auth.ScopeWrite})
	}
	return f, nil
}

func (s *server) publishersForm(w http.ResponseWriter, r *http.Request, c *request) error {
	f, err := s.newPublisherForm(r)
	if err != nil {
		return err
	}
	return s.render(w, r, c, http.StatusOK, "publishers-new", publishersPage("Add a trusted publisher"), f)
}

func (s *server) publishersAdd(w http.ResponseWriter, r *http.Request, c *request) error {
	f, err := s.newPublisherForm(r)
	if err != nil {
		return err
	}
	form := r.PostForm
	f.Issuer, f.IssuerURL = form.Get("issuer"), strings.TrimSpace(form.Get("issuer_url"))
	f.Repository, f.Handle = strings.TrimSpace(form.Get("repository")), form.Get("handle")
	f.Slugs, f.TTL = strings.TrimSpace(form.Get("slugs")), strings.TrimSpace(form.Get("ttl"))
	req := publisher.AddRequest{Issuer: f.Issuer, Repository: f.Repository, Handle: f.Handle,
		Slugs: strings.FieldsFunc(f.Slugs, func(c rune) bool { return c == ',' || c == ' ' || c == '\n' || c == '\r' || c == '\t' })}
	for i := range f.Scopes {
		f.Scopes[i].Checked = slices.Contains(form["scopes"], f.Scopes[i].Name)
		if f.Scopes[i].Checked {
			req.Scopes = append(req.Scopes, f.Scopes[i].Name)
		}
	}

	// Every field the form can check is checked before anything is made, so one answer names every mistake.
	f.Errors = map[string]string{}
	switch f.Issuer {
	case issuerGitHub, issuerGitLab:
	case issuerOther:
		if f.IssuerURL == "" {
			f.Errors["issuer"] = "Enter the https address of the issuer, as its tokens name it."
		}
		req.Issuer = f.IssuerURL
	default:
		f.Errors["issuer"] = "Choose where the CI's tokens come from."
	}
	if f.Repository == "" {
		f.Errors["repository"] = "Enter the repository, such as acme/site."
	}
	if f.Handle == "" {
		f.Errors["handle"] = "Choose the person the jobs publish as."
	}
	switch {
	case len(req.Slugs) == 0:
		f.Errors["slugs"] = "Name the pages the jobs may publish, such as site-pr-*."
	case artifact.ValidateSlugPatterns(req.Slugs) != nil:
		f.Errors["slugs"] = "Write each as the first part of a page's address, or its start followed by *, such as site-pr-*."
	}
	// With none ticked the service would choose its default, which the form did not offer.
	if len(req.Scopes) == 0 {
		f.Errors["scopes"] = "Tick at least one thing a job's key may do."
	}
	if req.TTL, err = artifact.ParseDuration("ttl", f.TTL); err != nil {
		f.Errors["ttl"] = "Enter a duration such as 30m or 2h, or leave it empty."
	}

	if len(f.Errors) == 0 {
		_, err := s.d.Publishers.Add(r.Context(), req)
		switch {
		case err == nil:
			return s.done(w, r, "/publishers", "publishers-added")
		case errors.Is(err, publisher.ErrExists):
			f.Errors["repository"] = "This repository has a publisher at that issuer already. Remove it first to change it."
		case errors.Is(err, user.ErrNotFound):
			f.Errors["handle"] = "That person no longer exists. Choose another."
		case errors.Is(err, publisher.ErrInvalid):
			f.Errors["form"] = asSentence(strings.TrimPrefix(err.Error(), publisher.ErrInvalid.Error()+": "))
		default:
			return err
		}
	}
	return s.render(w, r, c, http.StatusUnprocessableEntity, "publishers-new", publishersPage("Add a trusted publisher"), f)
}

func (s *server) publisherOf(r *http.Request) (*publisher.Publisher, error) {
	missing := notFound("There is no such publisher. It may have been removed already.")
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return nil, missing
	}
	all, err := s.d.Publishers.List(r.Context())
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].ID == id {
			return &all[i], nil
		}
	}
	return nil, missing
}

func (s *server) publishersRemoveConfirm(w http.ResponseWriter, r *http.Request, c *request) error {
	p, err := s.publisherOf(r)
	if err != nil {
		return err
	}
	return s.confirm(w, r, c, confirmation{
		Publisher:  p.Repository,
		Title:      "Remove the publisher of " + p.Repository,
		Lede:       "CI jobs of " + p.Repository + " (" + issuerName(p.Issuer) + ") stop getting keys that act as " + p.Handle + ".",
		EndsTitle:  "What ends",
		Ends:       []string{"The repository's next job gets no key: its exchange is refused."},
		StaysTitle: "What stays",
		Stays: []string{
			"Keys its jobs already hold, until they expire, at most " + publisher.FormatTTL(p.TTL) + " after they were issued. " +
				"To end them sooner, revoke them on the page of " + p.Handle + ", where each is labelled with the repository.",
			"The pages its jobs published, which " + p.Handle + " owns.",
			"The way back: add the repository again.",
		},
		Action: "/publishers/" + strconv.FormatInt(p.ID, 10) + "/remove", Button: "Remove the publisher", Danger: true, Cancel: "/publishers",
	})
}

func (s *server) publishersRemove(w http.ResponseWriter, r *http.Request, _ *request) error {
	p, err := s.publisherOf(r)
	if err != nil {
		return err
	}
	if err := s.d.Publishers.Remove(r.Context(), p.ID); err != nil && !errors.Is(err, publisher.ErrNotFound) {
		return err
	}
	return s.done(w, r, "/publishers", "publishers-removed")
}
