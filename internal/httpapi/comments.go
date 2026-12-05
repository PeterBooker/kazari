package httpapi

import (
	"context"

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
