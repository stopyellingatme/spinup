---
title: Upgrade matrix
parent: Contributing
nav_order: 4
---

# Upgrade matrix

This page has two jobs. It shows how to run the upgrade tests, and it shows how to review a template change.
If you change a template pack, go to [Review template changes](#review-template-changes) first.
For the user steps of an upgrade, read [Upgrade](../upgrading.md).

```sh
go test -race ./internal/upgrade/ -run 'Matrix|LockSchema'
```

Each pull request tests upgrades from the frozen apps in `testdata/corpus/`.
The matrix uses a temporary Git repository and the real upgrade runner.
It applies user edits, checks the exact conflicts, resolves them, and continues the upgrade.
It checks the final lock, preserved edits, tombstones, and clean Git state.
The build mode also runs `go build`, `go vet`, and `go test` in the upgraded API.

The current corpus is synthetic.
Real release corpora start at v0.3.
See `testdata/corpus/README.md` for the format and freeze procedure.

## Run the checks

Run these commands from the repository root:

```sh
go test -race ./internal/upgrade/ -run 'Matrix|LockSchema'
SPINUP_MATRIX_BUILD=1 go test -race ./internal/upgrade/ -run 'Matrix|LockSchema'
go test ./internal/templates/ -run PacksDigest
actionlint .github/workflows/ci.yml
make build lint
make doctest
```

The matrix sets `SPINUP_KIT_REPLACE` to the repository kit.
It uses the local Go toolchain and disables module downloads.
Before you run it, populate the module cache through the normal project installation procedure.
The CI workflow caches the kit dependencies before it starts the offline matrix.

The `upgrade` job of the [CI workflow](ci.md) requires at least 70% statement coverage in each selected package.
It includes `merge`, `upgrade`, `manifest`, and `migrate`, with their subpackages.
It prints each package percentage and fails if any package is below the threshold.

## Review template changes

`internal/templates/packs.digest` records one SHA-256 digest and one migration decision for each pack.
The digest includes every embedded file, including metadata and dotfiles.
The test sorts paths and hashes each path, content length, and content.
File boundaries use NUL delimiters.

After a template change, run:

```sh
SPINUP_GOLDEN_UPDATE=1 go test ./internal/templates/ -run PacksDigest
```

The update writes current digests.
It preserves the migration field for unchanged packs.
It writes `REVIEW` for new or changed packs and fails until you make a decision.

Review the pack diff and the upgrade effects.
Replace `REVIEW` with a registered migration ID when a codemod is necessary.
Use `none` when no codemod is necessary.
Explain the `none` decision in the pull request.
The initial digest baseline uses `none` because it introduces no template change.

Run the digest test again without the update variable.
Commit the template changes, reviewed digest decisions, and applicable corpus edits together.
Do not replace a frozen release tree to hide a regression.
The digest guard verifies a recorded decision.
Human review establishes whether that decision is correct.

## Generate a synthetic starting app

This example tests the generation commands in a temporary directory:

```console
$ spinup new corpus --api-only --module example.com/corpus --no-git
...
$ test -f corpus/spinup.lock
$ test -f corpus/api/internal/routes/routes.go
$ rm corpus/.env
$ test ! -e corpus/.env
```

Use the generated files as the synthetic tree when you deliberately refresh the development corpus.
Preserve dotfiles and file permissions when you copy them.
Refresh the schema fixtures only when their intended inputs change.

## Upgrade an app to roles

This section is a test reference with the user steps inside it.
App owners find the same steps in [Roles](../build/roles.md).

The roles cases are in `testdata/corpus/roles/`.
They use a small synthetic tree and the real Git merger.
They check existing users, an app migration at version 5, a `main.go` conflict, and custom roles.
The upgrade creates `api/db/kit/00005_users_role.sql` and `api/internal/roles/roles.gen.go`.
It preserves app files and `spinup.toml`.

Run the roles checks. `AuthUpgradeWarnings` tests the plan warnings, and `RolesUpgradeCorpus` runs the roles corpus:

```sh
go test -race ./internal/upgrade/... -run 'AuthUpgradeWarnings|RolesUpgradeCorpus'
make script RUN='upgrade_roles_*'
```

The script compiles the API without a database.
With `DATABASE_URL`, it applies the kit migration 5 and then the app migration 4.
It then resets the app migrations and checks that the kit migrations stay applied.
It checks that existing sessions read the default role.
It uses a recorder and needs no HTTP listener.
Set `DATABASE_URL` to run the database checks.

The kit migrations and the app migrations have separate version numbers (ADR 0028).
An app migration `00005_*.sql` does not clash with `api/db/kit/00005_users_role.sql`, and the plan shows no warning.
The kit accepts a pending migration below the highest applied version.

The plan stores each warning in the reason for the new file.
The JSON report also includes this reason.

If `[auth]` exists without `roles.gen.go`, the plan creates the default file and prints a note.
Run `spinup g roles` after the upgrade.
A custom `[auth]` does not change the template merge base.
No codemod is necessary for the `auth`, `web`, or `api` pack.
New files and the merge process handle these changes.
The behavior version stays at 1.

### Complete the auth configuration

Resolve a conflict in `api/cmd/api/main.go` before you start the new binary.
Import the app package `api/internal/roles` through its module path.
Parse `AUTH_REGISTRATION` with `auth.ParseRegistration` and handle its error.
Pass these options to `auth.New`:

```go
auth.WithRoles(roles.Set),
auth.WithRegistration(registration),
```

Register the operator command in `app.New`:

```go
app.WithCommand("user", auth.UserCommand(authn)),
```

Run `spinup doctor` to check the role file and the auth configuration.
The `roles-drift` check reports missing configuration in `main.go`.
If `main.go` keeps its previous configuration, the kit uses `auth.DefaultRoles()`.
Custom roles require `auth.WithRoles(roles.Set)`.

Run `spinup db migrate up` before you start the new binary.
The new auth queries need the `role` column.
An old schema causes login to fail with HTTP 500.
Deploy already migrates before it starts the new binary.

Assign an administrator to the existing app.
Run the app binary with `user set-role --email <email> --role <admin_role>`.
Then run the app binary with `user backfill`.
The first command assigns the administrator role from `[auth]`.
The second command assigns the default role to rows with an empty role.
It refuses when the default role equals the administrator role.

If `main.go` does not register `user`, use this SQL fallback:

```sql
UPDATE users SET role = '<admin_role>' WHERE email = lower('<email>');
```

Replace both placeholders with the app values.
Then add the command registration and run `user backfill`.
Before assignment, existing users have an empty stored role.
They read as the default role unless it equals the administrator role.
In that case, an empty role grants no role.

## Upgrade an app to the audit module

App owners find the user guide in [Audit trail](../audit.md).

The audit cases are in `testdata/corpus/audit/`.
They use the same small synthetic tree and the real Git merger as the roles cases.
The new template adds `api/db/kit/00005_users_role.sql`, `api/db/kit/00006_audit_events.sql`, and the audit wiring in `main.go`.
Each case checks the plan, the written files, and the doctor check `audit-wired`.

| Case | App state | Expected result |
| --- | --- | --- |
| `main-conflict` | The app changed the `auth.New` line of `main.go` | The plan reports a conflict on `api/cmd/api/main.go`. After you keep the app version, `audit-wired` warns. After you add the wiring, it passes. |
| `migration-clash` | The app owns `00006_create_notes.sql` | The plan creates the kit migrations 00005, then 00006. The plan has no warning, because the kit has its own numbers. |
| `resource-chain` | The app has resource migrations 00003 to 00006 | The plan creates the kit migrations 00005, then 00006. The plan has no warning. |
| `todo-shape` | The app has migrations 00001 to 00003, with no mail and no OIDC | The plan creates the kit migrations 00005, then 00006. The plan has no warning. |

A test also runs `module add audit` on an app with an app migration of the same number.
It checks that the preview has no clash warning, and it checks the `Next:` lines for `main.go`.
The `Next:` lines come from `modules.AuditNextSteps`.

Run the audit checks. `AuditUpgradeCorpus` runs the cases above, and `AuditModuleAddNextSteps` tests the `Next:` lines:

```sh
go test -race ./internal/upgrade/... -run 'AuditUpgradeCorpus|AuditModuleAddNextSteps'
make script RUN=audit_module
make script RUN=gen_audit
SPINUP_APP_GATE=1 make script RUN=app_gate_audit
SPINUP_APP_GATE=1 make script RUN=app_gate_pdf
```

The planner never renames a migration, because the app may have applied it.
The audit pack and the `api` pack need no codemod for a new app.
They add new files, and the 3-way merge handles the `main.go` change.

## Upgrade an app to the kit migration directory

The codemod `0003_kit_migrations` moves the pack migrations from `api/db/migrations/` to `api/db/kit/` (ADR 0028).
It runs before the plan, so the plan sees the kit paths on disk.
The packs `api`, `auth`, and `audit` record this codemod in `internal/templates/packs.digest`.
The codemod `0004_kit_testkit` rewrites the `testkit.DBWithMigrations` call in the test files of `api/`.

Run the checks:

```sh
go test -race ./internal/migrate/... ./internal/upgrade/...
make script RUN=upgrade_kit_migrations
```

The script moves a legacy app to the kit layout.
The corpus app in `testdata/corpus/kit-migrations/` has an app migration `00003_create_todos.sql`, and the script checks that this file stays.

## Upgrade an app across the removal of Node

A new app has one web mode: the Go binary serves a static SvelteKit app, and bun runs every JavaScript tool (ADR 0041).
An app from an earlier template can hold the answers `frontend_mode` and `package_manager` in its lock.
Two codemods move such an app across the cut.
They run when the upgrade crosses `migrate.RemoveNodeSince`.

- `0007_remove_node` runs before the plan. It drops the two answers. For a Node app and a pnpm app, it also deletes the seeds `web/pnpm-lock.yaml` and `web/pnpm-workspace.yaml`. The plan then removes their lock entries.
- `0008_remove_node_report` runs after the merge. It moves each SvelteKit server file and an edited `deploy/Dockerfile.web` to `web/node-removed/`. It never overwrites a file there. It prints a `Manual step:` line for each file and for each old name in `web/package.json` or an environment file.

| Old app | New app | Codemods |
| --- | --- | --- |
| Node mode with pnpm | embed with bun | `0007` drops the answers and deletes the pnpm seeds. `0008` moves the server files and prints the manual steps. |
| embed with pnpm | embed with bun | `0007` drops the answers and deletes the pnpm seeds. `0008` prints the manual steps of `web/package.json`, if any. |
| embed with bun | embed with bun | `0007` drops the answers only. |
| API only | API only | `0007` drops the answers, if the lock holds them. `0008` finds no `web/` directory and prints nothing. |

The 3-way merge changes the managed files, such as `deploy/compose.yml` and `web/package.json`.
The dependency step writes `web/bun.lock` with bun.
The doctor check `web-server-files` fails until the user deletes `web/node-removed/`.
The user guide is [Remove Node](../upgrade/remove-node.md).

The matrix corpus has no Node app, so the matrix does not select these codemods.
The scripts make an old Node app from the current packs and a rewritten lock.
`upgrade_remove_node` uses a stub bun. `upgrade_remove_node_bun` uses the real bun with no Node on `PATH`.
The harness gives each script `REMOVE_NODE_SINCE` and `REMOVE_NODE_BEFORE`, the version just below it.

Run the checks:

```sh
go test -race ./internal/migrate/... ./internal/upgrade/... -run 'RemoveNode'
make script RUN='upgrade_remove_node*'
```

## Upgrade an app to tenants

The codemod `0009_tenancy` moves the app tables to tenants (ADR 0043 section 15).
It runs before the merge when an upgrade crosses `migrate.TenancySince`.
The upgrade also runs it in the preview, before the worktree exists.

The codemod reads these inputs:

- The resource list `spinup.resources.toml`, through `internal/tenancy`. It never writes the list.
- The app migrations and the kit migrations of the new template version, for the tables and the migration number.
- The lock hashes, which tell it if the owner changed a generated file.
- The resource files, through `resource.ExistingFiles`, `resource.TenantTestFile`, and `resource.TenantSchemaTestFile`.

The codemod writes these files:

- One app migration `api/db/migrations/<n>_tenancy.sql`. `<n>` is one more than the highest app or kit number, and at least 00019.
- The files of each generated table that the owner did not change, with the bytes of `resource.ExistingFiles`.
- The isolation test `<table>_tenant_test.go` of each generated tenant table, and `tenant_schema_test.go`.
- The audit event schema `api/openapi/schemas/audit_event.yaml` with `tenant_id`, when the file has the old bytes or the hash of the lock. If the owner changed the file, the file stays, and the plan has a `Manual step:` line for it.

The upgrade writes the OpenAPI output and the sqlc output again before `go fix` and before the lock commit.

| Table | What the codemod does |
| --- | --- |
| Generated, scope `tenant` | The migration adds `tenant_id` and fills it with the personal tenant of `user_id`. The codemod replaces the resource files and adds the isolation test. |
| Generated, scope `shared` | The migration does not change the table. The codemod replaces the resource files with the shared form: writes need an operator. |
| Handwritten, scope `tenant` | The migration holds its statements. The codemod changes no code file of it. |
| Scope `manual` | The codemod changes nothing for the table. The plan has a `Manual step:` line for it. |
| Edited generated file | The file stays as a whole, byte for byte. The plan has a `Manual step:` line for it. The other files of the table change. |

The codemod stops the upgrade with an error in these cases:

- The resource list is missing. Run `spinup g tenancy`, check each scope, set `confirmed = true`, and commit the list.
- The list has `confirmed = false`.
- The list has no entry for a table of the app space.
- A table with the scope `tenant` has no `user_id` column. Give it the scope `manual`.

An app with no `auth` module, or with no table in the app space, needs no list.
The codemod writes nothing for it.
The migration has a `Down` part. It refuses the rollback when a row is in a tenant that is not the personal tenant of its maker.

The codemod `0010_tenancy_report` runs after the merge, with the same version window.
It never fails the upgrade and writes no file. It prints one `Manual step:` line for each of these:

- The maintenance stop for the deploy of this release.
- The operators: the SQL statement that lists the accounts with the admin role, and the command `user set-operator`.
- Each generated file of a `tenant` or `shared` table that has edits. It finds the files again with the lock hashes, as `0009_tenancy` does.
- Each table with the scope `manual`.
- The three statements of the audit backfill, only with the `audit` module.
- Each billing plan with the key `role`.

No state passes from `0009_tenancy` to `0010_tenancy_report`.
The two codemods split the lines:

| Line | Codemod |
| --- | --- |
| An edited resource file or a `manual` table, in the preview and in `--plan` | `0009_tenancy` |
| An edited resource file or a `manual` table, after the merge | `0010_tenancy_report` |
| `api/openapi/schemas/audit_event.yaml` and `tenant_schema_test.go` with edits | `0009_tenancy` only |
| The stop, the operators, the audit backfill, and billing | `0010_tenancy_report` only |

The preview before the confirmation hides each `Manual step:` line of `0010_tenancy_report`, as it does for `0008_remove_node_report` (`internal/upgrade/run_plan.go`).
So a run prints the line of an edited file or a `manual` table one time before the merge and one time after it.
`spinup upgrade --plan` prints the lines of both codemods.

The tests start from the frozen files of `testdata/corpus/tenancy/old/`.
The harness gives each script `TENANCY_SINCE` and `TENANCY_BEFORE`, the version just below it.
The script `upgrade_tenancy` makes an app with every module, runs both runs, checks the report lines, and checks the data with a database.

Run the checks:

```sh
go test -race ./internal/migrate/... ./internal/upgrade/... -run 'Tenancy'
make script RUN='upgrade_tenancy'
```

## See also

- [Upgrade](../upgrading.md), the user steps of an upgrade
- [Roles](../build/roles.md) and [Audit trail](../audit.md)
- [Release spinup](release.md)
- [Behavior versions](../policy/behavior-version.md)

## Add migration lint markers

The codemod `0006_migration_lint_markers` adds marker comments to unchanged kit migration files.
It reports customized files for a manual update.
