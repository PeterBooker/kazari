package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/review"
)

// ReviewStore implements review.Store.
type ReviewStore struct {
	db *DB
}

// NewReviewStore returns a review store backed by db.
func NewReviewStore(db *DB) *ReviewStore {
	return &ReviewStore{db: db}
}

func reviewErr(op string, err error) error {
	if err == nil || errcode.CodeOf(err) != "" {
		return err
	}
	return fmt.Errorf("sqlite: review %s: %w", op, err)
}

// querier is a *sql.DB or a *sql.Tx.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

const threadSelect = `SELECT t.id, a.slug, t.number, t.version, t.path, t.anchor, t.created_at, t.resolved_at, t.resolved_in,
	t.claim_credential, COALESCE(cu.handle, ''), t.claimed_until
FROM thread t JOIN artifact a ON a.id = t.artifact_id LEFT JOIN user cu ON cu.id = t.claim_user_id`

type threadRow struct {
	id int64
	review.Thread
}

func scanThread(row rowScanner) (threadRow, error) {
	var (
		t                 threadRow
		anchor            string
		created           int64
		resolved, claimed sql.NullInt64
		credential, by    string
	)
	if err := row.Scan(&t.id, &t.Slug, &t.Number, &t.Version, &t.Path, &anchor, &created, &resolved, &t.ResolvedIn,
		&credential, &by, &claimed); err != nil {
		return threadRow{}, err
	}
	if err := json.Unmarshal([]byte(anchor), &t.Anchor); err != nil {
		return threadRow{}, fmt.Errorf("anchor of thread %d: %w", t.Number, err)
	}
	t.CreatedAt = fromNanos(created)
	t.ResolvedAt = ptrTime(resolved)
	if credential != "" && claimed.Valid {
		t.Claim = &review.Claim{Credential: credential, Handle: by, Until: fromNanos(claimed.Int64)}
	}
	return t, nil
}

const commentSelect = `SELECT c.id, c.thread_id, t.number, c.kind, c.author_kind, COALESCE(u.handle, ''),
	COALESCE(NULLIF(u.display_name, ''), u.handle, g.name, ''), c.credential, COALESCE(c.guest_id, 0),
	COALESCE(l.prefix, ''), COALESCE(l.label, ''), c.body, c.idempotency_key, c.created_at, c.edited_at, c.deleted_at
FROM comment c
JOIN thread t ON t.id = c.thread_id
LEFT JOIN user u ON u.id = c.user_id
LEFT JOIN review_guest g ON g.id = c.guest_id
LEFT JOIN share_link l ON l.id = g.share_link_id`

type commentRow struct {
	thread int64
	review.Comment
}

func scanComment(row rowScanner) (commentRow, error) {
	var (
		c               commentRow
		created         int64
		edited, deleted sql.NullInt64
	)
	a := &c.Author
	if err := row.Scan(&c.ID, &c.thread, &c.Thread, &c.Kind, &a.Kind, &a.Handle, &a.Name, &a.Credential, &a.GuestID,
		&a.LinkPrefix, &a.Link, &c.Body, &c.Key, &created, &edited, &deleted); err != nil {
		return commentRow{}, err
	}
	c.CreatedAt = fromNanos(created)
	c.EditedAt = ptrTime(edited)
	c.DeletedAt = ptrTime(deleted)
	return c, nil
}

// placeholders returns "?, ?, ?" and the ids as arguments.
func placeholders(ids []int64) (string, []any) {
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return strings.TrimSuffix(strings.Repeat("?, ", len(ids)), ", "), args
}

