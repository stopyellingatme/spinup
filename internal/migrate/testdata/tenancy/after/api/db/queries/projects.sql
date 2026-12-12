-- Queries for the projects table. sqlc turns them into Go code in api/internal/store.
-- Run `spinup db sqlc` after you change this file or a migration.

-- name: ListProjects :many
SELECT sqlc.embed(projects), (SELECT count(*) FROM projects AS counted WHERE counted.tenant_id = sqlc.arg(tenant_id))::bigint AS total
FROM projects
WHERE tenant_id = sqlc.arg(tenant_id)
ORDER BY id
LIMIT sqlc.arg(row_limit) OFFSET sqlc.arg(row_offset);

-- name: CountProjects :one
SELECT count(*) FROM projects WHERE tenant_id = $1;

-- name: GetProject :one
SELECT id, user_id, name, created_at, updated_at, tenant_id FROM projects
WHERE id = $1 AND tenant_id = $2;

-- name: CreateProject :one
INSERT INTO projects (name, tenant_id, user_id) VALUES ($1, $2, $3)
RETURNING id, user_id, name, created_at, updated_at, tenant_id;

-- name: UpdateProject :one
UPDATE projects SET name = $2, updated_at = now()
WHERE id = $1 AND tenant_id = $3
RETURNING id, user_id, name, created_at, updated_at, tenant_id;

-- name: DeleteProject :execrows
DELETE FROM projects WHERE id = $1 AND tenant_id = $2;
