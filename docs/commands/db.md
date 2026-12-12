---
title: db — operate the database
parent: Command guides
---

# db — operate the database

`spinup db` runs the migrations of your app and manages the development database.
Use it to apply, create, and undo migrations, and to dump, restore, seed, or reset local data.

```console
$ spinup new todo --api-only --module example.com/todo --no-git --non-interactive
...
$ cd todo
$ spinup db new add_widgets
Created api/db/migrations/00002_add_widgets.sql
$ spinup db migrate --dry-run
go run ./cmd/api migrate up
```

| I want to ... | Run |
| --- | --- |
| Apply every pending migration | `spinup db migrate` |
| See which migrations ran | `spinup db status` |
| Create a migration file | `spinup db new <name>` |
| Check a migration for unsafe changes | [`spinup db lint`](db-lint.md) |
| Undo the last migration | `spinup db migrate down --i-know` |
| Undo and apply the last migration again | `spinup db redo --i-know` |
| Move to one version | `spinup db to <version>` |
| Open `psql` on the development database | `spinup db psql` |
| Save or load the development data | `spinup db dump`, `spinup db restore <file>` |
| Load sample rows | `spinup db seed` |
| Start again with an empty database | `spinup db reset` |
| Check the PostgreSQL version | `spinup db doctor` |
| Generate Go query code | `spinup db sqlc` |

The commands in the first group run the migrations through your app binary.
They read `DATABASE_URL` from the environment or from `.env`.
By default, `psql`, `dump`, `restore`, `seed`, `reset`, and `doctor` use the Docker Compose database of `spinup dev`.
For `dump` and `restore`, `--database-url` selects an explicit database through local PostgreSQL client tools.

## Apply migrations

Run `spinup db migrate` to apply every pending migration.
The command runs `go run ./cmd/api migrate up` in `api/` and shows its output.
Add `--dry-run` to print that command without running it.

<!-- doctest: requires-env DATABASE_URL -->
```console
$ spinup db migrate
...
```

Run `spinup db status` to list the applied and pending migrations.
Run `spinup db migrate status` to get the same answer.

```console
$ spinup db status --dry-run
go run ./cmd/api migrate status
```

The list has two parts. The kit migrations come first, with the prefix `kit`. Then come the migrations of your app.
The two parts have separate version numbers, so a kit migration and an app migration can have the same number.

<!-- doctest: skip -->
```console
$ spinup db status
applied  kit 00002_create_auth.sql
applied  kit 00005_users_role.sql
applied  00001_init.sql
applied  00003_create_todos.sql
```

The commands `spinup db new`, `spinup db redo`, and `spinup db to` work on the app migrations only.
Run `spinup db migrate kit <up|down|status|to <version>|version>` for the kit migrations.
A rollback (`down` or `to`) needs `--i-know`.

