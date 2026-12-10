-- Queries for the announcements table. sqlc turns them into Go code in api/internal/store.
-- Run `spinup db sqlc` after you change this file or a migration.

-- name: ListAnnouncements :many
SELECT sqlc.embed(announcements), (SELECT count(*) FROM announcements AS counted)::bigint AS total
FROM announcements
ORDER BY id
LIMIT sqlc.arg(row_limit) OFFSET sqlc.arg(row_offset);

-- name: CountAnnouncements :one
SELECT count(*) FROM announcements;

-- name: GetAnnouncement :one
SELECT id, title, created_at, updated_at
FROM announcements
WHERE id = $1;

-- name: CreateAnnouncement :one
-- spinup:tenant-scope operator: shared table, written by operators only
INSERT INTO announcements (title)
VALUES ($1)
RETURNING id, title, created_at, updated_at;

-- name: UpdateAnnouncement :one
-- spinup:tenant-scope operator: shared table, written by operators only
UPDATE announcements
SET title = $2, updated_at = now()
WHERE id = $1
RETURNING id, title, created_at, updated_at;

-- name: DeleteAnnouncement :execrows
-- spinup:tenant-scope operator: shared table, written by operators only
DELETE FROM announcements
WHERE id = $1;
