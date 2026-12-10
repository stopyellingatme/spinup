-- Queries for the todos table. sqlc turns them into Go code in api/internal/store.
-- Run `spinup db sqlc` after you change this file or a migration.

-- name: ListTodos :many
SELECT sqlc.embed(todos), (SELECT count(*) FROM todos AS counted WHERE counted.tenant_id = sqlc.arg(tenant_id))::bigint AS total
FROM todos
WHERE tenant_id = sqlc.arg(tenant_id)
ORDER BY id
LIMIT sqlc.arg(row_limit) OFFSET sqlc.arg(row_offset);

-- name: CountTodos :one
SELECT count(*) FROM todos WHERE tenant_id = $1;

-- name: GetTodo :one
SELECT id, tenant_id, user_id, title, done, due, priority, created_at, updated_at FROM todos
WHERE id = $1 AND tenant_id = $2;

-- name: CreateTodo :one
INSERT INTO todos (title, done, due, priority, tenant_id, user_id) VALUES ($1, $2, $3, $4, $5, $6)
RETURNING id, tenant_id, user_id, title, done, due, priority, created_at, updated_at;

-- name: UpdateTodo :one
UPDATE todos SET title = $2, done = $3, due = $4, priority = $5, updated_at = now()
WHERE id = $1 AND tenant_id = $6
RETURNING id, tenant_id, user_id, title, done, due, priority, created_at, updated_at;

-- name: DeleteTodo :execrows
DELETE FROM todos WHERE id = $1 AND tenant_id = $2;
