-- kazari:foreign-keys-off
-- Review is a switch of the artifact: off, the page is served as it was
-- published; on, it carries the comment layer at its own address.
ALTER TABLE artifact ADD COLUMN review INTEGER NOT NULL DEFAULT 0;

-- A guest is a name typed on a page, found again by the hash of the cookie
-- the page gave their browser. One who came by a share link belongs to the
-- link; one who opened a public page belongs to the artifact alone, which
-- the table's NOT NULL link could not hold. The runner applies this file
-- with foreign keys off, so dropping the old table leaves comment alone.
CREATE TABLE review_guest_new (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    artifact_id   INTEGER NOT NULL REFERENCES artifact(id) ON DELETE CASCADE,
    share_link_id INTEGER REFERENCES share_link(id) ON DELETE CASCADE,
    name          TEXT    NOT NULL,
    cookie_hash   TEXT    NOT NULL UNIQUE,
    created_at    INTEGER NOT NULL
);
INSERT INTO review_guest_new (id, artifact_id, share_link_id, name, cookie_hash, created_at)
SELECT g.id, l.artifact_id, g.share_link_id, g.name, g.cookie_hash, g.created_at
FROM review_guest g JOIN share_link l ON l.id = g.share_link_id;
DROP TABLE review_guest;
ALTER TABLE review_guest_new RENAME TO review_guest;
CREATE INDEX review_guest_link ON review_guest(share_link_id);
CREATE INDEX review_guest_artifact ON review_guest(artifact_id, created_at);
