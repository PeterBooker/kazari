-- When a cached client ID metadata document is fetched again, from the
-- Cache-Control header it came with. NULL for DCR clients, and for documents
-- cached before this column, which are fetched again an hour after fetched_at.
ALTER TABLE oauth_client ADD COLUMN fresh_until INTEGER;