```console
$ spinup db migrate kit status --dry-run
go run ./cmd/api migrate kit status
$ spinup db migrate kit to 5 --i-know --dry-run
go run ./cmd/api migrate kit to 5
```
See [Kit migrations](../concepts.md#kit-migrations).

## Create a migration

Run `spinup db new <name>` to write an empty migration with a goose `Up` and `Down` section.
Use a snake case name.
The number follows the highest number in `api/db/migrations/` and `api/db/kit/`.
If another migration has the name, the command fails.

```console
$ spinup db new add_widgets
Error: Cannot name the migration
  the migration 00002_add_widgets.sql already has the name add_widgets
  Try: choose another name, or edit the migration 00002_add_widgets.sql
[exit 1]
```

Before you deploy the migration, run [`spinup db lint`](db-lint.md).

## Undo a migration

A migration that goes down can delete data.
So `down`, `redo`, and a `to` that moves down all need `--i-know`.

{: .warning }
`spinup db migrate down --i-know` rolls back the last migration. Data in a dropped column or table is gone.

```console
$ spinup db migrate down
Error: This rolls back the last migration and can lose data
  down requires explicit acknowledgement
  Try: spinup db migrate down --i-know
[exit 1]
$ spinup db migrate down --i-know --dry-run
go run ./cmd/api migrate down
```

Run `spinup db redo --i-know` to roll back the last migration and apply it again.
Use it while you write a migration.

```console
$ spinup db redo --i-know --dry-run
go run ./cmd/api migrate redo
```

Run `spinup db to <version>` to move up or down to one version.
A move down needs `--i-know`.
A dry run cannot read the database, so it treats every version below the newest file as a move down.

```console
$ spinup db to 1 --i-know --dry-run
go run ./cmd/api migrate to 1
```

## Choose an environment

`--env <name>` picks an environment from `spinup.toml`.
It only selects the protection guard.
It does not change `DATABASE_URL`, so the migration still runs against the database in your environment.

| Your `spinup.toml` has | What `--env` does |
| --- | --- |
| One environment, or `default_env` | You can omit `--env`. The command uses that environment. |
| Several environments and no `default_env` | You must pass `--env <name>`. |
| No environments | Omit `--env`. An explicit `--env` is an error. |

Before a `down` on a protected environment, type the environment name in a terminal.
Without a terminal, pass `--confirm-env <name>`.
In CI, set `CI=true` and pass `--yes`.
A dry run does not skip these checks.

```sh
spinup db migrate down --env production --i-know --confirm-env production
```

## Use the development database

These commands use the `postgres` service in `deploy/compose.dev.yml`, as user `app` on database `app`.
Start it first with `docker compose -f deploy/compose.dev.yml up -d`, or run `spinup dev`.
If Docker is missing, the command fails and says what to install.

```console
$ spinup db psql --dry-run
docker compose -f deploy/compose.dev.yml exec postgres psql -U app -d app
```

### Dump and restore

`spinup db dump [file]` writes a `pg_dump -Fc` archive.
The default file is `.spinup/dumps/app.dump`.
A failed dump keeps the old file.

`spinup db restore <file>` loads an archive with `pg_restore --clean --if-exists`.
It asks for confirmation in a terminal.
Without a terminal, pass `--yes`.

```console
$ spinup db dump backup.dump --dry-run
docker compose -f deploy/compose.dev.yml exec -T postgres pg_dump -U app -d app -Fc > backup.dump
$ touch backup.dump
$ spinup db restore backup.dump --dry-run --yes
docker compose -f deploy/compose.dev.yml exec -T postgres pg_restore -U app -d app --clean --if-exists < backup.dump
```

### Copy an explicit database

Use `--database-url` to copy between databases that you select.
Run these commands from a project with `spinup.toml`.
Install compatible PostgreSQL client tools on your machine.
The commands run local `pg_dump` and `pg_restore` directly.
They do not require Docker.

```sh
spinup db dump copy.dump --database-url "$SOURCE_DATABASE_URL" --non-interactive
spinup db restore copy.dump --database-url "$DESTINATION_DATABASE_URL" --yes --non-interactive
```

Set each variable to a `postgres://` or `postgresql://` URL with one host and a database name.
The URL can include credentials, libpq SSL parameters, and `connect_timeout`.
The commands reject unsupported parameters and parameters that override the target, such as `host`, `port`, or `dbname`.
The commands remove inherited `PG*` settings before they construct the connection environment.
They do not print credentials or the URL.

Setting `DATABASE_URL` alone does not change either command.
Without `--database-url`, both commands continue to use the development database through Docker Compose.

Only `localhost`, `127.0.0.1`, and `::1` count as local hosts.
For another host, pass `--allow-production` after you verify the target.
An explicit protected environment, or an environment named `production`, also requires `--allow-production`.
For a protected environment without a terminal, also pass `--confirm-env <name>`.
Restore still requires `--yes` without a terminal.
The `--yes` flag does not replace `--allow-production`.

```sh
spinup db restore copy.dump --database-url "$DESTINATION_DATABASE_URL" \
  --env production --allow-production --confirm-env production --yes --non-interactive
```

A direct dump uses the custom archive format and a private temporary file with mode `0600`.
The command publishes the archive only after success.
A failed dump preserves an existing archive.
Direct restore uses `--clean --if-exists --no-owner --no-acl --single-transaction --exit-on-error`.
If restore fails, the transaction preserves the destination schema and rows.

{: .warning }
Restore replaces archive objects in the selected database.
Verify the destination before you pass `--yes`.

Add `--dry-run` to validate the target and print the command without a database connection.
The protection and confirmation checks still apply.

```console
$ spinup db dump copy.dump --database-url postgres://127.0.0.1/source --non-interactive --dry-run
pg_dump --format=custom --no-password '--dbname=***' > copy.dump
```

### Seed sample rows

`spinup db seed` runs the files `api/db/seeds/*.sql` in name order.
If the directory has no files, the command tells you to add one.

```console
$ mkdir -p api/db/seeds
$ echo "INSERT INTO widgets (id) VALUES (1);" > api/db/seeds/01_widgets.sql
$ spinup db seed --dry-run
docker compose -f deploy/compose.dev.yml exec -T postgres psql -U app -d app -v ON_ERROR_STOP=1 -f - < api/db/seeds/01_widgets.sql
```

### Reset the database

`spinup db reset` drops and recreates the `public` schema, then runs `migrate up`.
It asks for confirmation in a terminal.
Without a terminal, pass `--yes`.

{: .warning }
`spinup db reset` deletes every row in the development database.

```console
$ spinup db reset --dry-run --yes
docker compose -f deploy/compose.dev.yml exec -T postgres psql -U app -d app -v ON_ERROR_STOP=1 -c 'DROP SCHEMA IF EXISTS public CASCADE; CREATE SCHEMA public;'
go run ./cmd/api migrate up
```

Without an explicit database URL, the development commands work only on a local database.
If `--env` names an environment other than `local`, `dev`, or `development`, they fail.

```console
$ spinup db reset --env production --yes
Error: Cannot reset the database
  spinup db reset works only on the local development database, and --env names "production"
  Try: omit --env to use the postgres service in deploy/compose.dev.yml
[exit 1]
```

### Check the PostgreSQL version

`spinup db doctor` reads the server version and lists the pending migrations as a warning.

| Server version | Result |
| --- | --- |
| 15 to 18 | Pass |
| 14 | Pass with a warning. This version is near its end of life. |
| 13 and older | Fail |
| 19 and newer | Fail. Generated apps do not support it yet. |

```console
$ spinup db doctor --dry-run
docker compose -f deploy/compose.dev.yml exec -T postgres psql -U app -d app -At -c 'SELECT current_setting('"'"'server_version_num'"'"')'
go run ./cmd/api migrate status
```

## Generate query code with sqlc

`spinup db sqlc` runs sqlc in `api/`.
It reads the schema from `api/db/migrations` and your queries from `api/db/queries`.
It writes the Go package `store` to `api/internal/store`.
A new app has no queries, so the command stops early and shows the next step.

```console
$ spinup db sqlc
No queries in api/db/queries, so sqlc has nothing to generate.
Try: spinup g resource <name> <field:type>...
```

## Flags

| Flag | Meaning | Example |
| --- | --- | --- |
| `--i-know` | Allow `db migrate down`, `db redo`, or a `db to` that moves down. | `spinup db redo --i-know` |
| `--database-url <url>` | Select an explicit database for `dump` or `restore` through local client tools. | `spinup db dump copy.dump --database-url "$SOURCE_DATABASE_URL"` |
| `--allow-production` | Permit a protected or non-local explicit database target. | `spinup db dump copy.dump --database-url "$SOURCE_DATABASE_URL" --allow-production` |
| `--env <name>` | Pick the environment and its protection guard. | `spinup db migrate down --env staging --i-know` |
| `--confirm-env <name>` | Confirm a protected environment without a terminal. | `--confirm-env staging` |
| `--yes`, `-y` | Confirm `reset`, `restore`, or a protected environment in CI. | `spinup db reset --yes` |
| `--dry-run` | Print the command and skip it. Guards still apply. | `spinup db migrate --dry-run` |
| `--dir`, `-C <dir>` | Find the project from this directory. | `spinup db status -C ~/code/todo` |
| `--json` | Print errors as JSON. `db lint` also prints its findings as JSON. App output keeps its format. | `spinup db lint --json` |

## Troubleshooting

| Symptom | Cause and fix |
| --- | --- |
| `down requires explicit acknowledgement` | Add `--i-know`. |
| `could not resolve environment` | `spinup.toml` has several environments. Pass `--env <name>`. |
| The command cannot find Docker | The development commands need Docker. Install it and start `deploy/compose.dev.yml`. |
| `DATABASE_URL` is empty | Set it in the environment or in `.env`. |
| The explicit target is protected or is not local | Verify the target, then pass `--allow-production`. |
| `pg_dump` or `pg_restore` is missing | Install compatible PostgreSQL client tools on your machine. |

## See also

- [db lint — check migrations](db-lint.md)
- [dev — run the local stack](dev.md)
- [Flag reference: db](../site/commands/db.md), [db migrate](../site/commands/db-migrate.md), [db to](../site/commands/db-to.md), [db restore](../site/commands/db-restore.md)
