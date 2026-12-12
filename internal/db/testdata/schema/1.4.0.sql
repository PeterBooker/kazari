-- The schema of a Kazari 1.4.0 database, for TestMigrateFromEveryRelease.
-- Written with -dump-schema when the version was released; never edited.

CREATE TABLE schema_migration (
		version INTEGER PRIMARY KEY,
		name TEXT NOT NULL,
		applied_at INTEGER NOT NULL
	);

CREATE TABLE user (
    id           INTEGER PRIMARY KEY,
    handle       TEXT    NOT NULL UNIQUE,
    email        TEXT    UNIQUE,
    display_name TEXT    NOT NULL DEFAULT '',
    role         TEXT    NOT NULL CHECK (role IN ('admin', 'member')),
    quota_bytes  INTEGER NOT NULL DEFAULT 0,
    disabled_at  INTEGER,
    created_at   INTEGER NOT NULL
, identity_refused_at INTEGER);

CREATE TABLE user_identity (
    user_id        INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    issuer         TEXT    NOT NULL,
    subject        TEXT    NOT NULL,
    email_at_login TEXT    NOT NULL DEFAULT '',
    last_login_at  INTEGER NOT NULL, refresh_token TEXT NOT NULL DEFAULT '', checked_at INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (issuer, subject)
);

CREATE INDEX user_identity_user ON user_identity(user_id);

CREATE TABLE api_key (
    id           INTEGER PRIMARY KEY,
    user_id      INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    prefix       TEXT    NOT NULL UNIQUE,
    hash         TEXT    NOT NULL,
    label        TEXT    NOT NULL DEFAULT '',
    scopes       TEXT    NOT NULL DEFAULT '',
    last_used_at INTEGER,
    expires_at   INTEGER,
    revoked_at   INTEGER,
    created_at   INTEGER NOT NULL
, slugs TEXT NOT NULL DEFAULT '', issued_by INTEGER REFERENCES api_key(id) ON DELETE SET NULL, rotated_at INTEGER);

CREATE INDEX api_key_user ON api_key(user_id);

CREATE TABLE version (
    id          INTEGER PRIMARY KEY,
    artifact_id INTEGER NOT NULL REFERENCES artifact(id) ON DELETE CASCADE,
    number      INTEGER NOT NULL,
    label       TEXT    NOT NULL DEFAULT '',
    created_by  TEXT    NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL,
    size_bytes  INTEGER NOT NULL DEFAULT 0, staged INTEGER NOT NULL DEFAULT 0,
    UNIQUE (artifact_id, number)
);

CREATE TABLE version_file (
    version_id   INTEGER NOT NULL REFERENCES version(id) ON DELETE CASCADE,
    path         TEXT    NOT NULL,
    blob_hash    TEXT    NOT NULL,
    size         INTEGER NOT NULL,
    content_type TEXT    NOT NULL DEFAULT '', uploaded_by TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (version_id, path)
) WITHOUT ROWID;

CREATE INDEX version_file_blob ON version_file(blob_hash);

CREATE TABLE blob (
    hash       TEXT    PRIMARY KEY,
    size       INTEGER NOT NULL,
    created_at INTEGER NOT NULL
) WITHOUT ROWID;

CREATE TABLE artifact_actor (
    artifact_id INTEGER NOT NULL REFERENCES artifact(id) ON DELETE CASCADE,
    user_id     INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    created     INTEGER NOT NULL DEFAULT 0,
    updated     INTEGER NOT NULL DEFAULT 0,
    last_at     INTEGER NOT NULL,
    PRIMARY KEY (artifact_id, user_id)
) WITHOUT ROWID;

CREATE INDEX artifact_actor_user ON artifact_actor(user_id, last_at);

CREATE TABLE audit_event (
    id      INTEGER PRIMARY KEY,
    at      INTEGER NOT NULL,
    actor   TEXT    NOT NULL,
    action  TEXT    NOT NULL,
    slug    TEXT    NOT NULL DEFAULT '',
    details TEXT    NOT NULL DEFAULT '{}'
, subject TEXT NOT NULL DEFAULT '');

CREATE INDEX audit_event_at   ON audit_event(at);

CREATE INDEX audit_event_slug ON audit_event(slug, at);

