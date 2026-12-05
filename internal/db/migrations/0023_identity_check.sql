-- The identity check (auth.oidc.check_interval). An identity keeps the
-- refresh token its provider issued at the last sign-in, encrypted with a
-- key derived from auth.oidc.token_key, which the check redeems to learn
-- whether the provider still vouches for the person; empty when the
-- provider sent none or refused it, with when the provider last renewed it.
-- A user the provider refused is stamped with when, until their next
-- sign-in there: nothing they hold works in between.
ALTER TABLE user_identity ADD COLUMN refresh_token TEXT NOT NULL DEFAULT '';
ALTER TABLE user_identity ADD COLUMN checked_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE user ADD COLUMN identity_refused_at INTEGER;
