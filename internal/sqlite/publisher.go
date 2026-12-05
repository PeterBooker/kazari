package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/publisher"
	"github.com/PeterBooker/kazari/internal/user"
)

// PublisherStore implements publisher.Store.
type PublisherStore struct {
	db *DB
}

// NewPublisherStore returns a publisher store backed by db.
func NewPublisherStore(db *DB) *PublisherStore {
	return &PublisherStore{db: db}
}

func (s *PublisherStore) CreatePublisher(ctx context.Context, p *publisher.Publisher) (err error) {
	ctx, end := s.db.op(ctx, "PublisherStore.CreatePublisher")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		var uid int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM user WHERE handle = ?`, p.Handle).Scan(&uid)
		if errors.Is(err, sql.ErrNoRows) {
			return user.ErrNotFound
		}
		if err != nil {
			return err
		}
		var taken int
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM publisher WHERE issuer = ? AND repository = ?`,
			p.Issuer, p.Repository).Scan(&taken)
		if err != nil {
			return err
		}
		if taken > 0 {
			return fmt.Errorf("%w: %s at %s; remove it first", publisher.ErrExists, p.Repository, p.Issuer)
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO publisher (issuer, repository, user_id, slugs, scopes, ttl, created_by, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			p.Issuer, p.Repository, uid, strings.Join(p.Slugs, " "), strings.Join(p.Scopes, " "), int64(p.TTL), p.CreatedBy, db.Nanos(p.CreatedAt))
		if err != nil {
			return err
		}
		p.ID, err = res.LastInsertId()
		return err
	})
	if err != nil {
		return fmt.Errorf("sqlite: create publisher: %w", err)
	}
	return nil
}

const publisherSelect = `SELECT p.id, p.issuer, p.repository, p.repository_id, u.handle, p.slugs, p.scopes, p.ttl,
	p.created_by, p.created_at, p.last_used_at
FROM publisher p JOIN user u ON u.id = p.user_id`

func scanPublisher(row db.Scanner) (publisher.Publisher, error) {
	var (
		p             publisher.Publisher
		slugs, scopes string
		ttl, created  int64
		used          sql.NullInt64
	)
	if err := row.Scan(&p.ID, &p.Issuer, &p.Repository, &p.RepositoryID, &p.Handle, &slugs, &scopes, &ttl, &p.CreatedBy, &created, &used); err != nil {
		return publisher.Publisher{}, err
	}
	p.Slugs, p.Scopes = strings.Fields(slugs), strings.Fields(scopes)
	p.TTL = time.Duration(ttl)
	p.CreatedAt = db.Time(created)
	p.LastUsedAt = db.PtrTime(used)
	return p, nil
}

func (s *PublisherStore) ListPublishers(ctx context.Context) (_ []publisher.Publisher, err error) {
	ctx, end := s.db.op(ctx, "PublisherStore.ListPublishers")
	defer func() { end(err) }()
	rows, err := s.db.QueryContext(ctx, publisherSelect+` ORDER BY p.id`)
	out, err := db.Collect(rows, err, scanPublisher)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list publishers: %w", err)
	}
	if out == nil {
		out = []publisher.Publisher{}
	}
	return out, nil
}

func (s *PublisherStore) FindPublisher(ctx context.Context, issuer, repository string) (_ *publisher.Publisher, err error) {
	ctx, end := s.db.op(ctx, "PublisherStore.FindPublisher")
	defer func() { end(err) }()
	p, err := scanPublisher(s.db.QueryRowContext(ctx, publisherSelect+` WHERE p.issuer = ? AND p.repository = ?`, issuer, repository))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, publisher.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("sqlite: find publisher: %w", err)
	}
	return &p, nil
}

func (s *PublisherStore) TrustsIssuer(ctx context.Context, issuer string) (_ bool, err error) {
	ctx, end := s.db.op(ctx, "PublisherStore.TrustsIssuer")
	defer func() { end(err) }()
	var one int
	err = s.db.QueryRowContext(ctx, `SELECT 1 FROM publisher WHERE issuer = ? LIMIT 1`, issuer).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("sqlite: trusts issuer: %w", err)
	}
	return true, nil
}

func (s *PublisherStore) UsePublisher(ctx context.Context, id int64, at time.Time, repositoryID string) (err error) {
	ctx, end := s.db.op(ctx, "PublisherStore.UsePublisher")
	defer func() { end(err) }()
	_, err = s.db.ExecContext(ctx, `UPDATE publisher
		SET last_used_at = ?1, repository_id = CASE WHEN repository_id = '' THEN ?2 ELSE repository_id END
		WHERE id = ?3`, db.Nanos(at), repositoryID, id)
	if err != nil {
		return fmt.Errorf("sqlite: use publisher: %w", err)
	}
	return nil
}

func (s *PublisherStore) DeletePublisher(ctx context.Context, id int64) (err error) {
	ctx, end := s.db.op(ctx, "PublisherStore.DeletePublisher")
	defer func() { end(err) }()
	res, err := s.db.ExecContext(ctx, `DELETE FROM publisher WHERE id = ?`, id)
	if err == nil {
		var n int64
		if n, err = res.RowsAffected(); err == nil && n == 0 {
			err = publisher.ErrNotFound
		}
	}
	if err != nil {
		return fmt.Errorf("sqlite: delete publisher: %w", err)
	}
	return nil
}