// loadThreads returns the threads that match where, in its order, with
// their comments (the first of each unless full),
// their counts and the newest placement at or before version at, 0 for the
// newest of all.
func loadThreads(ctx context.Context, q querier, full bool, at int, where string, args ...any) ([]threadRow, error) {
	rows, err := q.QueryContext(ctx, threadSelect+` WHERE `+where, args...)
	threads, err := collect(rows, err, scanThread)
	if err != nil || len(threads) == 0 {
		return threads, err
	}
	byID := make(map[int64]*threadRow, len(threads))
	ids := make([]int64, len(threads))
	for i := range threads {
		byID[threads[i].id] = &threads[i]
		ids[i] = threads[i].id
	}
	in, inArgs := placeholders(ids)

	which := `c.thread_id IN (` + in + `)`
	if !full {
		which = `c.id IN (SELECT MIN(id) FROM comment WHERE thread_id IN (` + in + `) GROUP BY thread_id)`
	}
	rows, err = q.QueryContext(ctx, commentSelect+` WHERE `+which+` ORDER BY c.id`, inArgs...)
	comments, err := collect(rows, err, scanComment)
	if err != nil {
		return nil, err
	}
	for _, c := range comments {
		t := byID[c.thread]
		t.Comments = append(t.Comments, c.Comment)
	}

	rows, err = q.QueryContext(ctx, `SELECT thread_id, COUNT(*) FROM comment
		WHERE thread_id IN (`+in+`) AND kind = 'comment' AND deleted_at IS NULL GROUP BY thread_id`, inArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id int64
			n  int
		)
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		byID[id].CommentCount = n
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	for i := range threads {
		if threads[i].CommentCount > 0 {
			continue
		}
		for j := range threads[i].Comments {
			if a := &threads[i].Comments[j].Author; a.Kind == review.AuthorGuest {
				a.Name = ""
			}
		}
	}

	bound, placeArgs := ``, inArgs
	if at > 0 {
		bound = ` AND version <= ?`
		placeArgs = append(append([]any{}, inArgs...), at)
	}
	rows, err = q.QueryContext(ctx, `SELECT p.thread_id, p.version, p.state, p.anchor FROM thread_placement p
		WHERE p.thread_id IN (`+in+`)
		  AND p.version = (SELECT MAX(version) FROM thread_placement WHERE thread_id = p.thread_id`+bound+`)`, placeArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id     int64
			p      review.Placement
			anchor string
		)
		if err := rows.Scan(&id, &p.Version, &p.State, &anchor); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(anchor), &p.Anchor); err != nil {
			return nil, fmt.Errorf("placement of thread %d: %w", byID[id].Number, err)
		}
		byID[id].Placement = &p
	}
	return threads, errors.Join(rows.Err(), rows.Close())
}

func loadThread(ctx context.Context, q querier, slug string, aid int64, number int) (*threadRow, error) {
	threads, err := loadThreads(ctx, q, true, 0, `t.artifact_id = ? AND t.number = ?`, aid, number)
	if err != nil {
		return nil, err
	}
	if len(threads) == 0 {
		return nil, review.Errorf(review.ErrThreadNotFound, "%s has no thread #%d", slug, number)
	}
	return &threads[0], nil
}

