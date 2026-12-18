package artifact

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/headers"
)

// Store holds the artifact queries, which only Service runs; other features'
// tests set rows up with it. Each method owns its transaction; users are
// named by handle and callers pass the time.
type Store struct {
	db   *db.DB
	stmt statements
	// hook is set by tests: it runs as each method starts, and what it
	// returns, when not nil, as the method ends.
	hook func(method string) func()
}

// statements serve a page; parsing them on every call cost a page request
// more than running them.
type statements struct {
	resolvePublished *sql.Stmt
	resolveVersion   *sql.Stmt
	file             *sql.Stmt
	fileOrigin       *sql.Stmt
	shareLink        *sql.Stmt
	// The rest are the reads of get_artifact and of most tools, which start by
	// loading the artifact they act on.
	get      *sql.Stmt
	involved *sql.Stmt
	id       *sql.Stmt
	versions *sql.Stmt
}

const pkg = "github.com/PeterBooker/kazari/internal/artifact"

// NewStore prepares the statements for the life of d, which closes them.
func NewStore(ctx context.Context, d *db.DB) (*Store, error) {
	s := &Store{db: d}
	for _, q := range []struct {
		stmt  **sql.Stmt
		query string
	}{
		{&s.stmt.resolvePublished, artifactResolvePublished},
		{&s.stmt.resolveVersion, artifactResolveVersion},
		{&s.stmt.file, artifactFile},
		{&s.stmt.fileOrigin, artifactFileOrigin},
		{&s.stmt.shareLink, artifactShareLink},
		{&s.stmt.get, artifactGet},
		{&s.stmt.involved, artifactInvolved},
		{&s.stmt.id, artifactID},
		{&s.stmt.versions, artifactVersions},
	} {
		stmt, err := d.Prepared(ctx, q.query) //nolint:sqlclosecheck // d.Close closes it
		if err != nil {
			return nil, fmt.Errorf("artifact: prepare: %w", err)
		}
		*q.stmt = stmt
	}
	return s, nil
}

func (s *Store) op(ctx context.Context, name string) (context.Context, func(error)) {
	if s.hook == nil {
		return s.db.Op(ctx, pkg, name, nil)
	}
	after := s.hook(name)
	ctx, end := s.db.Op(ctx, pkg, name, nil)
	if after == nil {
		return ctx, end
	}
	return ctx, func(err error) { end(err); after() }
}

const (
	artifactListDefault = 50
	artifactListMax     = 200
)

// The derived numbers are subqueries over version so they are always current.
const artifactSelect = `SELECT a.id, a.slug, a.name, a.description, u.handle, a.visibility,
	COALESCE((SELECT pv.number FROM version pv WHERE pv.id = a.published_version_id), 0),
	COALESCE((SELECT MAX(lv.number) FROM version lv WHERE lv.artifact_id = a.id), 0),
	(SELECT COUNT(*) FROM version cv WHERE cv.artifact_id = a.id),
	COALESCE((SELECT SUM(sv.size_bytes) FROM version sv WHERE sv.artifact_id = a.id), 0),
	a.metadata, a.review, a.locked, a.stale_at, a.expires_at, a.unpublished_at, a.deleted_at, a.purged_at,
	a.created_at, a.updated_at
FROM artifact a JOIN user u ON u.id = a.owner_id`

func scanArtifact(row db.Scanner) (int64, *Artifact, error) {
	var (
		id                                int64
		a                                 Artifact
		vis, meta                         string
		stale, expires, unpub, del, purge sql.NullInt64
		created, updated                  int64
	)
	err := row.Scan(&id, &a.Slug, &a.Name, &a.Description, &a.OwnerHandle, &vis,
		&a.PublishedVersion, &a.LatestVersion, &a.VersionCount, &a.SizeBytes,
		&meta, &a.Review, &a.Locked, &stale, &expires, &unpub, &del, &purge, &created, &updated)
	if err != nil {
		return 0, nil, err
	}
	a.Visibility = Visibility(vis)
	if a.Metadata, err = decodeArtifactMetadata(meta); err != nil {
		return 0, nil, err
	}
	a.StaleAt = db.PtrTime(stale)
	a.ExpiresAt = db.PtrTime(expires)
	a.UnpublishedAt = db.PtrTime(unpub)
	a.DeletedAt = db.PtrTime(del)
	a.PurgedAt = db.PtrTime(purge)
	a.CreatedAt = db.Time(created)
	a.UpdatedAt = db.Time(updated)
	return id, &a, nil
}

func encodeArtifactMetadata(m map[string]string) (string, error) {
	if len(m) == 0 {
		return "{}", nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "", fmt.Errorf("artifact: encode metadata: %w", err)
	}
	return string(b), nil
}

// decodeArtifactMetadata always returns a non-nil map.
func decodeArtifactMetadata(s string) (map[string]string, error) {
	m := map[string]string{}
	// "{}" is what most artifacts store, and is read on every page view.
	if s == "" || s == "{}" {
		return m, nil
	}
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil, fmt.Errorf("artifact: decode metadata: %w", err)
	}
	return m, nil
}

