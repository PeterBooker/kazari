package audit

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/PeterBooker/kazari/internal/db"
)

type Log struct {
	db *db.DB
}

var (
	_ Recorder = (*Log)(nil)
	_ Reader   = (*Log)(nil)
)

func NewLog(d *db.DB) *Log {
	return &Log{db: d}
}

const pkg = "github.com/PeterBooker/kazari/internal/audit"

func (s *Log) op(ctx context.Context, name string) (context.Context, func(error)) {
	return s.db.Op(ctx, pkg, name, nil)
}

// Record stamps a zero e.At with the current time and ignores e.ID. The event has
// happened, so it is recorded even when the request that caused it has ended.
func (s *Log) Record(ctx context.Context, e Event) (err error) {
	ctx, end := s.op(context.WithoutCancel(ctx), "AuditStore.Record")
	defer func() { end(err) }()
	if e.At.IsZero() {
		e.At = time.Now()
	}
	details := []byte("{}")
	if len(e.Details) > 0 {
		var err error
		if details, err = json.Marshal(e.Details); err != nil {
			return fmt.Errorf("audit: record audit %s: %w", e.Action, err)
		}
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO audit_event (at, actor, action, slug, subject, details)
		VALUES (?, ?, ?, ?, ?, ?)`, db.Nanos(e.At), e.Actor, e.Action, e.Slug, e.Subject, string(details))
	if err != nil {
		return fmt.Errorf("audit: record audit %s: %w", e.Action, err)
	}
	return nil
}

// pruneBatch is how many events one statement of Prune removes: the first run on an
// instance with years of them is many short writes, not one that holds the lock.
const pruneBatch = 2000

// Prune deletes the events recorded before the given time, and returns how many.
func (s *Log) Prune(ctx context.Context, before time.Time) (n int64, err error) {
	ctx, end := s.op(ctx, "AuditStore.Prune")
	defer func() { end(err) }()
	for {
		res, err := s.db.ExecContext(ctx, `DELETE FROM audit_event WHERE id IN
			(SELECT id FROM audit_event WHERE at < ? ORDER BY at LIMIT ?)`, db.Nanos(before), pruneBatch)
		if err != nil {
			return n, fmt.Errorf("audit: prune: %w", err)
		}
		rows, err := res.RowsAffected()
		if err != nil {
			return n, fmt.Errorf("audit: prune: %w", err)
		}
		n += rows
		if rows < pruneBatch {
			return n, nil
		}
	}
}

const (
	defaultAuditLimit = 100
	maxAuditLimit     = 1000
)

type auditCursor struct {
	At int64 `json:"a"`
	ID int64 `json:"i"`
}

func encodeAuditCursor(c auditCursor) string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeAuditCursor(s string) (auditCursor, error) {
	var c auditCursor
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if err != nil || c.ID <= 0 {
		return c, fmt.Errorf("%w: invalid cursor", ErrInvalidQuery)
	}
	return c, nil
}

// List matches Slug, Actor and Subject exactly and pages by (at, id), so events
// recorded in the same nanosecond are neither repeated nor skipped.
func (s *Log) List(ctx context.Context, q Query) (_ Page, err error) {
	ctx, end := s.op(ctx, "AuditStore.List")
	defer func() { end(err) }()
	if err := q.Validate(); err != nil {
		return Page{}, err
	}
	var (
		where []string
		args  []any
	)
	if !q.Since.IsZero() {
		where = append(where, "at >= ?")
		args = append(args, db.Nanos(q.Since))
	}
	if !q.Until.IsZero() {
		where = append(where, "at < ?")
		args = append(args, db.Nanos(q.Until))
	}
	if q.Slug != "" {
		where = append(where, "slug = ?")
		args = append(args, q.Slug)
	}
	if q.Actor != "" {
		where = append(where, "actor = ?")
		args = append(args, q.Actor)
	}
	if q.Subject != "" {
		where = append(where, "subject = ?")
		args = append(args, q.Subject)
	}
	if len(q.Actions) > 0 {
		conds := make([]string, 0, len(q.Actions))
		for _, a := range q.Actions {
			if strings.HasSuffix(a, ".") {
				// substr rather than LIKE: the prefix is never read as a wildcard.
				conds = append(conds, "substr(action, 1, ?) = ?")
				args = append(args, len(a), a)
				continue
			}
			conds = append(conds, "action = ?")
			args = append(args, a)
		}
		where = append(where, "("+strings.Join(conds, " OR ")+")")
	}
	if q.Cursor != "" {
		c, err := decodeAuditCursor(q.Cursor)
		if err != nil {
			return Page{}, err
		}
		where = append(where, "(at < ? OR (at = ? AND id < ?))")
		args = append(args, c.At, c.At, c.ID)
	}
	limit := q.Limit
	switch {
	case limit <= 0:
		limit = defaultAuditLimit
	case limit > maxAuditLimit:
		limit = maxAuditLimit
	}
	query := `SELECT id, at, actor, action, slug, subject, details FROM audit_event`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY at DESC, id DESC LIMIT ?"
	args = append(args, limit+1)

	rows, err := s.db.QueryContext(ctx, query, args...)
	var page Page
	page.Events, err = db.Collect(rows, err, func(row db.Scanner) (Event, error) {
		var (
			e       Event
			at      int64
			details string
		)
		if err := row.Scan(&e.ID, &at, &e.Actor, &e.Action, &e.Slug, &e.Subject, &details); err != nil {
			return e, err
		}
		e.At = db.Time(at)
		if err := json.Unmarshal([]byte(details), &e.Details); err != nil {
			return e, fmt.Errorf("event %d details: %w", e.ID, err)
		}
		if len(e.Details) == 0 {
			e.Details = nil
		}
		return e, nil
	})
	if err != nil {
		return Page{}, fmt.Errorf("audit: list audit: %w", err)
	}
	if len(page.Events) > limit {
		page.Events = page.Events[:limit]
		last := page.Events[limit-1]
		page.NextCursor = encodeAuditCursor(auditCursor{At: db.Nanos(last.At), ID: last.ID})
	}
	return page, nil
}
