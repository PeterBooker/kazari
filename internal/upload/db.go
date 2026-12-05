package upload

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/db"
)

// store: each method owns its transaction; an unknown id is
// artifact.ErrUploadNotFound.
type store struct {
	db *db.DB
}

func (s *store) op(ctx context.Context, name string) (context.Context, func(error)) {
	return s.db.Op(ctx, scope, name, nil)
}

// Create inserts u without files and needs an existing owner. With maxOpen > 0
// it counts the owner's uploads, expired or not, in the insert's immediate
// transaction, so concurrent creates cannot both take the last slot.
func (s *store) Create(ctx context.Context, u *Upload, maxOpen int) (err error) {
	ctx, end := s.op(ctx, "UploadStore.Create")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		var ownerID int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM user WHERE handle = ?`, u.Owner).Scan(&ownerID)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("unknown owner %q", u.Owner)
		}
		if err != nil {
			return err
		}
		if maxOpen > 0 {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM upload WHERE owner_id = ?`, ownerID).Scan(&n); err != nil {
				return err
			}
			if n >= maxOpen {
				return artifact.Errorf(artifact.ErrTooManyUploads, "%d uploads already open (limit %d)", n, maxOpen)
			}
		}
		a := u.Archive
		if a == nil {
			a = &Archive{}
		}
		_, err = tx.ExecContext(ctx,
			`INSERT INTO upload (id, owner_id, bytes, created_at, expires_at,
			   archive_token_hash, archive_sha256, archive_bytes, archive_path)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			u.ID, ownerID, u.Bytes, db.Nanos(u.CreatedAt), db.Nanos(u.ExpiresAt), a.TokenHash, a.SHA256, a.Bytes, a.Path)
		return err
	})
	if artifact.CodeOf(err) != "" {
		return err
	}
	if err != nil {
		return fmt.Errorf("upload: create upload %s: %w", u.ID, err)
	}
	return nil
}

// Get sorts files by path.
func (s *store) Get(ctx context.Context, id string) (_ *Upload, err error) {
	ctx, end := s.op(ctx, "UploadStore.Get")
	defer func() { end(err) }()
	var u *Upload
	err = db.ReadTx(ctx, s.db, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx,
			`SELECT `+uploadColumns+`
			 FROM upload u JOIN user usr ON usr.id = u.owner_id
			 WHERE u.id = ?`, id)
		var err error
		u, err = scanUpload(row.Scan)
		if errors.Is(err, sql.ErrNoRows) {
			return artifact.ErrUploadNotFound
		}
		if err != nil {
			return err
		}
		u.Files, err = uploadFiles(ctx, tx, id)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("upload: get upload %s: %w", id, err)
	}
	return u, nil
}

func (s *store) UpsertFile(ctx context.Context, id string, f StagedFile, totalBytes int64) (err error) {
	ctx, end := s.op(ctx, "UploadStore.UpsertFile")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE upload SET bytes = ? WHERE id = ?`, totalBytes, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return artifact.ErrUploadNotFound
		}
		_, err = tx.ExecContext(ctx,
			`INSERT INTO upload_file (upload_id, path, staging_index, bytes, content_type)
			 VALUES (?, ?, ?, ?, ?)
			 ON CONFLICT (upload_id, path) DO UPDATE SET
			   staging_index = excluded.staging_index,
			   bytes = excluded.bytes,
			   content_type = excluded.content_type`,
			id, f.Path, f.StagingIndex, f.Bytes, f.ContentType)
		return err
	})
	if err != nil {
		return fmt.Errorf("upload: upsert upload file %s %q: %w", id, f.Path, err)
	}
	return nil
}