func artifactUserID(ctx context.Context, tx *sql.Tx, handle string) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM user WHERE handle = ?`, handle).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, Errorf(ErrInvalidArgument, "unknown user %q", handle)
	}
	return id, err
}

const artifactID = `SELECT id FROM artifact WHERE slug = ?`

func lookupArtifactID(ctx context.Context, q db.Querier, slug string) (int64, error) {
	return scanArtifactID(q.QueryRowContext(ctx, artifactID, slug))
}

func scanArtifactID(row db.Scanner) (int64, error) {
	var id int64
	err := row.Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return id, err
}

func insertArtifactVersion(ctx context.Context, tx *sql.Tx, aid int64, number int, v *Version) (int64, error) {
	res, err := tx.ExecContext(ctx,
		`INSERT INTO version (artifact_id, number, label, created_by, created_at, size_bytes, staged)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		aid, number, v.Label, v.CreatedBy, db.Nanos(v.CreatedAt), v.SizeBytes, v.Staged)
	if err != nil {
		if db.Duplicate(err) {
			return 0, ErrVersionConflict
		}
		return 0, err
	}
	vid, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	fileStmt, err := tx.PrepareContext(ctx,
		`INSERT INTO version_file (version_id, path, blob_hash, size, content_type, uploaded_by) VALUES (?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return 0, err
	}
	defer fileStmt.Close()
	blobStmt, err := tx.PrepareContext(ctx, artifactUpsertBlob)
	if err != nil {
		return 0, err
	}
	defer blobStmt.Close()
	for i := range v.Files {
		f := &v.Files[i]
		if f.UploadedBy == "" {
			f.UploadedBy = v.CreatedBy
		}
		if _, err := fileStmt.ExecContext(ctx, vid, f.Path, f.Hash, f.Size, f.ContentType, f.UploadedBy); err != nil {
			if db.Duplicate(err) {
				return 0, Errorf(ErrInvalidArgument, "duplicate path %q", f.Path)
			}
			return 0, err
		}
		if _, err := blobStmt.ExecContext(ctx, f.Hash, f.Size, db.Nanos(v.CreatedAt)); err != nil {
			return 0, err
		}
	}
	return vid, nil
}

const artifactUpsertBlob = `INSERT INTO blob (hash, size, created_at) VALUES (?, ?, ?)
	ON CONFLICT (hash) DO UPDATE SET created_at = MAX(blob.created_at, excluded.created_at)`

// markArtifactActor records nothing for an unknown handle. Admin and
// scheduler match no user: 0010 renamed those that held them, and the
// artifact service passes no handle for the operator or the sweep anyway.
func markArtifactActor(ctx context.Context, tx *sql.Tx, aid int64, handle string, created bool, at time.Time) error {
	c, u := 0, 1
	if created {
		c, u = 1, 0
	}
	_, err := tx.ExecContext(ctx,
		`INSERT INTO artifact_actor (artifact_id, user_id, created, updated, last_at)
		 SELECT ?, id, ?, ?, ? FROM user WHERE handle = ?
		 ON CONFLICT (artifact_id, user_id) DO UPDATE SET
		   created = MAX(artifact_actor.created, excluded.created),
		   updated = MAX(artifact_actor.updated, excluded.updated),
		   last_at = MAX(artifact_actor.last_at, excluded.last_at)`,
		aid, c, u, db.Nanos(at), handle)
	return err
}

// artifactUsage takes FileChargeBytes and the owner's handle.
const artifactUsage = `SELECT COALESCE(SUM(v.size_bytes +
		? * (SELECT COUNT(*) FROM version_file f WHERE f.version_id = v.id)), 0) FROM version v
	JOIN artifact a ON a.id = v.artifact_id
	JOIN user u ON u.id = a.owner_id
	WHERE u.handle = ?`

// checkArtifactQuota runs inside the write transaction, which is immediate,
// so concurrent publishes are checked one after the other.
func checkArtifactQuota(ctx context.Context, tx *sql.Tx, owner string, v *Version, quota int64) error {
	if quota <= 0 {
		return nil
	}
	var used int64
	if err := tx.QueryRowContext(ctx, artifactUsage, FileChargeBytes, owner).Scan(&used); err != nil {
		return err
	}
	if used+v.SizeBytes+int64(len(v.Files))*FileChargeBytes > quota {
		return Errorf(ErrQuotaExceeded, "the new version would exceed the owner's quota")
	}
	return nil
}

// Create inserts a with its first version (setting v.ID, v.Number = 1 and
// each empty UploadedBy to v.CreatedBy), the blob rows and the owner's
// actor row. ErrSlugTaken also covers tombstones. ErrQuotaExceeded, with
// nothing written, when quota > 0 and usage plus v's would exceed it.
func (s *Store) Create(ctx context.Context, a *Artifact, v *Version, quota int64) (err error) {
	ctx, end := s.op(ctx, "ArtifactStore.Create")
	defer func() { end(err) }()
	meta, err := encodeArtifactMetadata(a.Metadata)
	if err != nil {
		return err
	}
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		ownerID, err := artifactUserID(ctx, tx, a.OwnerHandle)
		if err != nil {
			return err
		}
		if err := checkArtifactQuota(ctx, tx, a.OwnerHandle, v, quota); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx,
			`INSERT INTO artifact (slug, name, description, owner_id, visibility, metadata, review, locked,
			   stale_at, expires_at, unpublished_at, deleted_at, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			a.Slug, a.Name, a.Description, ownerID, string(a.Visibility), meta, a.Review, a.Locked,
			db.NullNanos(a.StaleAt), db.NullNanos(a.ExpiresAt), db.NullNanos(a.UnpublishedAt), db.NullNanos(a.DeletedAt),
			db.Nanos(a.CreatedAt), db.Nanos(a.UpdatedAt))
		if err != nil {
			if db.Duplicate(err) {
				return Errorf(ErrSlugTaken, "slug %q is already taken", a.Slug)
			}
			return err
		}
		aid, err := res.LastInsertId()
		if err != nil {
			return err
		}
		vid, err := insertArtifactVersion(ctx, tx, aid, 1, v)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE artifact SET published_version_id = ? WHERE id = ?`, vid, aid); err != nil {
			return err
		}
		if err := markArtifactActor(ctx, tx, aid, a.OwnerHandle, true, a.CreatedAt); err != nil {
			return err
		}
		v.ID, v.Number = vid, 1
		return nil
	})
	if err != nil {
		return artifactErr("create", err)
	}
	a.PublishedVersion, a.LatestVersion, a.SizeBytes = 1, 1, v.SizeBytes
	return nil
}

func artifactErr(op string, err error) error {
	if err == nil || CodeOf(err) != "" {
		return err
	}
	return fmt.Errorf("artifact: %s: %w", op, err)
}

const artifactGet = artifactSelect + ` WHERE a.slug = ?`

// Get returns tombstones too, or ErrNotFound.
func (s *Store) Get(ctx context.Context, slug string) (_ *Artifact, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.Get")
	defer func() { end(err) }()
	_, a, err := scanArtifact(s.stmt.get.QueryRowContext(ctx, slug))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, artifactErr("get", err)
	}
	return a, nil
}

// GetVersion returns the version with its Files. The message of
// ErrVersionNotFound says when the version was deleted.
func (s *Store) GetVersion(ctx context.Context, slug string, number int) (_ *Version, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.GetVersion")
	defer func() { end(err) }()
	aid, err := lookupArtifactID(ctx, s.db, slug)
	if err != nil {
		return nil, artifactErr("get version", err)
	}
	// One statement, so a version deleted meanwhile is either read whole
	// or not found, never found without its files.
	rows, err := s.db.QueryContext(ctx,
		`SELECT v.id, v.number, v.label, v.created_by, v.created_at, v.size_bytes, v.staged,
		        f.path, f.blob_hash, f.size, f.content_type, f.uploaded_by
		 FROM version v JOIN version_file f ON f.version_id = v.id
		 WHERE v.artifact_id = ? AND v.number = ? ORDER BY f.path`, aid, number)
	if err != nil {
		return nil, artifactErr("get version", err)
	}
	defer rows.Close()
	var v *Version
	for rows.Next() {
		var (
			row     Version
			created int64
			f       File
		)
		if err := rows.Scan(&row.ID, &row.Number, &row.Label, &row.CreatedBy, &created, &row.SizeBytes, &row.Staged,
			&f.Path, &f.Hash, &f.Size, &f.ContentType, &f.UploadedBy); err != nil {
			return nil, artifactErr("get version", err)
		}
		if v == nil {
			row.CreatedAt = db.Time(created)
			v = &row
		}
		v.Files = append(v.Files, f)
	}
	if err := rows.Err(); err != nil {
		return nil, artifactErr("get version", err)
	}
	if v != nil {
		return v, nil
	}
	var latest int
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(number), 0) FROM version WHERE artifact_id = ?`, aid).Scan(&latest); err != nil {
		return nil, artifactErr("get version", err)
	}
	if number >= 1 && number < latest {
		return nil, Errorf(ErrVersionNotFound, "version %d of %s was deleted", number, slug)
	}
	return nil, ErrVersionNotFound
}

