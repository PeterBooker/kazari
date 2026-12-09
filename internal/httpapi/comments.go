package httpapi

import (
	"context"
	"net/http"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
)

// Comments is the comment layer as the artifact routes show it.
type Comments interface {
	// Answering runs before a version is written: it refuses threads p may not resolve.
	Answering(ctx context.Context, p auth.Principal, slug string, threads []int) error
	// Answered resolves the threads a version answers and reports the artifact's open
	// threads; nil for a credential that may not read them.
	Answered(ctx context.Context, p auth.Principal, slug string, version int, threads []int) (*artifact.CommentReport, error)
	// Count sets OpenThreads on artifacts whose comments p may read.
	Count(ctx context.Context, p auth.Principal, items []artifact.View) error
}

type noComments struct{}

func (noComments) Answering(context.Context, auth.Principal, string, []int) error { return nil }

func (noComments) Answered(context.Context, auth.Principal, string, int, []int) (*artifact.CommentReport, error) {
	return nil, nil
}

func (noComments) Count(context.Context, auth.Principal, []artifact.View) error { return nil }

// ViewCounter shows page views on the artifact records.
type ViewCounter interface {
	// Count sets Views30d on artifacts whose views p may read.
	Count(ctx context.Context, p auth.Principal, items []artifact.View) error
}

type noViews struct{}

func (noViews) Count(context.Context, auth.Principal, []artifact.View) error { return nil }

// annotate sets what the comment layer and page views add to the artifact records.
func annotate(ctx context.Context, c Comments, v ViewCounter, p auth.Principal, items []artifact.View) error {
	if err := c.Count(ctx, p, items); err != nil {
		return err
	}
	return v.Count(ctx, p, items)
}

// answered runs after the version is stored, which is there whatever becomes of
// the request, so the threads it answers are resolved even when the request has ended.
func (h *userAPI) answered(r *http.Request, p auth.Principal, slug string, version int, threads []int) (*artifact.CommentReport, error) {
	return h.d.Comments.Answered(context.WithoutCancel(r.Context()), p, slug, version, threads)
}
