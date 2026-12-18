package artifact_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/textedit"
	"github.com/PeterBooker/kazari/internal/wire/wiretest"
)

var links = artifact.Links{URL: func(sub string) string {
	if sub == "" {
		return "https://art.test/"
	}
	return "https://" + sub + ".art.test/"
}}

func day(n int) time.Time { return time.Date(2026, 11, n, 12, 0, 0, 0, time.UTC) }

// A wire field still zero after conversion must be named in unset, so a field forgotten in its conversion fails.
func TestConversions(t *testing.T) {
	a := &artifact.Artifact{
		Slug: "demo", Name: "Demo", Description: "A page", OwnerHandle: "ana", Visibility: artifact.Members,
		Metadata: map[string]string{"team": "docs"}, Review: true, Locked: true,
		PublishedVersion: 2, LatestVersion: 3, SizeBytes: 4096,
		StaleAt: new(day(3)), ExpiresAt: new(day(4)), UnpublishedAt: new(day(5)), DeletedAt: new(day(6)), PurgedAt: new(day(7)),
		CreatedAt: day(1), UpdatedAt: day(2),
	}
	wantArtifact := artifact.View{
		Slug: "demo", Name: "Demo", Description: "A page", Owner: "ana", Visibility: "members",
		Metadata: map[string]string{"team": "docs"}, URL: "https://demo.art.test/", Review: true, Locked: true,
		PublishedVersion: 2, LatestVersion: 3, SizeBytes: 4096,
		StaleAt: new(day(3)), ExpiresAt: new(day(4)), UnpublishedAt: new(day(5)), DeletedAt: new(day(6)), PurgedAt: new(day(7)),
		CreatedAt: day(1), UpdatedAt: day(2),
	}

	v := artifact.Version{ID: 9, Number: 3, Label: "fix", CreatedBy: "ben", CreatedAt: day(2), SizeBytes: 12, Staged: true,
		Files: []artifact.File{{Path: "index.html", Hash: "ab12", Size: 12, ContentType: "text/html"}}}
	wantVersion := artifact.VersionView{Number: 3, Label: "fix", CreatedBy: "ben", CreatedAt: day(2), SizeBytes: 12, Staged: true,
		URL:   "https://demo--v3.art.test/",
		Files: []artifact.FileView{{Path: "index.html", Hash: "ab12", Size: 12, ContentType: "text/html"}}}

	report := &artifact.ImportReport{Source: "https://example.com/", Fetched: 4,
		Skipped:        []artifact.SkippedFetch{{URL: "https://example.com/big.mp4", Reason: "too large"}},
		ScriptsRemoved: 2, Notes: []string{"forms do not submit"},
		Outline: []artifact.Landmark{{Line: 12, Tag: "<main>", Heading: "Welcome"}}}
	wantReport := &artifact.ImportReportView{Source: "https://example.com/", Fetched: 4,
		Skipped:        []artifact.SkippedFetch{{URL: "https://example.com/big.mp4", Reason: "too large"}},
		ScriptsRemoved: 2, Notes: []string{"forms do not submit"},
		Outline: []artifact.Landmark{{Line: 12, Tag: "<main>", Heading: "Welcome"}}}

	sl := &artifact.ShareLink{Prefix: "kzs_ab12", Label: "for the client", CreatedBy: "ana", CreatedAt: day(1), ExpiresAt: day(9),
		RevokedAt: new(day(3)), LastUsedAt: new(day(2)), Uses: 5, HasPassword: true, MayComment: true, Version: 4}
	wantShare := artifact.ShareLinkView{Prefix: "kzs_ab12", Label: "for the client", CreatedBy: "ana", CreatedAt: day(1), ExpiresAt: day(9),
		RevokedAt: new(day(3)), LastUsedAt: new(day(2)), Uses: 5, Password: true, Comment: true, Version: 4}

	tests := []struct {
		name  string
		got   any
		want  any
		unset []string
	}{
		{name: "Artifact", got: links.Artifact(a), want: wantArtifact},
		{
			name: "Artifacts",
			got:  links.Artifacts(artifact.ListPage{Items: []artifact.Artifact{*a}, NextCursor: "next"}),
			want: artifact.List{Items: []artifact.View{wantArtifact}, NextCursor: "next"},
		},
		{
			name:  "Artifacts of an empty page",
			got:   links.Artifacts(artifact.ListPage{}),
			want:  artifact.List{Items: []artifact.View{}},
			unset: []string{"List.NextCursor"},
		},
		{name: "Version", got: links.Version("demo", v), want: wantVersion},
		{
			name:  "Detail",
			got:   links.Detail(a, []artifact.Version{v}),
			want:  artifact.Detail{Artifact: wantArtifact, Versions: []artifact.VersionView{wantVersion}},
			unset: []string{"Detail.NextFilesBefore"},
		},
		{
			name:  "Result",
			got:   links.Result(a, 3),
			want:  artifact.PublishResult{URL: "https://demo.art.test/", Version: 3, VersionURL: "https://demo--v3.art.test/", Artifact: wantArtifact},
			unset: []string{"PublishResult.Comments", "PublishResult.Import", "PublishResult.Staged", "PublishResult.Unchanged", "PublishResult.Warnings"},
		},
		{
			name:  "Result of the published version",
			got:   links.Result(a, 0),
			want:  artifact.PublishResult{URL: "https://demo.art.test/", Version: 2, VersionURL: "https://demo--v2.art.test/", Artifact: wantArtifact},
			unset: []string{"PublishResult.Comments", "PublishResult.Import", "PublishResult.Staged", "PublishResult.Unchanged", "PublishResult.Warnings"},
		},
		{
			name: "Imported",
			got:  links.Imported(a, &artifact.Version{Number: 3, Unchanged: true, Staged: true, Warnings: []string{"no index.html"}}, report),
			want: artifact.PublishResult{URL: "https://demo.art.test/", Version: 3, VersionURL: "https://demo--v3.art.test/", Unchanged: true,
				Staged: true, Warnings: []string{"no index.html"}, Artifact: wantArtifact, Import: wantReport},
			unset: []string{"PublishResult.Comments"},
		},
		{name: "ShareLink", got: sl.View(day(8)), want: wantShare, unset: []string{"ShareLinkView.Active"}},
		{
			name:  "ShareLinks",
			got:   artifact.ShareLinkListOf([]artifact.ShareLink{*sl}, day(8)),
			want:  artifact.ShareLinkList{Items: []artifact.ShareLinkView{wantShare}},
			unset: []string{"ShareLinkList.Items.Active"},
		},
		{
			name:  "CreatedShareLink",
			got:   links.CreatedShareLink(a, sl, "a/b&c", day(8)),
			want:  artifact.CreatedShareLink{URL: "https://demo--v4.art.test" + artifact.SharePath + "?token=a%2Fb%26c", ShareLink: wantShare, Artifact: wantArtifact},
			unset: []string{"CreatedShareLink.ShareLink.Active"},
		},
		{
			name: "Edit",
			got: links.Edit(a, &artifact.Version{Number: 3, Staged: true, Warnings: []string{"w"}}, "index.html", []textedit.Outcome{
				{Match: "exact", Replacements: 1, StartLine: 4, EndLine: 6, Excerpt: "<h1>Hi</h1>", ExcerptOf: 2}}),
			want: artifact.EditResult{URL: "https://demo.art.test/", Version: 3, VersionURL: "https://demo--v3.art.test/", Staged: true,
				Path: "index.html", Warnings: []string{"w"}, Artifact: wantArtifact,
				Edits: []artifact.EditOutcome{{Match: "exact", Replacements: 1, StartLine: 4, EndLine: 6, Excerpt: "<h1>Hi</h1>", ExcerptOf: 2}}},
			unset: []string{"EditResult.Comments"},
		},
		{name: "Stale", got: links.Stale(a), want: artifact.StaleResult{StaleAt: day(3), ExpiresAt: day(4), Artifact: wantArtifact}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if diff := cmp.Diff(tt.want, tt.got); diff != "" {
				t.Errorf("%s (-want +got):\n%s", tt.name, diff)
			}
			if diff := cmp.Diff(tt.unset, wiretest.Unset(tt.got, "OpenThreads", "Views30d")); diff != "" {
				t.Errorf("%s leaves fields unset (-want +got):\n%s", tt.name, diff)
			}
		})
	}
}

