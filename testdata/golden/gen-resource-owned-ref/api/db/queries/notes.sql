-- Queries for the notes table. sqlc turns them into Go code in api/internal/store.
-- Run `spinup db sqlc` after you change this file or a migration.

-- name: ListNotes :many
SELECT sqlc.embed(notes), (SELECT count(*) FROM notes AS counted WHERE counted.tenant_id = sqlc.arg(tenant_id))::bigint AS total
FROM notes
WHERE tenant_id = sqlc.arg(tenant_id)
ORDER BY id
LIMIT sqlc.arg(row_limit) OFFSET sqlc.arg(row_offset);

-- name: CountNotes :one
SELECT count(*) FROM notes WHERE tenant_id = $1;

-- name: GetNote :one
SELECT id, tenant_id, user_id, title, project_id, parent_id, created_at, updated_at FROM notes
WHERE id = $1 AND tenant_id = $2;

-- name: CreateNote :one
INSERT INTO notes (title, project_id, parent_id, tenant_id, user_id) VALUES ($1, $2, $3, $4, $5)
RETURNING id, tenant_id, user_id, title, project_id, parent_id, created_at, updated_at;

-- name: UpdateNote :one
UPDATE notes SET title = $2, project_id = $3, parent_id = $4, updated_at = now()
WHERE id = $1 AND tenant_id = $5
RETURNING id, tenant_id, user_id, title, project_id, parent_id, created_at, updated_at;

-- name: DeleteNote :execrows
DELETE FROM notes WHERE id = $1 AND tenant_id = $2;