CREATE TABLE upload (
    id         TEXT    PRIMARY KEY,
    owner_id   INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    bytes      INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL
, archive_token_hash TEXT NOT NULL DEFAULT '', archive_sha256 TEXT NOT NULL DEFAULT '', archive_bytes INTEGER NOT NULL DEFAULT 0, archive_attempts INTEGER NOT NULL DEFAULT 0, archive_received_at INTEGER, archive_path TEXT NOT NULL DEFAULT '');

CREATE INDEX upload_owner   ON upload(owner_id);

CREATE INDEX upload_expires ON upload(expires_at);

CREATE TABLE upload_file (
    upload_id     TEXT    NOT NULL REFERENCES upload(id) ON DELETE CASCADE,
    path          TEXT    NOT NULL,
    staging_index INTEGER NOT NULL,
    bytes         INTEGER NOT NULL DEFAULT 0,
    content_type  TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (upload_id, path)
) WITHOUT ROWID;

CREATE TABLE oauth_client (
    id            TEXT    PRIMARY KEY,
    name          TEXT    NOT NULL DEFAULT '',
    redirect_uris TEXT    NOT NULL DEFAULT '[]', -- JSON array
    created_at    INTEGER NOT NULL,
    fetched_at    INTEGER
, granted_at INTEGER, fresh_until INTEGER);

CREATE TABLE oauth_request (
    id                TEXT    PRIMARY KEY,
    client_id         TEXT    NOT NULL REFERENCES oauth_client(id) ON DELETE CASCADE,
    redirect_uri      TEXT    NOT NULL,
    scopes            TEXT    NOT NULL DEFAULT '',
    code_challenge    TEXT    NOT NULL,
    resource          TEXT    NOT NULL DEFAULT '',
    client_state      TEXT    NOT NULL DEFAULT '',
    nonce             TEXT    NOT NULL DEFAULT '',
    upstream_state    TEXT    NOT NULL DEFAULT '',
    upstream_verifier TEXT    NOT NULL DEFAULT '',
    user_id           INTEGER REFERENCES user(id) ON DELETE CASCADE,
    expires_at        INTEGER NOT NULL
);

CREATE INDEX oauth_request_expires ON oauth_request(expires_at);

CREATE TABLE oauth_code (
    code_hash      TEXT    PRIMARY KEY,
    client_id      TEXT    NOT NULL REFERENCES oauth_client(id) ON DELETE CASCADE,
    user_id        INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    scopes         TEXT    NOT NULL DEFAULT '',
    redirect_uri   TEXT    NOT NULL,
    code_challenge TEXT    NOT NULL,
    resource       TEXT    NOT NULL DEFAULT '',
    expires_at     INTEGER NOT NULL,
    used_at        INTEGER
, key_prefix TEXT NOT NULL DEFAULT '', family_id INTEGER) WITHOUT ROWID;

CREATE INDEX oauth_code_expires ON oauth_code(expires_at);

CREATE TABLE oauth_token (
    id          INTEGER PRIMARY KEY,
    token_hash  TEXT    NOT NULL UNIQUE,
    kind        TEXT    NOT NULL CHECK (kind IN ('access', 'refresh')),
    client_id   TEXT    NOT NULL REFERENCES oauth_client(id) ON DELETE CASCADE,
    user_id     INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    scopes      TEXT    NOT NULL DEFAULT '',
    resource    TEXT    NOT NULL DEFAULT '',
    family_id   INTEGER NOT NULL DEFAULT 0,
    created_at  INTEGER NOT NULL,
    expires_at  INTEGER NOT NULL,
    revoked_at  INTEGER,
    replaced_by INTEGER REFERENCES oauth_token(id) ON DELETE SET NULL
, key_prefix TEXT NOT NULL DEFAULT '');

CREATE INDEX oauth_token_user    ON oauth_token(user_id, kind);

CREATE INDEX oauth_token_family  ON oauth_token(family_id);

CREATE INDEX oauth_token_expires ON oauth_token(expires_at);

