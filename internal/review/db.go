package review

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
	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/errcode"
)

// store: each method owns its transaction; artifacts are named by slug
// (unknown: artifact.ErrNotFound), users by handle, and the caller passes the
// time. A thread without a comment to read hides its guest's name.
type store struct {
	db *db.DB
}

const pkg = "github.com/PeterBooker/kazari/internal/review"

func (s *store) op(ctx context.Context, name string) (context.Context, func(error)) {
	return s.db.Op(ctx, pkg, name, nil)
}

// prepared is query prepared for the life of the pool, run in tx.
func (s *store) prepared(ctx context.Context, tx *sql.Tx, query string) (*sql.Stmt, error) {
	stmt, err := s.db.Prepared(ctx, query)
	if err != nil {
		return nil, err
	}
	return tx.StmtContext(ctx, stmt), nil
}

// scopeSize is how many artifacts the user of the handle ?1 owns or published to, the most
// a scope of theirs holds, and the newest comment there is.
const scopeSize = `SELECT COALESCE((SELECT (SELECT COUNT(*) FROM artifact a WHERE a.owner_id = u.id)
		+ (SELECT COUNT(*) FROM artifact_actor x WHERE x.user_id = u.id) FROM user u WHERE u.handle = ?1), 0),
	(SELECT COALESCE(MAX(id), 0) FROM comment)`

func artifactID(ctx context.Context, q db.Querier, slug string) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx, `SELECT id FROM artifact WHERE slug = ?`, slug).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, artifact.ErrNotFound
	}
	return id, err
}

func reviewErr(op string, err error) error {
	if err == nil || errcode.CodeOf(err) != "" {
		return err
	}
	return fmt.Errorf("review: %s: %w", op, err)
}

const threadSelect = `SELECT t.id, a.slug, t.number, t.version, t.path, t.anchor, t.created_at, t.resolved_at, t.resolved_in,
	t.claim_credential, COALESCE(cu.handle, ''), t.claimed_until
FROM thread t JOIN artifact a ON a.id = t.artifact_id LEFT JOIN user cu ON cu.id = t.claim_user_id`

type threadRow struct {
	id int64
	Thread
}

