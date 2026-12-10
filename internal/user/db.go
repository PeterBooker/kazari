package user

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/PeterBooker/kazari/internal/db"
)

// store: each method owns its transaction, and users are named by handle.
type store struct {
	db *db.DB
}

const pkg = "github.com/PeterBooker/kazari/internal/user"

func (s *store) op(ctx context.Context, name string) (context.Context, func(error)) {
	return s.db.Op(ctx, pkg, name, nil)
}

const userColumns = `user.id, user.handle, user.email, user.display_name, user.role,
	user.quota_bytes, user.disabled_at, user.created_at, user.identity_refused_at`

func userScan(s db.Scanner, u *User) error {
	var (
		email    sql.NullString
		role     string
		disabled sql.NullInt64
		created  int64
		refused  sql.NullInt64
	)
	if err := s.Scan(&u.ID, &u.Handle, &email, &u.DisplayName, &role,
		&u.QuotaBytes, &disabled, &created, &refused); err != nil {
		return err
	}
	u.Email = email.String
	u.Role = Role(role)
	u.DisabledAt = db.PtrTime(disabled)
	u.CreatedAt = db.Time(created)
	u.IdentityRefusedAt = db.PtrTime(refused)
	return nil
}

// An unknown email is NULL so UNIQUE allows any number of users without one.
func userNullEmail(email string) sql.NullString {
	return sql.NullString{String: email, Valid: email != ""}
}

func userUniqueErr(err error) error {
	if !db.Duplicate(err) {
		return err
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "user.handle"):
		return ErrHandleTaken
	case strings.Contains(msg, "user.email"):
		return ErrEmailTaken
	}
	return err
}

func userLookupID(ctx context.Context, tx *sql.Tx, handle string) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM user WHERE handle = ?`, handle).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return id, err
}

// Sets u.ID. ErrHandleTaken, ErrEmailTaken.
func (s *store) CreateUser(ctx context.Context, u *User) (err error) {
	ctx, end := s.op(ctx, "UserStore.CreateUser")
	defer func() { end(err) }()
	if err := userInsert(ctx, s.db, u); err != nil {
		return fmt.Errorf("user: create user %q: %w", u.Handle, err)
	}
	return nil
}

type userExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func userInsert(ctx context.Context, q userExecer, u *User) error {
	res, err := q.ExecContext(ctx, `INSERT INTO user
		(handle, email, display_name, role, quota_bytes, disabled_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		u.Handle, userNullEmail(u.Email), u.DisplayName, string(u.Role), u.QuotaBytes,
		db.NullNanos(u.DisabledAt), db.Nanos(u.CreatedAt))
	if err != nil {
		return userUniqueErr(err)
	}
	u.ID, err = res.LastInsertId()
	return err
}

// userGet and userGetKey are prepared: the check of every credential runs one
// or both.
const (
	userGet    = `SELECT ` + userColumns + ` FROM user WHERE handle = ?`
	userGetKey = `SELECT ` + userKeyColumns + `,
		user.id, user.email, user.display_name, user.role, user.quota_bytes,
		user.disabled_at, user.created_at, user.identity_refused_at
		FROM api_key JOIN user ON user.id = api_key.user_id
		WHERE api_key.prefix = ?`
)

func (s *store) GetUser(ctx context.Context, handle string) (_ *User, err error) {
	ctx, end := s.op(ctx, "UserStore.GetUser")
	defer func() { end(err) }()
	var u User
	stmt, err := s.db.Prepared(ctx, userGet) //nolint:sqlclosecheck // the pool closes it
	if err != nil {
		return nil, fmt.Errorf("user: get user %q: %w", handle, err)
	}
	if err := userScan(stmt.QueryRowContext(ctx, handle), &u); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrNotFound
		}
		return nil, fmt.Errorf("user: get user %q: %w", handle, err)
	}
	return &u, nil
}

// GetUserByEmail matches case-insensitively. ErrNotFound.
func (s *store) GetUserByEmail(ctx context.Context, email string) (_ *User, err error) {
	ctx, end := s.op(ctx, "UserStore.GetUserByEmail")
	defer func() { end(err) }()
	var u User
	row := s.db.QueryRowContext(ctx,
		`SELECT `+userColumns+` FROM user WHERE lower(email) = lower(?)`, email)
	if err := userScan(row, &u); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrNotFound
		}
		return nil, fmt.Errorf("user: get user by email: %w", err)
	}
	return &u, nil
}

func (s *store) ListUsers(ctx context.Context) (_ []User, err error) {
	ctx, end := s.op(ctx, "UserStore.ListUsers")
	defer func() { end(err) }()
	rows, err := s.db.QueryContext(ctx, `SELECT `+userColumns+` FROM user ORDER BY handle`)
	users, err := db.Collect(rows, err, db.Fill(userScan))
	if err != nil {
		return nil, fmt.Errorf("user: list users: %w", err)
	}
	return users, nil
}

// UpdateUser calls fn on the current row and writes the email, display name, role, quota and disabled_at fn left, in one transaction, so fields it leaves alone keep concurrent changes. An error from fn writes nothing and is returned as is. ErrNotFound. ErrLastAdmin, with nothing written, when the user was an active admin, no longer is and no other active admin exists.
func (s *store) UpdateUser(ctx context.Context, handle string, fn func(u *User) error) (_ *User, err error) {
	ctx, end := s.op(ctx, "UserStore.UpdateUser")
	defer func() { end(err) }()
	var u User
	var fnErr error
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `SELECT `+userColumns+` FROM user WHERE handle = ?`, handle)
		if err := userScan(row, &u); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		wasAdmin := u.Role == RoleAdmin && u.DisabledAt == nil
		if fnErr = fn(&u); fnErr != nil {
			return fnErr
		}
		if wasAdmin && (u.Role != RoleAdmin || u.DisabledAt != nil) {
			var others int
			err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM user
				WHERE role = 'admin' AND disabled_at IS NULL AND id <> ?`, u.ID).Scan(&others)
			if err != nil {
				return err
			}
			if others == 0 {
				return ErrLastAdmin
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE user
			SET email = ?, display_name = ?, role = ?, quota_bytes = ?, disabled_at = ?
			WHERE id = ?`,
			userNullEmail(u.Email), u.DisplayName, string(u.Role), u.QuotaBytes, db.NullNanos(u.DisabledAt), u.ID)
		return userUniqueErr(err)
	})
	if fnErr != nil {
		return nil, fnErr
	}
	if err != nil {
		return nil, fmt.Errorf("user: update user %q: %w", handle, err)
	}
	return &u, nil
}