// insertComment adds c to the thread and sets its ID.
func insertComment(ctx context.Context, tx *sql.Tx, aid, tid int64, c *review.Comment) error {
	var user, guest sql.NullInt64
	if c.Author.Kind == review.AuthorGuest {
		err := tx.QueryRowContext(ctx, `SELECT id FROM review_guest WHERE id = ? AND artifact_id = ?`, c.Author.GuestID, aid).Scan(&guest)
		if errors.Is(err, sql.ErrNoRows) {
			return review.Errorf(review.ErrInvalid, "unknown guest")
		}
		if err != nil {
			return err
		}
	} else {
		err := tx.QueryRowContext(ctx, `SELECT id FROM user WHERE handle = ?`, c.Author.Handle).Scan(&user)
		if errors.Is(err, sql.ErrNoRows) {
			return review.Errorf(review.ErrInvalid, "unknown user %q", c.Author.Handle)
		}
		if err != nil {
			return err
		}
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO comment
		(thread_id, artifact_id, kind, author_kind, user_id, guest_id, credential, body, idempotency_key, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		tid, aid, c.Kind, c.Author.Kind, user, guest, c.Author.Credential, c.Body, c.Key, toNanos(c.CreatedAt))
	if artifactIsUnique(err) {
		return review.Errorf(review.ErrInvalid, "a request with this idempotency key is being written; send it again")
	}
	if err != nil {
		return err
	}
	c.ID, err = res.LastInsertId()
	return err
}

func (s *ReviewStore) CreateThread(ctx context.Context, slug string, t *review.Thread, c *review.Comment, state string, maxOpen int) (err error) {
	ctx, end := s.db.op(ctx, "ReviewStore.CreateThread")
	defer func() { end(err) }()
	anchor, err := json.Marshal(t.Anchor)
	if err != nil {
		return reviewErr("create thread", err)
	}
	err = inTx(ctx, s.db, func(tx *sql.Tx) error {
		aid, err := lookupArtifactID(ctx, tx, slug)
		if err != nil {
			return err
		}
		var open, last int
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FILTER (WHERE resolved_at IS NULL), COALESCE(MAX(number), 0)
			FROM thread WHERE artifact_id = ?`, aid).Scan(&open, &last)
		if err != nil {
			return err
		}
		if maxOpen > 0 && open >= maxOpen {
			return review.ErrCommentLimit
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO thread (artifact_id, number, version, path, anchor, created_at)
			VALUES (?, ?, ?, ?, ?, ?)`, aid, last+1, t.Version, t.Path, string(anchor), toNanos(t.CreatedAt))
		if err != nil {
			return err
		}
		tid, err := res.LastInsertId()
		if err != nil {
			return err
		}
		if err := insertComment(ctx, tx, aid, tid, c); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO thread_placement (thread_id, version, state, anchor) VALUES (?, ?, ?, ?)`,
			tid, t.Version, state, string(anchor)); err != nil {
			return err
		}
		t.Number, c.Thread = last+1, last+1
		return nil
	})
	return reviewErr("create thread", err)
}

func (s *ReviewStore) Thread(ctx context.Context, slug string, number int) (_ *review.Thread, err error) {
	ctx, end := s.db.op(ctx, "ReviewStore.Thread")
	defer func() { end(err) }()
	var out *review.Thread
	err = readTx(ctx, s.db, func(tx *sql.Tx) error {
		aid, err := lookupArtifactID(ctx, tx, slug)
		if err != nil {
			return err
		}
		t, err := loadThread(ctx, tx, slug, aid, number)
		if err != nil {
			return err
		}
		out = &t.Thread
		return nil
	})
	if err != nil {
		return nil, reviewErr("thread", err)
	}
	return out, nil
}

func (s *ReviewStore) Threads(ctx context.Context, q review.Query) (_ review.Page, err error) {
	ctx, end := s.db.op(ctx, "ReviewStore.Threads")
	defer func() { end(err) }()
	limit := q.Limit
	if limit <= 0 {
		limit = review.DefaultListLimit
	}
	limit = min(limit, review.MaxListLimit)

	where, args := []string{`t.artifact_id = ?`}, []any{nil}
	switch q.Status {
	case review.StatusResolved:
		where = append(where, `t.resolved_at IS NOT NULL`)
	case review.StatusAll:
	default:
		where = append(where, `t.resolved_at IS NULL`)
	}
	if q.Version > 0 {
		where = append(where, `t.version = ?`)
		args = append(args, q.Version)
	}
	if q.Path != "" {
		where = append(where, `t.path = ?`)
		args = append(args, q.Path)
	}
	if len(q.Hide) > 0 {
		where = append(where, `t.version NOT IN (`+strings.TrimSuffix(strings.Repeat("?, ", len(q.Hide)), ", ")+`)`)
		for _, v := range q.Hide {
			args = append(args, v)
		}
	}
	if q.Cursor != "" {
		after, err := strconv.Atoi(q.Cursor)
		if err != nil || after < 0 {
			return review.Page{}, review.Errorf(review.ErrInvalid, "invalid cursor")
		}
		where = append(where, `t.number > ?`)
		args = append(args, after)
	}
	args = append(args, limit+1)

	var page review.Page
	err = readTx(ctx, s.db, func(tx *sql.Tx) error {
		aid, err := lookupArtifactID(ctx, tx, q.Slug)
		if err != nil {
			return err
		}
		args[0] = aid
		threads, err := loadThreads(ctx, tx, q.Full, q.At, strings.Join(where, ` AND `)+` ORDER BY t.number LIMIT ?`, args...)
		if err != nil {
			return err
		}
		if len(threads) > limit {
			threads = threads[:limit]
			page.NextCursor = strconv.Itoa(threads[limit-1].Number)
		}
		page.Threads = make([]review.Thread, len(threads))
		for i := range threads {
			page.Threads[i] = threads[i].Thread
		}
		return nil
	})
	if err != nil {
		return review.Page{}, reviewErr("threads", err)
	}
	return page, nil
}

func (s *ReviewStore) Inbox(ctx context.Context, handle string, slugs []string, cursor string, limit int) (_ review.Page, err error) {
	ctx, end := s.db.op(ctx, "ReviewStore.Inbox")
	defer func() { end(err) }()
	if limit <= 0 {
		limit = review.DefaultListLimit
	}
	limit = min(limit, review.MaxListLimit)
	before := int64(-1)
	if cursor != "" {
		if before, err = strconv.ParseInt(cursor, 10, 64); err != nil || before < 0 {
			return review.Page{}, review.Errorf(review.ErrInvalid, "invalid cursor")
		}
	}

	patterns, err := slugPatterns(slugs)
	if err != nil {
		return review.Page{}, reviewErr("inbox", err)
	}
	type latest struct{ thread, comment int64 }
	var page review.Page
	err = readTx(ctx, s.db, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT t.id, MAX(c.id) AS last FROM thread t
			JOIN artifact a ON a.id = t.artifact_id
			JOIN comment c ON c.thread_id = t.id
			JOIN user u ON u.handle = ?1
			WHERE t.resolved_at IS NULL AND a.deleted_at IS NULL AND a.purged_at IS NULL
			  AND (a.owner_id = u.id OR EXISTS (SELECT 1 FROM artifact_actor x WHERE x.artifact_id = a.id AND x.user_id = u.id))
			  AND `+slugMatches(4)+`
			GROUP BY t.id HAVING ?2 < 0 OR last < ?2
			ORDER BY last DESC LIMIT ?3`, handle, before, limit+1, patterns)
		found, err := collect(rows, err, func(row rowScanner) (latest, error) {
			var l latest
			err := row.Scan(&l.thread, &l.comment)
			return l, err
		})
		if err != nil || len(found) == 0 {
			return err
		}
		if len(found) > limit {
			found = found[:limit]
			page.NextCursor = strconv.FormatInt(found[limit-1].comment, 10)
		}
		ids := make([]int64, len(found))
		for i, l := range found {
			ids[i] = l.thread
		}
		in, args := placeholders(ids)
		threads, err := loadThreads(ctx, tx, false, 0, `t.id IN (`+in+`)`, args...)
		if err != nil {
			return err
		}
		byID := make(map[int64]review.Thread, len(threads))
		for _, t := range threads {
			byID[t.id] = t.Thread
		}
		page.Threads = make([]review.Thread, len(ids))
		for i, id := range ids {
			page.Threads[i] = byID[id]
		}
		return nil
	})
	if err != nil {
		return review.Page{}, reviewErr("inbox", err)
	}
	return page, nil
}

