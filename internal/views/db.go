package views

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/db"
)

// store: ranges are days in [from, to); methods for one slug return
// artifact.ErrNotFound for an unknown slug.
type store struct {
	db *db.DB
}

func (s *store) op(ctx context.Context, name string) (context.Context, func(error)) {
	return s.db.Op(ctx, scope, name, nil)
}

func viewErr(op string, err error) error {
	if err == nil || artifact.CodeOf(err) != "" {
		return err
	}
	return fmt.Errorf("views: %s: %w", op, err)
}

// AddViews skips counts for an artifact that is gone, and readers whose
// handle no longer resolves.
func (s *store) AddViews(ctx context.Context, b Batch) (err error) {
	ctx, end := s.op(ctx, "ViewStore.AddViews")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		days, err := tx.PrepareContext(ctx,
			`INSERT INTO view_day (artifact_id, day, views, visitors, member_views, link_views)
			 SELECT id, ?, ?, ?, ?, ? FROM artifact WHERE id = ? AND purged_at IS NULL
			 ON CONFLICT (artifact_id, day) DO UPDATE SET
			   views = views + excluded.views, visitors = visitors + excluded.visitors,
			   member_views = member_views + excluded.member_views, link_views = link_views + excluded.link_views`)
		if err != nil {
			return err
		}
		defer days.Close()
		for _, d := range b.Days {
			if _, err := days.ExecContext(ctx, db.Nanos(d.Day), d.Views, d.Visitors, d.MemberViews, d.LinkViews, d.ArtifactID); err != nil {
				return err
			}
		}
		paths, err := tx.PrepareContext(ctx,
			`INSERT INTO view_path_day (artifact_id, day, path, views)
			 SELECT id, ?, ?, ? FROM artifact WHERE id = ? AND purged_at IS NULL
			 ON CONFLICT (artifact_id, day, path) DO UPDATE SET views = views + excluded.views`)
		if err != nil {
			return err
		}
		defer paths.Close()
		for _, p := range b.Paths {
			if _, err := paths.ExecContext(ctx, db.Nanos(p.Day), p.Path, p.Views, p.ArtifactID); err != nil {
				return err
			}
		}
		readers, err := tx.PrepareContext(ctx,
			`INSERT INTO view_reader (artifact_id, user_id, first_at, last_at, views)
			 SELECT a.id, u.id, ?, ?, ? FROM artifact a, user u
			 WHERE a.id = ? AND a.purged_at IS NULL AND u.handle = ?
			 ON CONFLICT (artifact_id, user_id) DO UPDATE SET
			   first_at = min(first_at, excluded.first_at), last_at = max(last_at, excluded.last_at),
			   views = views + excluded.views`)
		if err != nil {
			return err
		}
		defer readers.Close()
		for _, r := range b.Readers {
			if _, err := readers.ExecContext(ctx, db.Nanos(r.FirstAt), db.Nanos(r.LastAt), r.Views, r.ArtifactID, r.Handle); err != nil {
				return err
			}
		}
		for _, d := range b.Instance {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO view_instance_day (day, visitors) VALUES (?, ?)
				 ON CONFLICT (day) DO UPDATE SET visitors = visitors + excluded.visitors`, db.Nanos(d.Day), d.Visitors); err != nil {
				return err
			}
		}
		return addBreakdowns(ctx, tx, b)
	})
	return viewErr("add views", err)
}

// addBreakdowns adds the links, versions and referrers of b: a link by its prefix, skipped once it no longer resolves.
func addBreakdowns(ctx context.Context, tx *sql.Tx, b Batch) error {
	if len(b.Links) > 0 {
		links, err := tx.PrepareContext(ctx,
			`INSERT INTO view_link_day (artifact_id, share_link_id, day, views, visitors)
			 SELECT a.id, l.id, ?, ?, ? FROM artifact a JOIN share_link l ON l.artifact_id = a.id
			 WHERE a.id = ? AND a.purged_at IS NULL AND l.prefix = ?
			 ON CONFLICT (artifact_id, share_link_id, day) DO UPDATE SET
			   views = views + excluded.views, visitors = visitors + excluded.visitors`)
		if err != nil {
			return err
		}
		defer links.Close()
		for _, l := range b.Links {
			if _, err := links.ExecContext(ctx, db.Nanos(l.Day), l.Views, l.Visitors, l.ArtifactID, l.Link); err != nil {
				return err
			}
		}
	}
	if len(b.Versions) > 0 {
		versions, err := tx.PrepareContext(ctx,
			`INSERT INTO view_version_day (artifact_id, version, day, views)
			 SELECT id, ?, ?, ? FROM artifact WHERE id = ? AND purged_at IS NULL
			 ON CONFLICT (artifact_id, version, day) DO UPDATE SET views = views + excluded.views`)
		if err != nil {
			return err
		}
		defer versions.Close()
		for _, v := range b.Versions {
			if _, err := versions.ExecContext(ctx, v.Version, db.Nanos(v.Day), v.Views, v.ArtifactID); err != nil {
				return err
			}
		}
	}
	if len(b.Referrers) > 0 {
		referrers, err := tx.PrepareContext(ctx,
			`INSERT INTO view_referrer_day (artifact_id, day, host, views)
			 SELECT id, ?, ?, ? FROM artifact WHERE id = ? AND purged_at IS NULL
			 ON CONFLICT (artifact_id, day, host) DO UPDATE SET views = views + excluded.views`)
		if err != nil {
			return err
		}
		defer referrers.Close()
		for _, r := range b.Referrers {
			if _, err := referrers.ExecContext(ctx, db.Nanos(r.Day), r.Host, r.Views, r.ArtifactID); err != nil {
				return err
			}
		}
	}
	return nil
}

// pruneBatch is the readers one statement of a prune deletes.
const pruneBatch = 5000

// PruneViews deletes in statements of their own, each one table's oldest day or pruneBatch
// readers: a retention lowered by months is many short writes, not one that holds the lock.
func (s *store) PruneViews(ctx context.Context, before time.Time) (n int64, err error) {
	ctx, end := s.op(ctx, "ViewStore.PruneViews")
	defer func() { end(err) }()
	type stmt struct {
		sql  string
		args []any
	}
	stmts := []stmt{{`DELETE FROM view_reader WHERE (artifact_id, user_id) IN
		(SELECT artifact_id, user_id FROM view_reader WHERE last_at < ? ORDER BY last_at LIMIT ?)`,
		[]any{db.Nanos(before), pruneBatch}}}
	// view_total_day goes after view_day, whose rows subtract from it as they go.
	for _, table := range []string{"view_day", "view_path_day", "view_link_day", "view_version_day", "view_referrer_day",
		"view_instance_day", "view_total_day"} {
		stmts = append(stmts, stmt{`DELETE FROM ` + table + ` WHERE day < ? AND day = (SELECT min(day) FROM ` + table + `)`,
			[]any{db.Nanos(before)}})
	}
	for _, st := range stmts {
		for {
			res, err := s.db.ExecContext(ctx, st.sql, st.args...)
			if err != nil {
				return n, viewErr("prune views", err)
			}
			rows, err := res.RowsAffected()
			if err != nil {
				return n, viewErr("prune views", err)
			}
			if rows == 0 {
				break
			}
			n += rows
		}
	}
	return n, nil
}

// filter narrows a summary to the pages one owner holds and to slug patterns; the zero filter is every page.
type filter struct {
	owner string
	mine  bool
	// slugs are artifact.MatchSlug patterns: a slug, or a prefix and "*", which GLOB reads alike.
	slugs []string
}

func (f filter) all() bool { return !f.mine && len(f.slugs) == 0 }

// where is the filter's condition on the artifact a, and its arguments.
func (f filter) where() (string, []any) {
	var (
		conds []string
		args  []any
	)
	if f.mine {
		conds = append(conds, `a.owner_id = (SELECT id FROM user WHERE handle = ?)`)
		args = append(args, f.owner)
	}
	if len(f.slugs) > 0 {
		globs := make([]string, len(f.slugs))
		for i, p := range f.slugs {
			globs[i] = `a.slug GLOB ?`
			args = append(args, p)
		}
		conds = append(conds, `(`+strings.Join(globs, ` OR `)+`)`)
	}
	if len(conds) == 0 {
		return `1`, nil
	}
	return strings.Join(conds, ` AND `), args
}

func (s *store) SummaryDays(ctx context.Context, f filter, from, to time.Time) (_ []DayTotals, err error) {
	ctx, end := s.op(ctx, "ViewStore.SummaryDays")
	defer func() { end(err) }()
	var rows *sql.Rows
	if f.all() {
		rows, err = s.db.QueryContext(ctx,
			`SELECT day, views, visitors, member_views, link_views
			 FROM view_total_day WHERE day >= ? AND day < ? ORDER BY day`, db.Nanos(from), db.Nanos(to))
	} else {
		// CROSS JOIN fixes the order: the pages the filter leaves, then their days. The other
		// way round reads every page's row of every day in the range.
		cond, args := f.where()
		rows, err = s.db.QueryContext(ctx,
			`SELECT d.day, sum(d.views), sum(d.visitors), sum(d.member_views), sum(d.link_views)
			 FROM artifact a CROSS JOIN view_day d ON d.artifact_id = a.id
			 WHERE d.day >= ? AND d.day < ? AND `+cond+`
			 GROUP BY d.day ORDER BY d.day`, append([]any{db.Nanos(from), db.Nanos(to)}, args...)...)
	}
	out, err := db.Collect(rows, err, scanDay)
	return out, viewErr("summary days", err)
}

// InstanceVisitors has an entry for each day in the range that kept the count.
func (s *store) InstanceVisitors(ctx context.Context, from, to time.Time) (_ []InstanceCount, err error) {
	ctx, end := s.op(ctx, "ViewStore.InstanceVisitors")
	defer func() { end(err) }()
	rows, err := s.db.QueryContext(ctx,
		`SELECT day, visitors FROM view_instance_day WHERE day >= ? AND day < ? ORDER BY day`, db.Nanos(from), db.Nanos(to))
	out, err := db.Collect(rows, err, func(row db.Scanner) (InstanceCount, error) {
		var (
			c   InstanceCount
			day int64
		)
		err := row.Scan(&day, &c.Visitors)
		c.Day = db.Time(day)
		return c, err
	})
	return out, viewErr("instance visitors", err)
}

// Ties go to the slug first in order.
func (s *store) TopArtifacts(ctx context.Context, f filter, from, to time.Time, limit int) (_ []ArtifactTotals, err error) {
	ctx, end := s.op(ctx, "ViewStore.TopArtifacts")
	defer func() { end(err) }()
	cond, args := f.where()
	rows, err := s.db.QueryContext(ctx,
		`SELECT a.slug, sum(d.views), sum(d.visitors), sum(d.member_views), sum(d.link_views)
		 FROM view_day d JOIN artifact a ON a.id = d.artifact_id
		 WHERE d.day >= ? AND d.day < ? AND a.purged_at IS NULL AND `+cond+`
		 GROUP BY a.id ORDER BY sum(d.views) DESC, a.slug LIMIT ?`,
		slices.Concat([]any{db.Nanos(from), db.Nanos(to)}, args, []any{limit})...)
	out, err := db.Collect(rows, err, func(row db.Scanner) (ArtifactTotals, error) {
		var a ArtifactTotals
		err := row.Scan(&a.Slug, &a.Views, &a.Visitors, &a.MemberViews, &a.LinkViews)
		return a, err
	})
	return out, viewErr("top artifacts", err)
}

func (s *store) ArtifactSums(ctx context.Context, slugs []string, from, to time.Time) (_ map[string]Totals, err error) {
	ctx, end := s.op(ctx, "ViewStore.ArtifactSums")
	defer func() { end(err) }()
	out := make(map[string]Totals, len(slugs))
	if len(slugs) == 0 {
		return out, nil
	}
	args := []any{db.Nanos(from), db.Nanos(to)}
	for _, slug := range slugs {
		args = append(args, slug)
	}
	query := `SELECT a.slug, sum(d.views), sum(d.visitors), sum(d.member_views), sum(d.link_views)
		 FROM view_day d JOIN artifact a ON a.id = d.artifact_id
		 WHERE d.day >= ? AND d.day < ? AND a.slug IN (?` + strings.Repeat(", ?", len(slugs)-1) + `)
		 GROUP BY a.id`
	var rows *sql.Rows
	if len(slugs) == 1 {
		// One slug is every read of one artifact, and one text: prepared, where
		// a list's text depends on its length.
		var stmt *sql.Stmt
		if stmt, err = s.db.Prepared(ctx, query); err == nil { //nolint:sqlclosecheck // the pool closes it
			rows, err = stmt.QueryContext(ctx, args...)
		}
	} else {
		rows, err = s.db.QueryContext(ctx, query, args...)
	}
	if err != nil {
		return nil, viewErr("artifact views", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			slug string
			t    Totals
		)
		if err := rows.Scan(&slug, &t.Views, &t.Visitors, &t.MemberViews, &t.LinkViews); err != nil {
			return nil, viewErr("artifact views", err)
		}
		out[slug] = t
	}
	return out, viewErr("artifact views", rows.Err())
}

// artifactID returns artifact.ErrNotFound for a slug that names no artifact.
func (s *store) artifactID(ctx context.Context, slug string) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT id FROM artifact WHERE slug = ?`, slug).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, artifact.ErrNotFound
	}
	return id, err
}

