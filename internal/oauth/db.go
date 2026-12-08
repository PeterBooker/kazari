package oauth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/user"
)

// store: each method owns its transaction; users are named by handle
// (unknown: user.ErrNotFound) and the caller passes the time.
type store struct {
	db *db.DB
}

const pkg = "github.com/PeterBooker/kazari/internal/oauth"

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

func joinScopes(scopes []string) string { return strings.Join(scopes, " ") }

func splitScopes(s string) []string {
	if s == "" {
		return []string{}
	}
	return strings.Fields(s)
}

func userID(ctx context.Context, q db.Querier, handle string) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx, `SELECT id FROM user WHERE handle = ?`, handle).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, user.ErrNotFound
	}
	return id, err
}

// UpsertClient never replaces GrantedAt.
func (s *store) UpsertClient(ctx context.Context, c *Client) (err error) {
	ctx, end := s.op(ctx, "OAuthStore.UpsertClient")
	defer func() { end(err) }()
	uris, err := json.Marshal(c.RedirectURIs)
	if err != nil {
		return fmt.Errorf("oauth: upsert client %q: %w", c.ID, err)
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO oauth_client (id, name, redirect_uris, created_at, fetched_at, fresh_until)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET name = excluded.name, redirect_uris = excluded.redirect_uris,
			fetched_at = excluded.fetched_at, fresh_until = excluded.fresh_until`,
		c.ID, c.Name, string(uris), db.Nanos(c.CreatedAt), db.NullNanos(c.FetchedAt), db.NullNanos(c.FreshUntil))
	if err != nil {
		return fmt.Errorf("oauth: upsert client %q: %w", c.ID, err)
	}
	return nil
}

// AddClient is UpsertClient for clients anyone can create: when maxUnused
// clients have no grant it stores nothing and returns ErrClientLimit. The
// insert reads the count inside its own write transaction, so the limit holds
// under concurrent calls.
func (s *store) AddClient(ctx context.Context, c *Client, maxUnused int) (err error) {
	ctx, end := s.op(ctx, "OAuthStore.AddClient")
	defer func() { end(err) }()
	uris, err := json.Marshal(c.RedirectURIs)
	if err != nil {
		return fmt.Errorf("oauth: add client %q: %w", c.ID, err)
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO oauth_client (id, name, redirect_uris, created_at, fetched_at, fresh_until)
		SELECT ?, ?, ?, ?, ?, ?
		WHERE (SELECT count(*) FROM oauth_client WHERE granted_at IS NULL) < ?
		ON CONFLICT (id) DO UPDATE SET name = excluded.name, redirect_uris = excluded.redirect_uris,
			fetched_at = excluded.fetched_at, fresh_until = excluded.fresh_until`,
		c.ID, c.Name, string(uris), db.Nanos(c.CreatedAt), db.NullNanos(c.FetchedAt), db.NullNanos(c.FreshUntil), maxUnused)
	if err != nil {
		return fmt.Errorf("oauth: add client %q: %w", c.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("oauth: add client %q: %w", c.ID, err)
	}
	if n == 0 {
		return ErrClientLimit
	}
	return nil
}

func (s *store) GetClient(ctx context.Context, id string) (_ *Client, err error) {
	ctx, end := s.op(ctx, "OAuthStore.GetClient")
	defer func() { end(err) }()
	var (
		c                       = Client{ID: id}
		uris                    string
		created                 int64
		fetched, fresh, granted sql.NullInt64
	)
	err = s.db.QueryRowContext(ctx, `SELECT name, redirect_uris, created_at, fetched_at, fresh_until, granted_at
		FROM oauth_client WHERE id = ?`, id).Scan(&c.Name, &uris, &created, &fetched, &fresh, &granted)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("oauth: get client %q: %w", id, err)
	}
	if err := json.Unmarshal([]byte(uris), &c.RedirectURIs); err != nil {
		return nil, fmt.Errorf("oauth: get client %q: redirect_uris: %w", id, err)
	}
	c.CreatedAt = db.Time(created)
	c.FetchedAt = db.PtrTime(fetched)
	c.FreshUntil = db.PtrTime(fresh)
	c.GrantedAt = db.PtrTime(granted)
	return &c, nil
}

