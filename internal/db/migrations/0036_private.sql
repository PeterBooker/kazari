-- kazari:foreign-keys-off
-- Private visibility: the page opens for its owner and admins alone.
-- SQLite cannot change a CHECK constraint in place, so artifact is rebuilt
-- to accept 'private'. The runner applies this file with foreign keys off,
-- so dropping the old table leaves version, share_link and the rest alone,
-- and it checks every reference before it commits.
CREATE TABLE artifact_new (
    id                   INTEGER PRIMARY KEY,
    slug                 TEXT    NOT NULL UNIQUE,
    name                 TEXT    NOT NULL DEFAULT '',
    description          TEXT    NOT NULL DEFAULT '',
    owner_id             INTEGER NOT NULL REFERENCES user(id),
    visibility           TEXT    NOT NULL CHECK (visibility IN ('public', 'unlisted', 'members', 'private')),
    published_version_id INTEGER REFERENCES version(id) ON DELETE SET NULL,
    metadata             TEXT    NOT NULL DEFAULT '{}',
    stale_at             INTEGER,
    expires_at           INTEGER,
    unpublished_at       INTEGER,
    deleted_at           INTEGER,
    purged_at            INTEGER,
    created_at           INTEGER NOT NULL,
    updated_at           INTEGER NOT NULL,
    review               INTEGER NOT NULL DEFAULT 0,
    locked               INTEGER NOT NULL DEFAULT 0
);
INSERT INTO artifact_new (id, slug, name, description, owner_id, visibility, published_version_id, metadata,
    stale_at, expires_at, unpublished_at, deleted_at, purged_at, created_at, updated_at, review, locked)
SELECT id, slug, name, description, owner_id, visibility, published_version_id, metadata,
    stale_at, expires_at, unpublished_at, deleted_at, purged_at, created_at, updated_at, review, locked
FROM artifact;
DROP TABLE artifact;
ALTER TABLE artifact_new RENAME TO artifact;
CREATE INDEX artifact_owner   ON artifact(owner_id);
CREATE INDEX artifact_updated ON artifact(updated_at, id);
CREATE INDEX artifact_published_version ON artifact(published_version_id) WHERE published_version_id IS NOT NULL;
CREATE INDEX artifact_deleted ON artifact(deleted_at) WHERE deleted_at IS NOT NULL;
CREATE INDEX artifact_purged  ON artifact(purged_at)  WHERE purged_at IS NOT NULL;
CREATE INDEX artifact_expires ON artifact(expires_at) WHERE expires_at IS NOT NULL;
