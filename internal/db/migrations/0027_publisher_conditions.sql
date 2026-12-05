-- A publisher may hold its jobs to a ref, a full one or a prefix ending in
-- *, and to an environment; '' is no condition. One repository can then have
-- a publisher for each, so the conditions join the unique key. No table
-- references publisher, so it is rebuilt with foreign keys on.
CREATE TABLE publisher_new (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    issuer        TEXT    NOT NULL,
    repository    TEXT    NOT NULL COLLATE NOCASE,
    ref           TEXT    NOT NULL DEFAULT '',
    environment   TEXT    NOT NULL DEFAULT '',
    repository_id TEXT    NOT NULL DEFAULT '',
    user_id       INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    slugs         TEXT    NOT NULL,
    scopes        TEXT    NOT NULL,
    ttl           INTEGER NOT NULL,
    created_by    TEXT    NOT NULL DEFAULT '',
    created_at    INTEGER NOT NULL,
    last_used_at  INTEGER,
    UNIQUE (issuer, repository, ref, environment)
);
INSERT INTO publisher_new (id, issuer, repository, repository_id, user_id, slugs, scopes, ttl, created_by, created_at, last_used_at)
SELECT id, issuer, repository, repository_id, user_id, slugs, scopes, ttl, created_by, created_at, last_used_at
FROM publisher;
DROP TABLE publisher;
ALTER TABLE publisher_new RENAME TO publisher;
