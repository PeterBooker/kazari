-- A trusted publisher: a repository whose CI jobs exchange the OIDC token
-- their CI issues them for a key of the user, restricted to the slugs.
-- repository_id is the id the CI gave the repository at the first exchange,
-- '' before it. slugs and scopes are space-separated, as on api_key; ttl is
-- in nanoseconds.
CREATE TABLE publisher (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    issuer        TEXT    NOT NULL,
    repository    TEXT    NOT NULL COLLATE NOCASE,
    repository_id TEXT    NOT NULL DEFAULT '',
    user_id       INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    slugs         TEXT    NOT NULL,
    scopes        TEXT    NOT NULL,
    ttl           INTEGER NOT NULL,
    created_by    TEXT    NOT NULL DEFAULT '',
    created_at    INTEGER NOT NULL,
    last_used_at  INTEGER,
    UNIQUE (issuer, repository)
);
