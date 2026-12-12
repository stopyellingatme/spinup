---
title: Move to tenants
parent: Upgrade
nav_order: 2
---

# Move to tenants

spinup apps keep the data of each customer in a tenant.
A tenant is a group of accounts that share rows. Each account is a member of one or more tenants, with a role in each tenant.
Each query of a tenant table has an explicit `tenant_id` predicate. spinup uses no row-level security.
This page tells you how to move an app from the model before tenants, where each row belonged to one user.
The contract is ADR 0043 (`docs/adr/0043-tenancy.md`).

## Who must read this page

Read this page if your app has the `auth` module and its `spinup.lock` names a template version below `migrate.TenancySince`.
`spinup upgrade --plan` then lists the codemods `0009_tenancy` and `0010_tenancy_report`.
An app with no `auth` module, or with no table of its own, needs no resource list and no manual step.
The deploy of such an app still needs the maintenance stop when it has a kit module with data, such as `apikeys` or `billing`.

## What changes for the users of the app

- Each account becomes the admin of its own personal tenant. The data of the account moves into that tenant.
- A role belongs to a membership now. The role of each account becomes its role in its personal tenant.
- A resource with `--role <admin role>` is then open to each account, for the rows of its own tenant, because each account is the admin of its personal tenant. Check each route that you guard with the admin role.
- An operator is a member of your staff. Only an operator opens the pages under `/admin/`. No account is an operator after the upgrade. See [Operators after the upgrade](#operators-after-the-upgrade).
- An API key belongs to a tenant and has its own role. A key request has no email.
- With the `teams` module, the admin of a tenant can invite other accounts. Turn it on with `spinup module add teams`. See [Teams](../build/teams.md).

The upgrade also changes these points for you, the owner of the app:

- The deploy of this release needs a stop. See [The maintenance stop](#the-maintenance-stop).
- `spinup doctor --quick` and the checks before `spinup dev` do not run the two tenant checks `tenant-filter` and `tenant-schema`. `spinup doctor` and the verification of `spinup upgrade` run them.
- The upgrade writes the OpenAPI output and the TypeScript client again.
- An app with edited resource files gets a build failure or a doctor failure in the upgrade worktree, never a query without a tenant predicate.
- The number of the next app migration moves by seven. The next number is the highest number of the app migrations and the kit migrations, plus one.
- Each query of a tenant resource has one more predicate, and each tenant table has one more index.
- The column `users.role` and five kit columns stay in the database for one release, with no use. See [What a later release drops](#what-a-later-release-drops).

## Before the upgrade

1. Take a backup of each environment. The rollback of this release needs it in most cases. See [Backups](../backups-pgdump.md).
2. Commit your work. The upgrade needs a clean Git tree.
3. Run `spinup g tenancy`. It writes the resource list `spinup.resources.toml` with one entry for each table of your app. See [generate tenancy](../commands/generate-tenancy.md).
4. Read each entry. Each table has one of three scopes:

| Scope | Meaning |
| --- | --- |
| `tenant` | The rows belong to a tenant. The upgrade adds `tenant_id` and moves each row into the personal tenant of its `user_id`. |
| `shared` | The rows belong to no tenant. Each account reads them, and only an operator writes them. `reason` is required. |
| `manual` | You move the table by hand. `reason` is required. See [Manual tables](#manual-tables). |

5. Set `confirmed = true` at the top of the list.
6. Commit the list and the lock.

<!-- doctest: skip -->
```console
$ spinup backup now --env production
$ git status --short
$ spinup g tenancy
Created 1, updated 0 files
Next: check the scope of each table in spinup.resources.toml
Next: set confirmed = true and commit the file
$ git add spinup.resources.toml spinup.lock
$ git commit -m 'confirm the resource list'
```

A handwritten table with `user_id bigint NOT NULL REFERENCES users(id)` can get the scope `tenant`.
It needs a primary key on `id` alone or a unique key on `(user_id, id)`.
A handwritten table with no such column gets the scope `manual`. Change it to `shared` with a reason when the table has no data of a customer.

## The two runs

The first run of `spinup upgrade` finds no resource list. It stops before it writes a file, and it makes no worktree:

```text
Error: cannot move the app to tenants: spinup.resources.toml is missing.
  Try: run spinup g tenancy, check the scope of each table, set confirmed = true, commit the file, then run spinup upgrade again.
```

Do the steps of [Before the upgrade](#before-the-upgrade), then run the upgrade again.
The second run also stops in the preview for these two errors:

```text
Error: cannot move the app to tenants: the resource list is not confirmed.
  Try: check the scope of each table in spinup.resources.toml, set confirmed = true, commit the file, then run spinup upgrade again.
Error: cannot move the app to tenants: the resource list has no entry for the table imports.
  Try: run spinup g tenancy, check the new entry, commit the file, then run spinup upgrade again.
```

A table with the scope `tenant` and no `user_id` column also stops the upgrade. Give it the scope `manual`.
`spinup upgrade --plan` shows the same errors and the same changes as the run.

<!-- doctest: skip -->
```console
$ spinup upgrade --plan
$ spinup upgrade --yes
```

## What the codemod writes

The codemod `0009_tenancy` runs before the merge. For each table with the scope `tenant`, it writes:

- One app migration `api/db/migrations/<n>_tenancy.sql`. `<n>` is at least `00019`. The migration adds `tenant_id`, fills it with the personal tenant of `user_id`, and adds the tenant key `(tenant_id, id)`.
- The files of each generated table that you did not change: the query file, the handler, the CRUD test, and the OpenAPI files. With them, the History handler, the live feed, and the MCP tool of the table, if the table has them.
- The isolation test `<table>_tenant_test.go` of each generated table, and `tenant_schema_test.go`.

An earlier app migration can already have an index that the migration needs, such as `notes_user_id_idx` on `notes (user_id)`.
The migration then does not make the index again, and its `Down` part does not drop it. An index of another name on the same columns also counts.
If an object of another shape has the name, the codemod stops with an error that names the object. Rename the object in a new app migration, or give the table the scope `manual`.
The migration quotes the name of a table, a column, an index, or a constraint when PostgreSQL needs quotes for it, such as `"Imports"`.

For a generated table with the scope `shared`, it writes the shared form: each write operation needs an operator.
The upgrade then writes the OpenAPI output, the Go types, the TypeScript client, and the sqlc output again.

The codemod `0010_tenancy_report` runs after the merge. It writes no file.
It prints one `Manual step:` line for each step that needs you. Each line names a section of this page.

```text
Manual step: stop the app for the deploy of this release: migrate up moves the data to tenants, and the old version cannot write the new tables (see docs/upgrade/tenancy.md, "maintenance stop")
Manual step: name the operators: no account is an operator after the move, so each page under /admin/ answers 403. List the accounts that held the admin role with SELECT email FROM users WHERE role = 'manager' ORDER BY email; Then run go run ./cmd/api user set-operator --email <email> in api/ for each account of your staff (see docs/upgrade/tenancy.md, "operators")
```

## Edited files

The codemod replaces a generated file only when its bytes match the hash in `spinup.lock`.
A file that you changed stays as it is, byte for byte. The codemod never changes a part of a file.
The preview and the report name each such file:

```text
Manual step: move api/db/queries/notes.sql to tenants by hand: the file has edits, so the upgrade did not replace it (see docs/upgrade/tenancy.md, "edited files")
```

The report also names `api/openapi/schemas/audit_event.yaml` and `api/internal/handlers/tenant_schema_test.go` when you changed them.
In `audit_event.yaml`, add the property `tenant_id` (type `integer`, format `int64`) to `AuditEvent`. In `tenant_schema_test.go`, name each shared table of `spinup.resources.toml`.

An edited file fails closed:

- An edited query file keeps the old parameters, and the new handler does not compile against them. The upgrade stops at `go fix` with `upgrade GoFix failed`.
- An edited handler does not compile against the new sqlc output.
- The doctor check `tenant-filter` fails on each statement with no tenant predicate.

Move each file by hand in the upgrade worktree `.spinup/upgrade/<version>/`:

1. Open a file of the same kind that the upgrade replaced, such as the query file of another tenant table. Use it as the pattern.
2. Add the tenant predicate to each statement: `WHERE tenant_id = sqlc.arg(tenant_id)`. Add `tenant_id` to each insert.
3. Read the tenant in the handler with `auth.TenantFrom` and pass it to each query.
4. Commit the change in the worktree, then continue the upgrade.

<!-- doctest: skip -->
```console
$ cd .spinup/upgrade/<version>
$ spinup doctor
$ git commit -am 'move the notes queries to tenants'
$ cd ../../..
$ spinup upgrade --continue
```

The isolation test `<table>_tenant_test.go` proves the file that you moved. It reads a row of one tenant with an account of another tenant and expects 404.

## Isolation tests

The codemod renders the isolation test `<table>_tenant_test.go` of each generated tenant table from the app after the migration.
If it cannot render the test, it writes no file. The preview and the report name the test and the reason:

```text
Manual step: write the isolation test api/internal/handlers/projects_tenant_test.go of projects by hand: spinup cannot render it: cannot read the Get guard for projects (see docs/upgrade/tenancy.md, "isolation tests")
```

Write the test by hand in the upgrade worktree, or after the merge:

1. Correct the cause that the line names. In this example, the handler of `projects` has no function `GetProject`.
2. Copy the isolation test of another tenant table, such as `notes_tenant_test.go`. Change the table, the routes, and the fields.
3. Run the test with a database: `go test ./internal/handlers/ -run TenantIsolation` in `api/`.

The test makes a row in one tenant, reads the row with an account of another tenant, and expects 404.
If the codemod cannot render the other files of a table, the preview names each file. Move each file by hand, as for an edited file.

## Manual tables

The codemod changes nothing for a table with the scope `manual`. The report names it:

```text
Manual step: move the table imports to tenants by hand, then set its scope in spinup.resources.toml (see docs/upgrade/tenancy.md, "manual tables")
```

Until you move the table, the doctor check `tenant-schema` warns on it, and the generated test `TestTenantSchema` fails for it.
Write a new app migration for the table. Copy this pattern and change the table name. The kit migrations run first, so the table `tenants` and the personal tenants exist.
The statement `UPDATE` needs a column that gives the account of each row. Here it is `user_id`.

```sql
-- +goose Up
ALTER TABLE imports DISABLE TRIGGER USER;
ALTER TABLE imports ADD COLUMN tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE;
UPDATE imports AS r SET tenant_id = t.id FROM tenants AS t WHERE t.personal_user_id = r.user_id;
ALTER TABLE imports ALTER COLUMN tenant_id SET NOT NULL;
CREATE UNIQUE INDEX imports_tenant_id_id_idx ON imports (tenant_id, id);
CREATE INDEX imports_user_id_idx ON imports (user_id);
ALTER TABLE imports ENABLE TRIGGER USER;
```

`DISABLE TRIGGER USER` stops the audit trigger for the backfill, so the backfill writes no audit event.
Then add the tenant predicate to each query of the table, and set the scope of the table to `tenant` in `spinup.resources.toml`.
If the table has no data of a customer, set its scope to `shared` with a reason in place of a migration.

## The maintenance stop

The deploy of this release stops the app, runs `migrate up`, and starts the new version.
`migrate up` runs the kit migrations first, then the app migrations.
Four kit tables get a new primary key, and each app table gets a new column that is not null. The old binary cannot write either form, so it must not run during the move.
Each migration is one transaction with one `UPDATE` for each table. For the data of an app on one VM, the stop is short.

Run `migrate up` with the role that owns the tables. That is the role that ran the earlier migrations.

Measure the stop on a copy of the database before the deploy:

<!-- doctest: skip -->
```console
$ pg_dump --format=custom --file=prod.dump "$PRODUCTION_DATABASE_URL"
$ createdb tenancy_copy
$ pg_restore --no-owner --dbname=tenancy_copy prod.dump
$ cd api
$ time DATABASE_URL=postgres:///tenancy_copy go run ./cmd/api migrate up
```

Then do the deploy:

1. Stop the API and the worker on the VM.
2. Take a backup.
3. Run `spinup deploy`. It runs `migrate up` before it starts the new version.

<!-- doctest: skip -->
```console
$ spinup server ssh --env production
$ docker stop $(docker ps --filter name=api --filter name=worker --quiet)
$ exit
$ spinup backup now --env production
$ spinup deploy --env production
```

## Operators after the upgrade

No account is an operator after the migrations. Until you name one, each page under `/admin/` answers 403 for each account.
Only the app binary sets the operator mark. A migration cannot know which admin of the old app is a member of your staff.

List the accounts that held the admin role of `[auth]`. Then name each member of your staff:

<!-- doctest: skip -->
```console
$ psql "$DATABASE_URL" -c "SELECT email FROM users WHERE role = 'manager' ORDER BY email;"
$ cd api
$ go run ./cmd/api user set-operator --email ada@example.com --reason 'staff after the tenancy move'
operator on ada@example.com
```

On the server, run the command in the API container. See [Run a command on the server](../reference/app-commands.md#run-a-command-on-the-server).

## Audit backfill

With the `audit` module, the kit migration `00013` gives each old event the personal tenant of its owner.
It disables the trigger `audit_events_immutable` for the backfill. Some hosts refuse `DISABLE TRIGGER` to the owner of the table.
On such a host, `migrate up` goes on and prints this notice:

```text
audit: the tenant backfill of old events was skipped
```

Old events then have no tenant, and the History page of a tenant does not show them.
Run these three statements in one transaction, with a role that can disable the trigger:

```sql
BEGIN;
ALTER TABLE audit_events DISABLE TRIGGER audit_events_immutable;
UPDATE audit_events AS e SET tenant_id = t.id FROM tenants AS t WHERE e.tenant_id IS NULL AND e.owner_id IS NOT NULL AND t.personal_user_id = e.owner_id;
ALTER TABLE audit_events ENABLE TRIGGER audit_events_immutable;
COMMIT;
```

An event with no owner, such as an event of a shared table or a flag, keeps an empty tenant. Only an operator reads it.

## API keys

- Each key moves into the personal tenant of its maker. It gets the role of its maker, so it gets no new rights.
- A key keeps its role after that. A key works after its maker leaves the tenant, until an admin of the tenant revokes it.
- The plan of an account moves to its personal tenant. The quotas and the key limit count for the tenant.
- The operator routes use the tenant: `PUT /api/admin/apikeys/tenants/{id}/plan` replaces the route with the email.
- The `apikeys` command takes `--tenant ID` in place of an email. See [apikeys](../reference/app-commands.md#apikeys).
- A key request has no email. An audit event of a key request has the maker in `actor_id` and no `actor_email`.

See [API keys](../build/api-keys.md).

## Flags

- The rules of each account stay.
- A flag can have a rule for each tenant. A rule of an account is above a rule of its tenant.
- A flag can turn on for each operator: `flags set KEY --operators=true`.
- The routes under `/api/admin/flags` and the page `/admin/flags` need an operator.

See [Feature flags](../build/flags.md) and [flags](../reference/app-commands.md#flags).

## Billing

- The tenant is the Stripe customer. The customer, the subscriptions, the entitlement, and the usage reports of an account move to its personal tenant. Each Stripe customer ID stays.
- The routes for Checkout, the Customer Portal, and the sync need the admin role of the active tenant.
- A Checkout that started before the stop and returns after it fails the return check. The webhook still applies its subscription.
- A plan grants an entitlement to the tenant and nothing else. The key `role` of a plan in `[billing]` has no effect. The doctor check `billing-drift` warns on it, and the report names it.
- The `billing status` and `billing sync` commands take `--tenant ID` in place of an email. See [billing](../reference/app-commands.md#billing).

Remove the key `role` from each plan. Guard each route that used the plan role with `billing.Require`. See [Billing](../build/billing.md).

```text
Manual step: remove the key role from the plan team in spinup.toml: a plan role has no effect after the move. Guard the route with billing.Require (see docs/upgrade/tenancy.md, "billing")
```

## Rollback

`migrate down` for the app file and `migrate kit` down to `00011` restore the old schema only while the old schema can hold the data.
Each `Down` part checks the data first. It refuses with an exception when it cannot, and it changes nothing.
The rollback works only when all these conditions are true:

- Each tenant is a personal tenant, and each account is a member of its own personal tenant only. No account accepted an invitation, and no operator added a member.
- Each row of a tenant table, and each API key, is in the personal tenant of its maker.
- No kit row has an empty `user_id`. The new version wrote no plan row and no billing row.

A rollback that passes still loses the operator marks, the tenant names, the tenant rules of flags, the open invitations, and the role of each API key.
Run the steps with the new binary, then start the old release:

<!-- doctest: skip -->
```console
$ go run ./cmd/api migrate down
$ go run ./cmd/api migrate kit to 11
$ spinup rollback --env production
```

`migrate down` rolls back only the last app migration. If you added an app migration after the tenancy file, roll it back first.
In each other case, restore the backup that you took in the stop. See [restore](../commands/restore.md).

## What a later release drops

A later release, with its own ADR, drops these columns and fields:

- `users.role`. A role is a membership role now.
- The five old kit columns `user_id` of `api_key_plans`, `billing_customers`, `billing_subscriptions`, `billing_entitlements`, and `billing_usage_reports`. The new code does not write them.
- The field `Plan.Role` of `kit/x/billing`.

The app tables keep `user_id` as the maker column. A kit migration cannot drop a column of an app table.
The drop of `billing_usage_reports.user_id` waits until each row with a `user_id` is older than the meter event window of Stripe (35 days).

## See also

- [Upgrade](../upgrading.md)
- [generate tenancy](../commands/generate-tenancy.md)
- [Teams](../build/teams.md)
- [Doctor checks](../reference/doctor-checks.md)
- [App binary commands](../reference/app-commands.md)
