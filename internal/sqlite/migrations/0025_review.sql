-- Review: threads of comments on an artifact. A thread has a number per
-- artifact, the version and file it was written on and its anchor as JSON.
-- It belongs to the artifact row: a purge removes it, and a deleted version
-- leaves it with that version's number. A claim is held by a credential
-- until claimed_until.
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

-- A share link may carry the right to comment, and may name the version it
-- opens; 0 is the published one.
ALTER TABLE share_link ADD COLUMN may_comment INTEGER NOT NULL DEFAULT 0;
ALTER TABLE share_link ADD COLUMN version INTEGER NOT NULL DEFAULT 0;

-- A guest is a name typed on a share link, found again by the hash of the
-- cookie the review host gave their browser.
CREATE TABLE review_guest (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    share_link_id INTEGER NOT NULL REFERENCES share_link(id) ON DELETE CASCADE,
    name          TEXT    NOT NULL,
    cookie_hash   TEXT    NOT NULL UNIQUE,
    created_at    INTEGER NOT NULL
);
CREATE INDEX review_guest_link ON review_guest(share_link_id);

-- Every activity on a thread is a row, a resolve and a reopen too, so id is
-- one increasing cursor over them all and is never reused. A comment is
-- written by a user (a member, or an agent with that user's credential) or
-- by a guest. A deleted comment keeps its row and loses its body.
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

-- Where a thread's anchor was found in a version: its state there and the
-- anchor as found.
CREATE TABLE thread_placement (
    thread_id INTEGER NOT NULL REFERENCES thread(id) ON DELETE CASCADE,
    version   INTEGER NOT NULL,
    state     TEXT    NOT NULL CHECK (state IN ('bound', 'moved', 'gone', 'unknown')),
    anchor    TEXT    NOT NULL DEFAULT '{}',
    PRIMARY KEY (thread_id, version)
) WITHOUT ROWID;

-- The last comment of an artifact a user has seen, for the unread mark.
CREATE TABLE review_seen (
    user_id     INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    artifact_id INTEGER NOT NULL REFERENCES artifact(id) ON DELETE CASCADE,
    comment_id  INTEGER NOT NULL,
    PRIMARY KEY (user_id, artifact_id)
) WITHOUT ROWID;