func (s *ReviewStore) UpdateThread(ctx context.Context, slug string, number, maxOpen int, fn func(t *review.Thread) error) (err error) {
	ctx, end := s.db.op(ctx, "ReviewStore.UpdateThread")
	defer func() { end(err) }()
	var refused error
	err = inTx(ctx, s.db, func(tx *sql.Tx) error {
		aid, err := lookupArtifactID(ctx, tx, slug)
		if err != nil {
			return err
		}
		t, err := loadThread(ctx, tx, slug, aid, number)
		if err != nil {
			return err
		}
		before := make(map[int64]review.Comment, len(t.Comments))
		for _, c := range t.Comments {
			before[c.ID] = c
		}
		wasResolved, anchor := t.ResolvedAt != nil, t.Anchor
		if refused = fn(&t.Thread); refused != nil {
			return refused
		}
		if wasResolved && t.ResolvedAt == nil && maxOpen > 0 {
			var open int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM thread WHERE artifact_id = ? AND resolved_at IS NULL`, aid).Scan(&open); err != nil {
				return err
			}
			if open >= maxOpen {
				return review.ErrCommentLimit
			}
		}
		if err := updateAnchor(ctx, tx, &t.Thread, t.id, anchor); err != nil {
			return err
		}

		var (
			credential string
			claimant   sql.NullInt64
			until      sql.NullInt64
		)
		if c := t.Claim; c != nil {
			credential, until = c.Credential, sql.NullInt64{Int64: toNanos(c.Until), Valid: true}
			err := tx.QueryRowContext(ctx, `SELECT id FROM user WHERE handle = ?`, c.Handle).Scan(&claimant)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE thread SET resolved_at = ?, resolved_in = ?, claim_credential = ?,
			claim_user_id = ?, claimed_until = ? WHERE id = ?`,
			nullNanos(t.ResolvedAt), t.ResolvedIn, credential, claimant, until, t.id); err != nil {
			return err
		}
		for i := range t.Comments {
			c := &t.Comments[i]
			if c.ID == 0 {
				if err := insertComment(ctx, tx, aid, t.id, c); err != nil {
					return err
				}
				c.Thread = t.Number
				continue
			}
			was, ok := before[c.ID]
			if !ok {
				return fmt.Errorf("comment %d is not of thread #%d", c.ID, t.Number)
			}
			if was.Body == c.Body && sameTime(was.EditedAt, c.EditedAt) && sameTime(was.DeletedAt, c.DeletedAt) {
				continue
			}
			if _, err := tx.ExecContext(ctx, `UPDATE comment SET body = ?, edited_at = ?, deleted_at = ? WHERE id = ?`,
				c.Body, nullNanos(c.EditedAt), nullNanos(c.DeletedAt), c.ID); err != nil {
				return err
			}
		}
		return nil
	})
	if refused != nil {
		return refused
	}
	return reviewErr("update thread", err)
}

