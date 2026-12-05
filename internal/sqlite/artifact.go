package sqlite

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ncruces/go-sqlite3"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/headers"
)

// ArtifactStore implements artifact.Store.
type ArtifactStore struct {
	db *DB
}

var _ artifact.Store = (*ArtifactStore)(nil)

// NewArtifactStore returns an artifact.Store backed by db.
func NewArtifactStore(db *DB) *ArtifactStore {
	return &ArtifactStore{db: db}
}

// Documented on artifact.ListQuery.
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
	a.metadata, a.review, a.stale_at, a.expires_at, a.unpublished_at, a.deleted_at, a.purged_at,
	a.created_at, a.updated_at
FROM artifact a JOIN user u ON u.id = a.owner_id`

func scanArtifact(row rowScanner) (int64, *artifact.Artifact, error) {
	var (
		id                                int64
		a                                 artifact.Artifact
		vis, meta                         string
		stale, expires, unpub, del, purge sql.NullInt64
		created, updated                  int64
	)
	err := row.Scan(&id, &a.Slug, &a.Name, &a.Description, &a.OwnerHandle, &vis,
		&a.PublishedVersion, &a.LatestVersion, &a.VersionCount, &a.SizeBytes,
		&meta, &a.Review, &stale, &expires, &unpub, &del, &purge, &created, &updated)
	if err != nil {
		return 0, nil, err
	}
	a.Visibility = artifact.Visibility(vis)
	if a.Metadata, err = decodeArtifactMetadata(meta); err != nil {
		return 0, nil, err
	}
	a.StaleAt = ptrTime(stale)
	a.ExpiresAt = ptrTime(expires)
	a.UnpublishedAt = ptrTime(unpub)
	a.DeletedAt = ptrTime(del)
	a.PurgedAt = ptrTime(purge)
	a.CreatedAt = fromNanos(created)
	a.UpdatedAt = fromNanos(updated)
	return id, &a, nil
}

func encodeArtifactMetadata(m map[string]string) (string, error) {
	if len(m) == 0 {
		return "{}", nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "", fmt.Errorf("sqlite: encode metadata: %w", err)
	}
	return string(b), nil
}

// decodeArtifactMetadata always returns a non-nil map.
func decodeArtifactMetadata(s string) (map[string]string, error) {
	m := map[string]string{}
	if s == "" {
		return m, nil
	}
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil, fmt.Errorf("sqlite: decode metadata: %w", err)
	}
	return m, nil
}

func artifactIsUnique(err error) bool {
	return errors.Is(err, sqlite3.CONSTRAINT_UNIQUE) || errors.Is(err, sqlite3.CONSTRAINT_PRIMARYKEY)
}

func artifactUserID(ctx context.Context, tx *sql.Tx, handle string) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM user WHERE handle = ?`, handle).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, artifact.Errorf(artifact.ErrInvalidArgument, "unknown user %q", handle)
	}
	return id, err
}

func lookupArtifactID(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, slug string) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx, `SELECT id FROM artifact WHERE slug = ?`, slug).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, artifact.ErrNotFound
	}
	return id, err
}

