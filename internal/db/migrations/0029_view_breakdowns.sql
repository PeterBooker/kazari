-- Page views broken down by share link, version and referring host, and the
-- instance's own visitor count, which the per-page counts cannot add up to. day
-- is the start of a day in analytics.timezone, in unix nanoseconds.

-- Views through each share link.
CREATE TABLE view_link_day (
    artifact_id   INTEGER NOT NULL REFERENCES artifact(id) ON DELETE CASCADE,
    share_link_id INTEGER NOT NULL REFERENCES share_link(id) ON DELETE CASCADE,
    day           INTEGER NOT NULL,
    views         INTEGER NOT NULL,
    visitors      INTEGER NOT NULL,
    PRIMARY KEY (artifact_id, share_link_id, day)
) WITHOUT ROWID;
CREATE INDEX view_link_day_day ON view_link_day(day);

-- Views of each version.
CREATE TABLE view_version_day (
    artifact_id INTEGER NOT NULL REFERENCES artifact(id) ON DELETE CASCADE,
    version     INTEGER NOT NULL,
    day         INTEGER NOT NULL,
    views       INTEGER NOT NULL,
    PRIMARY KEY (artifact_id, version, day)
) WITHOUT ROWID;
CREATE INDEX view_version_day_day ON view_version_day(day);

-- Referring hosts, kept only with analytics.referrers on.
CREATE TABLE view_referrer_day (
    artifact_id INTEGER NOT NULL REFERENCES artifact(id) ON DELETE CASCADE,
    day         INTEGER NOT NULL,
    host        TEXT    NOT NULL,
    views       INTEGER NOT NULL,
    PRIMARY KEY (artifact_id, day, host)
) WITHOUT ROWID;
CREATE INDEX view_referrer_day_day ON view_referrer_day(day);

-- Visitors of any page a day, each counted once.
CREATE TABLE view_instance_day (
    day      INTEGER PRIMARY KEY,
    visitors INTEGER NOT NULL
) WITHOUT ROWID;

-- Retention prunes readers by when they were last seen.
CREATE INDEX view_reader_last ON view_reader(last_at);
