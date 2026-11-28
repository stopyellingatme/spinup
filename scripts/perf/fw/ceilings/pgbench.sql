-- The two queries of the W2 request for pgbench (ADR 0042 section 12, issue 83).
-- The ceiling program loads the data first: the table notes from fw/dataset (schema.sql and
-- seed.sql) and the table ceil_sessions with one row for each user.
-- Query 1: the session lookup by a token on an indexed table. \gset keeps the user id.
-- Query 2: the list of 50 rows of the notes of that user, ordered by id.
\set uid random(1, 100)
SELECT user_id AS owner FROM ceil_sessions WHERE token = md5(:uid::text) AND expires_at > now() \gset
SELECT id, title, body, created_at, updated_at FROM notes WHERE user_id = :owner ORDER BY id LIMIT 50;
