package review

import (
	"github.com/PeterBooker/kazari/internal/httpx"
	"github.com/PeterBooker/kazari/internal/mcpx"
)

// Deps are what review's surfaces serve from.
type Deps struct {
	Service *Service
}

// Register adds review's routes to the user API and, while review is on, its tools to the MCP server.
func Register(d Deps, routes *httpx.Registry, tools *mcpx.Registry) {
	routes.Add(rest{d.Service}.routes()...)
	mcpTools{d.Service}.register(tools)
}