const artifactFiles = `SELECT path, blob_hash, size, content_type, uploaded_by FROM version_file
	WHERE version_id = ? ORDER BY path`

func scanFile(row db.Scanner, f *File) error {
	return row.Scan(&f.Path, &f.Hash, &f.Size, &f.ContentType, &f.UploadedBy)
}

func (s *Store) files(ctx context.Context, versionID int64) ([]File, error) {
	rows, err := s.db.QueryContext(ctx, artifactFiles, versionID)
	return db.Collect(rows, err, db.Fill(scanFile))
}

// ListVersions returns newest first, without Files.
func (s *Store) ListVersions(ctx context.Context, slug string) (_ []Version, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.ListVersions")
	defer func() { end(err) }()
	aid, err := scanArtifactID(s.stmt.id.QueryRowContext(ctx, slug))
	if err != nil {
		return nil, artifactErr("list versions", err)
	}
	rows, err := s.stmt.versions.QueryContext(ctx, aid)
	out, err := db.Collect(rows, err, scanVersion)
	if err != nil {
		return nil, artifactErr("list versions", err)
	}
	return out, nil
}

const artifactVersions = `SELECT id, number, label, created_by, created_at, size_bytes, staged FROM version
	WHERE artifact_id = ? ORDER BY number DESC`

func listArtifactVersions(ctx context.Context, q db.Querier, aid int64) ([]Version, error) {
	rows, err := q.QueryContext(ctx, artifactVersions, aid)
	return db.Collect(rows, err, scanVersion)
}

func scanVersion(row db.Scanner) (Version, error) {
	var (
		v       Version
		created int64
	)
	err := row.Scan(&v.ID, &v.Number, &v.Label, &v.CreatedBy, &created, &v.SizeBytes, &v.Staged)
	v.CreatedAt = db.Time(created)
	return v, err
}