func userOneRow(res sql.Result, notFound error) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return notFound
	}
	return nil
}

func userJoinScopes(scopes []string) string { return strings.Join(scopes, " ") }

func userSplitScopes(s string) []string { return strings.Fields(s) }

// userInsertKey resolves k.IssuedBy among the keys of the same user, unless
// issuer is already that key's row, and counts their live keys against maxLive
// inside the caller's transaction, so concurrent requests cannot pass the
// limit together.
func userInsertKey(ctx context.Context, tx *sql.Tx, k *APIKey, maxLive int, issuer sql.NullInt64) error {
	var (
		uid      int64
		disabled sql.NullInt64
	)
	err := tx.QueryRowContext(ctx, `SELECT id, disabled_at FROM user WHERE handle = ?`, k.UserHandle).Scan(&uid, &disabled)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if disabled.Valid {
		return ErrDisabled
	}
	if maxLive > 0 {
		var live int
		err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_key
			WHERE user_id = ? AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?)`,
			uid, db.Nanos(k.CreatedAt)).Scan(&live)
		if err != nil {
			return err
		}
		if live >= maxLive {
			return fmt.Errorf("%w: %d is the limit; revoke one first", ErrTooManyKeys, maxLive)
		}
	}
	if !issuer.Valid && k.IssuedBy != "" {
		// Live as of now, read here: a key revoked between the caller's
		// check and this insert must not leave a key that outlives it.
		err := tx.QueryRowContext(ctx, `SELECT id FROM api_key WHERE prefix = ?1 AND user_id = ?2
			AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?3)`,
			k.IssuedBy, uid, db.Nanos(k.CreatedAt)).Scan(&issuer.Int64)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrKeyNotFound
		}
		if err != nil {
			return err
		}
		issuer.Valid = true
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO api_key
		(user_id, prefix, hash, label, scopes, slugs, issued_by, last_used_at, expires_at, revoked_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		uid, k.Prefix, k.Hash, k.Label, userJoinScopes(k.Scopes), userJoinScopes(k.Slugs), issuer,
		db.NullNanos(k.LastUsedAt), db.NullNanos(k.ExpiresAt), db.NullNanos(k.RevokedAt),
		db.Nanos(k.CreatedAt))
	if err != nil {
		return err
	}
	k.ID, err = res.LastInsertId()
	return err
}

// CreateKey reads everything it depends on in its transaction, as of k.CreatedAt: ErrDisabled for a disabled user; ErrKeyNotFound when k.IssuedBy names no live key of the same user, so a key revoked a moment ago issues nothing; ErrTooManyKeys when maxLive > 0 and the user holds that many keys neither revoked nor expired. Nothing is written on an error.
func (s *store) CreateKey(ctx context.Context, k *APIKey, maxLive int) (err error) {
	ctx, end := s.op(ctx, "UserStore.CreateKey")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error { return userInsertKey(ctx, tx, k, maxLive, sql.NullInt64{}) })
	if err != nil {
		return fmt.Errorf("user: create key for %q: %w", k.UserHandle, err)
	}
	return nil
}

// RotateKey is CreateKey for the successor of the user's live key, which in the same transaction is marked rotated at k.CreatedAt and expires at expires unless it ends sooner. k.IssuedBy is set to the issuer of the key being replaced, read from its row and not required to be live: a rotation ends an issuer before the keys issued with it. The key being replaced does not count against maxLive: a rotation adds no key once its overlap has passed. ErrKeyNotFound when the key is unknown, revoked or expired; ErrKeyRotated when a rotation replaced it already.
func (s *store) RotateKey(ctx context.Context, prefix string, k *APIKey, expires time.Time, maxLive int) (err error) {
	ctx, end := s.op(ctx, "UserStore.RotateKey")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		var (
			id              int64
			issuer, rotated sql.NullInt64
			issuedBy        string
		)
		err := tx.QueryRowContext(ctx, `SELECT k.id, k.issued_by, k.rotated_at,
				coalesce((SELECT i.prefix FROM api_key i WHERE i.id = k.issued_by), '')
			FROM api_key k
			WHERE k.prefix = ?1 AND k.user_id = (SELECT id FROM user WHERE handle = ?2)
			  AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at > ?3)`,
			prefix, k.UserHandle, db.Nanos(k.CreatedAt)).Scan(&id, &issuer, &rotated, &issuedBy)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrKeyNotFound
		}
		if err != nil {
			return err
		}
		if rotated.Valid {
			return ErrKeyRotated
		}
		_, err = tx.ExecContext(ctx, `UPDATE api_key
			SET rotated_at = ?1,
			    expires_at = CASE WHEN expires_at IS NULL OR expires_at > ?2 THEN ?2 ELSE expires_at END
			WHERE id = ?3`, db.Nanos(k.CreatedAt), db.Nanos(expires), id)
		if err != nil {
			return err
		}
		// The key being replaced is still live for its overlap and is not
		// a key more.
		if maxLive > 0 && expires.After(k.CreatedAt) {
			maxLive++
		}
		k.IssuedBy = issuedBy
		return userInsertKey(ctx, tx, k, maxLive, issuer)
	})
	if err != nil {
		return fmt.Errorf("user: rotate key %q of %q: %w", prefix, k.UserHandle, err)
	}
	return nil
}

const userKeyColumns = `api_key.id, user.handle, api_key.prefix, api_key.hash, api_key.label,
	api_key.scopes, api_key.slugs,
	coalesce((SELECT i.prefix FROM api_key i WHERE i.id = api_key.issued_by), ''),
	api_key.last_used_at, api_key.expires_at, api_key.revoked_at, api_key.created_at`

func userScanKey(s db.Scanner, k *APIKey, extra ...any) error {
	var (
		scopes, slugs            string
		lastUsed, expires, revok sql.NullInt64
		created                  int64
	)
	dest := []any{&k.ID, &k.UserHandle, &k.Prefix, &k.Hash, &k.Label,
		&scopes, &slugs, &k.IssuedBy, &lastUsed, &expires, &revok, &created}
	if err := s.Scan(append(dest, extra...)...); err != nil {
		return err
	}
	k.Scopes = userSplitScopes(scopes)
	if slugs != "" {
		k.Slugs = userSplitScopes(slugs)
	}
	k.LastUsedAt = db.PtrTime(lastUsed)
	k.ExpiresAt = db.PtrTime(expires)
	k.RevokedAt = db.PtrTime(revok)
	k.CreatedAt = db.Time(created)
	return nil
}

// GetKey includes revoked and expired keys; the caller decides. It leaves RotatedAt unset, which ListKeys reads. ErrKeyNotFound.
func (s *store) GetKey(ctx context.Context, prefix string) (_ *APIKey, _ *User, err error) {
	ctx, end := s.op(ctx, "UserStore.GetKey")
	defer func() { end(err) }()
	var (
		k        APIKey
		u        User
		email    sql.NullString
		role     string
		disabled sql.NullInt64
		created  int64
		refused  sql.NullInt64
	)
	stmt, err := s.db.Prepared(ctx, userGetKey) //nolint:sqlclosecheck // the pool closes it
	if err != nil {
		return nil, nil, fmt.Errorf("user: get key %q: %w", prefix, err)
	}
	err = userScanKey(stmt.QueryRowContext(ctx, prefix), &k, &u.ID, &email, &u.DisplayName, &role, &u.QuotaBytes, &disabled, &created, &refused)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrKeyNotFound
		}
		return nil, nil, fmt.Errorf("user: get key %q: %w", prefix, err)
	}
	u.Handle = k.UserHandle
	u.Email = email.String
	u.Role = Role(role)
	u.DisabledAt = db.PtrTime(disabled)
	u.CreatedAt = db.Time(created)
	u.IdentityRefusedAt = db.PtrTime(refused)
	return &k, &u, nil
}

// Newest first. ErrNotFound.
func (s *store) ListKeys(ctx context.Context, handle string) (_ []APIKey, err error) {
	ctx, end := s.op(ctx, "UserStore.ListKeys")
	defer func() { end(err) }()
	var keys []APIKey
	err = db.ReadTx(ctx, s.db, func(tx *sql.Tx) error {
		uid, err := userLookupID(ctx, tx, handle)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+userKeyColumns+`, api_key.rotated_at
			FROM api_key JOIN user ON user.id = api_key.user_id
			WHERE api_key.user_id = ?
			ORDER BY api_key.created_at DESC, api_key.id DESC`, uid)
		keys, err = db.Collect(rows, err, func(row db.Scanner) (k APIKey, err error) {
			var rotated sql.NullInt64
			err = userScanKey(row, &k, &rotated)
			k.RotatedAt = db.PtrTime(rotated)
			return k, err
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("user: list keys of %q: %w", handle, err)
	}
	return keys, nil
}

// RevokeKey also revokes every key issued with it, directly or through another, unless already revoked, and returns those prefixes. ErrKeyNotFound.
func (s *store) RevokeKey(ctx context.Context, handle, prefix string, at time.Time) (_ []string, err error) {
	ctx, end := s.op(ctx, "UserStore.RevokeKey")
	defer func() { end(err) }()
	var issued []string
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		var id int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM api_key
			WHERE prefix = ? AND user_id = (SELECT id FROM user WHERE handle = ?)`, prefix, handle).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrKeyNotFound
		}
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `WITH RECURSIVE tree(id) AS (
				SELECT ?1
				UNION
				SELECT k.id FROM api_key k JOIN tree ON k.issued_by = tree.id
			)
			UPDATE api_key SET revoked_at = ?2
			WHERE id IN (SELECT id FROM tree) AND id <> ?1 AND revoked_at IS NULL
			RETURNING prefix`, id, db.Nanos(at))
		if issued, err = db.Collect(rows, err, db.Scalar[string]); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE api_key SET revoked_at = coalesce(revoked_at, ?) WHERE id = ?`, db.Nanos(at), id)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("user: revoke key %q of %q: %w", prefix, handle, err)
	}
	slices.Sort(issued)
	return issued, nil
}

// ErrNotFound.
func (s *store) RevokeAllKeys(ctx context.Context, handle string, at time.Time) (err error) {
	ctx, end := s.op(ctx, "UserStore.RevokeAllKeys")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		uid, err := userLookupID(ctx, tx, handle)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx,
			`UPDATE api_key SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL`,
			db.Nanos(at), uid)
		return err
	})
	if err != nil {
		return fmt.Errorf("user: revoke keys of %q: %w", handle, err)
	}
	return nil
}

func (s *store) TouchKey(ctx context.Context, prefix string, at time.Time) (err error) {
	ctx, end := s.op(ctx, "UserStore.TouchKey")
	defer func() { end(err) }()
	res, err := s.db.ExecContext(ctx,
		`UPDATE api_key SET last_used_at = ? WHERE prefix = ?`, db.Nanos(at), prefix)
	if err == nil {
		err = userOneRow(res, ErrKeyNotFound)
	}
	if err != nil {
		return fmt.Errorf("user: touch key %q: %w", prefix, err)
	}
	return nil
}

// ErrNotFound.
func (s *store) GetIdentity(ctx context.Context, issuer, subject string) (_ *User, err error) {
	ctx, end := s.op(ctx, "UserStore.GetIdentity")
	defer func() { end(err) }()
	var u User
	row := s.db.QueryRowContext(ctx, `SELECT `+userColumns+`
		FROM user_identity JOIN user ON user.id = user_identity.user_id
		WHERE user_identity.issuer = ? AND user_identity.subject = ?`, issuer, subject)
	if err := userScan(row, &u); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrNotFound
		}
		return nil, fmt.Errorf("user: get identity %q %q: %w", issuer, subject, err)
	}
	return &u, nil
}

// LinkIdentity moves the link from any other user and sets email_at_login and last_login_at. A zero LastLoginAt is a link made by hand: nobody has signed in, and it keeps the link's refresh token. Any other is a sign-in: the link holds that sign-in's refresh token (none when id has none) and the user's IdentityRefusedAt is cleared in the same transaction. ErrNotFound.
func (s *store) LinkIdentity(ctx context.Context, handle string, id Identity) (err error) {
	ctx, end := s.op(ctx, "UserStore.LinkIdentity")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		uid, err := userLookupID(ctx, tx, handle)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO user_identity
			(user_id, issuer, subject, email_at_login, last_login_at, refresh_token)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (issuer, subject) DO UPDATE SET
				user_id = excluded.user_id,
				email_at_login = excluded.email_at_login,
				last_login_at = excluded.last_login_at,
				refresh_token = CASE excluded.last_login_at WHEN 0 THEN refresh_token ELSE excluded.refresh_token END`,
			uid, id.Issuer, id.Subject, id.EmailAtLogin, identityLogin(id.LastLoginAt), id.RefreshToken)
		if err != nil || id.LastLoginAt.IsZero() {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE user SET identity_refused_at = NULL WHERE id = ? AND identity_refused_at IS NOT NULL`, uid)
		return err
	})
	if err != nil {
		return fmt.Errorf("user: link identity %q %q to %q: %w", id.Issuer, id.Subject, handle, err)
	}
	return nil
}

// identityLogin stores a sign-in time, with 0 for the zero time of a link
// made by hand: the column takes no NULL.
func identityLogin(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return db.Nanos(t)
}

func (s *store) UnlinkIdentity(ctx context.Context, handle, issuer, subject string) (err error) {
	ctx, end := s.op(ctx, "UserStore.UnlinkIdentity")
	defer func() { end(err) }()
	res, err := s.db.ExecContext(ctx, `DELETE FROM user_identity
		WHERE issuer = ? AND subject = ? AND user_id = (SELECT id FROM user WHERE handle = ?)`,
		issuer, subject, handle)
	if err == nil {
		err = userOneRow(res, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("user: unlink identity %q %q from %q: %w", issuer, subject, handle, err)
	}
	return nil
}

// ListIdentities leaves the refresh tokens out.
func (s *store) ListIdentities(ctx context.Context, handle string) (_ []Identity, err error) {
	ctx, end := s.op(ctx, "UserStore.ListIdentities")
	defer func() { end(err) }()
	var ids []Identity
	err = db.ReadTx(ctx, s.db, func(tx *sql.Tx) error {
		uid, err := userLookupID(ctx, tx, handle)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT issuer, subject, email_at_login, last_login_at
			FROM user_identity WHERE user_id = ? ORDER BY issuer, subject`, uid)
		ids, err = db.Collect(rows, err, func(row db.Scanner) (Identity, error) {
			var (
				id   Identity
				last int64
			)
			err := row.Scan(&id.Issuer, &id.Subject, &id.EmailAtLogin, &last)
			if last != 0 {
				id.LastLoginAt = db.Time(last)
			}
			return id, err
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("user: list identities of %q: %w", handle, err)
	}
	return ids, nil
}

