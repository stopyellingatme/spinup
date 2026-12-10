---
title: generate resource — add a CRUD API
parent: Command guides
---

# generate resource — add a CRUD API

`spinup g resource` turns one line into a working REST API for a database table.
It writes the migration, the SQL queries, the OpenAPI files, the handlers, and a test.
In an app with a web app, it also writes the pages.

```console
$ spinup new todo --api-only --module example.com/todo --no-git --non-interactive
...
$ cd todo
$ spinup g resource todo title:string done:bool 'due:date?' 'priority:enum:low|normal|high' --dry-run
create api/db/migrations/00002_create_todos.sql (seed)
create api/db/queries/todos.sql (scaffold)
create api/internal/handlers/server.go (scaffold)
create api/internal/handlers/todos.go (scaffold)
create api/internal/handlers/todos_test.go (scaffold)
create api/internal/handlers/validation.go (scaffold)
update api/internal/routes/routes_gen.go (managed)
create api/openapi/paths/todos.yaml (scaffold)
create api/openapi/schemas/todo.yaml (scaffold)
$ spinup g resource todo title:string done:bool 'due:date?' 'priority:enum:low|normal|high'
Created 8, updated 1 files
Next: spinup db migrate up
Next: cd api && go test ./...
```

Run the two `Next:` commands. The API now has these routes:

| Route | What it does |
| --- | --- |
| `GET /api/todos` | List the todos. |
| `POST /api/todos` | Create a todo. |
| `GET /api/todos/{id}` | Read one todo. |
| `PUT /api/todos/{id}` | Replace one todo. |
| `DELETE /api/todos/{id}` | Delete one todo. |

## Name the resource and its fields

The name can be singular or plural, and in snake, kebab, or camel case.
`todo`, `todos`, and `Todo` all give the table `todos` and the URL `/api/todos`.

Write each field as `<name>:<type>`.
Put `?` after the type to allow `null`, such as `'due:date?'`.
Quote a field in the shell when it has `?` or `|`.

| Type | Database column | Go type | Example |
| --- | --- | --- | --- |
| `string`, `text` | `text` | `string` | `title:string` |
| `int` | `integer` | `int32` | `quantity:int` |
| `bigint` | `bigint` | `int64` | `views:bigint` |
| `bool` | `boolean` | `bool` | `done:bool` |
| `float` | `double precision` | `float64` | `ratio:float` |
| `decimal` | `numeric` (a string in JSON) | `string` | `price:decimal` |
| `time` | `timestamptz` | `time.Time` | `sent_at:time` |
| `date` | `date` | `openapi_types.Date` | `due:date` |
| `uuid` | `uuid` | `uuid.UUID` | `token:uuid` |
| `json` | `jsonb` | `map[string]interface{}` | `meta:json` |
| `ref:<model>` | `bigint` with a foreign key and an index | `int64` | `owner:ref:user` |
| `enum:a\|b` | `text` with a `CHECK` constraint | a named string type | `'priority:enum:low\|high'` |