// DeleteVersions calls fn on the current row and its versions (newest
// first, without Files) and deletes the numbers fn returns, with their
// file rows, returning them. Blobs stay for the garbage collector. The
// published and latest version are never deleted (ErrInvalidArgument),
// and a number without a version is ErrVersionNotFound; nothing is
// written then, nor on an error from fn, which is returned as is.
func (s *Store) DeleteVersions(ctx context.Context, slug string,
	fn func(a *Artifact, vs []Version) ([]int, error)) (_ []int, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.DeleteVersions")
	defer func() { end(err) }()
	var deleted []int
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		aid, a, err := readArtifactTx(ctx, tx, slug)
		if err != nil {
			return err
		}
		vs, err := listArtifactVersions(ctx, tx, aid)
		if err != nil {
			return err
		}
		numbers, err := fn(a, vs)
		if err != nil {
			return err
		}
		for _, n := range numbers {
			// The latest keeps its number from being used again, and the
			// published one is what the page serves.
			if n == a.PublishedVersion || n == a.LatestVersion {
				return Errorf(ErrInvalidArgument, "version %d of %s is published or the latest, and is kept", n, slug)
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM version_file WHERE version_id =
				(SELECT id FROM version WHERE artifact_id = ? AND number = ?)`, aid, n); err != nil {
				return err
			}
			res, err := tx.ExecContext(ctx, `DELETE FROM version WHERE artifact_id = ? AND number = ?`, aid, n)
			if err != nil {
				return err
			}
			if gone, err := res.RowsAffected(); err != nil {
				return err
			} else if gone == 0 {
				return Errorf(ErrVersionNotFound, "%s has no version %d", slug, n)
			}
		}
		deleted = numbers
		return nil
	})
	if err != nil {
		return nil, artifactErr("delete versions", err)
	}
	return deleted, nil
}

func readArtifactTx(ctx context.Context, tx *sql.Tx, slug string) (int64, *Artifact, error) {
	aid, a, err := scanArtifact(tx.QueryRowContext(ctx, artifactSelect+` WHERE a.slug = ?`, slug))
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil, ErrNotFound
	}
	return aid, a, err
}

// AddVersion calls fn on the current row and, when it returns nil, inserts
// v (setting v.ID, v.Number = latest+1 and UploadedBy as Create does),
// publishes it unless v.Staged, writes what fn may change (name,
// description, visibility, metadata, lifecycle times, updated_at), records
// the blobs and marks v.CreatedBy an updater. Nothing is written on an
// error from fn (returned as is), on ErrVersionConflict when expected != 0
// is not the latest number, or on a quota failure as for Create.
func (s *Store) AddVersion(ctx context.Context, slug string, v *Version, expected int, quota int64,
	fn func(a *Artifact) error) (err error) {
	ctx, end := s.op(ctx, "ArtifactStore.AddVersion")
	defer func() { end(err) }()
	var number int
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		aid, a, err := readArtifactTx(ctx, tx, slug)
		if err != nil {
			return err
		}
		// fn cannot change the owner or the versions; take them first.
		latest, owner := a.LatestVersion, a.OwnerHandle
		if err := fn(a); err != nil {
			return err
		}
		if expected != 0 && latest != expected {
			return Errorf(ErrVersionConflict, "latest version is %d, expected %d", latest, expected)
		}
		if err := checkArtifactQuota(ctx, tx, owner, v, quota); err != nil {
			return err
		}
		meta, err := encodeArtifactMetadata(a.Metadata)
		if err != nil {
			return err
		}
		number = latest + 1
		vid, err := insertArtifactVersion(ctx, tx, aid, number, v)
		if err != nil {
			return err
		}
		publish := sql.NullInt64{Int64: vid, Valid: !v.Staged}
		_, err = tx.ExecContext(ctx,
			`UPDATE artifact SET name = ?, description = ?, visibility = ?, metadata = ?, review = ?, locked = ?,
			   stale_at = ?, expires_at = ?, unpublished_at = ?, deleted_at = ?, updated_at = ?,
			   published_version_id = COALESCE(?, published_version_id)
			 WHERE id = ?`,
			a.Name, a.Description, string(a.Visibility), meta, a.Review, a.Locked,
			db.NullNanos(a.StaleAt), db.NullNanos(a.ExpiresAt), db.NullNanos(a.UnpublishedAt), db.NullNanos(a.DeletedAt),
			db.Nanos(a.UpdatedAt), publish, aid)
		if err != nil {
			return err
		}
		if v.CreatedBy != "" {
			if err := markArtifactActor(ctx, tx, aid, v.CreatedBy, false, v.CreatedAt); err != nil {
				return err
			}
		}
		v.ID = vid
		return nil
	})
	if err != nil {
		return artifactErr("add version", err)
	}
	v.Number = number
	return nil
}

// Update calls fn on the current row and, when it returns nil, writes its
// mutable fields (including OwnerHandle and PublishedVersion), clears
// Staged on the published version and marks `by` an updater unless empty.
// Fields fn leaves alone keep concurrent changes. An error from fn writes
// nothing.
func (s *Store) Update(ctx context.Context, slug, by string, fn func(a *Artifact) error) (err error) {
	ctx, end := s.op(ctx, "ArtifactStore.Update")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		aid, a, err := readArtifactTx(ctx, tx, slug)
		if err != nil {
			return err
		}
		if err := fn(a); err != nil {
			return err
		}
		meta, err := encodeArtifactMetadata(a.Metadata)
		if err != nil {
			return err
		}
		ownerID, err := artifactUserID(ctx, tx, a.OwnerHandle)
		if err != nil {
			return err
		}
		var published sql.NullInt64
		if a.PublishedVersion != 0 {
			err := tx.QueryRowContext(ctx, `SELECT id FROM version WHERE artifact_id = ? AND number = ?`,
				aid, a.PublishedVersion).Scan(&published.Int64)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrVersionNotFound
			}
			if err != nil {
				return err
			}
			published.Valid = true
		}
		_, err = tx.ExecContext(ctx,
			`UPDATE artifact SET name = ?, description = ?, owner_id = ?, visibility = ?, metadata = ?, review = ?,
			   locked = ?, published_version_id = ?, stale_at = ?, expires_at = ?, unpublished_at = ?, deleted_at = ?,
			   updated_at = ?
			 WHERE id = ?`,
			a.Name, a.Description, ownerID, string(a.Visibility), meta, a.Review, a.Locked, published,
			db.NullNanos(a.StaleAt), db.NullNanos(a.ExpiresAt), db.NullNanos(a.UnpublishedAt), db.NullNanos(a.DeletedAt),
			db.Nanos(a.UpdatedAt), aid)
		if err != nil {
			return err
		}
		if published.Valid {
			if _, err := tx.ExecContext(ctx, `UPDATE version SET staged = 0 WHERE id = ? AND staged`, published.Int64); err != nil {
				return err
			}
		}
		if by != "" {
			return markArtifactActor(ctx, tx, aid, by, false, a.UpdatedAt)
		}
		return nil
	})
	return artifactErr("update", err)
}

// TransferOwned gives every artifact of from, soft-deleted ones included
// and tombstones not, to to, sets updated_at to at and marks `by` an
// updater unless empty. It returns the slugs moved, sorted.
// ErrInvalidArgument for an unknown handle, with nothing written.
func (s *Store) TransferOwned(ctx context.Context, from, to, by string, at time.Time) (_ []string, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.TransferOwned")
	defer func() { end(err) }()
	var moved []string
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		fromID, err := artifactUserID(ctx, tx, from)
		if err != nil {
			return err
		}
		toID, err := artifactUserID(ctx, tx, to)
		if err != nil {
			return err
		}
		type owned struct {
			id   int64
			slug string
		}
		rows, err := tx.QueryContext(ctx, `UPDATE artifact SET owner_id = ?, updated_at = ?
			WHERE owner_id = ? AND purged_at IS NULL RETURNING id, slug`, toID, db.Nanos(at), fromID)
		got, err := db.Collect(rows, err, func(row db.Scanner) (owned, error) {
			var o owned
			err := row.Scan(&o.id, &o.slug)
			return o, err
		})
		if err != nil {
			return err
		}
		for _, o := range got {
			moved = append(moved, o.slug)
			if by == "" {
				continue
			}
			if err := markArtifactActor(ctx, tx, o.id, by, false, at); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, artifactErr("transfer owned", err)
	}
	slices.Sort(moved)
	return moved, nil
}

const artifactInvolved = `SELECT EXISTS (SELECT 1 FROM artifact_actor aa
	JOIN artifact a ON a.id = aa.artifact_id
	JOIN user u ON u.id = aa.user_id
	WHERE a.slug = ? AND u.handle = ?)`

// Involved reports whether the handle created or updated the artifact
// (ListQuery.Mine); false for an unknown slug or handle.
func (s *Store) Involved(ctx context.Context, slug, handle string) (_ bool, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.Involved")
	defer func() { end(err) }()
	var ok bool
	err = s.stmt.involved.QueryRowContext(ctx, slug, handle).Scan(&ok)
	if err != nil {
		return false, artifactErr("involved", err)
	}
	return ok, nil
}

type artifactCursor struct {
	UpdatedAt int64 `json:"u"`
	ID        int64 `json:"i"`
}

func encodeArtifactCursor(c artifactCursor) string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeArtifactCursor(s string) (artifactCursor, error) {
	var c artifactCursor
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if err != nil || c.ID <= 0 {
		return c, Errorf(ErrInvalidArgument, "invalid cursor")
	}
	return c, nil
}

// List shows a viewer without All what it owns, created or updated, plus
// public and members artifacts that are neither unpublished nor deleted. It
// never lists tombstones.
func (s *Store) List(ctx context.Context, q ListQuery) (_ ListPage, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.List")
	defer func() { end(err) }()
	query, args, limit, err := listQuery(q)
	if err != nil {
		return ListPage{}, err
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return ListPage{}, artifactErr("list", err)
	}
	defer rows.Close()
	var (
		page ListPage
		ids  []int64
	)
	for rows.Next() {
		id, a, err := scanArtifact(rows)
		if err != nil {
			return ListPage{}, artifactErr("list", err)
		}
		ids = append(ids, id)
		page.Items = append(page.Items, *a)
	}
	if err := rows.Err(); err != nil {
		return ListPage{}, artifactErr("list", err)
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		last := page.Items[limit-1]
		page.NextCursor = encodeArtifactCursor(artifactCursor{UpdatedAt: db.Nanos(last.UpdatedAt), ID: ids[limit-1]})
	}
	return page, nil
}

// listQuery is List's statement, its arguments and the page's size; it asks for one row more.
func listQuery(q ListQuery) (query string, args []any, limit int, err error) {
	where := []string{"a.purged_at IS NULL"}
	involved := func(cond string) string {
		return `EXISTS (SELECT 1 FROM artifact_actor aa JOIN user au ON au.id = aa.user_id
			WHERE aa.artifact_id = a.id AND au.handle = ?` + cond + `)`
	}
	if !q.All {
		where = append(where, `((a.visibility IN ('public', 'members') AND a.unpublished_at IS NULL AND a.deleted_at IS NULL)
			OR u.handle = ? OR (a.visibility <> 'private' AND `+involved("")+`))`)
		args = append(args, q.Viewer, q.Viewer)
	}
	if err := q.Validate(); err != nil {
		return "", nil, 0, err
	}
	// IN, not EXISTS: the planner starts from the viewer's few artifacts, not from every one.
	mine := func(cond string) string {
		return `a.id IN (SELECT aa.artifact_id FROM artifact_actor aa JOIN user au ON au.id = aa.user_id
			WHERE au.handle = ?` + cond + `)`
	}
	switch q.Mine {
	case "":
	case "created":
		where = append(where, mine(" AND aa.created = 1"))
		args = append(args, q.Viewer)
	case "updated":
		where = append(where, mine(" AND aa.updated = 1"))
		args = append(args, q.Viewer)
	case "any":
		where = append(where, mine(""))
		args = append(args, q.Viewer)
	}
	if q.Owner != "" {
		where = append(where, "u.handle = ?")
		args = append(args, q.Owner)
	}
	if len(q.Slugs) > 0 {
		conds := make([]string, 0, len(q.Slugs))
		for _, p := range q.Slugs {
			if prefix, wild := strings.CutSuffix(p, "*"); wild {
				// substr rather than LIKE or GLOB: no character of the
				// pattern is ever read as a wildcard.
				conds = append(conds, "substr(a.slug, 1, ?) = ?")
				args = append(args, len(prefix), prefix)
				continue
			}
			conds = append(conds, "a.slug = ?")
			args = append(args, p)
		}
		where = append(where, "("+strings.Join(conds, " OR ")+")")
	}
	keys := make([]string, 0, len(q.Metadata))
	for k := range q.Metadata {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if err := ValidateMetadataKey(k); err != nil {
			return "", nil, 0, err
		}
		// Quoted so a dotted key such as kazari.spa is one member, not a
		// nested path. The key charset excludes quotes.
		where = append(where, `json_extract(a.metadata, '$."' || ? || '"') = ?`)
		args = append(args, k, q.Metadata[k])
	}
	switch q.Stale {
	case "", "include":
	case "exclude":
		where = append(where, "a.stale_at IS NULL")
	case "only":
		where = append(where, "a.stale_at IS NOT NULL")
	}
	switch q.Deleted {
	case "", "exclude":
		where = append(where, "a.deleted_at IS NULL")
	case "only":
		where = append(where, "a.deleted_at IS NOT NULL")
	}
	if q.Published {
		where = append(where, "a.unpublished_at IS NULL")
	}
	switch q.Visibility {
	case "":
	case Unpublished:
		where = append(where, "a.unpublished_at IS NOT NULL")
	default:
		where = append(where, "a.visibility = ? AND a.unpublished_at IS NULL")
		args = append(args, q.Visibility)
	}
	if q.Search != "" {
		// instr rather than LIKE: no character of the text is ever read as
		// a wildcard.
		where = append(where, "(instr(lower(a.slug), lower(?)) > 0 OR instr(lower(a.name), lower(?)) > 0)")
		args = append(args, q.Search, q.Search)
	}
	if q.Cursor != "" {
		c, err := decodeArtifactCursor(q.Cursor)
		if err != nil {
			return "", nil, 0, err
		}
		where = append(where, "(a.updated_at < ? OR (a.updated_at = ? AND a.id < ?))")
		args = append(args, c.UpdatedAt, c.UpdatedAt, c.ID)
	}
	limit = q.Limit
	if limit <= 0 {
		limit = artifactListDefault
	}
	limit = min(limit, artifactListMax)
	args = append(args, limit+1)

	// artifact_updated gives the newest first with no sort, which is the plan while most rows
	// pass: a page is the first few it reads. A filter that few rows pass would read every row
	// through it, a row at a time; the "+" keeps the planner off it, to read the table once and sort.
	order := "a.updated_at"
	if q.Search != "" || len(q.Metadata) > 0 || len(q.Slugs) > 0 {
		order = "+a.updated_at"
	}
	query = artifactSelect + " WHERE " + strings.Join(where, " AND ") +
		" ORDER BY " + order + " DESC, a.id DESC LIMIT ?"
	return query, args, limit, nil
}

// artifactResolveSelect takes what goes in the latest number's place: every
// page view resolves the published version, which needs no latest number.
const artifactResolveSelect = `SELECT a.id, a.slug, COALESCE(v.id, 0), COALESCE(v.number, 0), COALESCE(v.staged, 0),
	%s,
	CASE a.visibility WHEN 'private' THEN 'private:' || (SELECT ou.handle FROM user ou WHERE ou.id = a.owner_id)
		ELSE a.visibility END,
	a.metadata, a.review, a.unpublished_at, a.deleted_at, a.purged_at,
	COALESCE((SELECT hf.blob_hash FROM version_file hf WHERE hf.version_id = v.id AND hf.path = '` + headers.File + `'), '')`

var (
	artifactResolvePublished = fmt.Sprintf(artifactResolveSelect, "0") + `
		FROM artifact a LEFT JOIN version v ON v.id = a.published_version_id
		WHERE a.slug = ?`
	artifactResolveVersion = fmt.Sprintf(artifactResolveSelect,
		"COALESCE((SELECT MAX(lv.number) FROM version lv WHERE lv.artifact_id = a.id), 0)") + `
		FROM artifact a LEFT JOIN version v ON v.artifact_id = a.id AND v.number = ?
		WHERE a.slug = ?`
)

func scanArtifactPublished(row db.Scanner) (*Published, error) {
	// One value holds what Scan fills, so a page view allocates it once and
	// not once per column.
	var r struct {
		p                  Published
		vis, meta          string
		unpub, del, purged sql.NullInt64
	}
	p := &r.p
	if err := row.Scan(&p.ArtifactID, &p.Slug, &p.VersionID, &p.VersionNumber, &p.Staged, &p.LatestVersion,
		&r.vis, &r.meta, &p.Review, &r.unpub, &r.del, &r.purged, &p.HeadersHash); err != nil {
		return nil, err
	}
	var err error
	if p.Metadata, err = decodeArtifactMetadata(r.meta); err != nil {
		return nil, err
	}
	// A private page's owner rides in its visibility, so other pages read no
	// further column: a column costs every page view an allocation.
	vis, owner, _ := strings.Cut(r.vis, ":")
	p.Visibility, p.Owner = Visibility(vis), owner
	p.UnpublishedAt = db.PtrTime(r.unpub)
	p.DeletedAt = db.PtrTime(r.del)
	p.PurgedAt = db.PtrTime(r.purged)
	return p, nil
}

// ResolvePublished includes the lifecycle times (to choose between 404
// and 410) and HeadersHash, and leaves LatestVersion 0. ErrNotFound only
// when no row exists.
func (s *Store) ResolvePublished(ctx context.Context, slug string) (_ *Published, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.ResolvePublished")
	defer func() { end(err) }()
	p, err := scanArtifactPublished(s.stmt.resolvePublished.QueryRowContext(ctx, slug))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, artifactErr("resolve", err)
	}
	return p, nil
}

// ResolveVersion is ResolvePublished for one version, with LatestVersion
// set; a number below the latest without a version has VersionDeleted set.
// ErrVersionNotFound for any other missing number. A tombstone resolves with
// VersionID 0 and PurgedAt set, so the caller can answer 410.
func (s *Store) ResolveVersion(ctx context.Context, slug string, number int) (_ *Published, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.ResolveVersion")
	defer func() { end(err) }()
	p, err := scanArtifactPublished(s.stmt.resolveVersion.QueryRowContext(ctx, number, slug))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, artifactErr("resolve version", err)
	}
	if p.VersionID == 0 && p.PurgedAt == nil {
		// Only the latest is never deleted, so a lower number without a row
		// was deleted.
		if number < 1 || number >= p.LatestVersion {
			return nil, ErrVersionNotFound
		}
		p.VersionDeleted = true
	}
	return p, nil
}

func (s *Store) Files(ctx context.Context, versionID int64) (_ []File, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.Files")
	defer func() { end(err) }()
	files, err := s.files(ctx, versionID)
	if err != nil {
		return nil, artifactErr("files", err)
	}
	return files, nil
}

const artifactFile = `SELECT path, blob_hash, size, content_type, uploaded_by FROM version_file
	WHERE version_id = ? AND path = ?`

// File matches path exactly, else ErrNotFound.
func (s *Store) File(ctx context.Context, versionID int64, path string) (_ *File, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.File")
	defer func() { end(err) }()
	var f File
	err = scanFile(s.stmt.file.QueryRowContext(ctx, versionID, path), &f)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, artifactErr("file", err)
	}
	return &f, nil
}

const artifactFileOrigin = `
	SELECT cur.uploaded_by, COALESCE(u.role = 'admin', 1), u.disabled_at IS NOT NULL, owner.handle, a.locked
	FROM version_file cur
	JOIN version cv ON cv.id = cur.version_id
	JOIN artifact a ON a.id = cv.artifact_id
	JOIN user owner ON owner.id = a.owner_id
	LEFT JOIN user u ON u.handle = cur.uploaded_by
	WHERE cur.version_id = ? AND cur.path = ?`

// FileOrigin returns the file's UploadedBy, or ErrNotFound.
func (s *Store) FileOrigin(ctx context.Context, versionID int64, path string) (_ *FileOrigin, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.FileOrigin")
	defer func() { end(err) }()
	var o FileOrigin
	err = s.stmt.fileOrigin.QueryRowContext(ctx, versionID, path).Scan(&o.Author, &o.Admin, &o.Disabled, &o.Owner, &o.Locked)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, artifactErr("file origin", err)
	}
	return &o, nil
}

// Usage sums every version of the handle's artifacts: size plus
// FileChargeBytes per file.
func (s *Store) Usage(ctx context.Context, ownerHandle string) (_ int64, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.Usage")
	defer func() { end(err) }()
	var n int64
	err = s.db.QueryRowContext(ctx, artifactUsage, FileChargeBytes, ownerHandle).Scan(&n)
	if err != nil {
		return 0, artifactErr("usage", err)
	}
	return n, nil
}

func (s *Store) listWhere(ctx context.Context, op, cond, order string, arg any) ([]Artifact, error) {
	rows, err := s.db.QueryContext(ctx, artifactSelect+" WHERE "+cond+" ORDER BY "+order+", a.id", arg)
	out, err := db.Collect(rows, err, func(row db.Scanner) (Artifact, error) {
		_, a, err := scanArtifact(row)
		if err != nil {
			return Artifact{}, err
		}
		return *a, nil
	})
	return out, artifactErr(op, err)
}

// ListExpired, ListRetentionDue and ListTombstonesDue are the sweep's
// queries, oldest first; each excludes later states. ListExpired: expires_at
// <= now, not deleted.
func (s *Store) ListExpired(ctx context.Context, now time.Time) (_ []Artifact, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.ListExpired")
	defer func() { end(err) }()
	return s.listWhere(ctx, "list expired",
		"a.expires_at <= ? AND a.deleted_at IS NULL AND a.purged_at IS NULL", "a.expires_at", db.Nanos(now))
}

// ListKeepVersions returns live artifacts whose metadata sets MetaKeepVersions.
func (s *Store) ListKeepVersions(ctx context.Context) (_ []Artifact, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.ListKeepVersions")
	defer func() { end(err) }()
	return s.listWhere(ctx, "list keep versions",
		"json_extract(a.metadata, '$.\"' || ? || '\"') IS NOT NULL AND a.deleted_at IS NULL AND a.purged_at IS NULL",
		"a.id", MetaKeepVersions)
}

// ListRetentionDue: deleted_at <= before, not purged.
func (s *Store) ListRetentionDue(ctx context.Context, before time.Time) (_ []Artifact, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.ListRetentionDue")
	defer func() { end(err) }()
	return s.listWhere(ctx, "list retention due",
		"a.deleted_at <= ? AND a.purged_at IS NULL", "a.deleted_at", db.Nanos(before))
}

// ListTombstonesDue: purged_at <= before.
func (s *Store) ListTombstonesDue(ctx context.Context, before time.Time) (_ []Artifact, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.ListTombstonesDue")
	defer func() { end(err) }()
	return s.listWhere(ctx, "list tombstones due", "a.purged_at <= ?", "a.purged_at", db.Nanos(before))
}

// Purge calls fn, when not nil, on the current row and, when it returns
// nil, deletes every version and file row, clears the published pointer
// and sets purged_at; the row stays as a tombstone. An error from fn
// writes nothing and is returned as is. Purge also sets deleted_at if
// unset, so a hard delete leaves the same tombstone as the sweep. Purging
// again keeps the original purged_at.
func (s *Store) Purge(ctx context.Context, slug string, at time.Time, fn func(a *Artifact) error) (err error) {
	ctx, end := s.op(ctx, "ArtifactStore.Purge")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		aid, a, err := readArtifactTx(ctx, tx, slug)
		if err != nil {
			return err
		}
		if fn != nil {
			if err := fn(a); err != nil {
				return err
			}
		}
		ts := db.Nanos(at)
		if _, err := tx.ExecContext(ctx,
			`UPDATE artifact SET published_version_id = NULL,
			   purged_at = COALESCE(purged_at, ?), deleted_at = COALESCE(deleted_at, ?)
			 WHERE id = ?`, ts, ts, aid); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM version_file WHERE version_id IN (SELECT id FROM version WHERE artifact_id = ?)`, aid); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM version WHERE artifact_id = ?`, aid); err != nil {
			return err
		}
		for _, table := range []string{"view_day", "view_path_day", "view_reader", "view_link_day", "view_version_day", "view_referrer_day", "view_sketch_day", "view_link_sketch_day", "thread", "review_seen", "review_guest"} {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE artifact_id = ?`, aid); err != nil {
				return err
			}
		}
		return nil
	})
	return artifactErr("purge", err)
}