// ListIdentityTokens returns what the identity check has to look at among the identities of issuer whose user is neither disabled nor refused: those holding a refresh token nobody has signed in with or renewed since due, and those holding none though someone has signed in. Ordered by handle and subject.
func (s *store) ListIdentityTokens(ctx context.Context, issuer string, due time.Time) (_ []IdentityToken, err error) {
	ctx, end := s.op(ctx, "UserStore.ListIdentityTokens")
	defer func() { end(err) }()
	rows, err := s.db.QueryContext(ctx, `SELECT user.handle, user_identity.issuer, user_identity.subject, user_identity.refresh_token
		FROM user_identity JOIN user ON user.id = user_identity.user_id
		WHERE user.disabled_at IS NULL AND user.identity_refused_at IS NULL AND user_identity.issuer = ?
			AND CASE user_identity.refresh_token
				WHEN '' THEN user_identity.last_login_at != 0
				ELSE max(user_identity.last_login_at, user_identity.checked_at) <= ? END
		ORDER BY user.handle, user_identity.subject`, issuer, db.Nanos(due))
	out, err := db.Collect(rows, err, func(row db.Scanner) (IdentityToken, error) {
		var t IdentityToken
		err := row.Scan(&t.Handle, &t.Issuer, &t.Subject, &t.RefreshToken)
		return t, err
	})
	if err != nil {
		return nil, fmt.Errorf("user: list identity tokens: %w", err)
	}
	return out, nil
}