// DeleteUnusedClients removes clients that never completed a grant. It spares
// a client with a pending request or code: both are short-lived, and a grant
// may be about to complete.
func (s *store) DeleteUnusedClients(ctx context.Context, before time.Time) (_ int, err error) {
	ctx, end := s.op(ctx, "OAuthStore.DeleteUnusedClients")
	defer func() { end(err) }()
	res, err := s.db.ExecContext(ctx, `DELETE FROM oauth_client
		WHERE granted_at IS NULL AND created_at < ?
		  AND NOT EXISTS (SELECT 1 FROM oauth_request r WHERE r.client_id = oauth_client.id)
		  AND NOT EXISTS (SELECT 1 FROM oauth_code c WHERE c.client_id = oauth_client.id)`, db.Nanos(before))
	if err != nil {
		return 0, fmt.Errorf("oauth: delete unused clients: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("oauth: delete unused clients: %w", err)
	}
	return int(n), nil
}

// CreateRequest binds a non-empty UserHandle at once.
func (s *store) CreateRequest(ctx context.Context, r *Request) (err error) {
	ctx, end := s.op(ctx, "OAuthStore.CreateRequest")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		var uid sql.NullInt64
		if r.UserHandle != "" {
			id, err := userID(ctx, tx, r.UserHandle)
			if err != nil {
				return err
			}
			uid = sql.NullInt64{Int64: id, Valid: true}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO oauth_request
			(id, client_id, redirect_uri, scopes, code_challenge, resource, client_state,
			 nonce, upstream_state, upstream_verifier, user_id, expires_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.ID, r.ClientID, r.RedirectURI, joinScopes(r.Scopes), r.CodeChallenge, r.Resource,
			r.ClientState, r.Nonce, r.UpstreamState, r.UpstreamVerifier, uid, db.Nanos(r.ExpiresAt))
		return err
	})
	if err != nil {
		return fmt.Errorf("oauth: create request: %w", err)
	}
	return nil
}

func (s *store) GetRequest(ctx context.Context, id string) (_ *Request, err error) {
	ctx, end := s.op(ctx, "OAuthStore.GetRequest")
	defer func() { end(err) }()
	var (
		r       = Request{ID: id}
		scopes  string
		handle  sql.NullString
		expires int64
	)
	err = s.db.QueryRowContext(ctx, `SELECT r.client_id, r.redirect_uri, r.scopes, r.code_challenge,
			r.resource, r.client_state, r.nonce, r.upstream_state, r.upstream_verifier, u.handle, r.expires_at
		FROM oauth_request r LEFT JOIN user u ON u.id = r.user_id
		WHERE r.id = ?`, id).Scan(&r.ClientID, &r.RedirectURI, &scopes, &r.CodeChallenge,
		&r.Resource, &r.ClientState, &r.Nonce, &r.UpstreamState, &r.UpstreamVerifier, &handle, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("oauth: get request: %w", err)
	}
	r.Scopes = splitScopes(scopes)
	r.UserHandle = handle.String
	r.ExpiresAt = db.Time(expires)
	return &r, nil
}

// BindRequest returns ErrNotFound when the request is missing or bound, and
// user.ErrNotFound for an unknown handle.
func (s *store) BindRequest(ctx context.Context, id, handle string) (err error) {
	ctx, end := s.op(ctx, "OAuthStore.BindRequest")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		uid, err := userID(ctx, tx, handle)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx,
			`UPDATE oauth_request SET user_id = ? WHERE id = ? AND user_id IS NULL`, uid, id)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			if err == nil {
				err = ErrNotFound
			}
			return err
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("oauth: bind request: %w", err)
	}
	return nil
}