// updateAnchor writes t's anchor, and each placement's at its version, when
// it is not the one the thread had.
func updateAnchor(ctx context.Context, tx *sql.Tx, t *review.Thread, tid int64, was review.Anchor) error {
	now, err := json.Marshal(t.Anchor)
	if err != nil {
		return err
	}
	old, err := json.Marshal(was)
	if err != nil {
		return err
	}
	if string(now) == string(old) {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE thread SET anchor = ? WHERE id = ?`, string(now), tid); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT version FROM thread_placement WHERE thread_id = ?`, tid)
	versions, err := collect(rows, err, func(row rowScanner) (int, error) {
		var v int
		err := row.Scan(&v)
		return v, err
	})
	if err != nil {
		return err
	}
	for _, v := range versions {
		a := t.Anchor
		a.Version = v
		b, err := json.Marshal(a)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE thread_placement SET anchor = ? WHERE thread_id = ? AND version = ?`, string(b), tid, v); err != nil {
			return err
		}
	}
	return nil
}

// slugPatterns returns the patterns of artifact.MatchSlug as the JSON array
// slugMatches reads.
func slugPatterns(slugs []string) (string, error) {
	if slugs == nil {
		slugs = []string{}
	}
	b, err := json.Marshal(slugs)
	return string(b), err
}

// slugMatches is the condition that a.slug matches one of the patterns
// bound as the JSON array ?n, as artifact.MatchSlug decides: an empty array
// matches every slug. substr rather than LIKE or GLOB: no character of a
// pattern is ever read as a wildcard.
func slugMatches(n int) string {
	p := "?" + strconv.Itoa(n)
	return `(json_array_length(` + p + `) = 0 OR EXISTS (SELECT 1 FROM json_each(` + p + `) sp WHERE sp.value = a.slug
		OR (substr(sp.value, -1) = '*' AND substr(a.slug, 1, length(sp.value) - 1) = substr(sp.value, 1, length(sp.value) - 1))))`
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

func (s *ReviewStore) SetPlacements(ctx context.Context, slug string, version int, placed []review.Placed) (err error) {
	ctx, end := s.db.op(ctx, "ReviewStore.SetPlacements")
	defer func() { end(err) }()
	err = inTx(ctx, s.db, func(tx *sql.Tx) error {
		aid, err := lookupArtifactID(ctx, tx, slug)
		if err != nil {
			return err
		}
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO thread_placement (thread_id, version, state, anchor)
			SELECT id, ?3, ?4, ?5 FROM thread WHERE artifact_id = ?1 AND number = ?2
			ON CONFLICT (thread_id, version) DO UPDATE SET state = excluded.state, anchor = excluded.anchor`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, p := range placed {
			anchor, err := json.Marshal(p.Anchor)
			if err != nil {
				return err
			}
			if _, err := stmt.ExecContext(ctx, aid, p.Thread, version, p.State, string(anchor)); err != nil {
				return err
			}
		}
		return nil
	})
	return reviewErr("set placements", err)
}