func (s *store) ArtifactDays(ctx context.Context, slug string, from, to time.Time) (_ []DayTotals, err error) {
	ctx, end := s.op(ctx, "ViewStore.ArtifactDays")
	defer func() { end(err) }()
	id, err := s.artifactID(ctx, slug)
	if err != nil {
		return nil, viewErr("artifact days", err)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT day, views, visitors, member_views, link_views
		 FROM view_day WHERE artifact_id = ? AND day >= ? AND day < ? ORDER BY day`, id, db.Nanos(from), db.Nanos(to))
	out, err := db.Collect(rows, err, scanDay)
	return out, viewErr("artifact days", err)
}

// Ties go to the path first in order.
func (s *store) TopPaths(ctx context.Context, slug string, from, to time.Time, limit int) (_ []FileViews, err error) {
	ctx, end := s.op(ctx, "ViewStore.TopPaths")
	defer func() { end(err) }()
	id, err := s.artifactID(ctx, slug)
	if err != nil {
		return nil, viewErr("top paths", err)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT path, sum(views) FROM view_path_day
		 WHERE artifact_id = ? AND day >= ? AND day < ?
		 GROUP BY path ORDER BY sum(views) DESC, path LIMIT ?`, id, db.Nanos(from), db.Nanos(to), limit)
	out, err := db.Collect(rows, err, func(row db.Scanner) (FileViews, error) {
		var f FileViews
		err := row.Scan(&f.Path, &f.Views)
		return f, err
	})
	return out, viewErr("top paths", err)
}

