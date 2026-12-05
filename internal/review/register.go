package review

import "github.com/PeterBooker/kazari/internal/httpx"

// Deps are what review's surfaces serve from.
type Deps struct {
	Service *Service
}

// Register adds review's routes to the user API.
func Register(d Deps, routes *httpx.Registry) {
	routes.Add(rest{d.Service}.routes()...)
}