func (s *ReviewStore) Report(ctx context.Context, slug string, version int) (_ review.Report, err error) {
	ctx, end := s.db.op(ctx, "ReviewStore.Report")
	defer func() { end(err) }()
	var out review.Report
	err = readTx(ctx, s.db, func(tx *sql.Tx) error {
		aid, err := lookupArtifactID(ctx, tx, slug)
		if err != nil {
			return err
		}
		type placed struct {
			number int
			state  sql.NullString
		}
		rows, err := tx.QueryContext(ctx, `SELECT t.number, p.state FROM thread t
			LEFT JOIN thread_placement p ON p.thread_id = t.id AND p.version = ?2
			WHERE t.artifact_id = ?1 AND t.resolved_at IS NULL ORDER BY t.number`, aid, version)
		threads, err := collect(rows, err, func(row rowScanner) (placed, error) {
			var p placed
			err := row.Scan(&p.number, &p.state)
			return p, err
		})
		if err != nil {
			return err
		}
		out.Open = len(threads)
		for _, t := range threads {
			switch t.state.String {
			case review.Moved:
				out.Moved = append(out.Moved, t.number)
			case review.Gone:
				out.Gone = append(out.Gone, t.number)
			case review.Unknown:
				out.Unknown = append(out.Unknown, t.number)
			}
		}
		return nil
	})
	if err != nil {
		return review.Report{}, reviewErr("report", err)
	}
	return out, nil
}