// DeleteTombstone returns ErrInvalidArgument unless the artifact is purged.
func (s *Store) DeleteTombstone(ctx context.Context, slug string) (err error) {
	ctx, end := s.op(ctx, "ArtifactStore.DeleteTombstone")
	defer func() { end(err) }()
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		var purged sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT purged_at FROM artifact WHERE slug = ?`, slug).Scan(&purged)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if !purged.Valid {
			return Errorf(ErrInvalidArgument, "artifact %q is not a tombstone", slug)
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM artifact WHERE slug = ?`, slug)
		return err
	})
	return artifactErr("delete tombstone", err)
}

// RecordBlobs refreshes created_at so a re-put blob survives the garbage
// collector's grace window. It only moves created_at forward.
func (s *Store) RecordBlobs(ctx context.Context, blobs []StoredBlob, at time.Time) (err error) {
	ctx, end := s.op(ctx, "ArtifactStore.RecordBlobs")
	defer func() { end(err) }()
	if len(blobs) == 0 {
		return nil
	}
	err = db.InTx(ctx, s.db, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, artifactUpsertBlob)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, b := range blobs {
			if _, err := stmt.ExecContext(ctx, b.Hash, b.Size, db.Nanos(at)); err != nil {
				return err
			}
		}
		return nil
	})
	return artifactErr("record blobs", err)
}

