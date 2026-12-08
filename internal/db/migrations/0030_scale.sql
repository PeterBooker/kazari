-- Deleting a parent row looks its children up by the referring column: without an
-- index that led with it, each delete read the whole child table inside the write
-- transaction.
CREATE INDEX oauth_token_replaced_by ON oauth_token(replaced_by) WHERE replaced_by IS NOT NULL;
CREATE INDEX artifact_published_version ON artifact(published_version_id) WHERE published_version_id IS NOT NULL;
CREATE INDEX view_link_day_link ON view_link_day(share_link_id);

-- Every page's counts of a day added up: what a summary of the instance reads, in
-- place of each page's row. The triggers keep it equal to the sum over view_day
-- whatever writes or deletes there, a purge and a cascade included.
CREATE TABLE view_total_day (
    day          INTEGER PRIMARY KEY,
    views        INTEGER NOT NULL,
    visitors     INTEGER NOT NULL,
    member_views INTEGER NOT NULL,
    link_views   INTEGER NOT NULL
) WITHOUT ROWID;

INSERT INTO view_total_day (day, views, visitors, member_views, link_views)
SELECT day, sum(views), sum(visitors), sum(member_views), sum(link_views) FROM view_day GROUP BY day;

CREATE TRIGGER view_day_total_insert AFTER INSERT ON view_day BEGIN
    INSERT INTO view_total_day (day, views, visitors, member_views, link_views)
    VALUES (NEW.day, NEW.views, NEW.visitors, NEW.member_views, NEW.link_views)
    ON CONFLICT (day) DO UPDATE SET
        views = views + excluded.views, visitors = visitors + excluded.visitors,
        member_views = member_views + excluded.member_views, link_views = link_views + excluded.link_views;
END;

-- A row's day is part of its key and never changes.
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