// DeleteRequest of a missing request is not an error.
func (s *store) DeleteRequest(ctx context.Context, id string) (err error) {
	ctx, end := s.op(ctx, "OAuthStore.DeleteRequest")
	defer func() { end(err) }()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM oauth_request WHERE id = ?`, id); err != nil {
		return fmt.Errorf("oauth: delete request: %w", err)
	}
	return nil
}

func (s *store) CreateCode(ctx context.Context, c *Code) (err error) {
	ctx, end := s.op(ctx, "OAuthStore.CreateCode")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		uid, err := userID(ctx, tx, c.UserHandle)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO oauth_code
			(code_hash, client_id, user_id, scopes, redirect_uri, code_challenge, resource, key_prefix, expires_at, used_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			c.Hash, c.ClientID, uid, joinScopes(c.Scopes), c.RedirectURI, c.CodeChallenge,
			c.Resource, c.KeyPrefix, db.Nanos(c.ExpiresAt), db.NullNanos(c.UsedAt))
		return err
	})
	if err != nil {
		return fmt.Errorf("oauth: create code: %w", err)
	}
	return nil
}

// ConsumeCode returns ErrNotFound for an unknown code and ErrCodeUsed, still
// with the code, for a second use, so the caller can revoke what the first obtained.
func (s *store) ConsumeCode(ctx context.Context, hash string, at time.Time) (_ *Code, err error) {
	ctx, end := s.op(ctx, "OAuthStore.ConsumeCode")
	defer func() { end(err) }()
	var c *Code
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`UPDATE oauth_code SET used_at = ? WHERE code_hash = ? AND used_at IS NULL`, db.Nanos(at), hash)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		c, err = getCode(ctx, tx, hash)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrCodeUsed
		}
		return nil
	})
	if errors.Is(err, ErrCodeUsed) {
		return c, fmt.Errorf("oauth: consume code: %w", err)
	}
	if err != nil {
		return nil, fmt.Errorf("oauth: consume code: %w", err)
	}
	return c, nil
}

func (s *store) LinkCodeFamily(ctx context.Context, hash string, familyID int64) (err error) {
	ctx, end := s.op(ctx, "OAuthStore.LinkCodeFamily")
	defer func() { end(err) }()
	res, err := s.db.ExecContext(ctx, `UPDATE oauth_code SET family_id = ? WHERE code_hash = ?`, familyID, hash)
	if err != nil {
		return fmt.Errorf("oauth: link code: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err == nil {
			err = ErrNotFound
		}
		return fmt.Errorf("oauth: link code: %w", err)
	}
	return nil
}

func getCode(ctx context.Context, tx *sql.Tx, hash string) (*Code, error) {
	var (
		c            = Code{Hash: hash}
		scopes       string
		expires      int64
		used, family sql.NullInt64
	)
	err := tx.QueryRowContext(ctx, `SELECT c.client_id, u.handle, c.scopes, c.redirect_uri,
			c.code_challenge, c.resource, c.key_prefix, c.expires_at, c.used_at, c.family_id
		FROM oauth_code c JOIN user u ON u.id = c.user_id
		WHERE c.code_hash = ?`, hash).Scan(&c.ClientID, &c.UserHandle, &scopes, &c.RedirectURI,
		&c.CodeChallenge, &c.Resource, &c.KeyPrefix, &expires, &used, &family)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	c.Scopes = splitScopes(scopes)
	c.ExpiresAt = db.Time(expires)
	c.UsedAt = db.PtrTime(used)
	c.FamilyID = family.Int64
	return &c, nil
}

func insertToken(ctx context.Context, tx *sql.Tx, uid int64, t *Token) error {
	res, err := tx.ExecContext(ctx, `INSERT INTO oauth_token
		(token_hash, kind, client_id, user_id, scopes, resource, key_prefix, family_id, created_at, expires_at, revoked_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.Hash, t.Kind, t.ClientID, uid, joinScopes(t.Scopes), t.Resource, t.KeyPrefix, t.FamilyID,
		db.Nanos(t.CreatedAt), db.Nanos(t.ExpiresAt), db.NullNanos(t.RevokedAt))
	if err != nil {
		return err
	}
	t.ID, err = res.LastInsertId()
	return err
}