// An empty list goes out as [], never null.
func TestEmptyListsAreNotNull(t *testing.T) {
	tests := []struct {
		name string
		got  any
		want any
	}{
		{
			name: "Import of a report with nothing in it",
			got:  (&artifact.ImportReport{}).View(),
			want: &artifact.ImportReportView{Skipped: []artifact.SkippedFetch{}, Notes: []string{}, Outline: []artifact.Landmark{}},
		},
		{name: "Detail without versions", got: links.Detail(&artifact.Artifact{}, nil).Versions, want: []artifact.VersionView{}},
		{name: "ShareLinks of none", got: artifact.ShareLinkListOf(nil, day(1)), want: artifact.ShareLinkList{Items: []artifact.ShareLinkView{}}},
		{name: "Edit without outcomes", got: links.Edit(&artifact.Artifact{}, &artifact.Version{Number: 1}, "a", nil).Edits, want: []artifact.EditOutcome{}},
		{name: "Artifact without metadata", got: links.Artifact(&artifact.Artifact{}).Metadata, want: map[string]string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if diff := cmp.Diff(tt.want, tt.got); diff != "" {
				t.Errorf("%s (-want +got):\n%s", tt.name, diff)
			}
		})
	}
}

func TestShareLinkActive(t *testing.T) {
	tests := []struct {
		name string
		link artifact.ShareLink
		now  time.Time
		want bool
	}{
		{name: "before it expires", link: artifact.ShareLink{ExpiresAt: day(5)}, now: day(4), want: true},
		{name: "after it expires", link: artifact.ShareLink{ExpiresAt: day(5)}, now: day(6), want: false},
		{name: "revoked", link: artifact.ShareLink{ExpiresAt: day(5), RevokedAt: new(day(2))}, now: day(4), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.link.View(tt.now).Active; got != tt.want {
				t.Errorf("ShareLink.View(%+v, %v).Active = %v, want %v", tt.link, tt.now, got, tt.want)
			}
		})
	}
}