// RenewIdentityToken records the renewal at the given time and stores next in place of token, if the identity still holds token, and reports whether it did: a sign-in in the meantime stored its own, which stays.
func (s *store) RenewIdentityToken(ctx context.Context, issuer, subject, token, next string, at time.Time) (_ bool, err error) {
	ctx, end := s.op(ctx, "UserStore.RenewIdentityToken")
	defer func() { end(err) }()
	res, err := s.db.ExecContext(ctx, `UPDATE user_identity SET refresh_token = ?, checked_at = ?
		WHERE issuer = ? AND subject = ? AND refresh_token = ?`, next, db.Nanos(at), issuer, subject, token)
	if err != nil {
		return false, fmt.Errorf("user: renew identity token %q %q: %w", issuer, subject, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("user: renew identity token %q %q: %w", issuer, subject, err)
	}
	return n == 1, nil
}

// RefuseIdentity drops the token and stamps the user's IdentityRefusedAt with at, in one transaction, if the identity still holds token, and reports whether it did: a person who signed in meanwhile is not refused.
func (s *store) RefuseIdentity(ctx context.Context, issuer, subject, token string, at time.Time) (refused bool, err error) {
	ctx, end := s.op(ctx, "UserStore.RefuseIdentity")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		var uid int64
		err := tx.QueryRowContext(ctx, `UPDATE user_identity SET refresh_token = ''
			WHERE issuer = ? AND subject = ? AND refresh_token = ? RETURNING user_id`, issuer, subject, token).Scan(&uid)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		refused = true
		_, err = tx.ExecContext(ctx, `UPDATE user SET identity_refused_at = ? WHERE id = ?`, db.Nanos(at), uid)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("user: refuse identity %q %q: %w", issuer, subject, err)
	}
	return refused, nil
}