// BlobCursor is a blob's place in the collector's order, oldest first. The zero
// value is before every blob.
type BlobCursor struct {
	created int64
	hash    string
}

// unreferencedBlobs takes the cutoff, the cursor's created_at and hash, and the
// limit. blob_created serves it: each entry ends with the hash, the primary key,
// so the cursor is one seek and the order is the index's.
const unreferencedBlobs = `SELECT b.hash, b.created_at FROM blob b
	WHERE b.created_at < ? AND (b.created_at, b.hash) > (?, ?)
	  AND NOT EXISTS (SELECT 1 FROM version_file f WHERE f.blob_hash = b.hash)
	ORDER BY b.created_at, b.hash LIMIT ?`

// UnreferencedBlobs returns up to limit unreferenced hashes created before the
// given time, the oldest past the cursor first, and the cursor of the last of
// them: the one given when there are none.
func (s *Store) UnreferencedBlobs(ctx context.Context, before time.Time, after BlobCursor, limit int) (_ []string, last BlobCursor, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.UnreferencedBlobs")
	defer func() { end(err) }()
	if limit <= 0 {
		return nil, after, nil
	}
	created := after.created
	if after == (BlobCursor{}) {
		created = math.MinInt64
	}
	rows, err := s.db.QueryContext(ctx, unreferencedBlobs, db.Nanos(before), created, after.hash, limit)
	if err != nil {
		return nil, after, artifactErr("unreferenced blobs", err)
	}
	defer rows.Close()
	var out []string
	last = after
	for rows.Next() {
		if err := rows.Scan(&last.hash, &last.created); err != nil {
			return nil, after, artifactErr("unreferenced blobs", err)
		}
		out = append(out, last.hash)
	}
	if err := rows.Err(); err != nil {
		return nil, after, artifactErr("unreferenced blobs", err)
	}
	return out, last, nil
}

