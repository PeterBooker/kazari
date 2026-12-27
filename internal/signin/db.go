package signin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/user"
)

// store: each method owns its transaction; users are named by handle
// (unknown: user.ErrNotFound), a missing row is ErrNotFound and the caller
// passes the time.
type store struct {
	db *db.DB
}

const pkg = "github.com/PeterBooker/kazari/internal/signin"

func (s *store) op(ctx context.Context, name string) (context.Context, func(error)) {
	return s.db.Op(ctx, pkg, name, errorCode)
}

// errorCode names the expected outcomes that are not errcode errors.
func errorCode(err error) string {
	switch {
	case errors.Is(err, ErrNotFound):
		return errcode.NotFound
	case errors.Is(err, ErrCodeUsed):
		return errcode.InvalidArgument
	}
	return ""
}

func userID(ctx context.Context, q db.Querier, handle string) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx, `SELECT id FROM user WHERE handle = ?`, handle).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, user.ErrNotFound
	}
	return id, err
}

func (s *store) CreateSignIn(ctx context.Context, r *Request) (err error) {
	ctx, end := s.op(ctx, "SignInStore.CreateSignIn")
	defer func() { end(err) }()
	_, err = s.db.ExecContext(ctx, `INSERT INTO signin_request
		(id, binding, nonce, upstream_verifier, host, path, nonce_hash, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.Binding, r.Nonce, r.UpstreamVerifier, r.Host, r.Path, r.NonceHash, db.Nanos(r.ExpiresAt))
	if err != nil {
		return fmt.Errorf("signin: create sign-in: %w", err)
	}
	return nil
}

func (s *store) GetSignIn(ctx context.Context, id string) (_ *Request, err error) {
	ctx, end := s.op(ctx, "SignInStore.GetSignIn")
	defer func() { end(err) }()
	r := Request{ID: id}
	var expires int64
	err = s.db.QueryRowContext(ctx, `SELECT binding, nonce, upstream_verifier, host, path, nonce_hash, expires_at
		FROM signin_request WHERE id = ?`, id).Scan(
		&r.Binding, &r.Nonce, &r.UpstreamVerifier, &r.Host, &r.Path, &r.NonceHash, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("signin: get sign-in: %w", err)
	}
	r.ExpiresAt = db.Time(expires)
	return &r, nil
}

// DeleteSignIn returns ErrNotFound when the sign-in is already gone, so of two
// callbacks racing for one sign-in only one proceeds.
func (s *store) DeleteSignIn(ctx context.Context, id string) (err error) {
	ctx, end := s.op(ctx, "SignInStore.DeleteSignIn")
	defer func() { end(err) }()
	res, err := s.db.ExecContext(ctx, `DELETE FROM signin_request WHERE id = ?`, id)
	if err == nil {
		err = signInAffected(res)
	}
	if err != nil {
		return fmt.Errorf("signin: delete sign-in: %w", err)
	}
	return nil
}

// signInAffected maps a statement that changed no row to ErrNotFound.
func signInAffected(res sql.Result) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *store) CreateSession(ctx context.Context, sess *Session) (err error) {
	ctx, end := s.op(ctx, "SignInStore.CreateSession")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		uid, err := userID(ctx, tx, sess.UserHandle)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO signin_session (token_hash, browser, user_id, key_prefix, created_at, expires_at)
			VALUES (?, ?, ?, ?, ?, ?)`, sess.Hash, sess.Browser, uid, sess.KeyPrefix, db.Nanos(sess.CreatedAt), db.Nanos(sess.ExpiresAt))
		if err != nil {
			return err
		}
		sess.ID, err = res.LastInsertId()
		return err
	})
	if err != nil {
		return fmt.Errorf("signin: create session: %w", err)
	}
	return nil
}

const sessionSelect = `SELECT s.id, s.token_hash, s.browser, u.handle, s.key_prefix, s.created_at, s.expires_at,
	u.disabled_at IS NOT NULL
	FROM signin_session s JOIN user u ON u.id = s.user_id`