A `ref:<model>` field adds a `<name>_id` column.
The referenced table must already exist in a migration.
Use [`spinup g model`](#add-only-a-table) to create it first.

## What it writes

| File | Class | Contents |
| --- | --- | --- |
| `api/db/migrations/NNNNN_create_<plural>.sql` | seed | The table with `id`, your fields, `created_at`, and `updated_at`. |
| `api/db/queries/<plural>.sql` | scaffold | The sqlc queries to list (with the total count), count, get, create, update, and delete. |
| `api/openapi/paths/<plural>.yaml` | scaffold | The five routes. |
| `api/openapi/schemas/<singular>.yaml` | scaffold | The `Todo`, `TodoInput`, and `TodoList` schemas. |
| `api/internal/handlers/<plural>.go` | scaffold | The handlers. They convert between database types and API types. |
| `api/internal/handlers/<plural>_test.go` | scaffold | A create, get, list, update, and delete round trip, and the error cases. |
| `api/internal/handlers/server.go` | scaffold | The `Server` type and the error mapping. Only the first resource writes it. |
| `api/internal/handlers/validation.go` | scaffold | Rejects a create or update body with a missing or null required field (422, one error for each field). Only the first resource writes it. |
| `api/internal/routes/routes_gen.go` | managed | The router. It is the same for every resource. |

After the write, the generator bundles the OpenAPI files and runs `oapi-codegen`, `sqlc`, and `gofmt`.
The [generate](generate.md) page explains these steps and the file classes.

## Use the API

The list route takes `limit` (1 to 200, default 50) and `offset` (0 to 10000, default 0).
It returns the items in `id` order and the total count.
One query gets the page and the total.

```sh
curl 'http://localhost:8080/api/todos?limit=10&offset=0'
```

An offset above 10000 gets a 422 answer with a field error on `offset`.
PostgreSQL reads and skips every row before the page, so a deep page is slow.
For a large collection, add a filter to the list query and to the route.
Do not page through all the rows.

Errors use the problem details format (RFC 9457, `application/problem+json`):

| Cause | Status |
| --- | --- |
| A bad parameter, or a body that is not JSON | 400 |
| A row that does not exist | 404 |
| A unique value that already exists, or a delete of a row that other rows refer to | 409 |
| A value of the wrong type, a bad enum value, a missing required field, or a broken database rule | 422 |
| The request deadline of the app expired | 503 |

If the client closes the connection, the handler writes no answer.
The log then has only a debug line, not an error.
The handlers log through the request logger of the kit, so each line has the `request_id`.

## Change the resource later

You own the scaffold files after the first write.
Edit the queries, the OpenAPI files, and the handlers as you need.
Then regenerate the code that depends on them:

<!-- doctest: skip -->
```console
$ spinup db sqlc
$ spinup g openapi
```

To add a column, write a new migration with [`spinup g migration`](#add-an-empty-migration).
Do not run `g resource` again for the same table.

If a migration already creates the table, the generator stops.
It does not touch your files.

```console
$ spinup g resource todo title:string
Error: generator "resource" failed: the table todos already exists in api/db/migrations/00002_create_todos.sql
  Try: pass --force to generate the files again, or choose another name
[exit 1]
```

{: .warning }
`--force` writes the create migration again in place. If you already applied it, run `spinup db redo --i-know` to apply the new version. This deletes the rows of the table.

## Skip the test or the web pages

Use `--no-tests` to leave out the handler test file.
Use `--api-only` to write only the API files when the app has a web app.

```console
$ spinup g resource note body:text --no-tests --dry-run
create api/db/migrations/00003_create_notes.sql (seed)
create api/db/queries/notes.sql (scaffold)
create api/internal/handlers/notes.go (scaffold)
unchanged api/internal/routes/routes_gen.go (managed)
create api/openapi/paths/notes.yaml (scaffold)
create api/openapi/schemas/note.yaml (scaffold)
```

The web pages are described in [generate page](generate-page.md#pages-for-a-resource).
If the generator says the app lacks a web file or package, run `spinup upgrade` and run the generator again.

## Regenerate only the pages

Use `--pages-only` to regenerate the pages and the navigation for an existing resource.
Supply the resource name and its fields again.
The generator writes no API files and runs no API or client post-step.

| Flag | What it does |
| --- | --- |
| `--pages-only` | Regenerate only the resource pages and the navigation. Requires the web app. |

Keep `--role`, `--live`, `--audit`, and `--shared` consistent with the resource.
Use `--force` to replace pages with different content, as with a full generation.
You cannot combine `--pages-only` and `--api-only`.

<!-- doctest: skip -->
```sh
spinup g resource notes title:string --pages-only --force
```

## Add only a table

`spinup g model` writes the migration, the queries, and the OpenAPI schemas, but no routes or handlers.
Use it for a table that other resources refer to.

```console
$ spinup g model tag name:string
Created 3, updated 0 files
Next: spinup db migrate up
Next: cd api && go build ./...
```

## Add a plain handler

`spinup g handler` writes one `http.HandlerFunc` and its test.
It does not edit `routes.go`, so add the line from the `Next:` output yourself.

```console
$ spinup g handler ping
Created 2, updated 0 files
Next: add mux.HandleFunc("GET /api/ping", handlers.Ping) to Register in api/internal/routes/routes.go, and import "example.com/todo/api/internal/handlers"
Next: cd api && go test ./internal/handlers/...
```

## Add an empty migration

`spinup g migration` writes an empty goose migration.
Its number follows the highest number in `api/db/migrations` and `api/db/kit`.
The name must be in snake case.

```console
$ spinup g migration add_index
Created 1, updated 0 files
Next: edit api/db/migrations/00004_add_index.sql
Next: spinup db migrate up
```

## Keep the data of each tenant apart

If the app has the `auth` module, each new resource is a tenant resource.
Each row belongs to one tenant, and only the members of that tenant can use it.
The `auth` module needs the web app, so this example app has no `--api-only`.
The flag `--api-only` on the resource skips the web pages.

```console
$ spinup new crm --module example.com/crm --modules ci,auth,audit --no-git --non-interactive
...
$ cd crm
$ spinup g resource contact name:string --api-only --dry-run | head -n 3
...
create api/db/queries/contacts.sql (scaffold)
create api/internal/handlers/contacts.go (scaffold)
```

What changes with `auth`:

- The table gets a `tenant_id` column. The API shows it as a read-only field.
- The table also gets a `user_id` column: the user that made the row. No query filters on it, and an update does not change it.
- Every route needs a signed-in user with an active tenant. A request without one gets 401.
- A member sees only the rows of the active tenant. A request for a row of another tenant gets 404, also for update and delete.
- A `ref:<model>` field to another tenant resource can refer only to rows of the same tenant. This rule also applies to a field that refers to the resource itself.
- The generated tests check these rules with two tenants.

The migration enforces the reference rule with a foreign key on the reference and `tenant_id` together.
PostgreSQL checks it in the same statement as the insert or update, so the check needs no extra query.
A reference to a row of another tenant gets the same answer as a reference to a row that does not exist.
The answer is 422, with a field error on the reference field.
Thus the API does not show that the row of the other tenant exists.

```console
$ spinup g resource project name:string --api-only
...
$ spinup g resource task title:string project:ref:project --api-only --dry-run --diff | grep 'FOREIGN KEY'
+    CONSTRAINT tasks_project_id_fkey FOREIGN KEY (project_id, tenant_id) REFERENCES projects (id, tenant_id)
```

The foreign key needs the tenant key of the referenced table: a unique index on `(tenant_id, id)`.
Each new tenant table has this index.
The generator reads the key from all the migrations in order.
A table that a later migration moves to tenants is also a parent.
The move adds the column `tenant_id` and a unique index or a `UNIQUE` constraint on `(tenant_id, id)`.
If a later migration drops the key, the generator stops with the error `cannot reference <table>: the table has no tenant key (tenant_id, id).`
If the referenced table has only the old key `(user_id, id)`, the generator stops.
Run `spinup upgrade` to move the table, or add the column and the unique index in a migration.
A reference to a kit table, such as `api_keys` or `tenants`, keeps a plain foreign key on `id`.

Each tenant resource gets the test `api/internal/handlers/<plural>_tenant_test.go`.
It inserts a row of tenant A and proves these rules:

- A second member of tenant A lists, reads, and changes the row.
- A member of tenant B does not see the row, and gets 404 for a read, an update, and a delete. The row does not change.
- A member of tenant B cannot refer to a row of tenant A.
- A user with no active tenant gets 401.

```console
$ spinup g resource task title:string project:ref:project --api-only --dry-run | grep tenant_test
create api/internal/handlers/tasks_tenant_test.go (scaffold)
```

The file `api/internal/handlers/tenant_schema_test.go` checks the schema of all tables.
Each table must have the tenant key, or it must be a shared table in the resource list.
The generator writes this file again on each run.

The resource list `spinup.resources.toml` holds each table and its scope.
The generator adds an entry for each new resource.
Commit the file with the resource.

```console
$ cat spinup.resources.toml
# The tables of this app and their tenant scope (ADR 0043).
# `spinup g resource` adds an entry. Edit `scope` and `reason` by hand for a handwritten table.
schema = 1
confirmed = true

[[tables]]
name = "projects"
scope = "tenant"
generated = true
```

For a handwritten table, add an entry by hand.
The scope `tenant` needs the column `tenant_id` and the tenant key.
The scope `shared` needs a `reason`.
`spinup g destroy resource` removes the entry of the resource.

Use `--shared` for a table that every tenant reads.
A shared table has no tenant column, but its routes still need a signed-in user.
A shared table cannot refer to a tenant table. The generator stops with a `Try:` line.
Only an operator changes a shared table.

```console
$ spinup g resource announcement title:string --shared --api-only --dry-run --diff | grep -A5 'CREATE TABLE'
+CREATE TABLE announcements (
+    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
+    title text NOT NULL,
+    created_at timestamptz NOT NULL DEFAULT now(),
+    updated_at timestamptz NOT NULL DEFAULT now()
+);
```

Each signed-in user can list and read the rows of a shared resource.
The create, update, and delete routes need an operator.
Another user gets 403 with the detail `Only an operator can change <plural>. Try: ask an operator of this app.`

```console
$ spinup g resource announcement title:string --shared --api-only --dry-run --diff | grep -m 1 'user.Operator'
+	if !user.Operator {
```

The OpenAPI file lists the 403 answer for each write route.
Each write query has the line `-- spinup:tenant-scope operator: shared table, written by operators only`.
The CRUD test calls the routes as an operator.
The test `Test<Plural>WritesNeedOperator` proves that an admin of a tenant gets 403 for each write.

Without the `auth` module, `--shared` fails with `Try: drop --shared`.
Without `auth`, the output of the resource does not change.

## Limit a resource to roles

Use `--role` to let only some roles use the resource.
The flag takes a comma list of role names from the `[auth]` table of `spinup.toml`.
The default roles are `manager` and `staff`.
The guard covers all five routes.

```console
$ spinup g resource report title:string --role manager --api-only --dry-run --diff | grep -m 1 HasRole
+	if !user.HasRole(roles.Manager) {
```

Each handler checks the role after it checks the user.
A caller with another role gets a 403 problem response.
The OpenAPI files list the 403 answer, and the generated tests send a request from a role outside the list.

Two rules matter:

- A role does not change the tenant filter. With `--role`, each member with an allowed role sees all the rows of the active tenant, and no row of another tenant.
- On a shared resource, the role guard covers only the list and read routes. The write routes need an operator.
- A caller with the wrong role who sends bad input gets 400 or 422 before 403. The caller learns only the shape of the schema.

If a role is not declared, the generator stops and lists the roles that exist.
Add the role to `[auth]` and run [`spinup g roles`](generate-roles.md).
If the app has no `auth` module, add it with `spinup module add auth`.
If `api/internal/roles/roles.gen.go` is missing or differs from `[auth]`, run `spinup g roles`.
If the resource has web pages, they call `requireRole` in each `load` function and form action.

## Add an audit trail

If the app has the `audit` module, each new resource gets an audit trail by default.
The migration attaches triggers that record every insert, update, delete, and truncate.
The resource also gets a history route and a history page.

| Flag | What it does | Example |
| --- | --- | --- |
| `--audit` | Require the audit trail. Fails when the module is missing. | `spinup g resource note body:text --audit` |
| `--no-audit` | Leave the audit trail out of this resource. | `spinup g resource note body:text --no-audit` |
| `--audit-redact a,b` | Hide the values of more columns. | `spinup g resource note body:text --audit-redact body` |
| `--history-role a,b` | Let only these roles read the history. | `spinup g resource note body:text --role manager --history-role manager` |

The trail already hides columns whose names contain `password`, `passwd`, `secret`, `token`, `api_key`, `apikey`, `hash`, or `credential`.

```console
$ spinup g resource note body:text --audit-redact body --role manager --api-only --dry-run --diff | grep 'CREATE TRIGGER notes_audit '
+CREATE TRIGGER notes_audit AFTER INSERT OR UPDATE OR DELETE ON notes FOR EACH ROW EXECUTE FUNCTION audit_row_change('user_id', 'id', 'body');
```

The history roles default to the resource roles.
The history of a tenant resource shows only the events of the active tenant.
A member of another tenant gets 404 for the history of the row.
Only an operator reads the history of a shared resource.
The create, update, and delete handlers use `audit.InTx`, so the trail records who made each change.
The history route has the limits and the paging that [generate audit](generate-audit.md#read-the-history) describes.
For a table that already exists, use [`spinup g audit`](generate-audit.md).

## Add MCP tools

With the `mcp` module, `--mcp` also writes `api/internal/mcp/<plural>_tools.go`.
It has five tools: `list_<plural>`, `get_<name>`, `create_<name>`, `update_<name>`, and `delete_<name>`.
The list and get tools are read-only. The delete tool is marked destructive.

<!-- doctest: skip -->
```console
$ spinup g resource note body:text --mcp
```

Each tool calls the same handler as the REST route, so the tenant filter, validation, and the audit trail stay the same.
Each tool of a tenant resource first checks the tenant of the request.
A request with no tenant gets the tool error `The request has no tenant. Try: use an API key of a tenant.`
The tools get the `--role` list of the resource.
Without the `mcp` module, the generator fails and tells you to run `spinup module add mcp`.
See [generate mcp](generate-mcp.md) and [MCP server](../build/mcp.md).

## Options and tenants

This table gives the tenant rules of each option.
A tenant resource is the default in an app with the `auth` module.

| Option | Tenant resource | Shared resource (`--shared`) |
| --- | --- | --- |
| none | Each route needs a user with an active tenant. A member sees only the rows of the active tenant. | Each signed-in user reads. Only an operator writes. |
| `--role` | The guard covers all five routes. | The guard covers only the list and read routes. |
| `--audit` | The history shows the events of the active tenant. Another tenant gets 404. | Only an operator reads the history. |
| `--live` | The members of one tenant read one feed: `live.TenantKey("<plural>", user.TenantID)`. | All signed-in users read one feed: `live.SharedKey`. |
| `--mcp` | Each tool needs a request with a tenant. | The write tools give the 403 of the write routes. |
| `ref:<model>` | The parent must be in the same tenant, or be a shared table or `users`. | The parent cannot be a tenant table. |

## Reserved names

The names `doc`, `docs`, `openapi`, and `openapis` belong to the API reference page.
`g resource` and `g model` refuse them.
Use `document` for documents of your app.

```console
$ spinup g resource doc title:string
Error: generator "resource" failed: resource name "doc" is reserved for the API reference
  Try: choose another name, for example document
[exit 1]
```

## Run the tests

The handler tests need PostgreSQL.
They use the server in `DATABASE_URL` when it is set.

<!-- doctest: skip -->
```console
$ spinup db migrate up
$ cd api && go test ./...
```

## Troubleshooting

| Symptom | Cause and fix |
| --- | --- |
| `the table todos already exists` | A migration creates the table. Choose another name, or see [Change the resource later](#change-the-resource-later). |
| `resource name "doc" is reserved` | The name belongs to the API reference. Use another name. |
| `cannot generate a shared resource without the auth module` | Drop `--shared`, or add the `auth` module. |
| `cannot audit the resource because the audit module is missing` | Run `spinup module add audit`, or drop `--audit`. |
| `role "x" is not declared` | Add the role to `[auth]` and run `spinup g roles`. |
| `cannot reference x: the table has no tenant key (tenant_id, id).` | The table has only the old key. Run `spinup upgrade`, or add the column and the unique index in a migration. |
| `cannot reference x from the shared resource y` | A shared table cannot refer to a tenant table. Drop `--shared`, or remove the field. |
| `cannot read spinup.resources.toml: ...` | The resource list has a syntax error, an unknown key, or a shared table with no `reason`. Correct the file. |

## See also

- [generate](generate.md): preview, overwrite rules, and post-steps
- [generate page](generate-page.md): the pages of a resource
- [generate audit](generate-audit.md) and [generate roles](generate-roles.md)
- [Accounts and sign-in](../auth.md) and [Audit trail](../audit.md)
- Flag reference: [`generate resource`](../site/commands/generate-resource.md), [`generate model`](../site/commands/generate-model.md), [`generate handler`](../site/commands/generate-handler.md), [`generate migration`](../site/commands/generate-migration.md)

## Add live data

Add `--live` to generate a feed and publish each write in its transaction.
The app needs the `auth` and `live` modules.
The feed of a tenant resource uses the tenant scope and the roles of the resource.
The members of one tenant read one feed. A member of another tenant never gets its changes.
With `--shared`, all signed-in users with an allowed role read the same feed.

The generated list page calls `liveRefresh` when the app has the web module.
With `--api-only`, the generator omits the page.
An error during publishing rolls the transaction back.

For an existing resource, run [`spinup g live`](generate-live.md).
Follow its printed instructions to edit the handlers and the list page.

| Flag | What it does |
| --- | --- |
| `--live` | Publish live changes. Requires the `auth` and `live` modules. |