func (s *ReviewStore) Activity(ctx context.Context, q review.ActivityQuery) (_ review.ActivityPage, err error) {
	ctx, end := s.db.op(ctx, "ReviewStore.Activity")
	defer func() { end(err) }()
	limit := q.Limit
	if limit <= 0 {
		limit = review.MaxListLimit
	}
	scope := ` AND ?4 = '' AND (a.owner_id = u.id OR EXISTS (SELECT 1 FROM artifact_actor x WHERE x.artifact_id = a.id AND x.user_id = u.id))`
	if q.Slug != "" {
		scope = ` AND a.slug = ?4`
	}
	scope += ` AND ` + slugMatches(6)
	joins := ` FROM comment c JOIN thread t ON t.id = c.thread_id JOIN artifact a ON a.id = c.artifact_id
		JOIN user u ON u.handle = ?5 WHERE `
	from := joins + `c.id > ?1 AND c.deleted_at IS NULL AND a.deleted_at IS NULL AND a.purged_at IS NULL
		AND (?2 = '' OR c.kind = ?2) AND (?3 = '' OR c.credential <> ?3)` + scope
	patterns, err := slugPatterns(q.Slugs)
	if err != nil {
		return review.ActivityPage{}, reviewErr("activity", err)
	}
	args := []any{q.After, q.Kind, q.NotBy, q.Slug, q.Handle, patterns}
	since := int64(0)
	if !q.Since.IsZero() {
		since = toNanos(q.Since)
	}
	var page review.ActivityPage
	err = readTx(ctx, s.db, func(tx *sql.Tx) error {
		// ?1 to ?3 are bound for the statements below and narrow nothing here.
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(c.id), 0)`+joins+`?1 IS ?1 AND ?2 IS ?2 AND ?3 IS ?3`+scope,
			args...).Scan(&page.Head); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT c.id, c.kind, a.slug, t.number, t.version, c.author_kind, c.created_at`+from+
			` AND c.created_at >= ?7 ORDER BY c.id LIMIT ?8`, append(args, since, limit+1)...)
		page.Rows, err = collect(rows, err, func(row rowScanner) (review.Activity, error) {
			var (
				a       review.Activity
				created int64
			)
			err := row.Scan(&a.ID, &a.Kind, &a.Slug, &a.Thread, &a.Version, &a.AuthorKind, &created)
			a.CreatedAt = fromNanos(created)
			return a, err
		})
		if err != nil {
			return err
		}
		if len(page.Rows) > limit {
			page.Rows, page.More = page.Rows[:limit], true
		}
		if since == 0 {
			return nil
		}
		return tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1`+from+` AND c.created_at < ?7)`, append(args, since)...).Scan(&page.Skipped)
	})
	if err != nil {
		return review.ActivityPage{}, reviewErr("activity", err)
	}
	return page, nil
}

func (s *ReviewStore) Unseen(ctx context.Context, handle string, slugs []string) (_ map[string][]int, err error) {
	ctx, end := s.db.op(ctx, "ReviewStore.Unseen")
	defer func() { end(err) }()
	out := map[string][]int{}
	// SQLite binds at most 32766 values in one statement.
	const batch = 500
	for len(slugs) > 0 {
		n := min(len(slugs), batch)
		args := make([]any, 0, n+1)
		args = append(args, handle)
		for _, slug := range slugs[:n] {
			args = append(args, slug)
		}
		slugs = slugs[n:]
		rows, err := s.db.QueryContext(ctx, `SELECT a.slug, t.number FROM thread t
			JOIN artifact a ON a.id = t.artifact_id JOIN user u ON u.handle = ?
			LEFT JOIN review_seen r ON r.user_id = u.id AND r.artifact_id = t.artifact_id
			WHERE t.resolved_at IS NULL AND a.slug IN (`+strings.TrimSuffix(strings.Repeat("?, ", n), ", ")+`)
				AND EXISTS (SELECT 1 FROM comment c WHERE c.thread_id = t.id AND c.id > COALESCE(r.comment_id, 0)
					AND NOT (c.author_kind = 'member' AND c.user_id IS u.id))
			ORDER BY a.slug, t.number`, args...)
		found, err := collect(rows, err, func(row rowScanner) (slugCount, error) {
			var c slugCount
			err := row.Scan(&c.slug, &c.count)
			return c, err
		})
		if err != nil {
			return nil, reviewErr("unseen", err)
		}
		for _, f := range found {
			out[f.slug] = append(out[f.slug], f.count)
		}
	}
	return out, nil
}

func (s *ReviewStore) MarkSeen(ctx context.Context, handle, slug string) (err error) {
	ctx, end := s.db.op(ctx, "ReviewStore.MarkSeen")
	defer func() { end(err) }()
	_, err = s.db.ExecContext(ctx, `INSERT INTO review_seen (user_id, artifact_id, comment_id)
		SELECT u.id, a.id, (SELECT COALESCE(MAX(id), 0) FROM comment WHERE artifact_id = a.id)
		FROM user u, artifact a WHERE u.handle = ?1 AND a.slug = ?2
		ON CONFLICT (user_id, artifact_id) DO UPDATE SET comment_id = MAX(comment_id, excluded.comment_id)`, handle, slug)
	return reviewErr("mark seen", err)
}

func (s *ReviewStore) CommentThread(ctx context.Context, slug string, id int64) (_ int, err error) {
	ctx, end := s.db.op(ctx, "ReviewStore.CommentThread")
	defer func() { end(err) }()
	var number int
	err = s.db.QueryRowContext(ctx, `SELECT t.number FROM comment c
		JOIN thread t ON t.id = c.thread_id JOIN artifact a ON a.id = t.artifact_id
		WHERE c.id = ? AND a.slug = ?`, id, slug).Scan(&number)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, review.ErrCommentNotFound
	}
	if err != nil {
		return 0, reviewErr("comment thread", err)
	}
	return number, nil
}

func (s *ReviewStore) KeyedComment(ctx context.Context, slug, handle, key string) (_ *review.Comment, err error) {
	ctx, end := s.db.op(ctx, "ReviewStore.KeyedComment")
	defer func() { end(err) }()
	if key == "" {
		return nil, review.ErrCommentNotFound
	}
	c, err := scanComment(s.db.QueryRowContext(ctx, commentSelect+`
		WHERE c.artifact_id = (SELECT id FROM artifact WHERE slug = ?) AND u.handle = ? AND c.idempotency_key = ?`,
		slug, handle, key))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, review.ErrCommentNotFound
	}
	if err != nil {
		return nil, reviewErr("keyed comment", err)
	}
	return &c.Comment, nil
}

type slugCount struct {
	slug  string
	count int
}

func (s *ReviewStore) OpenCounts(ctx context.Context, slugs []string) (_ map[string]int, err error) {
	ctx, end := s.db.op(ctx, "ReviewStore.OpenCounts")
	defer func() { end(err) }()
	out := map[string]int{}
	// SQLite binds at most 32766 values in one statement.
	const batch = 500
	for len(slugs) > 0 {
		n := min(len(slugs), batch)
		args := make([]any, n)
		for i, slug := range slugs[:n] {
			args[i] = slug
		}
		slugs = slugs[n:]
		rows, err := s.db.QueryContext(ctx, `SELECT a.slug, COUNT(*) FROM thread t JOIN artifact a ON a.id = t.artifact_id
			WHERE t.resolved_at IS NULL AND a.slug IN (`+strings.TrimSuffix(strings.Repeat("?, ", n), ", ")+`)
			GROUP BY a.slug`, args...)
		counts, err := collect(rows, err, func(row rowScanner) (slugCount, error) {
			var c slugCount
			err := row.Scan(&c.slug, &c.count)
			return c, err
		})
		if err != nil {
			return nil, reviewErr("open counts", err)
		}
		for _, c := range counts {
			out[c.slug] = c.count
		}
	}
	return out, nil
}

func (s *ReviewStore) CreateGuest(ctx context.Context, slug, prefix string, g *review.Guest, cookieHash string, at time.Time, limit int) (err error) {
	ctx, end := s.db.op(ctx, "ReviewStore.CreateGuest")
	defer func() { end(err) }()
	err = inTx(ctx, s.db, func(tx *sql.Tx) error {
		aid, err := lookupArtifactID(ctx, tx, slug)
		if err != nil {
			return err
		}
		var (
			link   sql.NullInt64
			label  string
			guests int
		)
		if prefix == "" {
			err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM review_guest WHERE artifact_id = ? AND share_link_id IS NULL AND created_at >= ?`,
				aid, toNanos(at.Add(-24*time.Hour))).Scan(&guests)
		} else {
			err = tx.QueryRowContext(ctx, `SELECT id, label FROM share_link WHERE artifact_id = ? AND prefix = ?`, aid, prefix).Scan(&link, &label)
			if errors.Is(err, sql.ErrNoRows) {
				return artifact.ErrLinkNotFound
			}
			if err == nil {
				err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM review_guest WHERE share_link_id = ?`, link).Scan(&guests)
			}
		}
		if err != nil {
			return err
		}
		if limit > 0 && guests >= limit {
			return review.ErrCommentLimit
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO review_guest (artifact_id, share_link_id, name, cookie_hash, created_at) VALUES (?, ?, ?, ?, ?)`,
			aid, link, g.Name, cookieHash, toNanos(at))
		if err != nil {
			return err
		}
		if g.ID, err = res.LastInsertId(); err != nil {
			return err
		}
		g.LinkPrefix, g.Link = prefix, label
		return nil
	})
	return reviewErr("create guest", err)
}

