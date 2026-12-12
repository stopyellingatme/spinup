---
title: Upgrade
nav_order: 6
has_children: true
---

# Upgrade

Three things have versions: the spinup CLI, the templates your app was generated from, and the kit library your API imports.
`spinup upgrade` moves the templates, and the kit with them, to a new version on a Git branch. Your main checkout never changes until you merge.

```console
$ spinup new todo --api-only --module example.com/todo --no-git --non-interactive
...
$ cd todo
$ spinup upgrade --plan
Already up to date.
```

## Upgrade in four steps

1. Update the CLI: `spinup self-update`.
2. Preview: `spinup upgrade --plan`.
3. Apply on a branch: `spinup upgrade --yes`.
4. Merge the branch that the command prints.

<!-- doctest: skip -->
```console
$ spinup self-update
...
$ git status --short            # must be clean
$ spinup upgrade --plan
...
$ spinup upgrade --yes
...
$ git merge spinup/upgrade-0.12.0
```

## Check your versions

| What | Command | Where it is recorded |
| --- | --- | --- |
| The CLI | `spinup version` | Your machine. |
| The templates of your app | `grep template_version spinup.lock` | `spinup.lock` |
| The kit | `grep kit api/go.mod` | `api/go.mod` |
| The newest release | `spinup version --check` | GitHub releases |

```console
$ spinup version
...
```

`spinup releases` is not a version list. It shows the release history of a deployed environment. See [deploy](commands/deploy.md).

<!-- doctest: skip -->
```console
$ spinup version --check
...
$ spinup self-update --check
...
```

## Update the CLI

`spinup self-update` installs the newest stable release. It checks the SHA-256 sum, and the cosign signature when `cosign` is installed.

<!-- doctest: skip -->
```console
$ spinup self-update
$ spinup self-update --channel next
$ spinup self-update --version 0.10.0
$ spinup self-update --require-signature
```

If Homebrew installed spinup, run `brew upgrade --cask spinup`. The command prints this hint for you.
The CLI looks for a new release at most once a day and prints a notice on stderr. Set `SPINUP_NO_UPDATE_CHECK=1` to turn the notice off.
The CLI warns when its version differs from the version that wrote `spinup.lock`.
Set `SPINUP_NO_PIN_NOTICE=1` to turn this warning off.
See [self-update](commands/self-update.md).

## Upgrade the app

### 1. Plan

```console
$ spinup upgrade --plan
Already up to date.
```

When a newer version exists, the plan lists each file as `merge`, `overwrite`, `create`, `keep`, or `unchanged`.
It also prints notes from the kit for steps you must do by hand, such as running a migration.
The plan writes `.spinup/plan.json` and changes no project file.

### 2. Apply

Commit your work first. The upgrade needs a clean checkout, Git 2.44 or later, and a valid `spinup.lock`.
A generated app already ignores `.spinup/` in `.gitignore`.

<!-- doctest: skip -->
```console
$ spinup upgrade --yes
...
```

spinup creates the branch `spinup/upgrade-<version>` in a separate worktree at `.spinup/upgrade/<version>`.
It applies the template changes, runs codemods, updates the Go and bun dependencies (`bun install --lockfile-only` in `web/`), and then builds and tests the result.

Before verification, it regenerates billing, API keys, flags, and roles from `spinup.toml` for the modules that your app has.
It also rebuilds MCP registrations from the tool files in `api/internal/mcp/`.
It rebuilds `api/internal/live/feeds_gen.go` from the feed files in `api/internal/live/`, so each live feed stays registered.
An app with no live feed gets `feeds_gen.go` from the template. `spinup module add` does the same steps.
The lock records these outputs, so `spinup check` accepts the generated files without a manual generation step.
If a generator fails, the upgrade stops and names the generator command that helps you correct the inputs.

The upgrade reports a conflict if you edited a generated file after spinup last wrote it.
It keeps your content and names the generator command in a `Try:` line.
Run that command in the worktree.
Run `spinup upgrade --continue --yes` from the main checkout.

