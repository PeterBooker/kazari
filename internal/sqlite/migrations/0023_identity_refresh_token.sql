-- The identity provider's refresh token, sealed with a key derived from the
-- client secret, which the identity check redeems to learn whether the
-- person still exists there. Empty when none was asked for or it was
-- dropped.
ALTER TABLE user_identity ADD COLUMN refresh_token TEXT NOT NULL DEFAULT '';