func (s *store) CountUsers(ctx context.Context) (_ []Count, err error) {
	ctx, end := s.op(ctx, "UserStore.CountUsers")
	defer func() { end(err) }()
	rows, err := s.db.QueryContext(ctx, `SELECT role, disabled_at IS NOT NULL, COUNT(*) FROM user GROUP BY 1, 2`)
	out, err := db.Collect(rows, err, func(row db.Scanner) (Count, error) {
		var c Count
		err := row.Scan(&c.Role, &c.Disabled, &c.Count)
		return c, err
	})
	if err != nil {
		return nil, fmt.Errorf("user: count users: %w", err)
	}
	return out, nil
}

// PasswordHash returns "" when the user has no password or does not exist.
func (s *store) PasswordHash(ctx context.Context, handle string) (_ string, err error) {
	ctx, end := s.op(ctx, "UserStore.PasswordHash")
	defer func() { end(err) }()
	var hash string
	err = s.db.QueryRowContext(ctx, `SELECT p.hash FROM user_password p JOIN user u ON u.id = p.user_id
		WHERE u.handle = ?`, handle).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("user: password of %q: %w", handle, err)
	}
	return hash, nil
}

// ErrNotFound.
func (s *store) SetPassword(ctx context.Context, handle, hash string, at time.Time) (err error) {
	ctx, end := s.op(ctx, "UserStore.SetPassword")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		uid, err := userLookupID(ctx, tx, handle)
		if err != nil {
			return err
		}
		return userSetPassword(ctx, tx, uid, hash, at)
	})
	if err != nil {
		return fmt.Errorf("user: set password of %q: %w", handle, err)
	}
	return nil
}

func userSetPassword(ctx context.Context, tx *sql.Tx, uid int64, hash string, at time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO user_password (user_id, hash, updated_at) VALUES (?, ?, ?)
		ON CONFLICT (user_id) DO UPDATE SET hash = excluded.hash, updated_at = excluded.updated_at`,
		uid, hash, db.Nanos(at))
	return err
}

// A user without a password is not an error.
func (s *store) TouchPassword(ctx context.Context, handle string, at time.Time) (err error) {
	ctx, end := s.op(ctx, "UserStore.TouchPassword")
	defer func() { end(err) }()
	_, err = s.db.ExecContext(ctx, `UPDATE user_password SET last_login_at = ?
		WHERE user_id = (SELECT id FROM user WHERE handle = ?)`, db.Nanos(at), handle)
	if err != nil {
		return fmt.Errorf("user: touch password of %q: %w", handle, err)
	}
	return nil
}

// CreateLink revokes, at l.CreatedAt, every earlier unused link of the same person and purpose, so one works at a time. ErrNotFound for an unknown handle. A PurposeSetup link names no user and is refused with ErrSetupDone once any user exists.
func (s *store) CreateLink(ctx context.Context, l *Link) (err error) {
	ctx, end := s.op(ctx, "UserStore.CreateLink")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error { return userInsertLink(ctx, tx, l) })
	if err != nil {
		return fmt.Errorf("user: create %s link: %w", l.Purpose, err)
	}
	return nil
}

// CreateInvited is CreateUser and CreateLink in one transaction: an invited person never exists without their link.
func (s *store) CreateInvited(ctx context.Context, u *User, l *Link) (err error) {
	ctx, end := s.op(ctx, "UserStore.CreateInvited")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		if err := userInsert(ctx, tx, u); err != nil {
			return err
		}
		return userInsertLink(ctx, tx, l)
	})
	if err != nil {
		return fmt.Errorf("user: invite: %w", err)
	}
	return nil
}

func userInsertLink(ctx context.Context, tx *sql.Tx, l *Link) error {
	var uid sql.NullInt64
	if l.Purpose == PurposeSetup {
		if err := userNoneExist(ctx, tx); err != nil {
			return err
		}
	} else {
		id, err := userLookupID(ctx, tx, l.UserHandle)
		if err != nil {
			return err
		}
		uid = sql.NullInt64{Int64: id, Valid: true}
	}
	// IS, not =: a setup link's user is NULL.
	if _, err := tx.ExecContext(ctx, `UPDATE invite SET revoked_at = ?
		WHERE user_id IS ? AND purpose = ? AND used_at IS NULL AND revoked_at IS NULL`,
		db.Nanos(l.CreatedAt), uid, string(l.Purpose)); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO invite
		(user_id, purpose, token_hash, revoke_all, created_by, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		uid, string(l.Purpose), l.Hash, l.RevokeAll, l.CreatedBy, db.Nanos(l.CreatedAt), db.Nanos(l.ExpiresAt))
	if err != nil {
		return err
	}
	l.ID, err = res.LastInsertId()
	return err
}

// userNoneExist returns ErrSetupDone once the user table has a row.
func userNoneExist(ctx context.Context, tx *sql.Tx) error {
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM user)`).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return ErrSetupDone
	}
	return nil
}

const linkSelect = `SELECT v.id, coalesce(u.handle, ''), v.purpose, v.token_hash, v.revoke_all, v.created_by,
	v.created_at, v.expires_at, v.used_at, v.revoked_at
	FROM invite v LEFT JOIN user u ON u.id = v.user_id`

func scanLink(row db.Scanner, l *Link, extra ...any) error {
	var (
		purpose          string
		created, expires int64
		used, revoked    sql.NullInt64
	)
	dest := []any{&l.ID, &l.UserHandle, &purpose, &l.Hash, &l.RevokeAll, &l.CreatedBy, &created, &expires, &used, &revoked}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		return err
	}
	l.Purpose = Purpose(purpose)
	l.CreatedAt = db.Time(created)
	l.ExpiresAt = db.Time(expires)
	l.UsedAt = db.PtrTime(used)
	l.RevokedAt = db.PtrTime(revoked)
	return nil
}

type linkQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// userGetLink returns the link with its user, nil for a setup link.
func userGetLink(ctx context.Context, q linkQuerier, where string, arg any) (*Link, *User, error) {
	var l Link
	if err := scanLink(q.QueryRowContext(ctx, linkSelect+" WHERE "+where, arg), &l); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrLinkNotFound
		}
		return nil, nil, err
	}
	if l.UserHandle == "" {
		return &l, nil, nil
	}
	var u User
	row := q.QueryRowContext(ctx, `SELECT `+userColumns+` FROM user WHERE handle = ?`, l.UserHandle)
	if err := userScan(row, &u); err != nil {
		return nil, nil, err
	}
	return &l, &u, nil
}

// GetLink returns the link in any state, with its user (nil for PurposeSetup). ErrLinkNotFound.
func (s *store) GetLink(ctx context.Context, hash string) (_ *Link, _ *User, err error) {
	ctx, end := s.op(ctx, "UserStore.GetLink")
	defer func() { end(err) }()
	l, u, err := userGetLink(ctx, s.db, "v.token_hash = ?", hash)
	if err != nil {
		return nil, nil, fmt.Errorf("user: get link: %w", err)
	}
	return l, u, nil
}

// ListLinks returns the links usable at now, newest first: unused, unrevoked, unexpired, person enabled; a setup link only while no user exists.
func (s *store) ListLinks(ctx context.Context, now time.Time) (_ []Link, err error) {
	ctx, end := s.op(ctx, "UserStore.ListLinks")
	defer func() { end(err) }()
	rows, err := s.db.QueryContext(ctx, linkSelect+`
		WHERE v.used_at IS NULL AND v.revoked_at IS NULL AND v.expires_at > ?
		  AND u.disabled_at IS NULL
		  AND (v.purpose <> 'setup' OR NOT EXISTS (SELECT 1 FROM user))
		ORDER BY v.created_at DESC, v.id DESC`, db.Nanos(now))
	links, err := db.Collect(rows, err, func(row db.Scanner) (l Link, err error) {
		err = scanLink(row, &l)
		return l, err
	})
	if err != nil {
		return nil, fmt.Errorf("user: list links: %w", err)
	}
	return links, nil
}

// ErrNotFound.
func (s *store) RevokeUserLinks(ctx context.Context, handle string, at time.Time) (err error) {
	ctx, end := s.op(ctx, "UserStore.RevokeUserLinks")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		uid, err := userLookupID(ctx, tx, handle)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE invite SET revoked_at = ?
			WHERE user_id = ? AND used_at IS NULL AND revoked_at IS NULL`, db.Nanos(at), uid)
		return err
	})
	if err != nil {
		return fmt.Errorf("user: revoke links: %w", err)
	}
	return nil
}

// RevokeLink returns the link if it is live at the given time. ErrLinkNotFound otherwise.
func (s *store) RevokeLink(ctx context.Context, id int64, at time.Time) (_ *Link, err error) {
	ctx, end := s.op(ctx, "UserStore.RevokeLink")
	defer func() { end(err) }()
	var l *Link
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE invite SET revoked_at = ?1
			WHERE id = ?2 AND used_at IS NULL AND revoked_at IS NULL AND expires_at > ?1`, db.Nanos(at), id)
		if err == nil {
			err = userOneRow(res, ErrLinkNotFound)
		}
		if err != nil {
			return err
		}
		l, _, err = userGetLink(ctx, tx, "v.id = ?", id)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("user: revoke link %d: %w", id, err)
	}
	return l, nil
}

// UseLink stores passwordHash for its user and revokes that user's other unused links, in one transaction: a link passed over must not set the password again later. ErrLinkNotFound unless the link is live then and its user enabled. For PurposeSetup it first inserts first as a new user and answers ErrSetupDone, with nothing written, if any user exists: of two people racing for a fresh instance one becomes its admin. ErrHandleTaken and ErrEmailTaken cannot occur on an empty table.
func (s *store) UseLink(ctx context.Context, hash string, at time.Time, passwordHash string, first *User) (_ *Link, _ *User, err error) {
	ctx, end := s.op(ctx, "UserStore.UseLink")
	defer func() { end(err) }()
	var (
		l *Link
		u *User
	)
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		// The update is the claim: a second request with the token changes no row.
		res, err := tx.ExecContext(ctx, `UPDATE invite SET used_at = ?1
			WHERE token_hash = ?2 AND used_at IS NULL AND revoked_at IS NULL AND expires_at > ?1`, db.Nanos(at), hash)
		if err == nil {
			err = userOneRow(res, ErrLinkNotFound)
		}
		if err != nil {
			return err
		}
		if l, u, err = userGetLink(ctx, tx, "v.token_hash = ?", hash); err != nil {
			return err
		}
		if l.Purpose == PurposeSetup {
			if first == nil {
				return errors.New("a setup link needs the first user")
			}
			if err := userNoneExist(ctx, tx); err != nil {
				return err
			}
			if err := userInsert(ctx, tx, first); err != nil {
				return err
			}
			u = first
		}
		if u.DisabledAt != nil {
			return ErrLinkNotFound
		}
		if _, err := tx.ExecContext(ctx, `UPDATE invite SET revoked_at = ?
			WHERE user_id = ? AND id <> ? AND used_at IS NULL AND revoked_at IS NULL`, db.Nanos(at), u.ID, l.ID); err != nil {
			return err
		}
		return userSetPassword(ctx, tx, u.ID, passwordHash, at)
	})
	if err != nil {
		return nil, nil, fmt.Errorf("user: use link: %w", err)
	}
	return l, u, nil
}

const accountSelect = `SELECT u.handle, p.user_id IS NOT NULL, p.last_login_at,
		(SELECT MAX(NULLIF(i.last_login_at, 0)) FROM user_identity i WHERE i.user_id = u.id),
		(SELECT COUNT(*) FROM user_identity i WHERE i.user_id = u.id),
		(SELECT MAX(k.last_used_at) FROM api_key k WHERE k.user_id = u.id),
		(SELECT COUNT(*) FROM api_key k WHERE k.user_id = u.id AND k.revoked_at IS NULL
			AND (k.expires_at IS NULL OR k.expires_at > ?)),
		EXISTS (SELECT 1 FROM invite v WHERE v.user_id = u.id AND v.purpose = 'invite' AND v.used_at IS NULL),
		(SELECT COUNT(*) FROM recovery_code c WHERE c.user_id = u.id AND c.used_at IS NULL),
		(SELECT COUNT(*) FROM passkey k WHERE k.user_id = u.id),
		(SELECT MAX(k.last_used_at) FROM passkey k WHERE k.user_id = u.id)
	FROM user u LEFT JOIN user_password p ON p.user_id = u.id`