func (s *store) getSession(ctx context.Context, where string, arg any) (*Session, error) {
	var (
		sess             Session
		created, expires int64
	)
	err := s.db.QueryRowContext(ctx, sessionSelect+" WHERE "+where, arg).Scan(
		&sess.ID, &sess.Hash, &sess.Browser, &sess.UserHandle, &sess.KeyPrefix, &created, &expires, &sess.UserDisabled)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("signin: get session: %w", err)
	}
	sess.CreatedAt = db.Time(created)
	sess.ExpiresAt = db.Time(expires)
	return &sess, nil
}

func (s *store) GetSession(ctx context.Context, hash string) (_ *Session, err error) {
	ctx, end := s.op(ctx, "SignInStore.GetSession")
	defer func() { end(err) }()
	return s.getSession(ctx, "s.token_hash = ?", hash)
}

func (s *store) GetSessionByID(ctx context.Context, id int64) (_ *Session, err error) {
	ctx, end := s.op(ctx, "SignInStore.GetSessionByID")
	defer func() { end(err) }()
	return s.getSession(ctx, "s.id = ?", id)
}

// DeleteSession also removes every session with the same non-empty Browser.
// The codes and view sessions go by cascade.
func (s *store) DeleteSession(ctx context.Context, id int64) (err error) {
	ctx, end := s.op(ctx, "SignInStore.DeleteSession")
	defer func() { end(err) }()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM signin_session WHERE id = ?
		OR browser IN (SELECT browser FROM signin_session WHERE id = ? AND browser != '')`, id, id); err != nil {
		return fmt.Errorf("signin: delete session: %w", err)
	}
	return nil
}

// DeleteUserSessions spares the session with id keep and those of the same
// browser; 0 spares none. The codes and view sessions go by cascade.
func (s *store) DeleteUserSessions(ctx context.Context, handle string, keep int64) (_ int, err error) {
	ctx, end := s.op(ctx, "SignInStore.DeleteUserSessions")
	defer func() { end(err) }()
	res, err := s.db.ExecContext(ctx, `DELETE FROM signin_session
		WHERE user_id = (SELECT id FROM user WHERE handle = ?1) AND id <> ?2
		  AND (browser = '' OR browser NOT IN (SELECT browser FROM signin_session WHERE id = ?2))`, handle, keep)
	if err != nil {
		return 0, fmt.Errorf("signin: delete sessions of %q: %w", handle, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("signin: delete sessions of %q: %w", handle, err)
	}
	return int(n), nil
}

func (s *store) CountSessions(ctx context.Context, handle string, now time.Time) (_ int, err error) {
	ctx, end := s.op(ctx, "SignInStore.CountSessions")
	defer func() { end(err) }()
	var n int
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM signin_session
		WHERE user_id = (SELECT id FROM user WHERE handle = ?) AND expires_at > ?`, handle, db.Nanos(now)).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("signin: count sessions of %q: %w", handle, err)
	}
	return n, nil
}

func (s *store) CreateViewCode(ctx context.Context, c *ViewCode) (err error) {
	ctx, end := s.op(ctx, "SignInStore.CreateViewCode")
	defer func() { end(err) }()
	_, err = s.db.ExecContext(ctx, `INSERT INTO signin_code (code_hash, session_id, host, path, nonce_hash, expires_at)
		VALUES (?, ?, ?, ?, ?, ?)`, c.Hash, c.SessionID, c.Host, c.Path, c.NonceHash, db.Nanos(c.ExpiresAt))
	if err != nil {
		return fmt.Errorf("signin: create view code: %w", err)
	}
	return nil
}

// ConsumeViewCode is atomic: ErrCodeUsed for a second use.
func (s *store) ConsumeViewCode(ctx context.Context, hash string, at time.Time) (_ *ViewCode, err error) {
	ctx, end := s.op(ctx, "SignInStore.ConsumeViewCode")
	defer func() { end(err) }()
	var c *ViewCode
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`UPDATE signin_code SET used_at = ? WHERE code_hash = ? AND used_at IS NULL`, db.Nanos(at), hash)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if c, err = viewCode(ctx, tx, hash); err != nil {
			return err
		}
		if n == 0 {
			return ErrCodeUsed
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("signin: consume view code: %w", err)
	}
	return c, nil
}

