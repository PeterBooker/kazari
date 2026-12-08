-- The visitors of a day as a sketch (a HyperLogLog, exact while small), so that a restart
-- carries on the day's count and sketches under one seed add up to the visitors of several
-- days. A sketch holds 32 bits of a visitor's hash at most; seed names the key it was hashed
-- under, and only sketches of one seed merge.

-- The key that hashes visitors, for the window (a day or a month) starting at period. Only
-- the current window's row is kept: without its key a sketch cannot be tested for a visitor.
CREATE TABLE view_seed (
    id     INTEGER PRIMARY KEY,
    period INTEGER NOT NULL,
    key    BLOB    NOT NULL
);

-- A page's visitors of a day. Kept apart from view_day, whose rows a summary reads by the
-- thousand.
CREATE TABLE view_sketch_day (
    artifact_id INTEGER NOT NULL REFERENCES artifact(id) ON DELETE CASCADE,
    day         INTEGER NOT NULL,
    seed        INTEGER NOT NULL,
    sketch      BLOB    NOT NULL,
    PRIMARY KEY (artifact_id, day)
) WITHOUT ROWID;
CREATE INDEX view_sketch_day_day ON view_sketch_day(day);

-- The visitors through a share link of a day.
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

-- The instance's visitors of a day, beside their count.
ALTER TABLE view_instance_day ADD COLUMN seed INTEGER;
ALTER TABLE view_instance_day ADD COLUMN sketch BLOB;
