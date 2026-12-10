-- rotated_at: when a rotation replaced the key, the instant its successor was
-- created; NULL for a key that was not rotated. The key works until its
-- expires_at and is not rotated again.
ALTER TABLE api_key ADD COLUMN rotated_at INTEGER;

-- A key rotated before this column gets it from the audit log, which names
-- the key and its successor while it still holds the event: its latest
-- rotation, at the successor's creation, or at the event's time once that
-- key is gone. A prefix is unique on the instance; the subject keeps an old
-- event of a deleted person from matching a later key.
UPDATE api_key SET rotated_at = COALESCE(
        (SELECT n.created_at FROM api_key n WHERE n.prefix = r.next AND n.user_id = api_key.user_id), r.at)
    FROM (SELECT json_extract(details, '$.prefix') AS prefix, json_extract(details, '$.new_prefix') AS next,
                 subject, MAX(at) AS at
          FROM audit_event WHERE action = 'key.rotate' GROUP BY 1, 3) AS r
    WHERE api_key.prefix = r.prefix
      AND api_key.user_id = (SELECT id FROM user WHERE handle = r.subject);
