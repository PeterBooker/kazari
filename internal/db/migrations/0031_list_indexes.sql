-- Nearly every artifact has no deleted_at, purged_at or expires_at, and an index that holds
-- those rows too is one the planner picks for "IS NULL": a list then read every artifact
-- and sorted them, where artifact_updated gives the newest in order. Without the NULLs
-- the indexes serve what they are for, the sweep's "<= ?" and the bin.
DROP INDEX artifact_deleted;
DROP INDEX artifact_purged;
DROP INDEX artifact_expires;
CREATE INDEX artifact_deleted ON artifact(deleted_at) WHERE deleted_at IS NOT NULL;
CREATE INDEX artifact_purged  ON artifact(purged_at)  WHERE purged_at IS NOT NULL;
CREATE INDEX artifact_expires ON artifact(expires_at) WHERE expires_at IS NOT NULL;