func (s *ReviewStore) Guest(ctx context.Context, slug, cookieHash string) (_ *review.Guest, err error) {
	ctx, end := s.db.op(ctx, "ReviewStore.Guest")
	defer func() { end(err) }()
	var g review.Guest
	err = s.db.QueryRowContext(ctx, `SELECT g.id, g.name, COALESCE(l.prefix, ''), COALESCE(l.label, '') FROM review_guest g
		JOIN artifact a ON a.id = g.artifact_id LEFT JOIN share_link l ON l.id = g.share_link_id
		WHERE a.slug = ? AND g.cookie_hash = ?`, slug, cookieHash).Scan(&g.ID, &g.Name, &g.LinkPrefix, &g.Link)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, review.ErrGuestNotFound
	}
	if err != nil {
		return nil, reviewErr("guest", err)
	}
	return &g, nil
}

func (s *ReviewStore) GuestComments(ctx context.Context, slug, prefix string, since time.Time) (_ int, err error) {
	ctx, end := s.db.op(ctx, "ReviewStore.GuestComments")
	defer func() { end(err) }()
	var n int
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM comment c
		JOIN review_guest g ON g.id = c.guest_id JOIN artifact a ON a.id = g.artifact_id
		LEFT JOIN share_link l ON l.id = g.share_link_id
		WHERE a.slug = ? AND COALESCE(l.prefix, '') = ? AND c.created_at >= ?`, slug, prefix, toNanos(since)).Scan(&n)
	if err != nil {
		return 0, reviewErr("guest comments", err)
	}
	return n, nil
}
