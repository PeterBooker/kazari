package dashboard

import "net/http"

// confirmation is the page shown before a change that ends something; People, Pages and Publishers share it.
type confirmation struct {
	// Slug or Handle is what the change is about, for the way back; both empty is a change under People about nobody yet.
	Slug, Handle string
	// Publisher is the repository of a trusted publisher, when the change is about one.
	Publisher  string
	Title      string
	Lede       string
	EndsTitle  string
	Ends       []string
	StaysTitle string
	Stays      []string
	Select     *confirmSelect
	Check      *confirmCheck
	Hidden     map[string]string
	Note       string // why there is no option, when there is none
	Action     string // where the form posts to
	Button     string
	Danger     bool
	Cancel     string
}

type confirmSelect struct {
	Name, Label, Help string
	Required          bool
	Options           []confirmOption
}

type confirmOption struct {
	Value, Label string
	Selected     bool
}

type confirmCheck struct {
	Name, Label, Help string
	Legend            string
	Checked           bool
}

func (c confirmation) nav() string {
	switch {
	case c.Slug != "":
		return "pages"
	case c.Publisher != "":
		return "publishers"
	}
	return "people"
}

func (s *server) confirm(w http.ResponseWriter, r *http.Request, c *request, d confirmation) error {
	return s.render(w, r, c, http.StatusOK, "confirm", page{Title: d.Title, Nav: d.nav()}, d)
}

type shownOnce struct {
	Slug, Handle string
	Title        string
	Lede         string
	Label        string // of the field that holds the secret
	Value        string
	Button       string
	Notes        []string
	Snippets     []snippet
	Back         string // what the way back is called
}

type snippet struct {
	ID, Title, Text, Button string
}

// The response is never stored, and the secret goes nowhere else: not into a redirect, a cookie or a flash.
func (s *server) showOnce(w http.ResponseWriter, r *http.Request, c *request, d shownOnce) error {
	nav := "people"
	if d.Slug != "" {
		nav = "pages"
	}
	w.Header().Set("Cache-Control", "no-store")
	return s.render(w, r, c, http.StatusOK, "once", page{Title: d.Title, Nav: nav}, d)
}