// ReceiveArchive spends the archive in the same statement that checks it is
// unspent, so two bodies racing for one token cannot both be received; the
// loser gets artifact.ErrUploadNotFound.
func (s *store) ReceiveArchive(ctx context.Context, id string, files []StagedFile, totalBytes int64, at time.Time) (err error) {
	ctx, end := s.op(ctx, "UploadStore.ReceiveArchive")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`UPDATE upload SET bytes = ?, archive_received_at = ?
			 WHERE id = ? AND archive_token_hash != '' AND archive_received_at IS NULL`,
			totalBytes, db.Nanos(at), id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return artifact.ErrUploadNotFound
		}
		stmt, err := tx.PrepareContext(ctx,
			`INSERT INTO upload_file (upload_id, path, staging_index, bytes, content_type) VALUES (?, ?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, f := range files {
			if _, err := stmt.ExecContext(ctx, id, f.Path, f.StagingIndex, f.Bytes, f.ContentType); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("upload: receive archive %s: %w", id, err)
	}
	return nil
}

func (s *store) CountArchiveAttempt(ctx context.Context, id string) (_ int, err error) {
	ctx, end := s.op(ctx, "UploadStore.CountArchiveAttempt")
	defer func() { end(err) }()
	var n int
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE upload SET archive_attempts = archive_attempts + 1 WHERE id = ?`, id)
		if err != nil {
			return err
		}
		rows, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if rows == 0 {
			return artifact.ErrUploadNotFound
		}
		return tx.QueryRowContext(ctx, `SELECT archive_attempts FROM upload WHERE id = ?`, id).Scan(&n)
	})
	if err != nil {
		return 0, fmt.Errorf("upload: count archive attempt %s: %w", id, err)
	}
	return n, nil
}

func (s *store) Delete(ctx context.Context, id string) (err error) {
	ctx, end := s.op(ctx, "UploadStore.Delete")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM upload_file WHERE upload_id = ?`, id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM upload WHERE id = ?`, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return artifact.ErrUploadNotFound
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("upload: delete upload %s: %w", id, err)
	}
	return nil
}

// ListExpired returns the IDs of expired uploads, oldest expiry first.
func (s *store) ListExpired(ctx context.Context, now time.Time) (_ []string, err error) {
	ctx, end := s.op(ctx, "UploadStore.ListExpired")
	defer func() { end(err) }()
	rows, err := s.db.QueryContext(ctx,
		`SELECT id FROM upload WHERE expires_at <= ? ORDER BY expires_at, id`, db.Nanos(now))
	ids, err := db.Collect(rows, err, db.Scalar[string])
	if err != nil {
		return nil, fmt.Errorf("upload: list expired uploads: %w", err)
	}
	return ids, nil
}

const uploadColumns = `u.id, usr.handle, u.bytes, u.created_at, u.expires_at,
	u.archive_token_hash, u.archive_sha256, u.archive_bytes, u.archive_path, u.archive_attempts, u.archive_received_at`

func scanUpload(scan func(dest ...any) error) (*Upload, error) {
	var (
		u                  Upload
		a                  Archive
		created, expiresAt int64
		received           sql.NullInt64
	)
	if err := scan(&u.ID, &u.Owner, &u.Bytes, &created, &expiresAt,
		&a.TokenHash, &a.SHA256, &a.Bytes, &a.Path, &a.Attempts, &received); err != nil {
		return nil, err
	}
	u.CreatedAt = db.Time(created)
	u.ExpiresAt = db.Time(expiresAt)
	if a.TokenHash != "" {
		if received.Valid {
			a.ReceivedAt = db.Time(received.Int64)
		}
		u.Archive = &a
	}
	return &u, nil
}

func uploadFiles(ctx context.Context, tx *sql.Tx, id string) ([]StagedFile, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT path, staging_index, bytes, content_type FROM upload_file
		 WHERE upload_id = ? ORDER BY path`, id)
	return db.Collect(rows, err, func(row db.Scanner) (StagedFile, error) {
		var f StagedFile
		err := row.Scan(&f.Path, &f.StagingIndex, &f.Bytes, &f.ContentType)
		return f, err
	})
}

func (s *store) CountAll(ctx context.Context) (n int64, err error) {
	ctx, end := s.op(ctx, "UploadStore.CountAll")
	defer func() { end(err) }()
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM upload`).Scan(&n); err != nil {
		return 0, fmt.Errorf("upload: count uploads: %w", err)
	}
	return n, nil
}
