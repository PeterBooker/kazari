package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/PeterBooker/kazari/internal/apiclient"
	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/bytesize"
	"github.com/PeterBooker/kazari/internal/clix"
	"github.com/PeterBooker/kazari/internal/errcode"
)

type artifactFlags struct {
	Name        *string           `help:"Display name (default: the <title> of index.html)." placeholder:"NAME"`
	Description *string           `help:"Description." placeholder:"TEXT"`
	Label       string            `help:"Version label." placeholder:"LABEL"`
	Visibility  string            `help:"public, unlisted, members or private (default: the instance's)." enum:"public,unlisted,members,private," default:"" placeholder:"VISIBILITY"`
	Meta        map[string]string `help:"Metadata key=value (repeatable)." mapsep:"none" placeholder:"KEY=VALUE"`
	Review      *bool             `negatable:"" help:"Show the comment layer on the page: anyone comments on a public or unlisted page, members and comment links on a members page; --no-review takes it off (default: off for a new artifact)."`
}

type PublishCmd struct {
	Dir  string `arg:"" help:"Directory to publish, or one file (an HTML file becomes index.html)."`
	Slug string `help:"Artifact slug (default: the directory's or file's name)." placeholder:"SLUG"`
	artifactFlags
	Update bool `help:"The same as kazari deploy: if the slug exists, add a version that mirrors the directory, sending only the files that changed."`
	Base   int  `help:"With --update, the version to build on; needed when an earlier version is published." placeholder:"N"`
	DryRun bool `name:"dry-run" help:"List what would be sent, skipped and removed, and send nothing."`
}

func (c *PublishCmd) Run(r *runner) error {
	if c.Base != 0 && !c.Update {
		return clix.Usagef("publish: --base needs --update; a new artifact has no versions")
	}
	return r.publish(publishOptions{cmd: "publish", src: c.Dir, slug: c.Slug, fields: &c.artifactFlags,
		mirror: c.Update, base: c.Base, dryRun: c.DryRun})
}

type DeployCmd struct {
	Dir  string `arg:"" help:"Directory to deploy, or one file (an HTML file becomes index.html)."`
	Slug string `help:"Artifact slug (default: the directory's or file's name)." placeholder:"SLUG"`
	artifactFlags
	Base   int  `help:"The version to build on and delete from; needed when an earlier version is published." placeholder:"N"`
	Stage  bool `help:"Add the version without publishing it, for review at its version URL; kazari rollback SLUG N publishes it."`
	DryRun bool `name:"dry-run" help:"List what would be sent, left unchanged, skipped and removed, and send nothing."`
}

func (c *DeployCmd) Run(r *runner) error {
	return r.publish(publishOptions{cmd: "deploy", src: c.Dir, slug: c.Slug, fields: &c.artifactFlags,
		mirror: true, base: c.Base, stage: c.Stage, dryRun: c.DryRun})
}

type publishOptions struct {
	cmd, src, slug string
	fields         *artifactFlags
	mirror         bool
	base           int
	stage          bool
	dryRun         bool
}

// publish creates the artifact or, with mirror, adds a version holding exactly the
// plan's files when the slug exists, sending only what the base version lacks.
func (r *runner) publish(o publishOptions) error {
	f := o.fields
	slug, err := slugFor(o.cmd, o.slug, o.src)
	if err != nil {
		return err
	}
	plan, err := planBundle(o.src)
	if err != nil {
		return err
	}
	defer plan.close()
	if len(plan.Files) == 0 {
		return fmt.Errorf("%s: nothing to publish in %s (%s)", o.cmd, o.src, plan.summary())
	}
	if o.dryRun && !o.mirror {
		return r.printPlan(plan)
	}
	cl, err := r.userClient()
	if err != nil {
		return err
	}

	create := func() (*artifact.PublishResult, error) {
		bundle := plan.reader()
		defer bundle.Close()
		return cl.CreateBundle(r.Ctx, artifact.CreateManifest{
			Slug: slug, Name: deref(f.Name), Description: deref(f.Description), Visibility: f.Visibility,
			Metadata: nilIfEmpty(f.Meta), Review: f.Review != nil && *f.Review, Label: f.Label,
		}, bundle)
	}
	sent := plan
	update := func() (*artifact.PublishResult, bool, error) {
		want := apiclient.LatestVersion
		if o.base > 0 {
			want = o.base
		}
		cur, v, err := cl.VersionFiles(r.Ctx, slug, want)
		if err != nil {
			return nil, false, err
		}
		sent = plan.mirror(v.Files)
		if o.dryRun {
			return nil, true, r.printPlan(sent)
		}
		m := artifact.UpdateBody{Label: f.Label, ExpectedVersion: cur.Artifact.LatestVersion, BaseVersion: o.base,
			Stage: o.stage, Name: f.Name, Description: f.Description, Metadata: metaPatch(f.Meta), Review: f.Review}
		if f.Visibility != "" {
			m.Visibility = &f.Visibility
		}
		for _, p := range sent.Removed {
			m.Files = append(m.Files, artifact.FileBody{Path: p, Delete: true})
		}
		bundle := sent.reader()
		defer bundle.Close()
		res, err := cl.UpdateBundle(r.Ctx, slug, m, bundle)
		return res, false, r.baseHint(err, cl, slug)
	}

	var res *artifact.PublishResult
	if !o.mirror {
		res, err = create()
		if apiclient.IsCode(err, errcode.SlugTaken) && strings.Contains(err.Error(), "already taken") {
			err = clix.WithHints(err, fmt.Sprintf("to make it match %s: kazari deploy %s --slug %s", o.src, shellQuote(o.src), slug))
		}
	} else {
		var done bool
		res, done, err = update()
		switch {
		case done:
			return err
		case apiclient.IsCode(err, errcode.NotFound) && o.stage:
			return clix.Usagef("%s: --stage needs an existing artifact; %s does not exist, and a new one is published as version 1", o.cmd, slug)
		case apiclient.IsCode(err, errcode.NotFound):
			sent = plan
			if o.dryRun {
				fmt.Fprintf(r.Stderr, "%s does not exist yet and would be created\n", slug)
				return r.printPlan(plan)
			}
			res, err = create()
			if apiclient.IsCode(err, errcode.SlugTaken) {
				// Created meanwhile, unless it is a slug the caller cannot
				// see, whose create error says why.
				if res2, _, err2 := update(); !apiclient.IsCode(err2, errcode.NotFound) {
					res, err = res2, err2
				}
			}
		}
	}
	if err != nil {
		return err
	}
	return r.printPublished(slug, res, sent)
}

