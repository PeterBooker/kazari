package user

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/PeterBooker/kazari/internal/db"
)

// Flagged reports whether the person set the flag; an unknown handle has set none.
func (s *Service) Flagged(ctx context.Context, handle, name string) (bool, error) {
	return s.store.Flagged(ctx, handle, name)
}

// SetFlag keeps the first time on a repeat; an unknown handle sets nothing.
func (s *Service) SetFlag(ctx context.Context, handle, name string, at time.Time) error {
	return s.store.SetFlag(ctx, handle, name, at)
}

func (s *store) Flagged(ctx context.Context, handle, name string) (_ bool, err error) {
	ctx, end := s.op(ctx, "FlagStore.Flagged")
	defer func() { end(err) }()
	var one int
	err = s.db.QueryRowContext(ctx,
		`SELECT 1 FROM user_flag f JOIN user u ON u.id = f.user_id WHERE u.handle = ? AND f.name = ?`, handle, name).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("user: flagged: %w", err)
	}
	return true, nil
}

func (s *store) SetFlag(ctx context.Context, handle, name string, at time.Time) (err error) {
	ctx, end := s.op(ctx, "FlagStore.SetFlag")
	defer func() { end(err) }()
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO user_flag (user_id, name, set_at) SELECT id, ?, ? FROM user WHERE handle = ?
		 ON CONFLICT (user_id, name) DO NOTHING`, name, db.Nanos(at), handle)
	if err != nil {
		return fmt.Errorf("user: set flag: %w", err)
	}
	return nil
}