CREATE TABLE "artifact" (
    id                   INTEGER PRIMARY KEY,
    slug                 TEXT    NOT NULL UNIQUE,
    name                 TEXT    NOT NULL DEFAULT '',
    description          TEXT    NOT NULL DEFAULT '',
    owner_id             INTEGER NOT NULL REFERENCES user(id),
    visibility           TEXT    NOT NULL CHECK (visibility IN ('public', 'unlisted', 'members')),
    published_version_id INTEGER REFERENCES version(id) ON DELETE SET NULL,
    metadata             TEXT    NOT NULL DEFAULT '{}',
    stale_at             INTEGER,
    expires_at           INTEGER,
    unpublished_at       INTEGER,
    deleted_at           INTEGER,
    purged_at            INTEGER,
    created_at           INTEGER NOT NULL,
    updated_at           INTEGER NOT NULL
, review INTEGER NOT NULL DEFAULT 0);

CREATE INDEX artifact_owner   ON artifact(owner_id);

CREATE INDEX artifact_updated ON artifact(updated_at, id);

CREATE TABLE share_link (
    id           INTEGER PRIMARY KEY,
    artifact_id  INTEGER NOT NULL REFERENCES artifact(id) ON DELETE CASCADE,
    prefix       TEXT    NOT NULL UNIQUE,
    token_hash   TEXT    NOT NULL UNIQUE,
    label        TEXT    NOT NULL DEFAULT '',
    created_by   TEXT    NOT NULL DEFAULT '',
    created_at   INTEGER NOT NULL,
    expires_at   INTEGER NOT NULL,
    revoked_at   INTEGER,
    last_used_at INTEGER,
    uses         INTEGER NOT NULL DEFAULT 0
, password_hash TEXT NOT NULL DEFAULT '', may_comment INTEGER NOT NULL DEFAULT 0, version INTEGER NOT NULL DEFAULT 0);

CREATE INDEX share_link_artifact ON share_link(artifact_id, created_at);

CREATE TABLE signin_request (
    id                TEXT    PRIMARY KEY,
    binding           TEXT    NOT NULL,
    nonce             TEXT    NOT NULL,
    upstream_verifier TEXT    NOT NULL,
    host              TEXT    NOT NULL,
    path              TEXT    NOT NULL,
    nonce_hash        TEXT    NOT NULL,
    expires_at        INTEGER NOT NULL
);

CREATE INDEX signin_request_expires ON signin_request(expires_at);

CREATE TABLE signin_session (
    id         INTEGER PRIMARY KEY,
    token_hash TEXT    NOT NULL UNIQUE,
    user_id    INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    key_prefix TEXT    NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL
, browser TEXT NOT NULL DEFAULT '');

CREATE INDEX signin_session_user    ON signin_session(user_id);

CREATE INDEX signin_session_expires ON signin_session(expires_at);

CREATE TABLE signin_code (
    code_hash  TEXT    PRIMARY KEY,
    session_id INTEGER NOT NULL REFERENCES signin_session(id) ON DELETE CASCADE,
    host       TEXT    NOT NULL,
    path       TEXT    NOT NULL,
    nonce_hash TEXT    NOT NULL,
    expires_at INTEGER NOT NULL,
    used_at    INTEGER
) WITHOUT ROWID;

CREATE INDEX signin_code_expires ON signin_code(expires_at);

CREATE TABLE view_session (
    id         INTEGER PRIMARY KEY,
    token_hash TEXT    NOT NULL UNIQUE,
    session_id INTEGER NOT NULL REFERENCES signin_session(id) ON DELETE CASCADE,
    host       TEXT    NOT NULL,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL
);

CREATE INDEX view_session_session ON view_session(session_id);

CREATE INDEX view_session_expires ON view_session(expires_at);

CREATE INDEX signin_session_browser ON signin_session(browser);

CREATE INDEX api_key_issued_by ON api_key(issued_by);

CREATE TABLE user_password (
    user_id       INTEGER PRIMARY KEY REFERENCES user(id) ON DELETE CASCADE,
    hash          TEXT    NOT NULL,
    updated_at    INTEGER NOT NULL,
    last_login_at INTEGER
);

CREATE TABLE invite (
    id         INTEGER PRIMARY KEY,
    user_id    INTEGER REFERENCES user(id) ON DELETE CASCADE,
    purpose    TEXT    NOT NULL CHECK (purpose IN ('invite', 'reset', 'setup')),
    token_hash TEXT    NOT NULL UNIQUE,
    revoke_all INTEGER NOT NULL DEFAULT 0,
    created_by TEXT    NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,
    used_at    INTEGER,
    revoked_at INTEGER
);