// Lower-cased, other characters as hyphens.
func slugFor(cmd, slug, src string) (string, error) {
	if slug != "" {
		return slug, nil
	}
	abs, err := filepath.Abs(src)
	if err != nil {
		return "", clix.Usagef("%s: --slug is required: %v", cmd, err)
	}
	name := filepath.Base(abs)
	if ext := filepath.Ext(name); ext != "" && ext != name {
		if st, err := os.Stat(abs); err == nil && st.Mode().IsRegular() {
			name = strings.TrimSuffix(name, ext)
		}
	}
	guess := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if err := artifact.ValidateSlug(guess, nil); err != nil {
		return "", clix.Usagef("%s: %q does not make a slug; give --slug", cmd, name)
	}
	return guess, nil
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

type UpdateCmd struct {
	Slug        string            `arg:"" help:"Artifact slug."`
	Dir         string            `arg:"" optional:"" help:"Directory whose files are added, replacing those at the same paths; files not in it are kept (kazari deploy deletes them)."`
	Label       string            `help:"Version label." placeholder:"LABEL"`
	Expected    int               `help:"Fail unless the latest version is N." placeholder:"N"`
	Base        int               `help:"The version to build on; needed when an earlier version is published." placeholder:"N"`
	KeepStale   bool              `name:"keep-stale" help:"Keep the stale mark."`
	Stage       bool              `help:"Add the version without publishing it, for review at its version URL; kazari rollback SLUG N publishes it."`
	Name        *string           `help:"Display name." placeholder:"NAME"`
	Description *string           `help:"Description." placeholder:"TEXT"`
	Meta        map[string]string `help:"Metadata key=value (repeatable)." mapsep:"none" placeholder:"KEY=VALUE"`
	Review      *bool             `negatable:"" help:"Show the comment layer on the page: anyone comments on a public or unlisted page, members and comment links on a members page; --no-review takes it off."`
	Delete      []string          `help:"Delete the file at PATH (repeatable)." sep:"none" placeholder:"PATH"`
	DryRun      bool              `name:"dry-run" help:"List what would be sent and deleted, and send nothing."`
}

func (c *UpdateCmd) Run(r *runner) error {
	m := artifact.UpdateBody{Label: c.Label, ExpectedVersion: c.Expected, BaseVersion: c.Base, KeepStale: c.KeepStale,
		Stage: c.Stage, Name: c.Name, Description: c.Description, Review: c.Review}
	m.Metadata = metaPatch(c.Meta)
	for _, p := range c.Delete {
		m.Files = append(m.Files, artifact.FileBody{Path: p, Delete: true})
	}
	if c.Dir == "" && m.Name == nil && m.Description == nil && m.Metadata == nil && m.Review == nil && len(m.Files) == 0 {
		return clix.Usagef("update: nothing to update: give a directory, --delete, --name, --description, --meta, --review or --no-review")
	}
	var plan *bundlePlan
	if c.Dir != "" {
		var err error
		if plan, err = planBundle(c.Dir); err != nil {
			return err
		}
		defer plan.close()
		plan.Removed = c.Delete
	}
	if c.DryRun {
		if plan == nil {
			plan = &bundlePlan{Removed: c.Delete}
		}
		return r.printPlan(plan)
	}
	cl, err := r.userClient()
	if err != nil {
		return err
	}
	var res *artifact.PublishResult
	if plan != nil {
		bundle := plan.reader()
		defer bundle.Close()
		res, err = cl.UpdateBundle(r.Ctx, c.Slug, m, bundle)
	} else {
		res, err = cl.Update(r.Ctx, c.Slug, m)
	}
	if err != nil {
		return r.baseHint(err, cl, c.Slug)
	}
	return r.printPublished(c.Slug, res, plan)
}

// baseHint follows published_not_latest with the command rerun with the --base it
// needs.
func (r *runner) baseHint(err error, cl clix.UserAPI, slug string) error {
	if !apiclient.IsCode(err, errcode.PublishedNotLatest) {
		return err
	}
	d, gerr := cl.Get(r.Ctx, slug, false)
	if gerr != nil {
		return err
	}
	a := d.Artifact
	cmd := r.commandLine()
	return clix.WithHints(err,
		fmt.Sprintf("to change the published version %d: %s --base %d", a.PublishedVersion, cmd, a.PublishedVersion),
		fmt.Sprintf("to build on the latest version %d and publish it: %s --base %d", a.LatestVersion, cmd, a.LatestVersion),
		fmt.Sprintf("to add to the latest version %d without publishing: %s --stage", a.LatestVersion, cmd))
}

func (r *runner) commandLine() string {
	parts := []string{"kazari"}
	for i := 0; i < len(r.args); i++ {
		a := r.args[i]
		name, _, hasValue := strings.Cut(a, "=")
		if name == "--token" || name == "--admin-token" {
			if !hasValue {
				i++
			}
			continue
		}
		parts = append(parts, shellQuote(a))
	}
	return strings.Join(parts, " ")
}

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

func shellQuote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (r *runner) printPlan(p *bundlePlan) error {
	return r.Emit(p, func(w io.Writer) error {
		tw := clix.NewTable(w)
		for _, f := range p.Files {
			tw.Row("send", f.Path, bytesize.Format(f.Size))
		}
		for _, f := range p.Unchanged {
			tw.Row("unchanged", f.Path, bytesize.Format(f.Size))
		}
		for _, path := range p.Removed {
			tw.Row("delete", path, "")
		}
		for _, s := range p.Skipped {
			tw.Row("skip", s.Path, s.Reason)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
		fmt.Fprintf(clix.TermSafe(r.Stderr), "dry run, nothing sent: %s\n", p.summary())
		return nil
	})
}

// Stderr gets what was sent and what the server noticed, stdout the result: "hello
// v5 → URL (pinned: URL)".
func (r *runner) printPublished(slug string, res *artifact.PublishResult, plan *bundlePlan) error {
	errOut := clix.TermSafe(r.Stderr)
	if plan != nil {
		fmt.Fprintln(errOut, plan.summary())
	}
	if res.Unchanged {
		fmt.Fprintf(errOut, "no changes: version %d is already this content\n", res.Version)
	}
	printWarnings(errOut, res.Warnings)
	return r.Emit(res, func(w io.Writer) error {
		out := clix.TermSafe(w)
		if res.Version == 0 {
			fmt.Fprintf(out, "%s → %s\n", slug, res.URL)
			return nil
		}
		fmt.Fprintln(out, versionLine(slug, res.Version, res.URL, res.VersionURL, res.Staged, res.Artifact.PublishedVersion))
		return nil
	})
}

// A staged version opens only at its pinned URL.
func versionLine(slug string, version int, url, versionURL string, staged bool, published int) string {
	if staged {
		return fmt.Sprintf("%s v%d staged → %s (members only; %s serves v%d until kazari rollback %s %d)",
			slug, version, versionURL, url, published, slug, version)
	}
	line := fmt.Sprintf("%s v%d → %s", slug, version, url)
	if versionURL != "" {
		line += " (pinned: " + versionURL + ")"
	}
	return line
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func metaPatch(meta map[string]string) map[string]*string {
	if len(meta) == 0 {
		return nil
	}
	out := make(map[string]*string, len(meta))
	for k, v := range meta {
		out[k] = &v
	}
	return out
}

func removedFiles(have []artifact.FileView, local []string) []string {
	var out []string
	for _, f := range have {
		if _, found := slices.BinarySearch(local, f.Path); !found {
			out = append(out, f.Path)
		}
	}
	return out
}

func nilIfEmpty(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	return m
}

// printWarnings keeps each warning to its line: it repeats what the page's files hold.
func printWarnings(w io.Writer, warnings []string) {
	for _, warning := range warnings {
		fmt.Fprintf(w, "warning: %s\n", clix.OneLine(warning))
	}
}
