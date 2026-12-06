package publisher

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/user"
)

// store: each method owns its transaction.
type store struct {
	db *db.DB
}

const pkg = "github.com/PeterBooker/kazari/internal/publisher"

func (s *store) op(ctx context.Context, name string) (context.Context, func(error)) {
	return s.db.Op(ctx, pkg, name, nil)
}

func (s *store) CreatePublisher(ctx context.Context, p *Publisher) (err error) {
	ctx, end := s.op(ctx, "PublisherStore.CreatePublisher")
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
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM publisher WHERE issuer = ? AND repository = ? AND ref = ? AND environment = ?`,
			p.Issuer, p.Repository, p.Ref, p.Environment).Scan(&taken)
		if err != nil {
			return err
		}
		if taken > 0 {
			return fmt.Errorf("%w: %s at %s%s; remove it first", ErrExists, p.Repository, p.Issuer, describeConditions(p.Ref, p.Environment))
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO publisher (issuer, repository, ref, environment, user_id, slugs, scopes, ttl, created_by, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			p.Issuer, p.Repository, p.Ref, p.Environment, uid, strings.Join(p.Slugs, " "), strings.Join(p.Scopes, " "), int64(p.TTL), p.CreatedBy, db.Nanos(p.CreatedAt))
		if err != nil {
			return err
		}
		p.ID, err = res.LastInsertId()
		return err
	})
	if err != nil {
		return fmt.Errorf("publisher: create publisher: %w", err)
	}
	return nil
}

const publisherSelect = `SELECT p.id, p.issuer, p.repository, p.repository_id, u.handle, p.ref, p.environment, p.slugs, p.scopes, p.ttl,
	p.created_by, p.created_at, p.last_used_at
FROM publisher p JOIN user u ON u.id = p.user_id`

func scanPublisher(row db.Scanner) (Publisher, error) {
	var (
		p             Publisher
		slugs, scopes string
		ttl, created  int64
		used          sql.NullInt64
	)
	if err := row.Scan(&p.ID, &p.Issuer, &p.Repository, &p.RepositoryID, &p.Handle, &p.Ref, &p.Environment, &slugs, &scopes, &ttl, &p.CreatedBy, &created, &used); err != nil {
		return Publisher{}, err
	}
	p.Slugs, p.Scopes = strings.Fields(slugs), strings.Fields(scopes)
	p.TTL = time.Duration(ttl)
	p.CreatedAt = db.Time(created)
	p.LastUsedAt = db.PtrTime(used)
	return p, nil
}

func (s *store) ListPublishers(ctx context.Context) (_ []Publisher, err error) {
	ctx, end := s.op(ctx, "PublisherStore.ListPublishers")
	defer func() { end(err) }()
	rows, err := s.db.QueryContext(ctx, publisherSelect+` ORDER BY p.id`)
	out, err := db.Collect(rows, err, scanPublisher)
	if err != nil {
		return nil, fmt.Errorf("publisher: list publishers: %w", err)
	}
	if out == nil {
		out = []Publisher{}
	}
	return out, nil
}

// FindPublishers is every publisher of the repository at the issuer, whatever their conditions.
func (s *store) FindPublishers(ctx context.Context, issuer, repository string) (_ []Publisher, err error) {
	ctx, end := s.op(ctx, "PublisherStore.FindPublishers")
	defer func() { end(err) }()
	rows, err := s.db.QueryContext(ctx, publisherSelect+` WHERE p.issuer = ? AND p.repository = ? ORDER BY p.id`, issuer, repository)
	out, err := db.Collect(rows, err, scanPublisher)
	if err != nil {
		return nil, fmt.Errorf("publisher: find publishers: %w", err)
	}
	return out, nil
}

func (s *store) TrustsIssuer(ctx context.Context, issuer string) (_ bool, err error) {
	ctx, end := s.op(ctx, "PublisherStore.TrustsIssuer")
	defer func() { end(err) }()
	var one int
	err = s.db.QueryRowContext(ctx, `SELECT 1 FROM publisher WHERE issuer = ? LIMIT 1`, issuer).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("publisher: trusts issuer: %w", err)
	}
	return true, nil
}

func (s *store) UsePublisher(ctx context.Context, id int64, at time.Time, repositoryID string) (err error) {
	ctx, end := s.op(ctx, "PublisherStore.UsePublisher")
	defer func() { end(err) }()
	_, err = s.db.ExecContext(ctx, `UPDATE publisher
		SET last_used_at = ?1, repository_id = CASE WHEN repository_id = '' THEN ?2 ELSE repository_id END
		WHERE id = ?3`, db.Nanos(at), repositoryID, id)
	if err != nil {
		return fmt.Errorf("publisher: use publisher: %w", err)
	}
	return nil
}

func (s *store) DeletePublisher(ctx context.Context, id int64) (err error) {
	ctx, end := s.op(ctx, "PublisherStore.DeletePublisher")
	defer func() { end(err) }()
	res, err := s.db.ExecContext(ctx, `DELETE FROM publisher WHERE id = ?`, id)
	if err == nil {
		var n int64
		if n, err = res.RowsAffected(); err == nil && n == 0 {
			err = ErrNotFound
		}
	}
	if err != nil {
		return fmt.Errorf("publisher: delete publisher: %w", err)
	}
	return nil
}