CREATE INDEX invite_user    ON invite(user_id, purpose);

CREATE INDEX invite_expires ON invite(expires_at);

CREATE INDEX audit_event_actor ON audit_event(actor, at);

CREATE INDEX audit_event_action ON audit_event(action, at);

CREATE INDEX audit_event_subject ON audit_event(subject, at);

CREATE TABLE recovery_code (
    id         INTEGER PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    code_hash  TEXT    NOT NULL,
    created_at INTEGER NOT NULL,
    used_at    INTEGER,
    UNIQUE (user_id, code_hash)
);

CREATE TABLE passkey_user (
    user_id     INTEGER PRIMARY KEY REFERENCES user(id) ON DELETE CASCADE,
    webauthn_id BLOB    NOT NULL UNIQUE
);

CREATE TABLE passkey (
    id            INTEGER PRIMARY KEY,
    user_id       INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    credential_id BLOB    NOT NULL UNIQUE,
    name          TEXT    NOT NULL DEFAULT '',
    record        BLOB    NOT NULL,
    created_at    INTEGER NOT NULL,
    last_used_at  INTEGER
);

CREATE INDEX passkey_user_id ON passkey(user_id);

CREATE TABLE view_day (
    artifact_id  INTEGER NOT NULL REFERENCES artifact(id) ON DELETE CASCADE,
    day          INTEGER NOT NULL,
    views        INTEGER NOT NULL,
    visitors     INTEGER NOT NULL,
    member_views INTEGER NOT NULL,
    link_views   INTEGER NOT NULL,
    PRIMARY KEY (artifact_id, day)
) WITHOUT ROWID;

CREATE INDEX view_day_day ON view_day(day);

CREATE TABLE view_path_day (
    artifact_id INTEGER NOT NULL REFERENCES artifact(id) ON DELETE CASCADE,
    day         INTEGER NOT NULL,
    path        TEXT    NOT NULL,
    views       INTEGER NOT NULL,
    PRIMARY KEY (artifact_id, day, path)
) WITHOUT ROWID;

CREATE INDEX view_path_day_day ON view_path_day(day);

CREATE TABLE view_reader (
    artifact_id INTEGER NOT NULL REFERENCES artifact(id) ON DELETE CASCADE,
    user_id     INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    first_at    INTEGER NOT NULL,
    last_at     INTEGER NOT NULL,
    views       INTEGER NOT NULL,
    PRIMARY KEY (artifact_id, user_id)
) WITHOUT ROWID;

CREATE TABLE user_flag (
    user_id INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    name    TEXT    NOT NULL,
    set_at  INTEGER NOT NULL,
    PRIMARY KEY (user_id, name)
) WITHOUT ROWID;

CREATE INDEX blob_created ON blob(created_at);

CREATE TABLE thread (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    artifact_id      INTEGER NOT NULL REFERENCES artifact(id) ON DELETE CASCADE,
    number           INTEGER NOT NULL,
    version          INTEGER NOT NULL,
    path             TEXT    NOT NULL,
    anchor           TEXT    NOT NULL DEFAULT '{}',
    created_at       INTEGER NOT NULL,
    resolved_at      INTEGER,
    resolved_in      INTEGER NOT NULL DEFAULT 0,
    claim_credential TEXT    NOT NULL DEFAULT '',
    claim_user_id    INTEGER REFERENCES user(id) ON DELETE SET NULL,
    claimed_until    INTEGER,
    UNIQUE (artifact_id, number)
);

CREATE INDEX thread_open ON thread(artifact_id) WHERE resolved_at IS NULL;

CREATE TABLE comment (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    thread_id       INTEGER NOT NULL REFERENCES thread(id) ON DELETE CASCADE,
    artifact_id     INTEGER NOT NULL REFERENCES artifact(id) ON DELETE CASCADE,
    kind            TEXT    NOT NULL CHECK (kind IN ('comment', 'resolve', 'reopen')),
    author_kind     TEXT    NOT NULL CHECK (author_kind IN ('member', 'guest', 'agent')),
    user_id         INTEGER REFERENCES user(id) ON DELETE SET NULL,
    guest_id        INTEGER REFERENCES review_guest(id) ON DELETE SET NULL,
    credential      TEXT    NOT NULL DEFAULT '',
    body            TEXT    NOT NULL DEFAULT '',
    idempotency_key TEXT    NOT NULL DEFAULT '',
    created_at      INTEGER NOT NULL,
    edited_at       INTEGER,
    deleted_at      INTEGER
);