// Family 0 starts a new family at the refresh token's id, so refresh goes
// in first.
func insertPair(ctx context.Context, tx *sql.Tx, family int64, access, refresh *Token) error {
	if refresh.UserHandle != access.UserHandle {
		return errors.New("access and refresh token belong to different users")
	}
	uid, err := userID(ctx, tx, refresh.UserHandle)
	if err != nil {
		return err
	}
	refresh.FamilyID = family
	if err := insertToken(ctx, tx, uid, refresh); err != nil {
		return err
	}
	if family == 0 {
		refresh.FamilyID = refresh.ID
		if _, err := tx.ExecContext(ctx, `UPDATE oauth_token SET family_id = id WHERE id = ?`, refresh.ID); err != nil {
			return err
		}
	}
	access.FamilyID = refresh.FamilyID
	return insertToken(ctx, tx, uid, access)
}

// CreateTokens sets both IDs and FamilyID (the refresh token's id) and marks the client granted.
func (s *store) CreateTokens(ctx context.Context, access, refresh *Token) (err error) {
	ctx, end := s.op(ctx, "OAuthStore.CreateTokens")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		if err := insertPair(ctx, tx, 0, access, refresh); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE oauth_client SET granted_at = COALESCE(granted_at, ?) WHERE id = ?`,
			db.Nanos(refresh.CreatedAt), refresh.ClientID)
		return err
	})
	if err != nil {
		return fmt.Errorf("oauth: create tokens: %w", err)
	}
	return nil
}

const tokenColumns = `t.id, t.token_hash, t.kind, t.client_id, u.handle, t.scopes, t.resource,
	t.key_prefix, t.created_at, t.expires_at, t.revoked_at, t.replaced_by, t.family_id`

func scanToken(s db.Scanner, t *Token) error {
	var (
		scopes           string
		created, expires int64
		revoked, repl    sql.NullInt64
	)
	if err := s.Scan(&t.ID, &t.Hash, &t.Kind, &t.ClientID, &t.UserHandle, &scopes, &t.Resource,
		&t.KeyPrefix, &created, &expires, &revoked, &repl, &t.FamilyID); err != nil {
		return err
	}
	t.Scopes = splitScopes(scopes)
	t.CreatedAt = db.Time(created)
	t.ExpiresAt = db.Time(expires)
	t.RevokedAt = db.PtrTime(revoked)
	if repl.Valid {
		t.ReplacedBy = &repl.Int64
	}
	return nil
}

// tokenGet is prepared: every request with an access token runs it.
const tokenGet = `SELECT ` + tokenColumns + `
	FROM oauth_token t JOIN user u ON u.id = t.user_id WHERE t.token_hash = ?`

// GetToken returns revoked and expired tokens too.
func (s *store) GetToken(ctx context.Context, hash string) (_ *Token, err error) {
	ctx, end := s.op(ctx, "OAuthStore.GetToken")
	defer func() { end(err) }()
	var t Token
	stmt, err := s.db.Prepared(ctx, tokenGet) //nolint:sqlclosecheck // the pool closes it
	if err != nil {
		return nil, fmt.Errorf("oauth: get token: %w", err)
	}
	if err := scanToken(stmt.QueryRowContext(ctx, hash), &t); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrNotFound
		}
		return nil, fmt.Errorf("oauth: get token: %w", err)
	}
	return &t, nil
}

// Rotate atomically revokes the live refresh token oldID and stores the new
// pair in its family. ErrNotFound when oldID is missing, revoked or already rotated.
func (s *store) Rotate(ctx context.Context, oldID int64, at time.Time, access, refresh *Token) (err error) {
	ctx, end := s.op(ctx, "OAuthStore.Rotate")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		var family int64
		err := tx.QueryRowContext(ctx, `SELECT family_id FROM oauth_token
			WHERE id = ? AND kind = 'refresh' AND revoked_at IS NULL AND replaced_by IS NULL`, oldID).Scan(&family)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if err := insertPair(ctx, tx, family, access, refresh); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE oauth_token SET revoked_at = ?, replaced_by = ?
			WHERE id = ? AND revoked_at IS NULL AND replaced_by IS NULL`, db.Nanos(at), refresh.ID, oldID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			if err == nil {
				err = ErrNotFound
			}
			return err
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("oauth: rotate token %d: %w", oldID, err)
	}
	return nil
}