func scanAccount(row db.Scanner, a *Account) error {
	var (
		password, identity, key, passkey sql.NullInt64
		invited                          bool
	)
	if err := row.Scan(&a.Handle, &a.HasPassword, &password, &identity, &a.Identities, &key, &a.LiveKeys, &invited, &a.RecoveryCodes, &a.Passkeys, &passkey); err != nil {
		return err
	}
	a.Invited = invited && !a.HasPassword
	a.PasswordLoginAt, a.IdentityLoginAt, a.KeyUsedAt = db.PtrTime(password), db.PtrTime(identity), db.PtrTime(key)
	a.PasskeyLoginAt = db.PtrTime(passkey)
	return nil
}

// Keys are counted as live at now.
func (s *store) ListAccounts(ctx context.Context, now time.Time) (_ []Account, err error) {
	ctx, end := s.op(ctx, "UserStore.ListAccounts")
	defer func() { end(err) }()
	rows, err := s.db.QueryContext(ctx, accountSelect+` ORDER BY u.handle`, db.Nanos(now))
	out, err := db.Collect(rows, err, db.Fill(scanAccount))
	if err != nil {
		return nil, fmt.Errorf("user: list accounts: %w", err)
	}
	return out, nil
}

// ErrNotFound.
func (s *store) GetAccount(ctx context.Context, handle string, now time.Time) (_ Account, err error) {
	ctx, end := s.op(ctx, "UserStore.GetAccount")
	defer func() { end(err) }()
	var a Account
	err = scanAccount(s.db.QueryRowContext(ctx, accountSelect+` WHERE u.handle = ?`, db.Nanos(now), handle), &a)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	if err != nil {
		return Account{}, fmt.Errorf("user: get account: %w", err)
	}
	return a, nil
}

// nil when they never added one. ErrNotFound.
func (s *store) PasskeyUserID(ctx context.Context, handle string) (_ []byte, err error) {
	ctx, end := s.op(ctx, "UserStore.PasskeyUserID")
	defer func() { end(err) }()
	var (
		uid int64
		id  []byte
	)
	err = s.db.QueryRowContext(ctx, `SELECT u.id, p.webauthn_id FROM user u
		LEFT JOIN passkey_user p ON p.user_id = u.id WHERE u.handle = ?`, handle).Scan(&uid, &id)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("user: passkey user handle of %q: %w", handle, err)
	}
	return id, nil
}

// CreatePasskey stores webauthnID as the user's passkey user handle if they have none, in one transaction. ErrNotFound, ErrDisabled; ErrPasskeyStale when the user has another user handle; ErrTooManyPasskeys when they hold max; ErrPasskeyExists for a stored credential id.
func (s *store) CreatePasskey(ctx context.Context, p *Passkey, webauthnID []byte, max int) (err error) {
	ctx, end := s.op(ctx, "UserStore.CreatePasskey")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		var (
			uid      int64
			disabled sql.NullInt64
			stored   []byte
			count    int
		)
		err := tx.QueryRowContext(ctx, `SELECT u.id, u.disabled_at, p.webauthn_id,
			(SELECT COUNT(*) FROM passkey k WHERE k.user_id = u.id)
			FROM user u LEFT JOIN passkey_user p ON p.user_id = u.id WHERE u.handle = ?`, p.UserHandle).
			Scan(&uid, &disabled, &stored, &count)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		switch {
		case disabled.Valid:
			return ErrDisabled
		case stored != nil && !bytes.Equal(stored, webauthnID):
			return ErrPasskeyStale
		case max > 0 && count >= max:
			return ErrTooManyPasskeys
		}
		if stored == nil {
			if _, err := tx.ExecContext(ctx, `INSERT INTO passkey_user (user_id, webauthn_id) VALUES (?, ?)`, uid, webauthnID); err != nil {
				// Another person holds the same random handle: never in practice.
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO passkey (user_id, credential_id, name, record, created_at)
			VALUES (?, ?, ?, ?, ?)`, uid, p.CredentialID, p.Name, p.Record, db.Nanos(p.CreatedAt))
		if db.Duplicate(err) {
			return ErrPasskeyExists
		}
		if err != nil {
			return err
		}
		p.ID, err = res.LastInsertId()
		return err
	})
	if err != nil {
		return fmt.Errorf("user: create passkey of %q: %w", p.UserHandle, err)
	}
	return nil
}

const passkeySelect = `SELECT k.id, u.handle, k.name, k.credential_id, k.record, k.created_at, k.last_used_at
	FROM passkey k JOIN user u ON u.id = k.user_id`

func scanPasskey(row db.Scanner, p *Passkey, extra ...any) error {
	var (
		created int64
		used    sql.NullInt64
	)
	dest := append([]any{&p.ID, &p.UserHandle, &p.Name, &p.CredentialID, &p.Record, &created, &used}, extra...)
	if err := row.Scan(dest...); err != nil {
		return err
	}
	p.CreatedAt, p.LastUsedAt = db.Time(created), db.PtrTime(used)
	return nil
}

// Oldest first. ErrNotFound.
func (s *store) ListPasskeys(ctx context.Context, handle string) (_ []Passkey, err error) {
	ctx, end := s.op(ctx, "UserStore.ListPasskeys")
	defer func() { end(err) }()
	var out []Passkey
	err = db.ReadTx(ctx, s.db, func(tx *sql.Tx) error {
		if _, err := userLookupID(ctx, tx, handle); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, passkeySelect+` WHERE u.handle = ? ORDER BY k.id`, handle)
		out, err = db.Collect(rows, err, func(row db.Scanner) (p Passkey, err error) {
			err = scanPasskey(row, &p)
			return p, err
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("user: list passkeys of %q: %w", handle, err)
	}
	if out == nil {
		out = []Passkey{}
	}
	return out, nil
}

// Returns the passkey's user and their passkey user handle. ErrPasskeyNotFound.
func (s *store) GetPasskey(ctx context.Context, credentialID []byte) (_ *Passkey, _ *User, _ []byte, err error) {
	ctx, end := s.op(ctx, "UserStore.GetPasskey")
	defer func() { end(err) }()
	var (
		p      Passkey
		userID []byte
	)
	err = scanPasskey(s.db.QueryRowContext(ctx, `SELECT k.id, u.handle, k.name, k.credential_id, k.record, k.created_at,
		k.last_used_at, w.webauthn_id
		FROM passkey k JOIN user u ON u.id = k.user_id JOIN passkey_user w ON w.user_id = k.user_id
		WHERE k.credential_id = ?`, credentialID), &p, &userID)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrPasskeyNotFound
	}
	if err != nil {
		return nil, nil, nil, fmt.Errorf("user: get passkey: %w", err)
	}
	u, err := s.GetUser(ctx, p.UserHandle)
	if err != nil {
		return nil, nil, nil, err
	}
	return &p, u, userID, nil
}

func (s *store) TouchPasskey(ctx context.Context, id int64, record []byte, at time.Time) (err error) {
	ctx, end := s.op(ctx, "UserStore.TouchPasskey")
	defer func() { end(err) }()
	res, err := s.db.ExecContext(ctx, `UPDATE passkey SET record = ?, last_used_at = ? WHERE id = ?`, record, db.Nanos(at), id)
	if err == nil {
		err = userOneRow(res, ErrPasskeyNotFound)
	}
	if err != nil {
		return fmt.Errorf("user: touch passkey %d: %w", id, err)
	}
	return nil
}

// ErrPasskeyNotFound.
func (s *store) DeletePasskey(ctx context.Context, handle string, id int64) (_ *Passkey, err error) {
	ctx, end := s.op(ctx, "UserStore.DeletePasskey")
	defer func() { end(err) }()
	var p Passkey
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		err := scanPasskey(tx.QueryRowContext(ctx, passkeySelect+` WHERE k.id = ? AND u.handle = ?`, id, handle), &p)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrPasskeyNotFound
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM passkey WHERE id = ?`, id)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("user: delete passkey %d of %q: %w", id, handle, err)
	}
	return &p, nil
}