CREATE INDEX comment_thread ON comment(thread_id, id);

CREATE INDEX comment_artifact ON comment(artifact_id, id);

CREATE INDEX comment_guest ON comment(guest_id, created_at) WHERE guest_id IS NOT NULL;

CREATE UNIQUE INDEX comment_key ON comment(artifact_id, user_id, idempotency_key) WHERE idempotency_key <> '';

CREATE TABLE thread_placement (
    thread_id INTEGER NOT NULL REFERENCES thread(id) ON DELETE CASCADE,
    version   INTEGER NOT NULL,
    state     TEXT    NOT NULL CHECK (state IN ('bound', 'moved', 'gone', 'unknown')),
    anchor    TEXT    NOT NULL DEFAULT '{}',
    PRIMARY KEY (thread_id, version)
) WITHOUT ROWID;

CREATE TABLE review_seen (
    user_id     INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    artifact_id INTEGER NOT NULL REFERENCES artifact(id) ON DELETE CASCADE,
    comment_id  INTEGER NOT NULL,
    PRIMARY KEY (user_id, artifact_id)
) WITHOUT ROWID;

CREATE TABLE "review_guest" (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    artifact_id   INTEGER NOT NULL REFERENCES artifact(id) ON DELETE CASCADE,
    share_link_id INTEGER REFERENCES share_link(id) ON DELETE CASCADE,
    name          TEXT    NOT NULL,
    cookie_hash   TEXT    NOT NULL UNIQUE,
    created_at    INTEGER NOT NULL
);

CREATE INDEX review_guest_link ON review_guest(share_link_id);

CREATE INDEX review_guest_artifact ON review_guest(artifact_id, created_at);