func TestStaleWithoutDates(t *testing.T) {
	got := links.Stale(&artifact.Artifact{Slug: "demo"})
	if !got.StaleAt.IsZero() || !got.ExpiresAt.IsZero() {
		t.Errorf("Stale of an artifact that is not stale = %v and %v, want zero times", got.StaleAt, got.ExpiresAt)
	}
}

func TestLinksWithoutURL(t *testing.T) {
	var l artifact.Links
	if got := l.ArtifactURL("demo"); got != "" {
		t.Errorf("Links{}.ArtifactURL(%q) = %q, want none", "demo", got)
	}
	if got := l.VersionURL("demo", 3); got != "" {
		t.Errorf("Links{}.VersionURL(%q, 3) = %q, want none", "demo", got)
	}
}

func TestLinkURL(t *testing.T) {
	links := artifact.Links{URL: func(sub string) string { return "https://" + sub + ".art.test/" }}
	for _, tt := range []struct {
		name string
		slug string
		link artifact.ShareLink
		want string
	}{
		{"the page", "demo", artifact.ShareLink{}, "https://demo.art.test/.kazari/share?token=t"},
		{"a version", "demo", artifact.ShareLink{Version: 3}, "https://demo--v3.art.test/.kazari/share?token=t"},
		{"comments", "demo", artifact.ShareLink{MayComment: true}, "https://demo.art.test/.kazari/share?token=t"},
		{"comments on a version", "demo", artifact.ShareLink{MayComment: true, Version: 3}, "https://demo--v3.art.test/.kazari/share?token=t"},
		{"comments on the longest slug", strings.Repeat("a", artifact.SlugMaxLen), artifact.ShareLink{MayComment: true},
			"https://" + strings.Repeat("a", artifact.SlugMaxLen) + ".art.test/.kazari/share?token=t"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := links.LinkURL(tt.slug, &tt.link, "t")
			if got != tt.want {
				t.Errorf("LinkURL(%s, %+v) = %q, want %q", tt.slug, tt.link, got, tt.want)
			}
			plain := tt.link
			plain.MayComment = false
			if without := links.LinkURL(tt.slug, &plain, "t"); without != got {
				t.Errorf("LinkURL(%s, %+v) = %q, and %q without the right to comment; want one address", tt.slug, tt.link, got, without)
			}
		})
	}
	if got, want := links.LinkURL("demo", &artifact.ShareLink{MayComment: true}, "t"), links.ShareURL("demo", "t"); got != want {
		t.Errorf("LinkURL(demo, a comment link) = %q, want ShareURL's %q", got, want)
	}
}

func TestArtifactReview(t *testing.T) {
	for _, on := range []bool{true, false} {
		a := &artifact.Artifact{Slug: "demo", Visibility: artifact.Public, Review: on, PublishedVersion: 1, LatestVersion: 1}
		v := &artifact.Version{Number: 1}
		for name, got := range map[string]bool{
			"Artifact":         links.Artifact(a).Review,
			"Artifacts":        links.Artifacts(artifact.ListPage{Items: []artifact.Artifact{*a}}).Items[0].Review,
			"Detail":           links.Detail(a, nil).Artifact.Review,
			"Result":           links.Result(a, 0).Artifact.Review,
			"Published":        links.Published(a, v).Artifact.Review,
			"Edit":             links.Edit(a, v, "index.html", nil).Artifact.Review,
			"CreatedShareLink": links.CreatedShareLink(a, &artifact.ShareLink{}, "t", day(1)).Artifact.Review,
		} {
			if got != on {
				t.Errorf("%s of an artifact with Review %t has review %t", name, on, got)
			}
		}
	}
}

func TestLinks(t *testing.T) {
	l := artifact.Links{URL: func(sub string) string { return "https://" + sub + ".art.test/" }}
	a := &artifact.Artifact{Slug: "demo", PublishedVersion: 2, LatestVersion: 3}
	got := l.Artifact(a)
	if got.URL != "https://demo.art.test/" || got.Metadata == nil {
		t.Errorf("Artifact = %+v", got)
	}
	v := l.Version("demo", artifact.Version{Number: 3})
	if v.URL != "https://demo--v3.art.test/" {
		t.Errorf("Version URL = %q", v.URL)
	}
	if r := l.Result(a, 0); r.Version != 2 {
		t.Errorf("Result version = %d, want published 2", r.Version)
	}
	if (artifact.Links{}).ArtifactURL("x") != "" {
		t.Error("nil URL func should yield empty URL")
	}
}
