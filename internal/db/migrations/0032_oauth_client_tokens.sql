-- Deleting a client looks its tokens up by client_id, as revoking it does: without this index
-- each client the hourly cleanup removed read every token inside the write transaction.
CREATE INDEX oauth_token_client ON oauth_token(client_id);