// GetViewCode leaves the code as it is.
func (s *store) GetViewCode(ctx context.Context, hash string) (_ *ViewCode, err error) {
	ctx, end := s.op(ctx, "SignInStore.GetViewCode")
	defer func() { end(err) }()
	c, err := viewCode(ctx, s.db, hash)
	if err != nil {
		return nil, fmt.Errorf("signin: get view code: %w", err)
	}
	return c, nil
}

func viewCode(ctx context.Context, q db.Querier, hash string) (*ViewCode, error) {
	var (
		v       ViewCode
		expires int64
		used    sql.NullInt64
	)
	err := q.QueryRowContext(ctx, `SELECT session_id, host, path, nonce_hash, expires_at, used_at
		FROM signin_code WHERE code_hash = ?`, hash).Scan(&v.SessionID, &v.Host, &v.Path, &v.NonceHash, &expires, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	v.Hash = hash
	v.ExpiresAt = db.Time(expires)
	v.UsedAt = db.PtrTime(used)
	return &v, nil
}

func (s *store) CreateViewSession(ctx context.Context, v *ViewSession) (err error) {
	ctx, end := s.op(ctx, "SignInStore.CreateViewSession")
	defer func() { end(err) }()
	res, err := s.db.ExecContext(ctx, `INSERT INTO view_session (token_hash, session_id, host, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?)`, v.Hash, v.SessionID, v.Host, db.Nanos(v.CreatedAt), db.Nanos(v.ExpiresAt))
	if err == nil {
		v.ID, err = res.LastInsertId()
	}
	if err != nil {
		return fmt.Errorf("signin: create view session: %w", err)
	}
	return nil
}

// DeleteViewSession leaves the session.
func (s *store) DeleteViewSession(ctx context.Context, hash string) (err error) {
	ctx, end := s.op(ctx, "SignInStore.DeleteViewSession")
	defer func() { end(err) }()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM view_session WHERE token_hash = ?`, hash); err != nil {
		return fmt.Errorf("signin: delete view session: %w", err)
	}
	return nil
}

// viewSessionGet is prepared: every request for a gated page with a view
// session runs it.
const viewSessionGet = `SELECT v.id, v.session_id, v.host, v.created_at, v.expires_at, u.handle, s.key_prefix,
	u.disabled_at IS NOT NULL, u.role = 'admin'
	FROM view_session v
	JOIN signin_session s ON s.id = v.session_id
	JOIN user u ON u.id = s.user_id
	WHERE v.token_hash = ?`

func (s *store) GetViewSession(ctx context.Context, hash string) (_ *ViewSession, err error) {
	ctx, end := s.op(ctx, "SignInStore.GetViewSession")
	defer func() { end(err) }()
	var (
		v                ViewSession
		created, expires int64
	)
	stmt, err := s.db.Prepared(ctx, viewSessionGet) //nolint:sqlclosecheck // the pool closes it
	if err != nil {
		return nil, fmt.Errorf("signin: get view session: %w", err)
	}
	err = stmt.QueryRowContext(ctx, hash).Scan(&v.ID, &v.SessionID, &v.Host, &created, &expires, &v.UserHandle, &v.KeyPrefix, &v.UserDisabled, &v.UserAdmin)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("signin: get view session: %w", err)
	}
	v.Hash = hash
	v.CreatedAt = db.Time(created)
	v.ExpiresAt = db.Time(expires)
	return &v, nil
}

func (s *store) DeleteExpired(ctx context.Context, now time.Time) (_ int, err error) {
	ctx, end := s.op(ctx, "SignInStore.DeleteExpired")
	defer func() { end(err) }()
	var total int64
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		// Codes and view sessions before their sessions, so a row that
		// expired is counted rather than removed by the cascade.
		for _, table := range []string{"signin_request", "signin_code", "view_session", "signin_session"} {
			res, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE expires_at <= ?`, db.Nanos(now))
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			total += n
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("signin: delete expired sign-in rows: %w", err)
	}
	return int(total), nil
}