CREATE TABLE "publisher" (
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

CREATE TABLE view_link_day (
    artifact_id   INTEGER NOT NULL REFERENCES artifact(id) ON DELETE CASCADE,
    share_link_id INTEGER NOT NULL REFERENCES share_link(id) ON DELETE CASCADE,
    day           INTEGER NOT NULL,
    views         INTEGER NOT NULL,
    visitors      INTEGER NOT NULL,
    PRIMARY KEY (artifact_id, share_link_id, day)
) WITHOUT ROWID;

CREATE INDEX view_link_day_day ON view_link_day(day);

CREATE TABLE view_version_day (
    artifact_id INTEGER NOT NULL REFERENCES artifact(id) ON DELETE CASCADE,
    version     INTEGER NOT NULL,
    day         INTEGER NOT NULL,
    views       INTEGER NOT NULL,
    PRIMARY KEY (artifact_id, version, day)
) WITHOUT ROWID;

CREATE INDEX view_version_day_day ON view_version_day(day);

CREATE TABLE view_referrer_day (
    artifact_id INTEGER NOT NULL REFERENCES artifact(id) ON DELETE CASCADE,
    day         INTEGER NOT NULL,
    host        TEXT    NOT NULL,
    views       INTEGER NOT NULL,
    PRIMARY KEY (artifact_id, day, host)
) WITHOUT ROWID;

CREATE INDEX view_referrer_day_day ON view_referrer_day(day);

CREATE TABLE view_instance_day (
    day      INTEGER PRIMARY KEY,
    visitors INTEGER NOT NULL
, seed INTEGER, sketch BLOB) WITHOUT ROWID;

CREATE INDEX view_reader_last ON view_reader(last_at);

CREATE INDEX oauth_token_replaced_by ON oauth_token(replaced_by) WHERE replaced_by IS NOT NULL;

CREATE INDEX artifact_published_version ON artifact(published_version_id) WHERE published_version_id IS NOT NULL;

CREATE INDEX view_link_day_link ON view_link_day(share_link_id);

CREATE TABLE view_total_day (
    day          INTEGER PRIMARY KEY,
    views        INTEGER NOT NULL,
    visitors     INTEGER NOT NULL,
    member_views INTEGER NOT NULL,
    link_views   INTEGER NOT NULL
) WITHOUT ROWID;

CREATE TRIGGER view_day_total_insert AFTER INSERT ON view_day BEGIN
    INSERT INTO view_total_day (day, views, visitors, member_views, link_views)
    VALUES (NEW.day, NEW.views, NEW.visitors, NEW.member_views, NEW.link_views)
    ON CONFLICT (day) DO UPDATE SET
        views = views + excluded.views, visitors = visitors + excluded.visitors,
        member_views = member_views + excluded.member_views, link_views = link_views + excluded.link_views;
END;

CREATE TRIGGER view_day_total_update AFTER UPDATE ON view_day BEGIN
    UPDATE view_total_day SET
        views = views + NEW.views - OLD.views, visitors = visitors + NEW.visitors - OLD.visitors,
        member_views = member_views + NEW.member_views - OLD.member_views,
        link_views = link_views + NEW.link_views - OLD.link_views
    WHERE day = NEW.day;
END;

CREATE TRIGGER view_day_total_delete AFTER DELETE ON view_day BEGIN
    UPDATE view_total_day SET
        views = views - OLD.views, visitors = visitors - OLD.visitors,
        member_views = member_views - OLD.member_views, link_views = link_views - OLD.link_views
    WHERE day = OLD.day;
END;

CREATE INDEX artifact_deleted ON artifact(deleted_at) WHERE deleted_at IS NOT NULL;

CREATE INDEX artifact_purged  ON artifact(purged_at)  WHERE purged_at IS NOT NULL;

CREATE INDEX artifact_expires ON artifact(expires_at) WHERE expires_at IS NOT NULL;

CREATE INDEX oauth_token_client ON oauth_token(client_id);

CREATE TABLE view_seed (
    id     INTEGER PRIMARY KEY,
    period INTEGER NOT NULL,
    key    BLOB    NOT NULL
);

CREATE TABLE view_sketch_day (
    artifact_id INTEGER NOT NULL REFERENCES artifact(id) ON DELETE CASCADE,
    day         INTEGER NOT NULL,
    seed        INTEGER NOT NULL,
    sketch      BLOB    NOT NULL,
    PRIMARY KEY (artifact_id, day)
) WITHOUT ROWID;

CREATE INDEX view_sketch_day_day ON view_sketch_day(day);

CREATE TABLE view_link_sketch_day (
    artifact_id   INTEGER NOT NULL REFERENCES artifact(id) ON DELETE CASCADE,
    share_link_id INTEGER NOT NULL REFERENCES share_link(id) ON DELETE CASCADE,
    day           INTEGER NOT NULL,
    seed          INTEGER NOT NULL,
    sketch        BLOB    NOT NULL,
    PRIMARY KEY (artifact_id, share_link_id, day)
) WITHOUT ROWID;

CREATE INDEX view_link_sketch_day_day ON view_link_sketch_day(day);

CREATE INDEX view_link_sketch_day_link ON view_link_sketch_day(share_link_id);

INSERT INTO schema_migration (version, name, applied_at) VALUES (1, '0001_init.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (2, '0002_oauth.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (3, '0003_oauth_key.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (4, '0004_gated.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (5, '0005_oauth_client_grant.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (6, '0006_oauth_code_family.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (7, '0007_upload_archive.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (8, '0008_signin_browser.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (9, '0009_key_restriction.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (10, '0010_free_reserved_handles.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (11, '0011_accounts.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (12, '0012_audit_indexes.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (13, '0013_audit_subject.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (14, '0014_recovery_codes.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (15, '0015_passkeys.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (16, '0016_views.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (17, '0017_user_flags.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (18, '0018_version_staged.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (19, '0019_file_uploader.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (20, '0020_upload_archive_path.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (21, '0021_share_link_password.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (22, '0022_blob_created.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (23, '0023_identity_check.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (24, '0024_publisher.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (25, '0025_review.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (26, '0026_review_switch.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (27, '0027_publisher_conditions.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (28, '0028_oauth_client_fresh.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (29, '0029_view_breakdowns.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (30, '0030_scale.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (31, '0031_list_indexes.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (32, '0032_oauth_client_tokens.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (33, '0033_visitor_sketches.sql', 0);
INSERT INTO schema_migration (version, name, applied_at) VALUES (34, '0034_key_rotated.sql', 0);