If you want to replace your edits, abort the upgrade.
Restart the upgrade with `--force-managed`.
An ejected generated file stays unchanged, even with `--force-managed`.
The plan lists it as `keep` with the reason `ejected: generator skipped`.

Each step is its own commit, so you can read the history.
Use `--to <version>` for an exact target. Without it, spinup picks the newest version it can load.
If you skip several releases, the upgrade steps through each minor release in turn.

### 3. Resolve conflicts

If you changed a file that the new template also changed, spinup merges both. When the merge cannot decide, it exits with code 3 and lists the files.

<!-- doctest: skip -->
```console
$ spinup upgrade --yes
...
[exit 3]
$ git -C .spinup/upgrade/0.12.0 diff --name-only --diff-filter=U
api/cmd/api/main.go
```

1. Open each listed file in the worktree. Edit out the `<<<<<<<`, `=======`, and `>>>>>>>` lines. Keep the code you want.
2. From the main checkout, not the worktree, run `spinup upgrade --continue --yes`.

To give up, run `spinup upgrade --abort --yes`. It removes the worktree and the branch.

### 4. Merge

<!-- doctest: skip -->
```console
$ git merge spinup/upgrade-0.12.0
$ git worktree remove .spinup/upgrade/0.12.0
$ spinup db migrate up
```

Run `spinup db migrate up` if the plan mentioned a migration. Then run `spinup dev` or your tests.

### Upgrade from a version that has no kit migration directory

Older versions put the migrations of the modules (`auth`, `audit`) in `api/db/migrations/`. The upgrade moves them to `api/db/kit/` (ADR 0028) and keeps your own migrations where they are.
After you merge the branch, run `spinup db migrate up` once in every database. The first run moves the applied rows of the module migrations to their own version table.
It prints one line for each row to standard error:

<!-- doctest: skip -->
```console
$ spinup db migrate up
adopted  kit 00002_create_auth.sql
migrate: no pending migrations
```

