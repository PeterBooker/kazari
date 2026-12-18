package artifact

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/PeterBooker/kazari/internal/db"
)

// CreateShareLink adds l; hash is the hex SHA-256 of the token and
// passwordHash that of the password, "" for none. ErrNotFound for an
// unknown slug. A link belongs to the artifact row, not the slug: it goes
// with the tombstone and never opens a later artifact with the same slug.
func (s *Store) CreateShareLink(ctx context.Context, slug string, l *ShareLink, hash, passwordHash string) (err error) {
	ctx, end := s.op(ctx, "ArtifactStore.CreateShareLink")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		aid, err := lookupArtifactID(ctx, tx, slug)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx,
			`INSERT INTO share_link (artifact_id, prefix, token_hash, password_hash, label, created_by, created_at, expires_at,
			   may_comment, version)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			aid, l.Prefix, hash, passwordHash, l.Label, l.CreatedBy, db.Nanos(l.CreatedAt), db.Nanos(l.ExpiresAt),
			l.MayComment, l.Version)
		return err
	})
	return artifactErr("create share link", err)
}

const shareLinkSelect = `SELECT l.prefix, l.label, l.created_by, l.created_at, l.expires_at, l.revoked_at,
	l.last_used_at, l.uses, l.password_hash, l.may_comment, l.version
FROM share_link l JOIN artifact a ON a.id = l.artifact_id`

// scanShareLink returns the link and its password hash, "" for none.
func scanShareLink(row db.Scanner) (*ShareLink, string, error) {
	var (
		l                ShareLink
		created, expires int64
		revoked, used    sql.NullInt64
		passwordHash     string
	)
	if err := row.Scan(&l.Prefix, &l.Label, &l.CreatedBy, &created, &expires, &revoked, &used, &l.Uses, &passwordHash,
		&l.MayComment, &l.Version); err != nil {
		return nil, "", err
	}
	l.CreatedAt = db.Time(created)
	l.ExpiresAt = db.Time(expires)
	l.RevokedAt = db.PtrTime(revoked)
	l.LastUsedAt = db.PtrTime(used)
	l.HasPassword = passwordHash != ""
	return &l, passwordHash, nil
}

// ListShareLinks returns revoked and expired links too, newest first.
func (s *Store) ListShareLinks(ctx context.Context, slug string) (_ []ShareLink, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.ListShareLinks")
	defer func() { end(err) }()
	rows, err := s.db.QueryContext(ctx, shareLinkSelect+` WHERE a.slug = ? ORDER BY l.created_at DESC, l.id DESC`, slug)
	out, err := db.Collect(rows, err, func(row db.Scanner) (ShareLink, error) {
		l, _, err := scanShareLink(row)
		if err != nil {
			return ShareLink{}, err
		}
		return *l, nil
	})
	if err != nil {
		return nil, artifactErr("list share links", err)
	}
	if out == nil {
		out = []ShareLink{}
	}
	return out, nil
}

// RevokeShareLink keeps an earlier revoke time. ErrLinkNotFound for an
// unknown prefix.
func (s *Store) RevokeShareLink(ctx context.Context, slug, prefix string, at time.Time) (err error) {
	ctx, end := s.op(ctx, "ArtifactStore.RevokeShareLink")
	defer func() { end(err) }()
	res, err := s.db.ExecContext(ctx,
		`UPDATE share_link SET revoked_at = COALESCE(revoked_at, ?)
		 WHERE prefix = ? AND artifact_id = (SELECT id FROM artifact WHERE slug = ?)`, db.Nanos(at), prefix, slug)
	if err != nil {
		return artifactErr("revoke share link", err)
	}
	return shareLinkTouched(res, "revoke share link")
}

// RevokeUserShareLinks revokes every unrevoked link created by handle, on
// any artifact, and returns them.
func (s *Store) RevokeUserShareLinks(ctx context.Context, handle string, at time.Time) (_ []RevokedShareLink, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.RevokeUserShareLinks")
	defer func() { end(err) }()
	var out []RevokedShareLink
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx,
			`UPDATE share_link SET revoked_at = ? WHERE created_by = ? AND revoked_at IS NULL
			 RETURNING (SELECT slug FROM artifact WHERE id = artifact_id), prefix`, db.Nanos(at), handle)
		out, err = db.Collect(rows, err, func(row db.Scanner) (RevokedShareLink, error) {
			var l RevokedShareLink
			err := row.Scan(&l.Slug, &l.Prefix)
			return l, err
		})
		return err
	})
	if err != nil {
		return nil, artifactErr("revoke user share links", err)
	}
	return out, nil
}

// A private artifact's links open nothing; they are kept for when it is
// members again.
const artifactShareLink = shareLinkSelect + ` WHERE l.token_hash = ? AND a.slug = ? AND a.visibility <> 'private'`

// ShareLink returns the link in any state and its password hash.
// ErrLinkNotFound otherwise, including for another artifact's link and for a
// private artifact's.
func (s *Store) ShareLink(ctx context.Context, slug, hash string) (_ *ShareLink, _ string, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.ShareLink")
	defer func() { end(err) }()
	l, passwordHash, err := scanShareLink(s.stmt.shareLink.QueryRowContext(ctx, hash, slug))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrLinkNotFound
	}
	if err != nil {
		return nil, "", artifactErr("share link", err)
	}
	return l, passwordHash, nil
}

// UseShareLink counts one opening. ErrLinkNotFound.
func (s *Store) UseShareLink(ctx context.Context, slug, prefix string, at time.Time) (err error) {
	ctx, end := s.op(ctx, "ArtifactStore.UseShareLink")
	defer func() { end(err) }()
	res, err := s.db.ExecContext(ctx,
		`UPDATE share_link SET uses = uses + 1, last_used_at = ?
		 WHERE prefix = ? AND artifact_id = (SELECT id FROM artifact WHERE slug = ?)`, db.Nanos(at), prefix, slug)
	if err != nil {
		return artifactErr("use share link", err)
	}
	return shareLinkTouched(res, "use share link")
}

// shareLinkTouched maps an update that matched no row to ErrLinkNotFound.
func shareLinkTouched(res sql.Result, op string) error {
	n, err := res.RowsAffected()
	if err != nil {
		return artifactErr(op, err)
	}
	if n == 0 {
		return ErrLinkNotFound
	}
	return nil
}