// Reissue stores another pair in the family of the rotated refresh token oldID,
// for a client that never got the answer, without touching the pair that answer
// held. Only while the family is exactly as that rotation left it: oldID
// rotated after since, its successor live (at refresh.CreatedAt) and still the
// newest, and no reissue for oldID before. ErrNotFound otherwise, storing nothing.
// It reads and writes in one transaction, so of two reuses of one token at once
// only the first finds the family as the check needs it.
func (s *store) Reissue(ctx context.Context, oldID int64, since time.Time, access, refresh *Token) (err error) {
	ctx, end := s.op(ctx, "OAuthStore.Reissue")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		var family int64
		// A fork is the newest refresh token of its family, so "nothing
		// newer than the successor" also says the token was not reused
		// before and the successor was not rotated.
		err := tx.QueryRowContext(ctx, `SELECT o.family_id FROM oauth_token o
			JOIN oauth_token n ON n.id = o.replaced_by
			WHERE o.id = ?1 AND o.kind = 'refresh' AND o.revoked_at > ?2
			  AND n.revoked_at IS NULL AND n.replaced_by IS NULL AND n.expires_at > ?3
			  AND NOT EXISTS (SELECT 1 FROM oauth_token x
				WHERE x.family_id = o.family_id AND x.kind = 'refresh' AND x.id > n.id)`,
			oldID, db.Nanos(since), db.Nanos(refresh.CreatedAt)).Scan(&family)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		return insertPair(ctx, tx, family, access, refresh)
	})
	if err != nil {
		return fmt.Errorf("oauth: reissue for oauth token %d: %w", oldID, err)
	}
	return nil
}

func (s *store) RevokeFamily(ctx context.Context, familyID int64, at time.Time) (err error) {
	ctx, end := s.op(ctx, "OAuthStore.RevokeFamily")
	defer func() { end(err) }()
	_, err = s.db.ExecContext(ctx,
		`UPDATE oauth_token SET revoked_at = ? WHERE family_id = ? AND revoked_at IS NULL`, db.Nanos(at), familyID)
	if err != nil {
		return fmt.Errorf("oauth: revoke family: %w", err)
	}
	return nil
}

// RevokeClient revokes every token of a client and returns one live refresh
// token of each grant it ended, for its FamilyID and UserHandle.
func (s *store) RevokeClient(ctx context.Context, clientID string, at time.Time) (_ []Token, err error) {
	ctx, end := s.op(ctx, "OAuthStore.RevokeClient")
	defer func() { end(err) }()
	var out []Token
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT t.family_id, u.handle
			FROM oauth_token t JOIN user u ON u.id = t.user_id
			WHERE t.client_id = ? AND t.kind = 'refresh' AND t.revoked_at IS NULL AND t.expires_at > ?
			GROUP BY t.family_id ORDER BY t.family_id`, clientID, db.Nanos(at))
		out, err = db.Collect(rows, err, db.Fill(func(row db.Scanner, t *Token) error {
			t.ClientID = clientID
			return row.Scan(&t.FamilyID, &t.UserHandle)
		}))
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE oauth_token SET revoked_at = ? WHERE client_id = ? AND revoked_at IS NULL`,
			db.Nanos(at), clientID)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("oauth: revoke tokens of client %q: %w", clientID, err)
	}
	return out, nil
}