No migration runs twice. If you renamed a module migration, the upgrade stops with a manual step. See [A kit migration is in api/db/migrations](troubleshooting.md#a-kit-migration-is-in-apidbmigrations).
Deploy runs `migrate up` before it starts the new binary, so a deploy does the same move.

### Upgrade flags

| Flag | Use it to ... | Example |
| --- | --- | --- |
| `--plan` | Preview and change nothing. | `spinup upgrade --plan` |
| `--to` | Pick a version. | `spinup upgrade --to 0.12.0 --yes` |
| `--continue` | Resume after you fix conflicts. | `spinup upgrade --continue --yes` |
| `--abort` | Remove the worktree and branch. | `spinup upgrade --abort --yes` |
| `--force-managed` | Overwrite managed files that you edited. | `spinup upgrade --force-managed --yes` |
| `--no-verify` | Skip the build and test pass. | `spinup upgrade --no-verify --yes` |
| `--commit-conflicts` | Commit conflict markers and fix them later. | `spinup upgrade --commit-conflicts --yes` |
| `--allow-dirty` | Upgrade while the main checkout has changes. The worktree still starts from `HEAD`. | `spinup upgrade --allow-dirty --yes` |
| `--ui` | Merge new shadcn-svelte components. | `spinup upgrade --ui --yes` |
| `--offline` | Never download templates. | `spinup upgrade --offline --plan` |

### Codemods and the kit

A codemod is a small script that edits your code for a breaking change, such as a renamed import.
The upgrade runs codemods before and after the template merge. Each one prints its ID and what it does.
The lock records the codemods that ran, so none runs twice.

The kit moves with the app. For a release version, the upgrade sets the kit requirement in `api/go.mod` to the same version.
If you point the kit at a local directory for development, set `SPINUP_KIT_REPLACE`. The upgrade keeps that replacement.
The kit changes a default only when you raise `behavior_version` in `spinup.toml`, so an upgrade does not change how your app behaves.
See [Kit compatibility](policy/kit-compat.md) and [Behavior versions](policy/behavior-version.md).

### Move an app away from Node.js

An app from before template `0.1.0-alpha.1207` can hold a web app from before the removal of Node.js. spinup no longer supports that web app.
The upgrade runs the codemods `0007_remove_node` and `0008_remove_node_report` for such an app. They drop the old answers and move the server files to `web/node-removed/`.
Then follow the guide [Remove Node](upgrade/remove-node.md).

### Move an app to tenants

An app with the `auth` module from before `migrate.TenancySince` keeps the rows of each user apart by `user_id`. spinup apps now keep them in tenants.
The upgrade runs the codemods `0009_tenancy` and `0010_tenancy_report` for such an app. They need the resource list `spinup.resources.toml` from `spinup g tenancy`, confirmed and committed.
The deploy of this release needs a maintenance stop, and no account is an operator after it.
Follow the guide [Move to tenants](upgrade/tenancy.md).

### Update UI components

The shadcn-svelte components are seed files, so a normal upgrade keeps them. Add `--ui` to merge new component versions:

<!-- doctest: skip -->
```console
$ spinup upgrade --ui --yes
```

## What happens to your edits

Each template file has a class. The class decides what an upgrade does with your changes.

| Class | Meaning | Upgrade | Your edits |
| --- | --- | --- | --- |
| `managed` | spinup owns it. | Replaced if you did not edit it. Merged if you did. | `--force-managed` overwrites them. `spinup check` reports drift (exit 4). |
| `scaffold` | Starts from a template, then you own it. | Merged with a three-way merge. | Kept. Conflicts may need you. |
| `seed` | Created once. | Never touched. | Yours. |

If you edited a managed file, such as `deploy/compose.yml` for a CDN or a trusted proxy, the merge can conflict.
Resolve it like any other conflict. Use `eject` below to stop the merges for that file.

Three commands let you change the class or undo an edit:

```sh
spinup diff
spinup eject deploy/compose.yml
spinup restore deploy/compose.yml --force
```

| Command | Effect | Example |
| --- | --- | --- |
| `spinup diff [path]` | Show how your files differ from the template. | `spinup diff deploy/compose.yml` |
| `spinup eject <path>` | Take ownership of a managed file. It becomes scaffold. | `spinup eject deploy/compose.yml` |
| `spinup restore <path>` | Write the template version back. `--force` replaces your edits. | `spinup restore deploy/compose.yml --force` |
| `spinup check` | Fail with exit code 4 if a managed file drifted, or if a newer template exists. For CI. | `spinup check` |

If you edit a managed file, `spinup check` fails and suggests `eject` or `restore`.
Eject when you want to keep the edit. Restore when you do not.
See [diff](commands/diff.md), [eject](commands/eject.md), [restore](commands/restore.md), and [check](commands/check.md).

## Add modules

A module is an optional feature, such as `jobs`, `mail`, or `monitoring`.

```console
$ spinup module list
...
$ spinup module add jobs --dry-run --yes --non-interactive
...
```

`spinup module add <name>` works like an upgrade. It creates a branch `spinup/module-<names>` in a worktree, and you merge it.
It also adds required modules. Conflicts exit with code 3, and `--continue` and `--abort` work the same way.
Some modules ask questions, such as `--monitoring-profile`. In a script, pass the flag and `--non-interactive`.

spinup has no `module remove`, because module files can hold your data. To drop a module, delete its files and remove its name from `modules` in `spinup.toml`.
See [module](commands/module.md).

## Add a new module to an existing app

A new release of spinup can bring a module that did not exist when you made your app, such as `webhooks`.
`spinup module add` reads the template version in `spinup.lock`, so upgrade the app first:

1. Run `spinup upgrade --plan`, then `spinup upgrade --yes`. The app gets a template version and a kit version that hold the module.
2. Run `spinup module add <name> --yes --non-interactive`, then merge the branch `spinup/module-<name>`.
3. Review the files that hold the wiring of the module. For `webhooks`, these are `api/cmd/api/main.go` and `api/cmd/worker/main.go`.
4. Run `spinup db migrate up` when the module has a migration.
5. Run `spinup doctor`. For `webhooks`, the check `webhooks-wired` proves the wiring.

The module can change a file that you already have, such as a `main.go` file. `module add` uses the rule of an upgrade for it:

- If you did not edit the file, spinup writes it again from the new template, with the wiring of the module.
- If you edited the file, spinup does a three-way merge. A clean merge adds the wiring next to your edits.
- If the merge cannot join the two sides, the command stops with a conflict, and you resolve it.

Step 3 is a review, not a paste. After a clean write or a clean merge, add nothing.
After a conflict, or when your app keeps its wiring in another file, add only the missing lines.
The `Next:` lines of `module add` show each line of the wiring. They come at the end of the output, after the `git merge` line.
Do not paste a line that is already present.
See [Signed webhooks](build/webhooks.md#add-webhooks-to-an-existing-app) for an example.

## Upgrade PostgreSQL

A PostgreSQL upgrade is a separate operation on the VM. It is not part of `spinup upgrade`.

The major upgrade examples assume that the VM runs PostgreSQL 17. A new app already runs 18 and needs no major upgrade.
The target must be higher than the running major. To read the running major, print the plan of a minor upgrade.
Its second step reads `SHOW server_version` on the VM.

| Upgrade | Command | Downtime |
| --- | --- | --- |
| Minor (patch level) | `spinup maintenance pg-minor-upgrade --env production` | One restart. |
| Major, by dump and restore | `spinup maintenance pg-major-upgrade --env production --to 18 --i-know` | The app is down while it copies. |
| Major, in place | `spinup maintenance pg-upgrade-in-place --env production --to 18 --i-know` | The app is down during the upgrade. |

{: .warning }
A major upgrade stops the app. Run it in your maintenance window with `--plan` first, and make sure a recent backup exists.

<!-- doctest: skip -->
```console
$ spinup maintenance pg-minor-upgrade --env production --plan
...
$ spinup maintenance pg-major-upgrade --env production --to 18 --plan
...
```

See [PostgreSQL upgrades](commands/maintenance-pg.md) and [In-place PostgreSQL upgrades](commands/maintenance-pgupgrade.md).

## Checklist

1. Read the release notes. Run `spinup version --check`.
2. If the app has the `backups` module, take a backup: `spinup backup now --env production`.
3. Update the CLI: `spinup self-update`.
4. Commit your work, so `git status` is clean.
5. Run `spinup upgrade --plan`.
6. Run `spinup upgrade --yes`. Resolve conflicts, then `spinup upgrade --continue --yes`.
7. Merge the branch. Run `spinup db migrate up`.
8. Run `spinup check` and your tests.
9. Deploy to staging first: `spinup deploy --env staging`.
10. Deploy to production: `spinup deploy --env production`.

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| The upgrade says the checkout is dirty. | You have uncommitted changes. | Commit or stash them. |
| Exit code 3. | A conflict. | Resolve the files in the worktree, then `--continue`. |
| Verification fails. | The merged code does not build or test. | Fix it in the worktree, then `--continue`. The commits stay for you to read. |
| The upgrade cannot download a template. | You are offline. | Run `spinup cache warm` when online, then use `--offline`. |
| `spinup check` exits 4 after the merge. | A managed file differs from the lock. | Run `spinup diff`, then `eject` or `restore`. |
| `spinup check` exits 4 after `self-update`, with no edits. | A newer template version exists. | Run `spinup upgrade`, or pass `--allow-behind` to `check`. |
| A kit replace points to a missing directory. | `SPINUP_KIT_REPLACE` or `api/go.mod` has a bad path. | Fix the path or remove the replace. |

## See also

- [upgrade](commands/upgrade.md) and [self-update](commands/self-update.md) for every detail.
- [Support policy](policy/support.md) and [Kit compatibility](policy/kit-compat.md).
- Flag reference: [upgrade](site/commands/upgrade.md), [self-update](site/commands/self-update.md), [module add](site/commands/module-add.md), [version](site/commands/version.md).
- [Backups with WAL-G](backups-walg.md) and [Backups with pg_dump](backups-pgdump.md) before a risky upgrade.

The codemod `0006_migration_lint_markers` adds lint markers to unchanged kit migrations.
If you changed a kit migration, add the reported marker by hand before each unmarked dynamic SQL block.