// StillUnreferenced returns the hashes among those given that are still unreferenced
// and created before the given time.
func (s *Store) StillUnreferenced(ctx context.Context, hashes []string, before time.Time) (_ []string, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.StillUnreferenced")
	defer func() { end(err) }()
	if len(hashes) == 0 {
		return nil, nil
	}
	list, err := json.Marshal(hashes)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT b.hash FROM blob b
		WHERE b.hash IN (SELECT value FROM json_each(?)) AND b.created_at < ?
		  AND NOT EXISTS (SELECT 1 FROM version_file f WHERE f.blob_hash = b.hash)`, string(list), db.Nanos(before))
	out, err := db.Collect(rows, err, db.Scalar[string])
	return out, artifactErr("still unreferenced blobs", err)
}

func (s *Store) BlobReferenced(ctx context.Context, hash string) (_ bool, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.BlobReferenced")
	defer func() { end(err) }()
	var referenced bool
	err = s.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM version_file WHERE blob_hash = ?)`, hash).Scan(&referenced)
	if err != nil {
		return false, artifactErr("blob referenced", err)
	}
	return referenced, nil
}

// ReferencedBlobs returns the hash of every blob a version refers to, in order. It
// takes a database of its own, such as a backup's opened with db.OpenReadOnly,
// and prepares nothing, so it reads the schema of older releases too.
func ReferencedBlobs(ctx context.Context, d *db.DB) ([]string, error) {
	rows, err := d.QueryContext(ctx, `SELECT DISTINCT blob_hash FROM version_file ORDER BY blob_hash`)
	out, err := db.Collect(rows, err, db.Scalar[string])
	return out, artifactErr("referenced blobs", err)
}