func insertArtifactVersion(ctx context.Context, tx *sql.Tx, aid int64, number int, v *artifact.Version) (int64, error) {
	res, err := tx.ExecContext(ctx,
		`INSERT INTO version (artifact_id, number, label, created_by, created_at, size_bytes, staged)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		aid, number, v.Label, v.CreatedBy, toNanos(v.CreatedAt), v.SizeBytes, v.Staged)
	if err != nil {
		if artifactIsUnique(err) {
			return 0, artifact.ErrVersionConflict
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
			if artifactIsUnique(err) {
				return 0, artifact.Errorf(artifact.ErrInvalidArgument, "duplicate path %q", f.Path)
			}
			return 0, err
		}
		if _, err := blobStmt.ExecContext(ctx, f.Hash, f.Size, toNanos(v.CreatedAt)); err != nil {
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
		aid, c, u, toNanos(at), handle)
	return err
}

// artifactUsage takes artifact.FileChargeBytes and the owner's handle.
const artifactUsage = `SELECT COALESCE(SUM(v.size_bytes +
		? * (SELECT COUNT(*) FROM version_file f WHERE f.version_id = v.id)), 0) FROM version v
	JOIN artifact a ON a.id = v.artifact_id
	JOIN user u ON u.id = a.owner_id
	WHERE u.handle = ?`

// checkArtifactQuota runs inside the write transaction, which is immediate,
// so concurrent publishes are checked one after the other.
func checkArtifactQuota(ctx context.Context, tx *sql.Tx, owner string, v *artifact.Version, quota int64) error {
	if quota <= 0 {
		return nil
	}
	var used int64
	if err := tx.QueryRowContext(ctx, artifactUsage, artifact.FileChargeBytes, owner).Scan(&used); err != nil {
		return err
	}
	if used+v.SizeBytes+int64(len(v.Files))*artifact.FileChargeBytes > quota {
		return artifact.Errorf(artifact.ErrQuotaExceeded, "the new version would exceed the owner's quota")
	}
	return nil
}

func (s *ArtifactStore) Create(ctx context.Context, a *artifact.Artifact, v *artifact.Version, quota int64) (err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.Create")
	defer func() { end(err) }()
	meta, err := encodeArtifactMetadata(a.Metadata)
	if err != nil {
		return err
	}
	err = inTx(ctx, s.db, func(tx *sql.Tx) error {
		ownerID, err := artifactUserID(ctx, tx, a.OwnerHandle)
		if err != nil {
			return err
		}
		if err := checkArtifactQuota(ctx, tx, a.OwnerHandle, v, quota); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx,
			`INSERT INTO artifact (slug, name, description, owner_id, visibility, metadata, review,
			   stale_at, expires_at, unpublished_at, deleted_at, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			a.Slug, a.Name, a.Description, ownerID, string(a.Visibility), meta, a.Review,
			nullNanos(a.StaleAt), nullNanos(a.ExpiresAt), nullNanos(a.UnpublishedAt), nullNanos(a.DeletedAt),
			toNanos(a.CreatedAt), toNanos(a.UpdatedAt))
		if err != nil {
			if artifactIsUnique(err) {
				return artifact.Errorf(artifact.ErrSlugTaken, "slug %q is already taken", a.Slug)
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
	if err == nil || artifact.CodeOf(err) != "" {
		return err
	}
	return fmt.Errorf("sqlite: artifact %s: %w", op, err)
}

func (s *ArtifactStore) Get(ctx context.Context, slug string) (_ *artifact.Artifact, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.Get")
	defer func() { end(err) }()
	_, a, err := scanArtifact(s.db.QueryRowContext(ctx, artifactSelect+` WHERE a.slug = ?`, slug))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, artifact.ErrNotFound
	}
	if err != nil {
		return nil, artifactErr("get", err)
	}
	return a, nil
}

func (s *ArtifactStore) GetVersion(ctx context.Context, slug string, number int) (_ *artifact.Version, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.GetVersion")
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
	var v *artifact.Version
	for rows.Next() {
		var (
			row     artifact.Version
			created int64
			f       artifact.File
		)
		if err := rows.Scan(&row.ID, &row.Number, &row.Label, &row.CreatedBy, &created, &row.SizeBytes, &row.Staged,
			&f.Path, &f.Hash, &f.Size, &f.ContentType, &f.UploadedBy); err != nil {
			return nil, artifactErr("get version", err)
		}
		if v == nil {
			row.CreatedAt = fromNanos(created)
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
		return nil, artifact.Errorf(artifact.ErrVersionNotFound, "version %d of %s was deleted", number, slug)
	}
	return nil, artifact.ErrVersionNotFound
}

const artifactFiles = `SELECT path, blob_hash, size, content_type, uploaded_by FROM version_file
	WHERE version_id = ? ORDER BY path`

func scanFile(row rowScanner, f *artifact.File) error {
	return row.Scan(&f.Path, &f.Hash, &f.Size, &f.ContentType, &f.UploadedBy)
}

func (s *ArtifactStore) files(ctx context.Context, versionID int64) ([]artifact.File, error) {
	rows, err := s.db.QueryContext(ctx, artifactFiles, versionID)
	return collect(rows, err, fill(scanFile))
}

func (s *ArtifactStore) ListVersions(ctx context.Context, slug string) (_ []artifact.Version, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.ListVersions")
	defer func() { end(err) }()
	aid, err := lookupArtifactID(ctx, s.db, slug)
	if err != nil {
		return nil, artifactErr("list versions", err)
	}
	out, err := listArtifactVersions(ctx, s.db, aid)
	if err != nil {
		return nil, artifactErr("list versions", err)
	}
	return out, nil
}

func listArtifactVersions(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, aid int64) ([]artifact.Version, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, number, label, created_by, created_at, size_bytes, staged FROM version
		 WHERE artifact_id = ? ORDER BY number DESC`, aid)
	return collect(rows, err, func(row rowScanner) (artifact.Version, error) {
		var (
			v       artifact.Version
			created int64
		)
		err := row.Scan(&v.ID, &v.Number, &v.Label, &v.CreatedBy, &created, &v.SizeBytes, &v.Staged)
		v.CreatedAt = fromNanos(created)
		return v, err
	})
}

func (s *ArtifactStore) DeleteVersions(ctx context.Context, slug string,
	fn func(a *artifact.Artifact, vs []artifact.Version) ([]int, error)) (_ []int, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.DeleteVersions")
	defer func() { end(err) }()
	var deleted []int
	err = inTx(ctx, s.db, func(tx *sql.Tx) error {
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
				return artifact.Errorf(artifact.ErrInvalidArgument, "version %d of %s is published or the latest, and is kept", n, slug)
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
				return artifact.Errorf(artifact.ErrVersionNotFound, "%s has no version %d", slug, n)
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

func readArtifactTx(ctx context.Context, tx *sql.Tx, slug string) (int64, *artifact.Artifact, error) {
	aid, a, err := scanArtifact(tx.QueryRowContext(ctx, artifactSelect+` WHERE a.slug = ?`, slug))
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil, artifact.ErrNotFound
	}
	return aid, a, err
}

func (s *ArtifactStore) AddVersion(ctx context.Context, slug string, v *artifact.Version, expected int, quota int64,
	fn func(a *artifact.Artifact) error) (err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.AddVersion")
	defer func() { end(err) }()
	var number int
	err = inTx(ctx, s.db, func(tx *sql.Tx) error {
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
			return artifact.Errorf(artifact.ErrVersionConflict, "latest version is %d, expected %d", latest, expected)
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
			`UPDATE artifact SET name = ?, description = ?, visibility = ?, metadata = ?, review = ?,
			   stale_at = ?, expires_at = ?, unpublished_at = ?, deleted_at = ?, updated_at = ?,
			   published_version_id = COALESCE(?, published_version_id)
			 WHERE id = ?`,
			a.Name, a.Description, string(a.Visibility), meta, a.Review,
			nullNanos(a.StaleAt), nullNanos(a.ExpiresAt), nullNanos(a.UnpublishedAt), nullNanos(a.DeletedAt),
			toNanos(a.UpdatedAt), publish, aid)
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

func (s *ArtifactStore) Update(ctx context.Context, slug, by string, fn func(a *artifact.Artifact) error) (err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.Update")
	defer func() { end(err) }()
	err = inTx(ctx, s.db, func(tx *sql.Tx) error {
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
				return artifact.ErrVersionNotFound
			}
			if err != nil {
				return err
			}
			published.Valid = true
		}
		_, err = tx.ExecContext(ctx,
			`UPDATE artifact SET name = ?, description = ?, owner_id = ?, visibility = ?, metadata = ?, review = ?,
			   published_version_id = ?, stale_at = ?, expires_at = ?, unpublished_at = ?, deleted_at = ?,
			   updated_at = ?
			 WHERE id = ?`,
			a.Name, a.Description, ownerID, string(a.Visibility), meta, a.Review, published,
			nullNanos(a.StaleAt), nullNanos(a.ExpiresAt), nullNanos(a.UnpublishedAt), nullNanos(a.DeletedAt),
			toNanos(a.UpdatedAt), aid)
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

func (s *ArtifactStore) TransferOwned(ctx context.Context, from, to, by string, at time.Time) (_ []string, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.TransferOwned")
	defer func() { end(err) }()
	var moved []string
	err = inTx(ctx, s.db, func(tx *sql.Tx) error {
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
			WHERE owner_id = ? AND purged_at IS NULL RETURNING id, slug`, toID, toNanos(at), fromID)
		got, err := collect(rows, err, func(row rowScanner) (owned, error) {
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

func (s *ArtifactStore) Involved(ctx context.Context, slug, handle string) (_ bool, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.Involved")
	defer func() { end(err) }()
	var ok bool
	err = s.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM artifact_actor aa
		   JOIN artifact a ON a.id = aa.artifact_id
		   JOIN user u ON u.id = aa.user_id
		   WHERE a.slug = ? AND u.handle = ?)`, slug, handle).Scan(&ok)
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
		return c, artifact.Errorf(artifact.ErrInvalidArgument, "invalid cursor")
	}
	return c, nil
}

// List shows a viewer without All what it owns, created or updated, plus
// public and members artifacts that are neither unpublished nor deleted.
func (s *ArtifactStore) List(ctx context.Context, q artifact.ListQuery) (_ artifact.ListPage, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.List")
	defer func() { end(err) }()
	var (
		where = []string{"a.purged_at IS NULL"}
		args  []any
	)
	involved := func(cond string) string {
		return `EXISTS (SELECT 1 FROM artifact_actor aa JOIN user au ON au.id = aa.user_id
			WHERE aa.artifact_id = a.id AND au.handle = ?` + cond + `)`
	}
	if !q.All {
		where = append(where, `((a.visibility IN ('public', 'members') AND a.unpublished_at IS NULL AND a.deleted_at IS NULL)
			OR u.handle = ? OR `+involved("")+`)`)
		args = append(args, q.Viewer, q.Viewer)
	}
	if err := q.Validate(); err != nil {
		return artifact.ListPage{}, err
	}
	switch q.Mine {
	case "":
	case "created":
		where = append(where, involved(" AND aa.created = 1"))
		args = append(args, q.Viewer)
	case "updated":
		where = append(where, involved(" AND aa.updated = 1"))
		args = append(args, q.Viewer)
	case "any":
		where = append(where, involved(""))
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
		if err := artifact.ValidateMetadataKey(k); err != nil {
			return artifact.ListPage{}, err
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
	case artifact.Unpublished:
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
			return artifact.ListPage{}, err
		}
		where = append(where, "(a.updated_at < ? OR (a.updated_at = ? AND a.id < ?))")
		args = append(args, c.UpdatedAt, c.UpdatedAt, c.ID)
	}
	limit := q.Limit
	if limit <= 0 {
		limit = artifactListDefault
	}
	limit = min(limit, artifactListMax)
	args = append(args, limit+1)

	query := artifactSelect + " WHERE " + strings.Join(where, " AND ") +
		" ORDER BY a.updated_at DESC, a.id DESC LIMIT ?"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return artifact.ListPage{}, artifactErr("list", err)
	}
	defer rows.Close()
	var (
		page artifact.ListPage
		ids  []int64
	)
	for rows.Next() {
		id, a, err := scanArtifact(rows)
		if err != nil {
			return artifact.ListPage{}, artifactErr("list", err)
		}
		ids = append(ids, id)
		page.Items = append(page.Items, *a)
	}
	if err := rows.Err(); err != nil {
		return artifact.ListPage{}, artifactErr("list", err)
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		last := page.Items[limit-1]
		page.NextCursor = encodeArtifactCursor(artifactCursor{UpdatedAt: toNanos(last.UpdatedAt), ID: ids[limit-1]})
	}
	return page, nil
}

// artifactResolveSelect takes what goes in the latest number's place: every
// page view resolves the published version, which needs no latest number.
const artifactResolveSelect = `SELECT a.id, a.slug, COALESCE(v.id, 0), COALESCE(v.number, 0), COALESCE(v.staged, 0),
	%s, a.visibility, a.metadata, a.review, a.unpublished_at, a.deleted_at, a.purged_at,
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

func scanArtifactPublished(row rowScanner) (*artifact.Published, error) {
	var (
		p                  artifact.Published
		vis, meta          string
		unpub, del, purged sql.NullInt64
	)
	if err := row.Scan(&p.ArtifactID, &p.Slug, &p.VersionID, &p.VersionNumber, &p.Staged, &p.LatestVersion,
		&vis, &meta, &p.Review, &unpub, &del, &purged, &p.HeadersHash); err != nil {
		return nil, err
	}
	var err error
	if p.Metadata, err = decodeArtifactMetadata(meta); err != nil {
		return nil, err
	}
	p.Visibility = artifact.Visibility(vis)
	p.UnpublishedAt = ptrTime(unpub)
	p.DeletedAt = ptrTime(del)
	p.PurgedAt = ptrTime(purged)
	return &p, nil
}

func (s *ArtifactStore) ResolvePublished(ctx context.Context, slug string) (_ *artifact.Published, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.ResolvePublished")
	defer func() { end(err) }()
	p, err := scanArtifactPublished(s.db.stmt.resolvePublished.QueryRowContext(ctx, slug))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, artifact.ErrNotFound
	}
	if err != nil {
		return nil, artifactErr("resolve", err)
	}
	return p, nil
}

// ResolveVersion resolves a tombstone with VersionID 0 and PurgedAt set, so
// the caller can answer 410.
func (s *ArtifactStore) ResolveVersion(ctx context.Context, slug string, number int) (_ *artifact.Published, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.ResolveVersion")
	defer func() { end(err) }()
	p, err := scanArtifactPublished(s.db.stmt.resolveVersion.QueryRowContext(ctx, number, slug))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, artifact.ErrNotFound
	}
	if err != nil {
		return nil, artifactErr("resolve version", err)
	}
	if p.VersionID == 0 && p.PurgedAt == nil {
		// Only the latest is never deleted, so a lower number without a row
		// was deleted.
		if number < 1 || number >= p.LatestVersion {
			return nil, artifact.ErrVersionNotFound
		}
		p.VersionDeleted = true
	}
	return p, nil
}

func (s *ArtifactStore) Files(ctx context.Context, versionID int64) (_ []artifact.File, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.Files")
	defer func() { end(err) }()
	files, err := s.files(ctx, versionID)
	if err != nil {
		return nil, artifactErr("files", err)
	}
	return files, nil
}

const artifactFile = `SELECT path, blob_hash, size, content_type, uploaded_by FROM version_file
	WHERE version_id = ? AND path = ?`

func (s *ArtifactStore) File(ctx context.Context, versionID int64, path string) (_ *artifact.File, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.File")
	defer func() { end(err) }()
	var f artifact.File
	err = scanFile(s.db.stmt.file.QueryRowContext(ctx, versionID, path), &f)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, artifact.ErrNotFound
	}
	if err != nil {
		return nil, artifactErr("file", err)
	}
	return &f, nil
}

const artifactFileOrigin = `
	SELECT cur.uploaded_by, COALESCE(u.role = 'admin', 1), u.disabled_at IS NOT NULL, owner.handle
	FROM version_file cur
	JOIN version cv ON cv.id = cur.version_id
	JOIN artifact a ON a.id = cv.artifact_id
	JOIN user owner ON owner.id = a.owner_id
	LEFT JOIN user u ON u.handle = cur.uploaded_by
	WHERE cur.version_id = ? AND cur.path = ?`

func (s *ArtifactStore) FileOrigin(ctx context.Context, versionID int64, path string) (_ *artifact.FileOrigin, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.FileOrigin")
	defer func() { end(err) }()
	var o artifact.FileOrigin
	err = s.db.stmt.fileOrigin.QueryRowContext(ctx, versionID, path).Scan(&o.Author, &o.Admin, &o.Disabled, &o.Owner)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, artifact.ErrNotFound
	}
	if err != nil {
		return nil, artifactErr("file origin", err)
	}
	return &o, nil
}

func (s *ArtifactStore) Usage(ctx context.Context, ownerHandle string) (_ int64, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.Usage")
	defer func() { end(err) }()
	var n int64
	err = s.db.QueryRowContext(ctx, artifactUsage, artifact.FileChargeBytes, ownerHandle).Scan(&n)
	if err != nil {
		return 0, artifactErr("usage", err)
	}
	return n, nil
}

func (s *ArtifactStore) listWhere(ctx context.Context, op, cond, order string, arg any) ([]artifact.Artifact, error) {
	rows, err := s.db.QueryContext(ctx, artifactSelect+" WHERE "+cond+" ORDER BY "+order+", a.id", arg)
	out, err := collect(rows, err, func(row rowScanner) (artifact.Artifact, error) {
		_, a, err := scanArtifact(row)
		if err != nil {
			return artifact.Artifact{}, err
		}
		return *a, nil
	})
	return out, artifactErr(op, err)
}

func (s *ArtifactStore) ListExpired(ctx context.Context, now time.Time) (_ []artifact.Artifact, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.ListExpired")
	defer func() { end(err) }()
	return s.listWhere(ctx, "list expired",
		"a.expires_at <= ? AND a.deleted_at IS NULL AND a.purged_at IS NULL", "a.expires_at", toNanos(now))
}

func (s *ArtifactStore) ListKeepVersions(ctx context.Context) (_ []artifact.Artifact, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.ListKeepVersions")
	defer func() { end(err) }()
	return s.listWhere(ctx, "list keep versions",
		"json_extract(a.metadata, '$.\"' || ? || '\"') IS NOT NULL AND a.deleted_at IS NULL AND a.purged_at IS NULL",
		"a.id", artifact.MetaKeepVersions)
}

func (s *ArtifactStore) ListRetentionDue(ctx context.Context, before time.Time) (_ []artifact.Artifact, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.ListRetentionDue")
	defer func() { end(err) }()
	return s.listWhere(ctx, "list retention due",
		"a.deleted_at <= ? AND a.purged_at IS NULL", "a.deleted_at", toNanos(before))
}

func (s *ArtifactStore) ListTombstonesDue(ctx context.Context, before time.Time) (_ []artifact.Artifact, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.ListTombstonesDue")
	defer func() { end(err) }()
	return s.listWhere(ctx, "list tombstones due", "a.purged_at <= ?", "a.purged_at", toNanos(before))
}

// Purge also sets deleted_at if unset, so a hard delete leaves the same
// tombstone as the sweep. Purging again keeps the original purged_at.
func (s *ArtifactStore) Purge(ctx context.Context, slug string, at time.Time, fn func(a *artifact.Artifact) error) (err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.Purge")
	defer func() { end(err) }()
	err = inTx(ctx, s.db, func(tx *sql.Tx) error {
		aid, a, err := readArtifactTx(ctx, tx, slug)
		if err != nil {
			return err
		}
		if fn != nil {
			if err := fn(a); err != nil {
				return err
			}
		}
		ts := toNanos(at)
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
		for _, table := range []string{"view_day", "view_path_day", "view_reader", "thread", "review_seen", "review_guest"} {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE artifact_id = ?`, aid); err != nil {
				return err
			}
		}
		return nil
	})
	return artifactErr("purge", err)
}

// DeleteTombstone returns ErrInvalidArgument unless the artifact is purged.
func (s *ArtifactStore) DeleteTombstone(ctx context.Context, slug string) (err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.DeleteTombstone")
	defer func() { end(err) }()
	err = inTx(ctx, s.db, func(tx *sql.Tx) error {
		var purged sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT purged_at FROM artifact WHERE slug = ?`, slug).Scan(&purged)
		if errors.Is(err, sql.ErrNoRows) {
			return artifact.ErrNotFound
		}
		if err != nil {
			return err
		}
		if !purged.Valid {
			return artifact.Errorf(artifact.ErrInvalidArgument, "artifact %q is not a tombstone", slug)
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM artifact WHERE slug = ?`, slug)
		return err
	})
	return artifactErr("delete tombstone", err)
}

// RecordBlobs only moves created_at forward.
func (s *ArtifactStore) RecordBlobs(ctx context.Context, blobs []artifact.StoredBlob, at time.Time) (err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.RecordBlobs")
	defer func() { end(err) }()
	if len(blobs) == 0 {
		return nil
	}
	err = inTx(ctx, s.db, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, artifactUpsertBlob)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, b := range blobs {
			if _, err := stmt.ExecContext(ctx, b.Hash, b.Size, toNanos(at)); err != nil {
				return err
			}
		}
		return nil
	})
	return artifactErr("record blobs", err)
}

// unreferencedBlobs takes the cutoff and the limit; blob_created serves it.
const unreferencedBlobs = `SELECT b.hash FROM blob b
	WHERE b.created_at < ?
	  AND NOT EXISTS (SELECT 1 FROM version_file f WHERE f.blob_hash = b.hash)
	ORDER BY b.created_at, b.hash LIMIT ?`

func (s *ArtifactStore) UnreferencedBlobs(ctx context.Context, before time.Time, limit int) (_ []string, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.UnreferencedBlobs")
	defer func() { end(err) }()
	if limit <= 0 {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, unreferencedBlobs, toNanos(before), limit)
	if err != nil {
		return nil, artifactErr("unreferenced blobs", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, artifactErr("unreferenced blobs", err)
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, artifactErr("unreferenced blobs", err)
	}
	return out, nil
}

func (s *ArtifactStore) BlobReferenced(ctx context.Context, hash string) (_ bool, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.BlobReferenced")
	defer func() { end(err) }()
	var referenced bool
	err = s.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM version_file WHERE blob_hash = ?)`, hash).Scan(&referenced)
	if err != nil {
		return false, artifactErr("blob referenced", err)
	}
	return referenced, nil
}

func (s *ArtifactStore) KnownBlobs(ctx context.Context, hashes []string) (_ map[string]bool, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.KnownBlobs")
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
	found, err := collect(rows, err, func(row rowScanner) (string, error) {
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

func (s *ArtifactStore) DeleteBlob(ctx context.Context, hash string) (err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.DeleteBlob")
	defer func() { end(err) }()
	_, err = s.db.ExecContext(ctx, `DELETE FROM blob WHERE hash = ?`, hash)
	return artifactErr("delete blob", err)
}

func (s *ArtifactStore) DeleteBlobs(ctx context.Context, hashes []string, before time.Time) (_ int, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.DeleteBlobs")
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
		string(list), toNanos(before))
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

func (s *ArtifactStore) OwnerUsage(ctx context.Context) (_ []artifact.OwnerUsage, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.OwnerUsage")
	defer func() { end(err) }()
	rows, err := s.db.QueryContext(ctx, `SELECT u.handle, COUNT(*), COALESCE(SUM(
			(SELECT COALESCE(SUM(v.size_bytes + ? * (SELECT COUNT(*) FROM version_file f WHERE f.version_id = v.id)), 0)
			 FROM version v WHERE v.artifact_id = a.id)), 0)
		FROM artifact a JOIN user u ON u.id = a.owner_id
		WHERE a.purged_at IS NULL
		GROUP BY u.id ORDER BY u.handle`, artifact.FileChargeBytes)
	out, err := collect(rows, err, func(row rowScanner) (artifact.OwnerUsage, error) {
		var o artifact.OwnerUsage
		err := row.Scan(&o.Handle, &o.Artifacts, &o.Bytes)
		return o, err
	})
	return out, artifactErr("owner usage", err)
}

func (s *ArtifactStore) CountArtifacts(ctx context.Context) (_ []artifact.StatusCount, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.CountArtifacts")
	defer func() { end(err) }()
	rows, err := s.db.QueryContext(ctx, `SELECT `+artifactStatus+`, visibility, COUNT(*) FROM artifact GROUP BY 1, 2`)
	out, err := collect(rows, err, func(row rowScanner) (artifact.StatusCount, error) {
		var c artifact.StatusCount
		err := row.Scan(&c.Status, &c.Visibility, &c.Count)
		return c, err
	})
	return out, artifactErr("count", err)
}

func (s *ArtifactStore) VersionTotals(ctx context.Context) (_ artifact.Totals, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.VersionTotals")
	defer func() { end(err) }()
	return s.totals(ctx, `SELECT COUNT(*), COALESCE(SUM(size_bytes), 0) FROM version`)
}

func (s *ArtifactStore) BlobTotals(ctx context.Context) (_ artifact.Totals, err error) {
	ctx, end := s.db.op(ctx, "ArtifactStore.BlobTotals")
	defer func() { end(err) }()
	return s.totals(ctx, `SELECT COUNT(*), COALESCE(SUM(size), 0) FROM blob`)
}

func (s *ArtifactStore) totals(ctx context.Context, query string) (artifact.Totals, error) {
	var t artifact.Totals
	if err := s.db.QueryRowContext(ctx, query).Scan(&t.Count, &t.Bytes); err != nil {
		return artifact.Totals{}, artifactErr("totals", err)
	}
	return t, nil
}