func (s *store) DeletePasskeys(ctx context.Context, handle string) (err error) {
	ctx, end := s.op(ctx, "UserStore.DeletePasskeys")
	defer func() { end(err) }()
	_, err = s.db.ExecContext(ctx, `DELETE FROM passkey WHERE user_id = (SELECT id FROM user WHERE handle = ?)`, handle)
	if err != nil {
		return fmt.Errorf("user: delete passkeys of %q: %w", handle, err)
	}
	return nil
}

// ErrNotFound.
func (s *store) ReplaceRecoveryCodes(ctx context.Context, handle string, hashes []string, at time.Time) (err error) {
	ctx, end := s.op(ctx, "UserStore.ReplaceRecoveryCodes")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		uid, err := userLookupID(ctx, tx, handle)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM recovery_code WHERE user_id = ?`, uid); err != nil {
			return err
		}
		for _, h := range hashes {
			if _, err := tx.ExecContext(ctx, `INSERT INTO recovery_code (user_id, code_hash, created_at) VALUES (?, ?, ?)`,
				uid, h, db.Nanos(at)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("user: recovery codes of %q: %w", handle, err)
	}
	return nil
}

// An unknown user holds none.
func (s *store) HasRecoveryCode(ctx context.Context, handle, hash string) (_ bool, err error) {
	ctx, end := s.op(ctx, "UserStore.HasRecoveryCode")
	defer func() { end(err) }()
	var ok bool
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM recovery_code c JOIN user u ON u.id = c.user_id
		WHERE u.handle = ? AND c.code_hash = ? AND c.used_at IS NULL)`, handle, hash).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("user: recovery code of %q: %w", handle, err)
	}
	return ok, nil
}

// UseRecoveryCode stores passwordHash and revokes the user's unused links in one transaction, and returns how many unused codes are left. ErrBadRecoveryCode, with nothing written, for an unknown or disabled user or a code that is not theirs or is used.
func (s *store) UseRecoveryCode(ctx context.Context, handle, hash string, at time.Time, passwordHash string) (_ int, err error) {
	ctx, end := s.op(ctx, "UserStore.UseRecoveryCode")
	defer func() { end(err) }()
	var left int
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		// The update is the claim: a second request with the code changes no row.
		res, err := tx.ExecContext(ctx, `UPDATE recovery_code SET used_at = ?
			WHERE code_hash = ? AND used_at IS NULL
			AND user_id = (SELECT id FROM user WHERE handle = ? AND disabled_at IS NULL)`, db.Nanos(at), hash, handle)
		if err == nil {
			err = userOneRow(res, ErrBadRecoveryCode)
		}
		if err != nil {
			return err
		}
		uid, err := userLookupID(ctx, tx, handle)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE invite SET revoked_at = ?
			WHERE user_id = ? AND used_at IS NULL AND revoked_at IS NULL`, db.Nanos(at), uid); err != nil {
			return err
		}
		if err := userSetPassword(ctx, tx, uid, passwordHash, at); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM recovery_code WHERE user_id = ? AND used_at IS NULL`, uid).Scan(&left)
	})
	if err != nil {
		return 0, fmt.Errorf("user: use recovery code of %q: %w", handle, err)
	}
	return left, nil
}

func (s *store) DeleteRecoveryCodes(ctx context.Context, handle string) (err error) {
	ctx, end := s.op(ctx, "UserStore.DeleteRecoveryCodes")
	defer func() { end(err) }()
	_, err = s.db.ExecContext(ctx, `DELETE FROM recovery_code WHERE user_id = (SELECT id FROM user WHERE handle = ?)`, handle)
	if err != nil {
		return fmt.Errorf("user: delete recovery codes of %q: %w", handle, err)
	}
	return nil
}
