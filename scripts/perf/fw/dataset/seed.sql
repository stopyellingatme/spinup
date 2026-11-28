-- Deterministic seed of the notes table. Run it with psql and these variables:
--   tbl, c_user, c_title, c_body, c_created, c_updated: the identifiers
--   ids: the user ids in user order, separated by commas
--   per_user: the number of notes for each user (100)
-- No clock and no random value is used. Each user gets the same rows on every run.
-- The title and the body of a note name the user and the note number, so a
-- response with the rows of another user never matches.
BEGIN;
TRUNCATE :"tbl" RESTART IDENTITY;
INSERT INTO :"tbl" (:"c_user", :"c_title", :"c_body", :"c_created", :"c_updated")
SELECT u.id,
       'user ' || u.ord || ' note ' || g,
       left(repeat(md5(u.ord || ':' || g), 7), 200),
       timestamptz '2026-01-01 00:00:00+00' + (u.ord * 1000 + g) * interval '1 minute',
       timestamptz '2026-01-01 00:00:00+00' + (u.ord * 1000 + g) * interval '1 minute'
FROM unnest(string_to_array(:'ids', ',')::bigint[]) WITH ORDINALITY AS u(id, ord)
CROSS JOIN generate_series(1, :per_user) AS g
ORDER BY u.ord, g;
COMMIT;