// ListGrants returns the newest live refresh token of each family; its FamilyID names the grant.
func (s *store) ListGrants(ctx context.Context, handle string, now time.Time) (_ []Token, err error) {
	ctx, end := s.op(ctx, "OAuthStore.ListGrants")
	defer func() { end(err) }()
	rows, err := s.db.QueryContext(ctx, `SELECT `+tokenColumns+`
		FROM oauth_token t JOIN user u ON u.id = t.user_id
		WHERE u.handle = ?1 AND t.kind = 'refresh' AND t.revoked_at IS NULL AND t.expires_at > ?2
		  AND NOT EXISTS (SELECT 1 FROM oauth_token x
			WHERE x.family_id = t.family_id AND x.kind = 'refresh' AND x.id > t.id
			  AND x.revoked_at IS NULL AND x.expires_at > ?2)
		ORDER BY t.created_at DESC, t.id DESC`, handle, db.Nanos(now))
	out, err := db.Collect(rows, err, db.Fill(scanToken))
	if err != nil {
		return nil, fmt.Errorf("oauth: list grants: %w", err)
	}
	return out, nil
}

// RevokeGrant returns the handle of the person it belongs to; ErrNotFound for a
// family that never held a refresh token.
func (s *store) RevokeGrant(ctx context.Context, familyID int64, at time.Time) (handle string, err error) {
	ctx, end := s.op(ctx, "OAuthStore.RevokeGrant")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx,
			`SELECT u.handle FROM oauth_token t JOIN user u ON u.id = t.user_id
			WHERE t.family_id = ? AND t.kind = 'refresh' LIMIT 1`, familyID).Scan(&handle)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx,
			`UPDATE oauth_token SET revoked_at = ? WHERE family_id = ? AND revoked_at IS NULL`, db.Nanos(at), familyID)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("oauth: revoke grant: %w", err)
	}
	return handle, nil
}

// RevokeAllForUser also deletes the user's browser sessions.
func (s *store) RevokeAllForUser(ctx context.Context, handle string, at time.Time) (err error) {
	ctx, end := s.op(ctx, "OAuthStore.RevokeAllForUser")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE oauth_token SET revoked_at = ?
			WHERE revoked_at IS NULL AND user_id = (SELECT id FROM user WHERE handle = ?)`, db.Nanos(at), handle); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM signin_session WHERE user_id = (SELECT id FROM user WHERE handle = ?)`, handle)
		return err
	})
	if err != nil {
		return fmt.Errorf("oauth: revoke tokens of %q: %w", handle, err)
	}
	return nil
}

// expiredBatch is how many rows one statement of DeleteExpired removes: after days without
// a cleanup the backlog goes in short writes, not in one that holds the lock for all of it.
const expiredBatch = 2000

func (s *store) DeleteExpired(ctx context.Context, now time.Time) (_ int, err error) {
	ctx, end := s.op(ctx, "OAuthStore.DeleteExpired")
	defer func() { end(err) }()
	var total int64
	for _, t := range []struct{ table, key string }{
		{"oauth_request", "id"}, {"oauth_code", "code_hash"}, {"oauth_token", "id"},
	} {
		for {
			res, err := s.db.ExecContext(ctx, `DELETE FROM `+t.table+` WHERE `+t.key+` IN
				(SELECT `+t.key+` FROM `+t.table+` WHERE expires_at <= ? ORDER BY expires_at LIMIT ?)`, db.Nanos(now), expiredBatch)
			if err != nil {
				return int(total), fmt.Errorf("oauth: delete expired oauth rows: %w", err)
			}
			n, err := res.RowsAffected()
			if err != nil {
				return int(total), fmt.Errorf("oauth: delete expired oauth rows: %w", err)
			}
			total += n
			if n < expiredBatch {
				break
			}
		}
	}
	return int(total), nil
}
