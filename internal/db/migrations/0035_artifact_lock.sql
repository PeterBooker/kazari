-- locked: only the owner and admins change the artifact, whatever the
-- instance's write policy.
ALTER TABLE artifact ADD COLUMN locked INTEGER NOT NULL DEFAULT 0;
