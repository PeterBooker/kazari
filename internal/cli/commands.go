package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/PeterBooker/kazari/internal/apiclient"
	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/bytesize"
	"github.com/PeterBooker/kazari/internal/clix"
	"github.com/PeterBooker/kazari/internal/units"
	"github.com/PeterBooker/kazari/internal/user"
	"github.com/PeterBooker/kazari/internal/wire"
)

type ImportCmd struct {
	URL         string            `arg:"" help:"Address of the page to copy."`
	Slug        string            `help:"Artifact slug (required)." placeholder:"SLUG"`
	Name        *string           `help:"Display name (default: the page title)." placeholder:"NAME"`
	Description *string           `help:"Description (default: the page's meta description)." placeholder:"TEXT"`
	Label       string            `help:"Version label." placeholder:"LABEL"`
	Visibility  string            `help:"public, unlisted, members or private (default: the instance's)." enum:"public,unlisted,members,private," default:"" placeholder:"VISIBILITY"`
	Meta        map[string]string `help:"Metadata key=value (repeatable)." mapsep:"none" placeholder:"KEY=VALUE"`
	Review      bool              `help:"Show the comment layer on the page: anyone comments on a public or unlisted page, members and comment links on a members page."`
	KeepScripts bool              `name:"keep-scripts" help:"Keep the page's scripts and event handlers."`
}

func (c *ImportCmd) Run(r *runner) error {
	if c.Slug == "" {
		return clix.Usagef("import: --slug is required")
	}
	cl, err := r.userClient()
	if err != nil {
		return err
	}
	res, err := cl.Create(r.Ctx, artifact.CreateBody{
		Slug: c.Slug, Name: deref(c.Name), Description: deref(c.Description), Visibility: c.Visibility,
		Metadata: nilIfEmpty(c.Meta), Review: c.Review, Label: c.Label, SourceURL: c.URL, KeepScripts: c.KeepScripts,
	})
	if err != nil {
		return err
	}
	return r.Emit(res, func(w io.Writer) error {
		fmt.Fprintln(w, res.URL)
		if imp := res.Import; imp != nil {
			out := clix.TermSafe(w)
			fmt.Fprintf(out, "%d files from %s; %d scripts removed\n", imp.Fetched+1, imp.Source, imp.ScriptsRemoved)
			for _, s := range imp.Skipped {
				fmt.Fprintf(out, "left remote: %s (%s)\n", s.URL, s.Reason)
			}
			for _, n := range imp.Notes {
				fmt.Fprintf(out, "note: %s\n", n)
			}
		}
		return nil
	})
}

type GetCmd struct {
	Slug  string `arg:"" help:"Artifact slug."`
	Files bool   `help:"Include each version's files."`
}