// KnownBlobs returns which hashes have a row, referenced or not.
func (s *Store) KnownBlobs(ctx context.Context, hashes []string) (_ map[string]bool, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.KnownBlobs")
	defer func() { end(err) }()
	known := map[string]bool{}
	if len(hashes) == 0 {
		return known, nil
	}
	list, err := json.Marshal(hashes)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT hash FROM blob WHERE hash IN (SELECT value FROM json_each(?))`, string(list))
	found, err := db.Collect(rows, err, func(row db.Scanner) (string, error) {
		var h string
		err := row.Scan(&h)
		return h, err
	})
	if err != nil {
		return nil, artifactErr("known blobs", err)
	}
	for _, h := range found {
		known[h] = true
	}
	return known, nil
}

func (s *Store) DeleteBlob(ctx context.Context, hash string) (err error) {
	ctx, end := s.op(ctx, "ArtifactStore.DeleteBlob")
	defer func() { end(err) }()
	_, err = s.db.ExecContext(ctx, `DELETE FROM blob WHERE hash = ?`, hash)
	return artifactErr("delete blob", err)
}

// DeleteBlobs deletes the unreferenced rows among hashes created before
// the given time, and returns how many.
func (s *Store) DeleteBlobs(ctx context.Context, hashes []string, before time.Time) (_ int, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.DeleteBlobs")
	defer func() { end(err) }()
	if len(hashes) == 0 {
		return 0, nil
	}
	list, err := json.Marshal(hashes)
	if err != nil {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM blob WHERE hash IN (SELECT value FROM json_each(?))
		   AND created_at < ?
		   AND NOT EXISTS (SELECT 1 FROM version_file f WHERE f.blob_hash = blob.hash)`,
		string(list), db.Nanos(before))
	if err != nil {
		return 0, artifactErr("delete blobs", err)
	}
	n, err := res.RowsAffected()
	return int(n), artifactErr("delete blobs", err)
}

// artifactStatus applies the lifecycle's precedence, so each artifact has
// exactly one status.
const artifactStatus = `CASE
	WHEN purged_at IS NOT NULL THEN 'purged'
	WHEN deleted_at IS NOT NULL THEN 'deleted'
	WHEN unpublished_at IS NOT NULL THEN 'unpublished'
	WHEN stale_at IS NOT NULL THEN 'stale'
	ELSE 'published'
END`

// OwnerUsage returns, for each of the handles that owns a non-tombstone artifact, the
// count and Usage, ordered by handle. Its cost is that of the artifacts those people
// own, not of the instance.
func (s *Store) OwnerUsage(ctx context.Context, handles []string) (_ []OwnerUsage, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.OwnerUsage")
	defer func() { end(err) }()
	if len(handles) == 0 {
		return nil, nil
	}
	list, err := json.Marshal(handles)
	if err != nil {
		return nil, err
	}
	// CROSS JOIN fixes the order: the people asked for, then what each owns.
	rows, err := s.db.QueryContext(ctx, `SELECT u.handle, COUNT(*), COALESCE(SUM(
			(SELECT COALESCE(SUM(v.size_bytes + ?1 * (SELECT COUNT(*) FROM version_file f WHERE f.version_id = v.id)), 0)
			 FROM version v WHERE v.artifact_id = a.id)), 0)
		FROM user u CROSS JOIN artifact a ON a.owner_id = u.id
		WHERE u.handle IN (SELECT value FROM json_each(?2)) AND a.purged_at IS NULL
		GROUP BY u.id ORDER BY u.handle`, FileChargeBytes, string(list))
	out, err := db.Collect(rows, err, func(row db.Scanner) (OwnerUsage, error) {
		var o OwnerUsage
		err := row.Scan(&o.Handle, &o.Artifacts, &o.Bytes)
		return o, err
	})
	return out, artifactErr("owner usage", err)
}

// CountArtifacts counts tombstones too.
func (s *Store) CountArtifacts(ctx context.Context) (_ []StatusCount, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.CountArtifacts")
	defer func() { end(err) }()
	rows, err := s.db.QueryContext(ctx, `SELECT `+artifactStatus+`, visibility, COUNT(*) FROM artifact GROUP BY 1, 2`)
	out, err := db.Collect(rows, err, func(row db.Scanner) (StatusCount, error) {
		var c StatusCount
		err := row.Scan(&c.Status, &c.Visibility, &c.Count)
		return c, err
	})
	return out, artifactErr("count", err)
}

func (s *Store) VersionTotals(ctx context.Context) (_ Totals, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.VersionTotals")
	defer func() { end(err) }()
	return s.totals(ctx, `SELECT COUNT(*), COALESCE(SUM(size_bytes), 0) FROM version`)
}

// ChargedBytes is what every owner's Usage adds up to: a tombstone has no version left.
func (s *Store) ChargedBytes(ctx context.Context) (_ int64, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.ChargedBytes")
	defer func() { end(err) }()
	var n int64
	err = s.db.QueryRowContext(ctx, `SELECT (SELECT COALESCE(SUM(size_bytes), 0) FROM version)
		+ ? * (SELECT COUNT(*) FROM version_file)`, FileChargeBytes).Scan(&n)
	return n, artifactErr("charged bytes", err)
}

func (s *Store) BlobTotals(ctx context.Context) (_ Totals, err error) {
	ctx, end := s.op(ctx, "ArtifactStore.BlobTotals")
	defer func() { end(err) }()
	return s.totals(ctx, `SELECT COUNT(*), COALESCE(SUM(size), 0) FROM blob`)
}

func (s *Store) totals(ctx context.Context, query string) (Totals, error) {
	var t Totals
	if err := s.db.QueryRowContext(ctx, query).Scan(&t.Count, &t.Bytes); err != nil {
		return Totals{}, artifactErr("totals", err)
	}
	return t, nil
}

// Statuses are in the order the lifecycle checks them: a soft-deleted stale
// artifact counts as deleted.
const (
	StatusPurged      = "purged"
	StatusDeleted     = "deleted"
	StatusUnpublished = "unpublished"
	StatusStale       = "stale"
	StatusPublished   = "published"
)

var Statuses = []string{StatusPurged, StatusDeleted, StatusUnpublished, StatusStale, StatusPublished}

type StatusCount struct {
	Status     string
	Visibility Visibility
	Count      int64
}

// OwnerUsage counts non-tombstone artifacts and the bytes charged to quota.
type OwnerUsage struct {
	Handle    string
	Artifacts int64
	Bytes     int64
}

type StoredBlob struct {
	Hash string
	Size int64
}

type Totals struct {
	Count int64
	Bytes int64
}
