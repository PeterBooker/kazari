package views

import (
	"context"
	"log/slog"
	"time"

	"github.com/PeterBooker/kazari/internal/httpx"
	"github.com/PeterBooker/kazari/internal/mcpx"
	"github.com/PeterBooker/kazari/internal/scheduler"
)

const (
	// FlushEvery: a minute of views is what a crash loses.
	FlushEvery = time.Minute
	PruneEvery = 24 * time.Hour
)

// Deps are what the views surfaces serve from; with analytics off Service and Recorder are nil.
type Deps struct {
	Service  *Service
	Recorder *Recorder
	Logger   *slog.Logger
}

// Register adds the views routes to the user and admin APIs, which answer that analytics is off while it is,
// and while it is on the get_views tool and the jobs.
func Register(d Deps, routes *httpx.Registry, tools *mcpx.Registry, jobs *scheduler.Registry) {
	routes.Add(rest{d.Service}.routes()...)
	routes.AddAdmin(rest{d.Service}.adminRoutes()...)
	if d.Service == nil {
		return
	}
	mcpTools{d.Service}.register(tools)
	if d.Recorder == nil {
		return
	}
	log := d.Logger
	if log == nil {
		log = slog.Default()
	}
	jobs.Add(
		scheduler.Job{Name: "views-flush", About: "Saves the page views counted in the last minute.", Every: FlushEvery, Run: d.Recorder.Flush},
		scheduler.Job{Name: "views-prune", About: "Deletes daily view counts older than analytics.retention.", Every: PruneEvery, Run: func(ctx context.Context) error {
			n, err := d.Service.Prune(ctx)
			if n > 0 {
				log.InfoContext(ctx, "views pruned", "rows", n)
			}
			return err
		}},
	)
}