func (c *GetCmd) Run(r *runner, cl clix.UserAPI) error {
	d, err := cl.Get(r.Ctx, c.Slug, c.Files)
	if err != nil {
		return r.NearSlug(err, cl, c.Slug)
	}
	return r.Emit(d, func(w io.Writer) error {
		if err := printArtifact(w, &d.Artifact); err != nil {
			return err
		}
		if len(d.Versions) == 0 {
			return nil
		}
		fmt.Fprintln(w)
		tw := clix.NewTable(w)
		tw.Row("VERSION", "LABEL", "CREATED BY", "CREATED", "SIZE", "URL")
		for _, v := range d.Versions {
			num := strconv.Itoa(v.Number)
			switch {
			case v.Number == d.Artifact.PublishedVersion:
				num += " *"
			case v.Staged:
				num += " staged"
			}
			tw.Row(num, dash(v.Label), dash(v.CreatedBy), clix.FmtTime(v.CreatedAt), bytesize.Format(v.SizeBytes), v.URL)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
		if !c.Files {
			return nil
		}
		for _, v := range d.Versions {
			if d.NextFilesBefore != 0 && v.Number < d.NextFilesBefore {
				fmt.Fprintf(w, "\nversions below %d not listed; ask the API with files_before=%d\n", d.NextFilesBefore, d.NextFilesBefore)
				break
			}
			fmt.Fprintf(w, "\nversion %d files:\n", v.Number)
			tw := clix.NewTable(w)
			tw.Row("PATH", "SIZE", "TYPE", "HASH")
			for _, f := range v.Files {
				tw.Row(f.Path, bytesize.Format(f.Size), f.ContentType, shortHash(f.Hash))
			}
			if err := tw.Flush(); err != nil {
				return err
			}
		}
		return nil
	})
}

func printArtifact(w io.Writer, a *artifact.View) error {
	tw := clix.NewTable(w)
	kv := func(k, v string) {
		if v != "" {
			tw.Row(k+":", v)
		}
	}
	kv("slug", a.Slug)
	kv("name", a.Name)
	kv("description", a.Description)
	kv("owner", a.Owner)
	kv("url", a.URL)
	if a.Review {
		kv("review", "on")
	}
	if a.OpenThreads > 0 {
		kv("comments", clix.Count(a.OpenThreads, "open thread"))
	}
	kv("visibility", a.Visibility)
	if a.Locked {
		kv("locked", "only the owner and admins change it")
	}
	kv("state", artifactState(a))
	kv("version", fmt.Sprintf("%d published, %d latest", a.PublishedVersion, a.LatestVersion))
	kv("size", bytesize.Format(a.SizeBytes))
	kv("metadata", fmtMap(a.Metadata))
	kv("created", clix.FmtTime(a.CreatedAt))
	kv("updated", clix.FmtTime(a.UpdatedAt))
	if a.StaleAt != nil {
		kv("stale at", clix.FmtTime(*a.StaleAt))
	}
	if a.ExpiresAt != nil {
		kv("expires at", clix.FmtTime(*a.ExpiresAt))
	}
	if a.UnpublishedAt != nil {
		kv("unpublished at", clix.FmtTime(*a.UnpublishedAt))
	}
	if a.DeletedAt != nil {
		kv("deleted at", clix.FmtTime(*a.DeletedAt))
	}
	if a.PurgedAt != nil {
		kv("purged at", clix.FmtTime(*a.PurgedAt))
	}
	return tw.Flush()
}

type listFlags struct {
	Mine       string            `help:"created, updated or any." placeholder:"WHICH"`
	Meta       map[string]string `help:"Metadata filter key=value (repeatable)." mapsep:"none" placeholder:"KEY=VALUE"`
	Stale      string            `help:"include, exclude or only." placeholder:"WHICH"`
	Deleted    string            `help:"include, exclude or only." placeholder:"WHICH"`
	Search     string            `help:"Only artifacts with this text in their slug or name." placeholder:"TEXT"`
	Visibility string            `help:"public, unlisted, members, private or unpublished." placeholder:"WHICH"`
	Cursor     string            `help:"Page cursor from a previous list." placeholder:"CURSOR"`
	Limit      int               `help:"Page size." placeholder:"N"`
	All        bool              `help:"Follow cursors and print every page."`
}

func (f *listFlags) params() apiclient.ListParams {
	return apiclient.ListParams{Mine: f.Mine, Metadata: nilIfEmpty(f.Meta), Stale: f.Stale, Deleted: f.Deleted,
		Search: f.Search, Visibility: f.Visibility, Cursor: f.Cursor, Limit: f.Limit}
}

func (r *runner) fetchList(f *listFlags, list func(apiclient.ListParams) (*artifact.List, error)) (*artifact.List, error) {
	p := f.params()
	out, err := list(p)
	if err != nil || !f.All {
		return out, err
	}
	for out.NextCursor != "" && out.NextCursor != p.Cursor {
		p.Cursor = out.NextCursor
		page, err := list(p)
		if err != nil {
			return nil, err
		}
		out.Items = append(out.Items, page.Items...)
		out.NextCursor = page.NextCursor
	}
	out.NextCursor = ""
	return out, nil
}

type ListCmd struct {
	listFlags
}

func (c *ListCmd) Run(r *runner, cl clix.UserAPI) error {
	l, err := r.fetchList(&c.listFlags, func(p apiclient.ListParams) (*artifact.List, error) { return cl.List(r.Ctx, p) })
	if err != nil {
		return err
	}
	return r.printList(l, false)
}

func (r *runner) printList(l *artifact.List, owner bool) error {
	return r.Emit(l, func(w io.Writer) error {
		tw := clix.NewTable(w)
		head := []any{"SLUG", "VERSION", "VISIBILITY", "STATE", "SIZE", "COMMENTS", "UPDATED", "NAME"}
		if owner {
			head = append([]any{"OWNER"}, head...)
		}
		tw.Row(head...)
		for _, a := range l.Items {
			ver := strconv.Itoa(a.PublishedVersion)
			if a.LatestVersion != a.PublishedVersion {
				ver += "/" + strconv.Itoa(a.LatestVersion)
			}
			comments := "-"
			if a.OpenThreads > 0 {
				comments = strconv.Itoa(a.OpenThreads)
			}
			cells := []any{a.Slug, ver, a.Visibility, artifactState(&a), bytesize.Format(a.SizeBytes), comments, clix.FmtTime(a.UpdatedAt), a.Name}
			if owner {
				cells = append([]any{a.Owner}, cells...)
			}
			tw.Row(cells...)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
		if l.NextCursor != "" {
			fmt.Fprintf(r.Stderr, "more results: --cursor %s (or --all)\n", l.NextCursor)
		}
		return nil
	})
}

// nearSlug adds the closest visible slug to not_found when it is close enough to be
// a typo.
type RmCmd struct {
	Slug string `arg:"" help:"Artifact slug."`
	Hard bool   `help:"Purge now instead of a soft delete (needs artifacts:delete); asks for the slug on a terminal."`
	Yes  bool   `help:"Purge without asking; needed for --hard when stdin is not a terminal."`
}

func (c *RmCmd) Run(r *runner) error {
	if c.Hard && !c.Yes {
		if err := r.confirmPurge(c.Slug); err != nil {
			return err
		}
	}
	cl, err := r.userClient()
	if err != nil {
		return err
	}
	if err := cl.Delete(r.Ctx, c.Slug, c.Hard); err != nil {
		return err
	}
	return r.Emit(wire.OK{OK: true}, func(w io.Writer) error {
		verb := "deleted"
		if c.Hard {
			verb = "purged"
		}
		fmt.Fprintf(w, "%s %s\n", verb, c.Slug)
		return nil
	})
}

// A purge cannot be undone.
func (r *runner) confirmPurge(slug string) error {
	if !r.terminal() {
		return clix.Usagef("rm: --hard purges %s and every version for good; add --yes to do it without a terminal to confirm on", slug)
	}
	fmt.Fprintf(r.Stderr, "This purges %s and every version for good. Type the slug to confirm: ", slug)
	line, err := r.readLine(bufio.NewReader(r.Stdin))
	if err != nil {
		return fmt.Errorf("rm: read the confirmation: %w", err)
	}
	if strings.TrimSpace(line) != slug {
		return clix.Usagef("rm: not purged: the slug did not match")
	}
	return nil
}

type StaleCmd struct {
	Slug  string `arg:"" help:"Artifact slug."`
	Grace string `help:"Time until expiry, such as 72h, 3d or 2w (default: the server's)." placeholder:"DURATION"`
}

func (c *StaleCmd) Validate() error {
	if c.Grace != "" {
		if _, err := units.ParseDuration(c.Grace); err != nil {
			return clix.Usagef("stale: --grace: %v", err)
		}
	}
	return nil
}

func (c *StaleCmd) Run(r *runner, cl clix.UserAPI) error {
	res, err := cl.MarkStale(r.Ctx, c.Slug, c.Grace)
	if err != nil {
		return err
	}
	return r.Emit(res, func(w io.Writer) error {
		fmt.Fprintf(w, "%s is stale since %s and expires at %s\n", c.Slug, clix.FmtTime(res.StaleAt), clix.FmtTime(res.ExpiresAt))
		return nil
	})
}

type UnstaleCmd struct {
	Slug string `arg:"" help:"Artifact slug."`
}

func (c *UnstaleCmd) Run(r *runner, cl clix.UserAPI) error {
	a, err := cl.UnmarkStale(r.Ctx, c.Slug)
	if err != nil {
		return err
	}
	return r.Emit(a, func(w io.Writer) error {
		fmt.Fprintf(w, "%s is no longer stale\n", c.Slug)
		return nil
	})
}

type LockCmd struct {
	Slug string `arg:"" help:"Artifact slug."`
}

func (c *LockCmd) Run(r *runner, cl clix.UserAPI) error { return setLocked(r, cl, c.Slug, true) }

type UnlockCmd struct {
	Slug string `arg:"" help:"Artifact slug."`
}

func (c *UnlockCmd) Run(r *runner, cl clix.UserAPI) error { return setLocked(r, cl, c.Slug, false) }

func setLocked(r *runner, cl clix.UserAPI, slug string, locked bool) error {
	res, err := cl.SetLocked(r.Ctx, slug, locked)
	if err != nil {
		return err
	}
	return r.Emit(res, func(w io.Writer) error {
		if locked {
			fmt.Fprintf(w, "%s is locked: only its owner and admins can change it\n", slug)
		} else {
			fmt.Fprintf(w, "%s is unlocked\n", slug)
		}
		return nil
	})
}

type VisibilityCmd struct {
	Slug       string `arg:"" help:"Artifact slug."`
	Visibility string `arg:"" help:"public, unlisted, members, private or unpublished." enum:"public,unlisted,members,private,unpublished"`
}

func (c *VisibilityCmd) Run(r *runner, cl clix.UserAPI) error {
	res, err := cl.SetVisibility(r.Ctx, c.Slug, c.Visibility)
	if err != nil {
		return err
	}
	return r.Emit(res, func(w io.Writer) error {
		fmt.Fprintf(w, "%s is now %s\n", c.Slug, c.Visibility)
		return nil
	})
}

type ShareCmd struct {
	Create ShareCreateCmd `cmd:"" help:"Create a share link that opens a members artifact."`
	List   ShareListCmd   `cmd:"" help:"List an artifact's share links."`
	Revoke ShareRevokeCmd `cmd:"" help:"Revoke a share link."`
}

type ShareCreateCmd struct {
	Slug    string `arg:"" help:"Artifact slug."`
	Label   string `help:"Note on who the link is for." placeholder:"LABEL"`
	Expires string `help:"How long the link works, such as 72h or 14d (default: 7d, or the longest the instance allows where that is shorter)." placeholder:"DURATION"`
	// A flag, not a value: a password on the command line would be in the
	// shell's history and the process list.
	Password bool `help:"Ask for a password the link needs before it opens the page: typed twice on a terminal, else the first line of stdin."`
	Comment  bool `help:"Let the link's holder comment on the page, under a name they type; the artifact needs review on."`
	Version  int  `help:"Name a version: the URL opens it, even while it is staged." placeholder:"N"`
}

func (c *ShareCreateCmd) Run(r *runner) error {
	var password string
	if c.Password {
		var err error
		if password, err = r.readLinkPassword(); err != nil {
			return err
		}
	}
	cl, err := r.userClient()
	if err != nil {
		return err
	}
	res, err := cl.CreateShareLink(r.Ctx, c.Slug, artifact.ShareLinkBody{Label: c.Label, ExpiresIn: c.Expires, Password: password,
		Comment: c.Comment, Version: c.Version})
	if err != nil {
		return err
	}
	return r.Emit(res, func(w io.Writer) error {
		fmt.Fprintln(w, res.URL)
		who := "anyone with the URL"
		if res.ShareLink.Password {
			who = "anyone with the URL and the password; send the password apart from it"
		}
		what := c.Slug
		if res.ShareLink.Version != 0 {
			what = fmt.Sprintf("version %d of %s", res.ShareLink.Version, c.Slug)
		}
		can := "open it"
		if res.ShareLink.Comment {
			can = "open it and comment there"
		}
		fmt.Fprintf(r.Stderr, "share link %s opens %s until %s; %s can %s\n",
			res.ShareLink.Prefix, what, clix.FmtTime(res.ShareLink.ExpiresAt), who, can)
		if res.Artifact.Visibility != "members" {
			fmt.Fprintf(r.Stderr, "note: %s is %s, so it opens without the link too (kazari visibility %s members)\n",
				c.Slug, res.Artifact.Visibility, c.Slug)
		}
		return nil
	})
}

// Typed twice with echo off on a terminal, else the first line of stdin.
func (r *runner) readLinkPassword() (string, error) {
	in := bufio.NewReader(r.Stdin)
	line := func() (string, error) {
		s, err := r.readLine(in)
		if err != nil {
			return "", fmt.Errorf("share create: read the password: %w", err)
		}
		return strings.TrimRight(s, "\r\n"), nil
	}
	if !r.terminal() {
		p, err := line()
		if err == nil && p == "" {
			err = clix.Usagef("share create: --password read an empty line from stdin")
		}
		return p, err
	}
	var first, second string
	ask := func(prompt string, into *string) error {
		fmt.Fprint(r.Stderr, prompt)
		err := withoutEcho(r.Stdin, func() error {
			var err error
			*into, err = line()
			return err
		})
		fmt.Fprintln(r.Stderr)
		return err
	}
	if err := ask("Password for the link: ", &first); err != nil {
		return "", err
	}
	if err := ask("The same password again: ", &second); err != nil {
		return "", err
	}
	switch {
	case first == "":
		return "", clix.Usagef("share create: no password was typed")
	case first != second:
		return "", clix.Usagef("share create: the two passwords differ")
	}
	return first, nil
}

type ShareListCmd struct {
	Slug string `arg:"" help:"Artifact slug."`
}

func (c *ShareListCmd) Run(r *runner, cl clix.UserAPI) error {
	list, err := cl.ListShareLinks(r.Ctx, c.Slug)
	if err != nil {
		return err
	}
	return r.Emit(list, func(w io.Writer) error {
		tw := clix.NewTable(w)
		tw.Row("PREFIX", "LABEL", "CREATED BY", "CREATED", "EXPIRES", "USES", "LAST USED", "PASSWORD", "COMMENTS", "VERSION", "STATE")
		for _, l := range list.Items {
			state := "active"
			switch {
			case l.RevokedAt != nil:
				state = "revoked"
			case !l.Active:
				state = "expired"
			}
			password := "no"
			if l.Password {
				password = "yes"
			}
			comments, version := "no", "-"
			if l.Comment {
				comments = "yes"
			}
			if l.Version != 0 {
				version = "v" + strconv.Itoa(l.Version)
			}
			tw.Row(l.Prefix, dash(l.Label), l.CreatedBy, clix.FmtTime(l.CreatedAt), clix.FmtTime(l.ExpiresAt), l.Uses, fmtTimePtr(l.LastUsedAt), password,
				comments, version, state)
		}
		return tw.Flush()
	})
}

type ShareRevokeCmd struct {
	Slug   string `arg:"" help:"Artifact slug."`
	Prefix string `arg:"" help:"The link's prefix, from share list."`
}

func (c *ShareRevokeCmd) Run(r *runner, cl clix.UserAPI) error {
	if err := cl.RevokeShareLink(r.Ctx, c.Slug, c.Prefix); err != nil {
		return err
	}
	return r.Emit(wire.OK{OK: true}, func(w io.Writer) error {
		fmt.Fprintf(w, "revoked share link %s of %s\n", c.Prefix, c.Slug)
		return nil
	})
}

type VersionsCmd struct {
	Rm    VersionsRmCmd    `cmd:"" help:"Delete versions that are neither published nor the latest."`
	Prune VersionsPruneCmd `cmd:"" help:"Delete every version but the newest, the published one and staged ones newer than it."`
}

type VersionsRmCmd struct {
	Slug     string   `arg:"" help:"Artifact slug."`
	Versions []string `arg:"" help:"Version numbers to delete."`
	numbers  []int
}

func (c *VersionsRmCmd) Validate() error {
	c.numbers = make([]int, len(c.Versions))
	for i, s := range c.Versions {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			return clix.Usagef("versions rm: version must be a positive integer, got %q", s)
		}
		c.numbers[i] = n
	}
	return nil
}

func (c *VersionsRmCmd) Run(r *runner, cl clix.UserAPI) error {
	var last *artifact.DeletedVersions
	for _, n := range c.numbers {
		var err error
		if last, err = cl.DeleteVersion(r.Ctx, c.Slug, n); err != nil {
			return err
		}
		if !r.g.JSON {
			fmt.Fprintf(r.Stdout, "deleted version %d of %s\n", n, c.Slug)
		}
	}
	if r.g.JSON {
		return r.PrintJSON(artifact.DeletedVersions{Deleted: slices.Sorted(slices.Values(c.numbers)), Artifact: last.Artifact})
	}
	return nil
}

type VersionsPruneCmd struct {
	Slug   string `arg:"" help:"Artifact slug."`
	Keep   int    `required:"" help:"How many of the newest versions to keep; the published one and staged ones newer than it are kept too." placeholder:"N"`
	DryRun bool   `name:"dry-run" help:"List the versions it would delete, and delete nothing."`
}

func (c *VersionsPruneCmd) Validate() error {
	if c.Keep < 1 {
		return clix.Usagef("versions prune: --keep must be at least 1")
	}
	return nil
}

func (c *VersionsPruneCmd) Run(r *runner, cl clix.UserAPI) error {
	res, err := cl.PruneVersions(r.Ctx, c.Slug, c.Keep, c.DryRun)
	if err != nil {
		return err
	}
	return r.Emit(res, func(w io.Writer) error {
		parts := make([]string, len(res.Deleted))
		for i, n := range res.Deleted {
			parts[i] = strconv.Itoa(n)
		}
		switch {
		case len(parts) == 0:
			fmt.Fprintf(w, "nothing to delete: %s keeps every version it has\n", c.Slug)
		case c.DryRun:
			fmt.Fprintf(w, "would delete versions %s of %s\n", strings.Join(parts, ", "), c.Slug)
		default:
			fmt.Fprintf(w, "deleted versions %s of %s\n", strings.Join(parts, ", "), c.Slug)
		}
		return nil
	})
}

type RestoreCmd struct {
	Slug string `arg:"" help:"Artifact slug."`
}

func (c *RestoreCmd) Run(r *runner, cl clix.UserAPI) error {
	res, err := cl.Patch(r.Ctx, c.Slug, artifact.UpdateBody{Restore: true})
	if err != nil {
		return err
	}
	return r.Emit(res, func(w io.Writer) error {
		fmt.Fprintf(w, "restored %s: %s\n", c.Slug, res.URL)
		return nil
	})
}

type RollbackCmd struct {
	Slug    string `arg:"" help:"Artifact slug."`
	Version string `arg:"" help:"Version number to publish."`
}

func (c *RollbackCmd) Validate() error {
	if v, err := strconv.Atoi(c.Version); err != nil || v < 1 {
		return clix.Usagef("rollback: version must be a positive integer, got %q", c.Version)
	}
	return nil
}

func (c *RollbackCmd) Run(r *runner, cl clix.UserAPI) error {
	v, _ := strconv.Atoi(c.Version)
	res, err := cl.Publish(r.Ctx, c.Slug, v)
	if err != nil {
		return err
	}
	return r.Emit(res, func(w io.Writer) error {
		fmt.Fprintf(w, "%s now serves version %d: %s\n", c.Slug, res.Version, res.URL)
		if res.Artifact.LatestVersion > res.Version {
			fmt.Fprintf(r.Stderr, "the next change needs --base: %d to build on this version, %d to build on the latest\n",
				res.Version, res.Artifact.LatestVersion)
		}
		return nil
	})
}

type EditCmd struct {
	Slug      string  `arg:"" help:"Artifact slug."`
	Path      string  `arg:"" help:"File to edit."`
	Old       string  `help:"Exact text to replace." placeholder:"TEXT"`
	New       *string `help:"Replacement text; empty deletes." placeholder:"TEXT"`
	All       bool    `help:"Replace every match of --old."`
	Start     string  `help:"Anchor of the first line to replace, from files cat --anchors." placeholder:"ANCHOR"`
	End       string  `help:"Anchor of the last line to replace (default: --start)." placeholder:"ANCHOR"`
	After     string  `help:"Insert --new as lines after the line with this anchor." placeholder:"ANCHOR"`
	Before    string  `help:"Insert --new as lines before the line with this anchor." placeholder:"ANCHOR"`
	Edits     string  `help:"Read a JSON array of edits from FILE (- for stdin) instead of the flags above." placeholder:"FILE"`
	Label     string  `help:"Version label." placeholder:"LABEL"`
	Expected  int     `help:"Fail unless the latest version is N." placeholder:"N"`
	Base      int     `help:"The version whose file to edit; needed when an earlier version is published." placeholder:"N"`
	KeepStale bool    `name:"keep-stale" help:"Keep the stale mark."`
	Stage     bool    `help:"Add the version without publishing it, for review at its version URL; kazari rollback SLUG N publishes it."`
}

func (c *EditCmd) Run(r *runner) error {
	var edits []artifact.Edit
	var err error
	single := c.Old != "" || c.New != nil || c.Start != "" || c.End != "" || c.After != "" || c.Before != "" || c.All
	switch {
	case c.Edits != "" && single:
		return clix.Usagef("edit: --edits replaces --old, --new, --all, --start, --end, --after and --before")
	case c.Edits != "":
		if edits, err = r.readEdits(c.Edits); err != nil {
			return err
		}
	case c.Old == "" && c.Start == "" && c.After == "" && c.Before == "":
		return clix.Usagef("edit: give --old, --start, --after or --before, with --new, or --edits FILE")
	case c.New == nil:
		return clix.Usagef("edit: --new is required; --new \"\" deletes")
	default:
		edits = []artifact.Edit{{OldText: c.Old, NewText: *c.New, ReplaceAll: c.All, Start: c.Start, End: c.End,
			After: c.After, Before: c.Before}}
	}
	cl, err := r.userClient()
	if err != nil {
		return err
	}
	res, err := cl.Edit(r.Ctx, c.Slug, artifact.EditBody{
		Path: c.Path, Edits: edits, Label: c.Label, ExpectedVersion: c.Expected, BaseVersion: c.Base, KeepStale: c.KeepStale,
		Stage: c.Stage,
	})
	if err != nil {
		return r.baseHint(err, cl, c.Slug)
	}
	printWarnings(clix.TermSafe(r.Stderr), res.Warnings)
	return r.Emit(res, func(w io.Writer) error {
		fmt.Fprintln(clix.TermSafe(w), versionLine(c.Slug, res.Version, res.URL, res.VersionURL, res.Staged,
			res.Artifact.PublishedVersion))
		for i, e := range res.Edits {
			where := fmt.Sprintf("lines %d-%d", e.StartLine, e.EndLine)
			if e.EndLine < e.StartLine {
				where = fmt.Sprintf("removed at line %d", e.StartLine)
			}
			fmt.Fprintf(w, "edit %d: %s (%s", i+1, where, e.Match)
			if e.Replacements > 1 {
				fmt.Fprintf(w, ", %d places", e.Replacements)
			}
			fmt.Fprintln(w, ")")
		}
		return nil
	})
}

func (r *runner) readEdits(name string) ([]artifact.Edit, error) {
	var (
		data []byte
		err  error
	)
	if name == "-" {
		data, err = interruptibly(r.Ctx, func() ([]byte, error) { return io.ReadAll(r.Stdin) })
	} else {
		data, err = os.ReadFile(name)
	}
	if err != nil {
		return nil, fmt.Errorf("edit: read edits: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var edits []artifact.Edit
	if err := dec.Decode(&edits); err != nil {
		return nil, clix.Usagef("edit: --edits must be a JSON array of {old_text, new_text, replace_all} or {start, end, new_text}: %v", err)
	}
	if len(edits) == 0 {
		return nil, clix.Usagef("edit: --edits holds no edits")
	}
	return edits, nil
}

type FilesCmd struct {
	Ls  FilesLsCmd  `cmd:"" help:"List the files of a version."`
	Cat FilesCatCmd `cmd:"" help:"Write a file to stdout."`
}

type FilesLsCmd struct {
	Slug    string `arg:"" help:"Artifact slug."`
	Version int    `help:"List version N instead of the published one." placeholder:"N"`
}

func (c *FilesLsCmd) Validate() error {
	if c.Version < 0 {
		return clix.Usagef("files ls: --version must be a positive integer")
	}
	return nil
}

func (c *FilesLsCmd) Run(r *runner, cl clix.UserAPI) error {
	_, v, err := cl.VersionFiles(r.Ctx, c.Slug, c.Version)
	if err != nil {
		return r.NearSlug(err, cl, c.Slug)
	}
	return r.Emit(v.Files, func(w io.Writer) error {
		tw := clix.NewTable(w)
		tw.Row("PATH", "SIZE", "TYPE", "HASH")
		for _, f := range v.Files {
			tw.Row(f.Path, bytesize.Format(f.Size), f.ContentType, shortHash(f.Hash))
		}
		return tw.Flush()
	})
}

type FilesCatCmd struct {
	Slug    string `arg:"" help:"Artifact slug."`
	Path    string `arg:"" help:"File path within the artifact."`
	Version int    `help:"Read from version N instead of the published one." placeholder:"N"`
	Anchors bool   `help:"Prefix each line with its anchor, for kazari edit --start and --end."`
}

func (c *FilesCatCmd) Run(r *runner, cl clix.UserAPI) error {
	body, _, err := cl.ReadFile(r.Ctx, c.Slug, c.Path, c.Version, c.Anchors)
	if err != nil {
		return err
	}
	defer body.Close()
	if _, err := io.Copy(r.Stdout, body); err != nil {
		return fmt.Errorf("read %s: %w", c.Path, err)
	}
	return nil
}

type SkillCmd struct{}

func (c *SkillCmd) Run(r *runner, cl clix.UserAPI) error {
	md, err := cl.Skill(r.Ctx)
	if err != nil {
		return err
	}
	_, err = io.WriteString(r.Stdout, md)
	return err
}

type MeCmd struct{}

func (c *MeCmd) Run(r *runner, cl clix.UserAPI) error {
	me, err := cl.Me(r.Ctx)
	if err != nil {
		return err
	}
	return r.Emit(me, func(w io.Writer) error {
		tw := clix.NewTable(w)
		tw.Row("handle:", me.Handle)
		switch {
		case me.Role == "":
			tw.Row("admin:", me.Admin)
		case me.Role == "admin" && !me.Admin:
			tw.Row("role:", "admin (this key has no admin scope)")
		default:
			tw.Row("role:", me.Role)
		}
		tw.Row("scopes:", dash(strings.Join(me.Scopes, ", ")))
		tw.Row("source:", dash(me.Source))
		if len(me.Slugs) > 0 {
			tw.Row("slugs:", strings.Join(me.Slugs, ", "))
		}
		if me.ExpiresAt != nil {
			tw.Row("expires:", clix.FmtTime(*me.ExpiresAt))
		}
		tw.Row("storage:", fmtQuota(me.UsedBytes, me.QuotaBytes))
		return tw.Flush()
	})
}

// Without a subcommand it lists.
type KeysCmd struct {
	List   KeysListCmd   `cmd:"" default:"1" help:"List the caller's keys."`
	Issue  KeysIssueCmd  `cmd:"" help:"Issue a key no wider than the one in use; the secret is printed once."`
	Rotate KeysRotateCmd `cmd:"" help:"Replace a key with a new one; the secret is printed once."`
	Revoke KeysRevokeCmd `cmd:"" help:"Revoke a key by its prefix, with the keys issued with it."`
}

type KeysListCmd struct{}

func (c *KeysListCmd) Run(r *runner, cl clix.UserAPI) error {
	keys, err := cl.MyKeys(r.Ctx)
	if err != nil {
		return err
	}
	return r.printKeys(keys)
}

// keyFlags leaves out --scopes, whose default differs between the two commands that issue a key.
type keyFlags struct {
	Label   string `help:"Key label." placeholder:"LABEL"`
	Slugs   string `help:"Comma-separated slug patterns the key is restricted to: an exact slug, or a prefix ending in *, such as 'reports-*' (default: no restriction)." placeholder:"A,B"`
	Expires string `help:"Lifetime, such as 720h or 90d (default: no expiry, or the server's limit)." placeholder:"DURATION"`
}

func (f *keyFlags) request(scopes string) user.IssueKeyBody {
	return user.IssueKeyBody{Label: f.Label, Scopes: splitList(scopes), Slugs: splitList(f.Slugs), ExpiresIn: f.Expires}
}

func splitList(s string) []string {
	var out []string
	for item := range strings.SplitSeq(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// Key alone on stdout so it can be piped into a secret store; what it is on stderr.
func (r *runner) printIssued(k *user.IssuedKey, note string) error {
	return r.Emit(k, func(w io.Writer) error {
		fmt.Fprintln(w, k.Key)
		fmt.Fprintf(clix.TermSafe(r.Stderr), "%s; the key is shown only once\n", note)
		return nil
	})
}

func keyNote(k user.APIKeyView) string {
	note := "scopes " + strings.Join(k.Scopes, ",")
	if len(k.Slugs) > 0 {
		note += ", restricted to " + strings.Join(k.Slugs, ",")
	}
	if k.ExpiresAt != nil {
		note += ", expires " + clix.FmtTime(*k.ExpiresAt)
	}
	return note
}

func rotatedNote(k *user.IssuedKey) string {
	note := fmt.Sprintf("issued key %s (%s)", k.APIKey.Prefix, keyNote(k.APIKey))
	if old := k.Replaces; old != nil && old.ExpiresAt != nil {
		note += fmt.Sprintf(" in place of %s, which works until %s", old.Prefix, clix.FmtTime(*old.ExpiresAt))
	}
	return note
}

type KeysIssueCmd struct {
	Scopes string `help:"Comma-separated scopes (default: those of the key that issues this one)." placeholder:"A,B"`
	keyFlags
}

func (c *KeysIssueCmd) Run(r *runner, cl clix.UserAPI) error {
	k, err := cl.IssueMyKey(r.Ctx, c.request(c.Scopes))
	if err != nil {
		return err
	}
	return r.printIssued(k, fmt.Sprintf("issued key %s (%s)", k.APIKey.Prefix, keyNote(k.APIKey)))
}

type KeysRotateCmd struct {
	Prefix  string `arg:"" help:"The key's prefix, from keys list."`
	Overlap string `help:"How long the old key keeps working, such as 24h (the default), 7d (the most) or 0." placeholder:"DURATION"`
}

func (c *KeysRotateCmd) Run(r *runner, cl clix.UserAPI) error {
	k, err := cl.RotateMyKey(r.Ctx, c.Prefix, c.Overlap)
	if err != nil {
		return err
	}
	return r.printIssued(k, rotatedNote(k))
}

type KeysRevokeCmd struct {
	Prefix string `arg:"" help:"The key's prefix, from keys list."`
}

func (c *KeysRevokeCmd) Run(r *runner, cl clix.UserAPI) error {
	if err := cl.RevokeMyKey(r.Ctx, c.Prefix); err != nil {
		return err
	}
	return r.Emit(wire.OK{OK: true}, func(w io.Writer) error {
		fmt.Fprintf(w, "revoked %s\n", c.Prefix)
		return nil
	})
}

func (r *runner) printKeys(keys []user.APIKeyView) error {
	return r.Emit(keys, func(w io.Writer) error {
		tw := clix.NewTable(w)
		tw.Row("PREFIX", "LABEL", "SCOPES", "SLUGS", "ISSUED BY", "CREATED", "LAST USED", "EXPIRES", "REVOKED", "ROTATED")
		for _, k := range keys {
			tw.Row(k.Prefix, dash(k.Label), dash(strings.Join(k.Scopes, ",")), dash(strings.Join(k.Slugs, ",")), dash(k.IssuedBy), clix.FmtTime(k.CreatedAt), fmtTimePtr(k.LastUsedAt), fmtTimePtr(k.ExpiresAt), fmtTimePtr(k.RevokedAt), fmtTimePtr(k.RotatedAt))
		}
		return tw.Flush()
	})
}

func fmtMap(m map[string]string) string {
	keys := slices.Sorted(maps.Keys(m))
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + m[k]
	}
	return strings.Join(parts, ", ")
}