// Readers returns those last seen in the range, the latest first.
func (s *store) Readers(ctx context.Context, slug string, from, to time.Time, limit int) (_ []Reader, err error) {
	ctx, end := s.op(ctx, "ViewStore.Readers")
	defer func() { end(err) }()
	id, err := s.artifactID(ctx, slug)
	if err != nil {
		return nil, viewErr("readers", err)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT u.handle, u.display_name, r.first_at, r.last_at, r.views
		 FROM view_reader r JOIN user u ON u.id = r.user_id
		 WHERE r.artifact_id = ? AND r.last_at >= ? AND r.last_at < ?
		 ORDER BY r.last_at DESC, u.handle LIMIT ?`, id, db.Nanos(from), db.Nanos(to), limit)
	out, err := db.Collect(rows, err, func(row db.Scanner) (Reader, error) {
		var (
			r           Reader
			first, last int64
		)
		err := row.Scan(&r.Handle, &r.Name, &first, &last, &r.Views)
		r.FirstAt, r.LastAt = db.Time(first), db.Time(last)
		return r, err
	})
	return out, viewErr("readers", err)
}

// Links returns the links opened in the range, the most viewed first.
func (s *store) Links(ctx context.Context, slug string, from, to time.Time) (_ []LinkViews, err error) {
	ctx, end := s.op(ctx, "ViewStore.Links")
	defer func() { end(err) }()
	id, err := s.artifactID(ctx, slug)
	if err != nil {
		return nil, viewErr("links", err)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT l.prefix, l.label, sum(v.views), sum(v.visitors), min(v.day), max(v.day)
		 FROM view_link_day v JOIN share_link l ON l.id = v.share_link_id
		 WHERE v.artifact_id = ? AND v.day >= ? AND v.day < ?
		 GROUP BY l.id ORDER BY sum(v.views) DESC, l.prefix`, id, db.Nanos(from), db.Nanos(to))
	out, err := db.Collect(rows, err, func(row db.Scanner) (LinkViews, error) {
		var (
			l           LinkViews
			first, last int64
		)
		err := row.Scan(&l.Prefix, &l.Label, &l.Views, &l.Visitors, &first, &last)
		l.First, l.Last = db.Time(first), db.Time(last)
		return l, err
	})
	return out, viewErr("links", err)
}

