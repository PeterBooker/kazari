package artifact

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/PeterBooker/kazari/internal/audit"
)

// ImportRequest: Files win over the snapshot's on a path clash.
type ImportRequest struct {
	URL         string
	Slug        string
	Name        string // defaults to the page title
	Description string // defaults to the page's meta description
	Visibility  Visibility
	Metadata    map[string]string
	Review      bool
	Locked      bool
	Label       string
	KeepScripts bool
	Files       []FileInput
}

type ImportReport struct {
	Source         string
	Fetched        int
	Skipped        []SkippedFetch
	ScriptsRemoved int
	Notes          []string
	Outline        []Landmark
}

type SkippedFetch struct {
	URL    string `json:"url"`
	Reason string `json:"reason"`
}

type Landmark struct {
	Line    int    `json:"line"`
	Tag     string `json:"tag"`
	Heading string `json:"heading,omitempty"`
}

type Snapshot struct {
	Title       string
	Description string
	Files       []FileInput
	Report      ImportReport
	Close       func() error
}

type PageSource interface {
	Take(ctx context.Context, url string, keepScripts bool) (*Snapshot, error)
}

func (s *Service) Import(ctx context.Context, actor Actor, req ImportRequest) (_ *Artifact, v *Version, report *ImportReport, err error) {
	ctx, span := s.span(ctx, "artifact.import", req.Slug)
	defer func() {
		s.published(ctx, publishImport, v, err)
		countOutcome(ctx, s.m.imports, err)
		versionAttrs(span, v)
		importAttrs(span, report)
		endSpan(span, err)
	}()
	if s.opts.Pages == nil {
		return nil, nil, nil, Errorf(ErrForbidden, "fetching URLs is disabled on this instance")
	}
	if actor.Handle == "" {
		return nil, nil, nil, Errorf(ErrForbidden, "an authenticated actor is required")
	}
	if err := checkSlug(actor, req.Slug); err != nil {
		return nil, nil, nil, err
	}
	// The fetch is the expensive part, so the cheap refusals come first.
	if err := ValidateSlug(req.Slug, s.opts.ReservedSlugs); err != nil {
		return nil, nil, nil, err
	}
	if cur, err := s.store.Get(ctx, req.Slug); err == nil {
		return nil, nil, nil, s.slugTaken(ctx, actor, cur)
	} else if CodeOf(err) != ErrNotFound.Code {
		return nil, nil, nil, err
	}
	if req.Review {
		if err := s.checkReview(); err != nil {
			return nil, nil, nil, err
		}
	}
	snap, err := s.opts.Pages.Take(ctx, req.URL, req.KeepScripts)
	if err != nil {
		return nil, nil, nil, err
	}
	if snap.Close != nil {
		defer func() {
			if err := snap.Close(); err != nil {
				s.opts.Logger.WarnContext(ctx, "artifact: import: remove the snapshot", "slug", req.Slug, "err", err)
			}
		}()
	}
	name, desc := req.Name, req.Description
	if name == "" {
		name = cleanText(snap.Title, NameMaxBytes)
	}
	if name == "" {
		name = req.Slug
	}
	if desc == "" {
		desc = cleanText(snap.Description, DescriptionMaxBytes)
	}
	a, v, err := s.create(ctx, actor, CreateRequest{
		Slug:        req.Slug,
		Name:        name,
		Description: desc,
		Visibility:  req.Visibility,
		Metadata:    req.Metadata,
		Review:      req.Review,
		Locked:      req.Locked,
		Label:       req.Label,
		Files:       MergeFiles(req.Files, snap.Files),
	})
	if err != nil {
		return nil, nil, nil, err
	}
	details := versionDetails(v)
	details["source"] = snap.Report.Source
	s.record(ctx, actor, audit.ArtifactImport, a.Slug, details)
	rep := snap.Report
	return a, v, &rep, nil
}

// MergeFiles returns primary plus the secondary entries whose path it lacks.
func MergeFiles(primary, secondary []FileInput) []FileInput {
	taken := make(map[string]bool, len(primary))
	for _, f := range primary {
		taken[cleanPath(f.Path)] = true
	}
	out := append([]FileInput(nil), primary...)
	for _, f := range secondary {
		if !taken[cleanPath(f.Path)] {
			out = append(out, f)
		}
	}
	return out
}

func cleanPath(p string) string {
	if c, err := ValidatePath(p); err == nil {
		return c
	}
	return p
}

func cleanText(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) || unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	for len(s) > max {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return strings.TrimSpace(s)
}