func scanThread(row db.Scanner) (threadRow, error) {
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
	t.CreatedAt = db.Time(created)
	t.ResolvedAt = db.PtrTime(resolved)
	if credential != "" && claimed.Valid {
		t.Claim = &Claim{Credential: credential, Handle: by, Until: db.Time(claimed.Int64)}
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
	Comment
}

func scanComment(row db.Scanner) (commentRow, error) {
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
	c.CreatedAt = db.Time(created)
	c.EditedAt = db.PtrTime(edited)
	c.DeletedAt = db.PtrTime(deleted)
	return c, nil
}

func placeholders(ids []int64) (string, []any) {
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return strings.TrimSuffix(strings.Repeat("?, ", len(ids)), ", "), args
}

// loadThreads attaches the first comment of each thread (all unless full) and
// the newest placement at or before version at, 0 for the newest of all.
func loadThreads(ctx context.Context, q db.Querier, full bool, at int, where string, args ...any) ([]threadRow, error) {
	rows, err := q.QueryContext(ctx, threadSelect+` WHERE `+where, args...)
	threads, err := db.Collect(rows, err, scanThread)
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
	comments, err := db.Collect(rows, err, scanComment)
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
			if a := &threads[i].Comments[j].Author; a.Kind == AuthorGuest {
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
			p      Placement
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

func loadThread(ctx context.Context, q db.Querier, slug string, aid int64, number int) (*threadRow, error) {
	threads, err := loadThreads(ctx, q, true, 0, `t.artifact_id = ? AND t.number = ?`, aid, number)
	if err != nil {
		return nil, err
	}
	if len(threads) == 0 {
		return nil, Errorf(ErrThreadNotFound, "%s has no thread #%d", slug, number)
	}
	return &threads[0], nil
}

func insertComment(ctx context.Context, tx *sql.Tx, aid, tid int64, c *Comment) error {
	var user, guest sql.NullInt64
	if c.Author.Kind == AuthorGuest {
		err := tx.QueryRowContext(ctx, `SELECT id FROM review_guest WHERE id = ? AND artifact_id = ?`, c.Author.GuestID, aid).Scan(&guest)
		if errors.Is(err, sql.ErrNoRows) {
			return Errorf(ErrInvalid, "unknown guest")
		}
		if err != nil {
			return err
		}
	} else {
		err := tx.QueryRowContext(ctx, `SELECT id FROM user WHERE handle = ?`, c.Author.Handle).Scan(&user)
		if errors.Is(err, sql.ErrNoRows) {
			return Errorf(ErrInvalid, "unknown user %q", c.Author.Handle)
		}
		if err != nil {
			return err
		}
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO comment
		(thread_id, artifact_id, kind, author_kind, user_id, guest_id, credential, body, idempotency_key, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		tid, aid, c.Kind, c.Author.Kind, user, guest, c.Author.Credential, c.Body, c.Key, db.Nanos(c.CreatedAt))
	if db.Duplicate(err) {
		return Errorf(ErrInvalid, "a request with this idempotency key is being written; send it again")
	}
	if err != nil {
		return err
	}
	c.ID, err = res.LastInsertId()
	return err
}

func (s *store) CreateThread(ctx context.Context, slug string, t *Thread, c *Comment, state string, maxOpen int) (err error) {
	ctx, end := s.op(ctx, "ReviewStore.CreateThread")
	defer func() { end(err) }()
	anchor, err := json.Marshal(t.Anchor)
	if err != nil {
		return reviewErr("create thread", err)
	}
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		aid, err := artifactID(ctx, tx, slug)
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
			return ErrCommentLimit
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO thread (artifact_id, number, version, path, anchor, created_at)
			VALUES (?, ?, ?, ?, ?, ?)`, aid, last+1, t.Version, t.Path, string(anchor), db.Nanos(t.CreatedAt))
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

func (s *store) Thread(ctx context.Context, slug string, number int) (_ *Thread, err error) {
	ctx, end := s.op(ctx, "ReviewStore.Thread")
	defer func() { end(err) }()
	var out *Thread
	err = db.ReadTx(ctx, s.db, func(tx *sql.Tx) error {
		aid, err := artifactID(ctx, tx, slug)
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

func (s *store) Threads(ctx context.Context, q Query) (_ Page, err error) {
	ctx, end := s.op(ctx, "ReviewStore.Threads")
	defer func() { end(err) }()
	limit := q.Limit
	if limit <= 0 {
		limit = DefaultListLimit
	}
	limit = min(limit, MaxListLimit)

	where, args := []string{`t.artifact_id = ?`}, []any{nil}
	switch q.Status {
	case StatusResolved:
		where = append(where, `t.resolved_at IS NOT NULL`)
	case StatusAll:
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
			return Page{}, Errorf(ErrInvalid, "invalid cursor")
		}
		where = append(where, `t.number > ?`)
		args = append(args, after)
	}
	args = append(args, limit+1)

	var page Page
	err = db.ReadTx(ctx, s.db, func(tx *sql.Tx) error {
		aid, err := artifactID(ctx, tx, q.Slug)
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
		page.Threads = make([]Thread, len(threads))
		for i := range threads {
			page.Threads[i] = threads[i].Thread
		}
		return nil
	})
	if err != nil {
		return Page{}, reviewErr("threads", err)
	}
	return page, nil
}

func (s *store) Inbox(ctx context.Context, handle string, slugs []string, cursor string, limit int) (_ Page, err error) {
	ctx, end := s.op(ctx, "ReviewStore.Inbox")
	defer func() { end(err) }()
	if limit <= 0 {
		limit = DefaultListLimit
	}
	limit = min(limit, MaxListLimit)
	before := int64(-1)
	if cursor != "" {
		if before, err = strconv.ParseInt(cursor, 10, 64); err != nil || before < 0 {
			return Page{}, Errorf(ErrInvalid, "invalid cursor")
		}
	}

	patterns, err := slugPatterns(slugs)
	if err != nil {
		return Page{}, reviewErr("inbox", err)
	}
	type latest struct{ thread, comment int64 }
	var page Page
	err = db.ReadTx(ctx, s.db, func(tx *sql.Tx) error {
		read := func(query string, start, end int64, limit int) ([]latest, error) {
			stmt, err := s.prepared(ctx, tx, query) //nolint:sqlclosecheck // the transaction closes it
			if err != nil {
				return nil, err
			}
			rows, err := stmt.QueryContext(ctx, handle, start, end, patterns, limit)
			return db.Collect(rows, err, func(row db.Scanner) (latest, error) {
				var l latest
				err := row.Scan(&l.thread, &l.comment)
				return l, err
			})
		}
		stmt, err := s.prepared(ctx, tx, scopeSize) //nolint:sqlclosecheck // the transaction closes it
		if err != nil {
			return err
		}
		var n, newest int64
		if err := stmt.QueryRowContext(ctx, handle).Scan(&n, &newest); err != nil || n == 0 {
			return err
		}
		// The threads with the newest comments are most often among the newest comments there
		// are, read down from the cursor until a window of inboxWindow ids for each artifact in
		// scope; reading the threads of each artifact costs more than an id each.
		end := newest + 1
		if before >= 0 {
			end = min(before, end)
		}
		start := max(end-inboxWindow*n, 0)
		found, err := read(inboxByComment, start, end, limit+1)
		if err == nil && len(found) <= limit && start > 0 {
			var rest []latest
			rest, err = read(inboxByArtifact, 0, start, limit+1-len(found))
			found = append(found, rest...)
		}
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
		byID := make(map[int64]Thread, len(threads))
		for _, t := range threads {
			byID[t.id] = t.Thread
		}
		page.Threads = make([]Thread, len(ids))
		for i, id := range ids {
			page.Threads[i] = byID[id]
		}
		return nil
	})
	if err != nil {
		return Page{}, reviewErr("inbox", err)
	}
	return page, nil
}

// inboxWindow is the ids read down from the cursor for each artifact in scope before the
// threads of each artifact.
const inboxWindow = 2

// The statements of Inbox read the open threads in scope whose newest comment is at least ?2
// and before ?3, the newest first, for the handle ?1, the slug patterns ?4 and ?5 at most.
var (
	// inboxByComment reads comments down, the newest of each open thread in scope: the scope
	// first, which leaves out most comments for the least.
	inboxByComment = `SELECT c.thread_id, c.id FROM comment c JOIN artifact a ON a.id = c.artifact_id
		JOIN user u ON u.handle = ?1 JOIN thread t ON t.id = c.thread_id
		WHERE c.id >= ?2 AND c.id < ?3 AND a.deleted_at IS NULL AND a.purged_at IS NULL
		  AND (a.owner_id = u.id OR EXISTS (SELECT 1 FROM artifact_actor x WHERE x.artifact_id = a.id AND x.user_id = u.id))
		  AND ` + slugMatches(4) + ` AND t.resolved_at IS NULL
		  AND NOT EXISTS (SELECT 1 FROM comment n WHERE n.thread_id = t.id AND n.id > c.id)
		ORDER BY c.id DESC LIMIT ?5`
	// inboxByArtifact reads the open threads of each artifact in scope by thread_open, and the
	// newest comment of each thread once, by comment_thread. It lists the artifacts with a
	// union, where an OR reads artifact_actor again for each artifact.
	inboxByArtifact = `WITH o AS MATERIALIZED (
			SELECT t.id, (SELECT MAX(c.id) FROM comment c WHERE c.thread_id = t.id) AS last
			FROM user u CROSS JOIN artifact a CROSS JOIN thread t ON t.artifact_id = a.id
			WHERE u.handle = ?1 AND t.resolved_at IS NULL AND a.deleted_at IS NULL AND a.purged_at IS NULL
			  AND a.id IN (SELECT y.id FROM artifact y WHERE y.owner_id = u.id
			    UNION ALL SELECT x.artifact_id FROM artifact_actor x WHERE x.user_id = u.id)
			  AND ` + slugMatches(4) + `)
		SELECT id, last FROM o WHERE last >= ?2 AND last < ?3 ORDER BY last DESC LIMIT ?5`
)

func (s *store) UpdateThread(ctx context.Context, slug string, number, maxOpen int, fn func(t *Thread) error) (err error) {
	ctx, end := s.op(ctx, "ReviewStore.UpdateThread")
	defer func() { end(err) }()
	var refused error
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		aid, err := artifactID(ctx, tx, slug)
		if err != nil {
			return err
		}
		t, err := loadThread(ctx, tx, slug, aid, number)
		if err != nil {
			return err
		}
		before := make(map[int64]Comment, len(t.Comments))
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
				return ErrCommentLimit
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
			credential, until = c.Credential, sql.NullInt64{Int64: db.Nanos(c.Until), Valid: true}
			err := tx.QueryRowContext(ctx, `SELECT id FROM user WHERE handle = ?`, c.Handle).Scan(&claimant)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE thread SET resolved_at = ?, resolved_in = ?, claim_credential = ?,
			claim_user_id = ?, claimed_until = ? WHERE id = ?`,
			db.NullNanos(t.ResolvedAt), t.ResolvedIn, credential, claimant, until, t.id); err != nil {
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
				c.Body, db.NullNanos(c.EditedAt), db.NullNanos(c.DeletedAt), c.ID); err != nil {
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

// updateAnchor writes only anchors that changed.
func updateAnchor(ctx context.Context, tx *sql.Tx, t *Thread, tid int64, was Anchor) error {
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
	versions, err := db.Collect(rows, err, func(row db.Scanner) (int, error) {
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

func slugPatterns(slugs []string) (string, error) {
	if slugs == nil {
		slugs = []string{}
	}
	b, err := json.Marshal(slugs)
	return string(b), err
}

// slugMatches mirrors artifact.MatchSlug over the JSON array ?n; an empty array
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

func (s *store) SetPlacements(ctx context.Context, slug string, version int, placed []Placed) (err error) {
	ctx, end := s.op(ctx, "ReviewStore.SetPlacements")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		aid, err := artifactID(ctx, tx, slug)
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

func (s *store) Report(ctx context.Context, slug string, version int) (_ Report, err error) {
	ctx, end := s.op(ctx, "ReviewStore.Report")
	defer func() { end(err) }()
	var out Report
	err = db.ReadTx(ctx, s.db, func(tx *sql.Tx) error {
		aid, err := artifactID(ctx, tx, slug)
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
		threads, err := db.Collect(rows, err, func(row db.Scanner) (placed, error) {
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
			case Moved:
				out.Moved = append(out.Moved, t.number)
			case Gone:
				out.Gone = append(out.Gone, t.number)
			case Unknown:
				out.Unknown = append(out.Unknown, t.number)
			}
		}
		return nil
	})
	if err != nil {
		return Report{}, reviewErr("report", err)
	}
	return out, nil
}

func (s *store) Activity(ctx context.Context, q ActivityQuery) (_ ActivityPage, err error) {
	ctx, end := s.op(ctx, "ReviewStore.Activity")
	defer func() { end(err) }()
	limit := q.Limit
	if limit <= 0 {
		limit = MaxListLimit
	}
	patterns, err := slugPatterns(q.Slugs)
	if err != nil {
		return ActivityPage{}, reviewErr("activity", err)
	}
	r := activityRead{s: s, args: []any{q.After, q.Kind, q.NotBy, q.Slug, q.Handle, patterns}}
	if !q.Since.IsZero() {
		r.since = db.Nanos(q.Since)
	}
	walk := activityScope
	if q.Slug != "" {
		walk = activityOne
	}
	var page ActivityPage
	err = db.ReadTx(ctx, s.db, func(tx *sql.Tx) error {
		r.tx = tx
		err := r.head(ctx, q.Slug != "", &page.Head)
		// The head's scope holds every row, so none is newer than it.
		if err != nil || page.Head <= q.After {
			return err
		}
		if page.Rows, err = r.rows(ctx, walk.rows, q.After, page.Head, limit+1); err != nil {
			return err
		}
		if len(page.Rows) > limit {
			page.Rows, page.More = page.Rows[:limit], true
		}
		if r.since == 0 {
			return nil
		}
		page.Skipped, err = r.skipped(ctx, walk.skipped, q.After, page.Head)
		return err
	})
	if err != nil {
		return ActivityPage{}, reviewErr("activity", err)
	}
	return page, nil
}

// Before the newest comment of each artifact in scope, the head reads down the newest
// comment ids there are: a scope with recent activity finds its head in a few of them, where
// the newest of each artifact costs a read of every artifact. A scope that misses has read
// those ids for nothing, at about what an artifact costs each.
const (
	// artifactsPerHeadID keeps a miss to an eighth more than reading each artifact.
	artifactsPerHeadID = 8
	// headIDs keeps a miss to about a millisecond for the largest scopes, whose own count of
	// artifacts already costs more.
	headIDs = 1024
)

// activityRead runs the statements of one Activity, prepared: a poll at the head runs them
// often and finds little.
type activityRead struct {
	s  *store
	tx *sql.Tx
	// args are ?1 to ?6 of every statement.
	args  []any
	since int64
}

func (r *activityRead) row(ctx context.Context, query string, args []any, dest ...any) error {
	stmt, err := r.s.prepared(ctx, r.tx, query) //nolint:sqlclosecheck // the transaction closes it
	if err != nil {
		return err
	}
	return stmt.QueryRowContext(ctx, args...).Scan(dest...)
}

// head reads the newest comment in scope.
func (r *activityRead) head(ctx context.Context, oneSlug bool, head *int64) error {
	if oneSlug {
		return r.row(ctx, activityOne.head, r.args, head)
	}
	var n, newest int64
	if err := r.row(ctx, scopeSize, r.args[4:5], &n, &newest); err != nil || n == 0 {
		return err
	}
	err := r.row(ctx, activityScope.head, append(r.args[:6:6], newest-min(max(n/artifactsPerHeadID, 1), headIDs)), head)
	if errors.Is(err, sql.ErrNoRows) {
		err = r.row(ctx, activityHeadOfEach, r.args, head)
	}
	return err
}

func (r *activityRead) bind(after, last int64, more ...any) []any {
	args := make([]any, 0, 9)
	args = append(append(args, after), r.args[1:]...)
	return append(append(args, last, r.since), more...)
}

func (r *activityRead) rows(ctx context.Context, query string, after, last int64, limit int) ([]Activity, error) {
	stmt, err := r.s.prepared(ctx, r.tx, query) //nolint:sqlclosecheck // the transaction closes it
	if err != nil {
		return nil, err
	}
	rows, err := stmt.QueryContext(ctx, r.bind(after, last, limit)...)
	return db.Collect(rows, err, func(row db.Scanner) (Activity, error) {
		var (
			a       Activity
			created int64
		)
		err := row.Scan(&a.ID, &a.Kind, &a.Slug, &a.Thread, &a.Version, &a.AuthorKind, &created)
		a.CreatedAt = db.Time(created)
		return a, err
	})
}

func (r *activityRead) skipped(ctx context.Context, query string, after, last int64) (bool, error) {
	var skipped bool
	return skipped, r.row(ctx, query, r.bind(after, last), &skipped)
}

// The statements of Activity bind ?1 the cursor, ?2 the kind, ?3 the credential left out, ?4
// the slug, ?5 the handle and ?6 the slug patterns, and read none of ?1 to ?3 for the head.
// Rows and skipped walk comment ids after ?1 up to ?7, the head, testing each for scope; ?8
// is Since and rows reads ?9 at most.
type activityStatements struct{ head, rows, skipped string }

const (
	activityCols    = `SELECT c.id, c.kind, a.slug, t.number, t.version, c.author_kind, c.created_at`
	activityComment = `c.id > ?1 AND c.id <= ?7 AND c.deleted_at IS NULL AND (?2 = '' OR c.kind = ?2) AND (?3 = '' OR c.credential <> ?3)`
	activityLive    = ` AND a.deleted_at IS NULL AND a.purged_at IS NULL`
	activityUnbound = `?1 IS ?1 AND ?2 IS ?2 AND ?3 IS ?3`
	activityHeads   = ` FROM comment c JOIN artifact a ON a.id = c.artifact_id JOIN user u ON u.handle = ?5 WHERE `
	activityJoins   = ` FROM comment c JOIN thread t ON t.id = c.thread_id JOIN artifact a ON a.id = c.artifact_id
		JOIN user u ON u.handle = ?5 WHERE `
)

var (
	activityOneScope = ` AND a.slug = ?4 AND ` + slugMatches(6)
	activityInScope  = ` AND ?4 = '' AND (a.owner_id = u.id
		OR EXISTS (SELECT 1 FROM artifact_actor x WHERE x.artifact_id = a.id AND x.user_id = u.id)) AND ` + slugMatches(6)

	// activityOne reads one artifact.
	activityOne = activityStatements{
		head:    `SELECT COALESCE(MAX(c.id), 0)` + activityHeads + activityUnbound + activityOneScope,
		rows:    activityRows(activityJoins + activityComment + activityLive + activityOneScope),
		skipped: activitySkipped(activityJoins + activityComment + activityLive + activityOneScope),
	}
	// activityScope reads a person's artifacts; its head reads down from the newest comment
	// to ?7.
	activityScope = activityStatements{
		head:    `SELECT c.id` + activityHeads + `c.id >= ?7 AND ` + activityUnbound + activityInScope + ` ORDER BY c.id DESC LIMIT 1`,
		rows:    activityRows(activityJoins + activityComment + activityLive + activityInScope),
		skipped: activitySkipped(activityJoins + activityComment + activityLive + activityInScope),
	}
	// activityHeadOfEach is the newest comment of each artifact in a person's scope, by
	// comment_artifact.
	activityHeadOfEach = `SELECT COALESCE(MAX((SELECT MAX(c.id) FROM comment c WHERE c.artifact_id = a.id)), 0)
		FROM user u CROSS JOIN artifact a WHERE u.handle = ?5 AND ?4 = ''
		  AND (a.owner_id = u.id OR a.id IN (SELECT x.artifact_id FROM artifact_actor x WHERE x.user_id = u.id))
		  AND ` + slugMatches(6) + ` AND ` + activityUnbound
)

func activityRows(from string) string {
	return activityCols + from + ` AND c.created_at >= ?8 ORDER BY c.id LIMIT ?9`
}

func activitySkipped(from string) string {
	return `SELECT EXISTS (SELECT 1` + from + ` AND c.created_at < ?8)`
}

func (s *store) Unseen(ctx context.Context, handle string, slugs []string) (_ map[string][]int, err error) {
	ctx, end := s.op(ctx, "ReviewStore.Unseen")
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
		found, err := db.Collect(rows, err, func(row db.Scanner) (slugCount, error) {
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

func (s *store) MarkSeen(ctx context.Context, handle, slug string) (err error) {
	ctx, end := s.op(ctx, "ReviewStore.MarkSeen")
	defer func() { end(err) }()
	_, err = s.db.ExecContext(ctx, `INSERT INTO review_seen (user_id, artifact_id, comment_id)
		SELECT u.id, a.id, (SELECT COALESCE(MAX(id), 0) FROM comment WHERE artifact_id = a.id)
		FROM user u, artifact a WHERE u.handle = ?1 AND a.slug = ?2
		ON CONFLICT (user_id, artifact_id) DO UPDATE SET comment_id = MAX(comment_id, excluded.comment_id)`, handle, slug)
	return reviewErr("mark seen", err)
}

func (s *store) CommentThread(ctx context.Context, slug string, id int64) (_ int, err error) {
	ctx, end := s.op(ctx, "ReviewStore.CommentThread")
	defer func() { end(err) }()
	var number int
	err = s.db.QueryRowContext(ctx, `SELECT t.number FROM comment c
		JOIN thread t ON t.id = c.thread_id JOIN artifact a ON a.id = t.artifact_id
		WHERE c.id = ? AND a.slug = ?`, id, slug).Scan(&number)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrCommentNotFound
	}
	if err != nil {
		return 0, reviewErr("comment thread", err)
	}
	return number, nil
}

func (s *store) KeyedComment(ctx context.Context, slug, handle, key string) (_ *Comment, err error) {
	ctx, end := s.op(ctx, "ReviewStore.KeyedComment")
	defer func() { end(err) }()
	if key == "" {
		return nil, ErrCommentNotFound
	}
	c, err := scanComment(s.db.QueryRowContext(ctx, commentSelect+`
		WHERE c.artifact_id = (SELECT id FROM artifact WHERE slug = ?) AND u.handle = ? AND c.idempotency_key = ?`,
		slug, handle, key))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrCommentNotFound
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

func (s *store) OpenCounts(ctx context.Context, slugs []string) (_ map[string]int, err error) {
	ctx, end := s.op(ctx, "ReviewStore.OpenCounts")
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
		query := `SELECT a.slug, COUNT(*) FROM thread t JOIN artifact a ON a.id = t.artifact_id
			WHERE t.resolved_at IS NULL AND a.slug IN (` + strings.TrimSuffix(strings.Repeat("?, ", n), ", ") + `)
			GROUP BY a.slug`
		var (
			rows *sql.Rows
			err  error
		)
		if n == 1 {
			// One slug is every read of one artifact, and one text: prepared,
			// where a list's text depends on its length.
			var stmt *sql.Stmt
			if stmt, err = s.db.Prepared(ctx, query); err == nil { //nolint:sqlclosecheck // the pool closes it
				rows, err = stmt.QueryContext(ctx, args...)
			}
		} else {
			rows, err = s.db.QueryContext(ctx, query, args...)
		}
		counts, err := db.Collect(rows, err, func(row db.Scanner) (slugCount, error) {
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

func (s *store) CreateGuest(ctx context.Context, slug, prefix string, g *Guest, cookieHash string, at time.Time, limit int) (err error) {
	ctx, end := s.op(ctx, "ReviewStore.CreateGuest")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		aid, err := artifactID(ctx, tx, slug)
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
				aid, db.Nanos(at.Add(-24*time.Hour))).Scan(&guests)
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
			return ErrCommentLimit
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO review_guest (artifact_id, share_link_id, name, cookie_hash, created_at) VALUES (?, ?, ?, ?, ?)`,
			aid, link, g.Name, cookieHash, db.Nanos(at))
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

func (s *store) Guest(ctx context.Context, slug, cookieHash string) (_ *Guest, err error) {
	ctx, end := s.op(ctx, "ReviewStore.Guest")
	defer func() { end(err) }()
	var g Guest
	err = s.db.QueryRowContext(ctx, `SELECT g.id, g.name, COALESCE(l.prefix, ''), COALESCE(l.label, '') FROM review_guest g
		JOIN artifact a ON a.id = g.artifact_id LEFT JOIN share_link l ON l.id = g.share_link_id
		WHERE a.slug = ? AND g.cookie_hash = ?`, slug, cookieHash).Scan(&g.ID, &g.Name, &g.LinkPrefix, &g.Link)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrGuestNotFound
	}
	if err != nil {
		return nil, reviewErr("guest", err)
	}
	return &g, nil
}

func (s *store) GuestComments(ctx context.Context, slug, prefix string, since time.Time) (_ int, err error) {
	ctx, end := s.op(ctx, "ReviewStore.GuestComments")
	defer func() { end(err) }()
	var n int
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM comment c
		JOIN review_guest g ON g.id = c.guest_id JOIN artifact a ON a.id = g.artifact_id
		LEFT JOIN share_link l ON l.id = g.share_link_id
		WHERE a.slug = ? AND COALESCE(l.prefix, '') = ? AND c.created_at >= ?`, slug, prefix, db.Nanos(since)).Scan(&n)
	if err != nil {
		return 0, reviewErr("guest comments", err)
	}
	return n, nil
}
