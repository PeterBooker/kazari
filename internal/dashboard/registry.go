package dashboard

import (
	"net/http"
	"strings"
)

// Registry holds the pages features add to the dashboard and the places they add to
// its navigation, after its own.
type Registry struct {
	pages []Page
	nav   []Destination
}

// Page is served to a signed-in admin; a POST also needs the session's form token.
type Page struct {
	Pattern string
	Handler http.Handler
}

type Destination struct {
	Label string
	Href  string
}

func (g *Registry) AddPages(pages ...Page) { g.pages = append(g.pages, pages...) }

func (g *Registry) AddNav(nav ...Destination) { g.nav = append(g.nav, nav...) }

// Pages is nil for a nil Registry.
func (g *Registry) Pages() []Page {
	if g == nil {
		return nil
	}
	return g.pages
}

// Nav is nil for a nil Registry.
func (g *Registry) Nav() []Destination {
	if g == nil {
		return nil
	}
	return g.nav
}

func (s *server) featureRoutes(mux *http.ServeMux) {
	for _, p := range s.d.Features.Pages() {
		serve := func(w http.ResponseWriter, r *http.Request, _ *request) error {
			p.Handler.ServeHTTP(w, r)
			return nil
		}
		if strings.HasPrefix(p.Pattern, "POST ") {
			s.action(mux, p.Pattern, serve)
			continue
		}
		s.view(mux, p.Pattern, serve)
	}
}