// Versions returns the versions viewed in the range, the newest first.
func (s *store) Versions(ctx context.Context, slug string, from, to time.Time) (_ []VersionViews, err error) {
	ctx, end := s.op(ctx, "ViewStore.Versions")
	defer func() { end(err) }()
	id, err := s.artifactID(ctx, slug)
	if err != nil {
		return nil, viewErr("versions", err)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT version, sum(views) FROM view_version_day
		 WHERE artifact_id = ? AND day >= ? AND day < ?
		 GROUP BY version ORDER BY version DESC`, id, db.Nanos(from), db.Nanos(to))
	out, err := db.Collect(rows, err, func(row db.Scanner) (VersionViews, error) {
		var v VersionViews
		err := row.Scan(&v.Version, &v.Views)
		return v, err
	})
	return out, viewErr("versions", err)
}

// TopReferrers: ties go to the host first in order.
func (s *store) TopReferrers(ctx context.Context, slug string, from, to time.Time, limit int) (_ []ReferrerViews, err error) {
	ctx, end := s.op(ctx, "ViewStore.TopReferrers")
	defer func() { end(err) }()
	id, err := s.artifactID(ctx, slug)
	if err != nil {
		return nil, viewErr("referrers", err)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT host, sum(views) FROM view_referrer_day
		 WHERE artifact_id = ? AND day >= ? AND day < ?
		 GROUP BY host ORDER BY sum(views) DESC, host LIMIT ?`, id, db.Nanos(from), db.Nanos(to), limit)
	out, err := db.Collect(rows, err, func(row db.Scanner) (ReferrerViews, error) {
		var r ReferrerViews
		err := row.Scan(&r.Host, &r.Views)
		return r, err
	})
	return out, viewErr("referrers", err)
}

func scanDay(row db.Scanner) (DayTotals, error) {
	var (
		d   DayTotals
		day int64
	)
	err := row.Scan(&day, &d.Views, &d.Visitors, &d.MemberViews, &d.LinkViews)
	d.Day = db.Time(day)
	return d, err
}
