package mcpserver

import (
	"context"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
)

// Comments is the comment layer as the artifact tools show it.
type Comments interface {
	// Answering checks before the write that p may resolve the threads it claims to answer.
	Answering(ctx context.Context, p auth.Principal, slug string, threads []int) error
	// Answered resolves the threads a version answers and reports the artifact's open
	// threads, with the sentences the summary adds; nothing for a connection that may not read them.
	Answered(ctx context.Context, p auth.Principal, slug string, version int, threads []int) (*artifact.CommentReport, string, error)
	// Count sets OpenThreads on artifacts whose comments p may read.
	Count(ctx context.Context, p auth.Principal, items []artifact.View) error
}

type noComments struct{}

func (noComments) Answering(context.Context, auth.Principal, string, []int) error { return nil }

func (noComments) Answered(context.Context, auth.Principal, string, int, []int) (*artifact.CommentReport, string, error) {
	return nil, "", nil
}

func (noComments) Count(context.Context, auth.Principal, []artifact.View) error { return nil }

// reviewed resolves the threads the version answers, sets res's comment report and
// returns the summary's added sentences. The version is stored whatever becomes of
// the call, so this does not end with it.
func (b *builder) reviewed(ctx context.Context, p auth.Principal, res *WriteResult, threads []int) (string, error) {
	report, said, err := b.d.Comments.Answered(context.WithoutCancel(ctx), p, res.Slug, res.Version, threads)
	res.Comments = report
	return said, err
}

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
