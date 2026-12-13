---
title: backup — back up the database
parent: Command guides
---

# backup: back up the database

`spinup backup` takes, lists, checks, and removes backups of the production database.
It runs on the VM through SSH, so use it after your first deploy.

```sh
spinup backup now --env production
```

```console
$ spinup backup --help
...
Available Commands:
  deletions   Copy the tenant delete list between this machine and the VM
  list        List the backups in the repository
  now         Take a backup now and print its label, size, and duration
  prune       Apply backup retention and list the remaining backups
  restore     Restore a backup into a new or live database
  schedule    Install or remove backup timers on the VM
  status      Show the repository status and the last backup
  verify      Restore a backup in isolation and check the database
...
```

Every `backup` command needs `--env`, for example `--env production`.
Use `--dir` (or `-C`) to run the command for a project in another directory:

```sh
spinup backup list --env production -C ~/code/todo
```

## Pick a command

| I want to ... | Run | Read |
| --- | --- | --- |
| Take a backup now | `spinup backup now --env production` | [Take a backup](#take-a-backup) |
| See my backups | `spinup backup list --env production` | [List and check backups](#list-and-check-backups) |
| Check the repository | `spinup backup status --env production` | [List and check backups](#list-and-check-backups) |
| Prove a backup restores | `spinup backup verify --env production` | [backup restore](backup-restore.md) |
| Bring a backup back | `spinup backup restore --env production --into new` | [backup restore](backup-restore.md) |
| Remove old backups | `spinup backup prune --env production` | [backup restore](backup-restore.md#remove-old-backups) |
| Back up on a timer | `spinup backup schedule --env production` | [backup schedule](backup-schedule.md) |

## Choose a backend

The `backend` key in `spinup.toml` selects how spinup stores the backups.
The default is `pgbackrest`. The commands on this page support every backend. The age policy supports `pgdump` only.

| Backend | Good for | Point-in-time restore | Guide |
| --- | --- | --- | --- |
| `pgbackrest` (default) | Most production apps. Full, differential, and WAL backups in S3-compatible storage, encrypted. | Yes | This page |
| `walg` | The same storage model, with WAL-G. | Yes | [Backups with WAL-G](../backups-walg.md) |
| `pgdump` | A small app or a staging environment. Full dumps on the VM disk, seven kept. | No | [Backups with pg_dump](../backups-pgdump.md) |

```toml
[backups]
backend = "pgbackrest"
```

## Set up pgBackRest backups

Add the `backups` module to an app that has the `deploy` module.
For an existing app, run `spinup module add backups` and merge the branch it prints. See [module](module.md).
The module adds the files in the table below.

```console
$ spinup new todo --api-only --module example.com/todo --modules ci,deploy,backups --no-git --non-interactive
...
$ cd todo
$ ls deploy/pgbackrest
pgbackrest.conf
```

| File | Purpose |
| --- | --- |
| `deploy/pgbackrest/pgbackrest.conf` | The repository settings, the encryption type, the retention, and the stanza name. |
| `deploy/compose.backups.yml` | Turns on WAL archiving for the `postgres` service. `spinup deploy` loads it after `compose.edge.yml`. |

WAL archiving ships the write-ahead log to storage at least every five minutes.
A quiet database therefore loses at most five minutes of changes if the VM dies.

Next, put the storage keys in the encrypted secrets file.
They are never in `pgbackrest.conf`, in an image, or in `docker inspect`.

| Secret name | Value |
| --- | --- |
| `PGBACKREST_REPO1_S3_ENDPOINT` | The S3 host, for example `s3.eu-central-1.amazonaws.com` |
| `PGBACKREST_REPO1_S3_BUCKET` | The bucket |
| `PGBACKREST_REPO1_S3_REGION` | The region, for example `eu-central-1` |
| `PGBACKREST_REPO1_S3_KEY` | The access key ID |
| `PGBACKREST_REPO1_S3_KEY_SECRET` | The secret access key |
| `PGBACKREST_REPO1_CIPHER_PASS` | The passphrase for the `aes-256-cbc` repository encryption |

<!-- doctest: skip -->
```console
$ printf '%s' 'backups-todo' | spinup secrets set --env production PGBACKREST_REPO1_S3_BUCKET
$ spinup secrets push --env production
```

{: .warning }
Keep a copy of `PGBACKREST_REPO1_CIPHER_PASS` outside the VM and outside the repository. Without it, nobody can restore a backup.

Any other `PGBACKREST_*` secret becomes a pgBackRest option.
For example, `PGBACKREST_REPO1_S3_URI_STYLE=path` selects path-style requests for storage that has no virtual-host buckets.

Last, deploy. The files above reach the VM only through `spinup deploy`.
With the pgBackRest backend, preflight refuses a deploy when a required storage secret is absent or empty.
The error names each missing secret and gives a `Try:` line before the deploy changes the VM.
S3 repositories require the endpoint, bucket, and region secrets.
They require static keys only when `repo1-s3-key-type` is absent or `shared`.
Other authentication types, including `auto` and `web-id`, need neither static key.
The passphrase is required only when `repo1-cipher-type` is not `none`.
The default cipher type is `none`. The generated configuration selects `aes-256-cbc`.
These options come from `pgbackrest.conf`, with values in the application stanza taking precedence over global values.
The secrets `PGBACKREST_REPO1_S3_KEY_TYPE` and `PGBACKREST_REPO1_CIPHER_TYPE` override the configuration.
The repository type comes from `repo1-type` in `pgbackrest.conf`, with `PGBACKREST_REPO1_TYPE` taking precedence.

`--skip-backup` does not bypass this check, because PostgreSQL starts with WAL archiving enabled.
The deploy uploads the secrets in `upload`, then restarts PostgreSQL in `edge` when any `PGBACKREST_*` hash changed.
The restart includes added and removed secrets, and the deploy waits until PostgreSQL is healthy.
PostgreSQL reads these secrets only at start.
Unchanged secrets cause no restart when PostgreSQL has a record of the applied hashes.
If that record is absent, the deploy restarts PostgreSQL once, even when no storage secrets remain.

Before a resumed restart, the deploy checks that the VM secret hashes match the uploaded release.
If they differ, run a new `spinup deploy` without `--resume`.
Until you deploy, `backup now` fails with an S3 or stanza error.

<!-- doctest: skip -->
```console
$ spinup deploy --env production
...
$ spinup backup now --env production --type full
...
```

## Take a backup

`backup now` takes one backup and prints its label, size, stored size, and duration.
The default type is `diff`. If the repository has no full backup yet, pgBackRest takes a full backup.
The first run also creates the stanza. A stanza is the entry that pgBackRest keeps for your database in the repository.

<!-- doctest: skip -->
```console
$ spinup backup now --env production --type full
backup 20261015-082351F (full) of production: size 29.9 MiB, stored 3.6 MiB, took 1s
```

| Flag | Meaning | Example |
| --- | --- | --- |
| `--type` | `full`, `diff` (default), or `incr` | `spinup backup now --env production --type incr` |
| `--json` | Print the result as JSON on stdout | `spinup backup now --env production --json` |

Each run uploads `deploy/pgbackrest/pgbackrest.conf` to the VM first.
The progress of pgBackRest goes to stderr, so `--json` stays easy to parse.

## List and check backups

`backup list` prints each backup, oldest first, with its label, type, finish time, size, and stored size.
`backup status` prints the stanza status, the encryption type, the last backup, and the range of archived WAL.
If you installed [a schedule](backup-schedule.md), it also lists the timers and the backup metrics.
Both commands only read. They change nothing.

<!-- doctest: skip -->
```console
$ spinup backup list --env production
20261015-082351F  full  2026-10-15T08:23:52Z  size 29.9 MiB  stored 3.6 MiB
20261015-082351F_20261015-082353D  diff  2026-10-15T08:23:54Z  size 29.9 MiB  stored 408 B
$ spinup backup status --env production
stanza todo: ok (code 0)
cipher: aes-256-cbc
last backup: 20261015-082351F_20261015-082353D (diff), finished 2026-10-15T08:23:54Z
backups: 2
WAL archive: 000000010000000000000001 to 000000010000000000000005
```

Use `--json` for a script:

<!-- doctest: skip -->
```console
$ spinup backup list --env production --json
...
```

## Keep more or fewer backups

pgBackRest keeps 4 full backups by default, with their differential backups and their WAL.
Set another whole number from 1 to 999 in `spinup.toml`.
Each backup removes the backups that the retention no longer keeps.

```toml
[backups]
retention = "8"
```

To apply a new retention now, run `spinup backup prune`. See [backup restore](backup-restore.md#remove-old-backups).

## Limit the age of dumps

For `pgdump`, combine a count with a maximum age:

```toml
[backups]
backend = "pgdump"
retention = "7"
max_age = "672h"
```

`retention` counts dumps. `max_age` accepts a Go duration from `1h` through `87600h`.
An omitted or empty `max_age` disables age expiry.
Pruning removes dumps outside the newest count or at or before the age cutoff.
The UTC label supplies the creation time. Copying a file or changing its modification time does not renew its age.
Pruning always keeps the newest dump, even when it is older than the age cutoff.

The default backend remains `pgbackrest`. Both `pgbackrest` and `walg` reject a non-empty `max_age`.
Select `pgdump` for this policy. It has no point-in-time restore.

The `672h` example means 28 days.
A healthy daily prune leaves a scheduling margin below a 30-day requirement.
A stopped VM or scheduler can exceed that interval.
The policy covers only `/opt/<app>/backups/pgdump/`.
Separate copies, exports, snapshots, and storage versions need their own expiry policy.

After an upgrade, repeat bootstrap before installing the schedule:

```sh
spinup server bootstrap --env production
spinup backup schedule --env production
```

Bootstrap connects as a user with passwordless sudo. The `deploy` user does not have general sudo. So for the bootstrap run, set `user` of the environment to an administrator account with passwordless sudo. Then set `user` back to `deploy` and install the schedule.

An existing VM receives the new sudo rule for the prune timer only when bootstrap runs again.
The independent prune runs without a new backup. See [backup schedule](backup-schedule.md).
Preview removals with `spinup backup prune --env production --plan`.

## Back up before each deploy

`spinup deploy` takes a `diff` backup in `hooks`, before `upload` pushes the secrets and before migrations run.
If the backup fails, the deploy stops.

- An app without the `backups` module skips the backup.
- With no recorded release, the first deploy skips the backup, even when an earlier failed deploy left PostgreSQL running.
- With pgBackRest, changed storage hashes skip the backup with a clear message.

The comparison uses the applied hashes in `postgres/backup-secrets.json` and includes every `PGBACKREST_*` secret.
When storage hashes differ, the deploy continues through `upload` and restarts PostgreSQL in `edge`.
This deploy has no automatic backup before its migrations.
Take a backup with `spinup backup now` after the deploy.

{: .warning }
The pre-deploy backup always uses pgBackRest, whatever `[backups] backend` says. With `pgdump` or `walg`, the second deploy fails because the VM has no pgBackRest repository. Take a backup with `spinup backup now`, then deploy with `--skip-backup`.

To skip the backup, run `spinup deploy --skip-backup`.
This works only when every pending migration is safe.
A pending migration is a file in `api/db/migrations` that is newer than the newest migration the VM applied.
A safe migration has a line that starts with `-- spinup:safe`, followed by an optional reason:

```sql
-- +goose Up
-- spinup:safe adds a nullable column
ALTER TABLE todos ADD COLUMN note text;
```

If a pending migration has no marker, the deploy fails with a `Try:` line.
Deploy without `--skip-backup`, or add the marker to a migration that keeps all data.

## Keep a copy of the delete list

`spinup backup deletions` copies the tenant delete list between your machine and the VM.
These commands need `--env`. They do not need the `backups` module.
They never prompt, including without a terminal.

<!-- doctest: skip -->
```sh
spinup backup deletions pull --env production
spinup backup deletions push --env production
```

`spinup backup deletions pull` merges both lists into `~/.config/spinup/deletions/<app>-<env>.jsonl`, with mode 0600.
It keeps one record for each tenant ID, with the earliest removal time.
It sorts the records by removal time, then tenant ID.
It syncs a temporary file before it renames that file over the local copy.

`spinup backup deletions push` appends local IDs that the VM list does not contain.
The VM list is `/opt/<app>/deletions/tenants.jsonl`.
The command syncs the append. It never replaces the VM file.
Both commands take the deploy lock before they read either file.
They hold the lock until the sync ends and release it after success or failure.
A competing pull, push, deploy, or in-place restore exits with code 5 while the lock remains held.
Both commands validate both files before any write.
An invalid record stops the command with its file and line number.

| Flag | Meaning | Example |
| --- | --- | --- |
| `--env` | Select the VM environment. Required. | `--env production` |
| `--file` | Select another local copy for pull or push. | `--file ./deletions.jsonl` |

A successful deploy runs `pull` after the release under its existing deploy lock.
If the pull fails, the deploy prints a warning and succeeds.
Run `spinup backup deletions pull --env production` to retry the copy.

After you replace a lost VM, run `push` before an in-place restore.
A lost VM disk can lose removals made after the last pull.
The list does not remove data from vendors, logs, or app files.
Keep backups for less time than your promise for tenant removal.
`remote-backup-retention` checks the configured age policy for `pgdump`.
It does not compare that policy with your promise for tenant removal.

## Check that backups run

The backup alerts do not call your app. They read a metrics file that `backup now`, the scheduled timers, and `backup verify` write on the VM.
The Backups dashboard and the `BackupStale` alert show the age of the newest backup from that file.
`BackupStale` fires when the newest backup is older than 26 hours.
See [Monitoring](../monitoring.md#backup-metrics) for the metrics and alerts.

If Docker created the metrics directory as root, `backup now` repairs its ownership through the deploy user's Docker access.
The repair uses the local Postgres image and needs no `sudo` permission.

To see the age of the newest backup now, read the `last backup` line of `backup status`.
The `remote-backup-age` check keeps its existing metric and freshness thresholds.
The `remote-backup-retention` check inspects every retained dump when `max_age` is enabled.
It fails on expired dumps or unreadable inventory. It warns about an absent, disabled, or failed prune schedule.
The check performs no deletion. See [Doctor checks](../reference/doctor-checks.md#remote-checks).

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| `select backup environment: --env is missing` | The command needs an environment. | Pass `--env production`. |
| `backup now` fails with an S3 or stanza error | A storage secret is wrong or missing, or you did not deploy after you added the `backups` module. | Fix the secret with `spinup secrets set`. Then run `spinup deploy --env production` to upload the secrets and restart PostgreSQL. |
| The deploy refuses missing storage secrets | The pgBackRest backend needs the storage secrets before PostgreSQL can archive WAL. | Set every named secret, then deploy again. `--skip-backup` does not bypass this check. |
| The second deploy fails in the backup step | The backend is `pgdump` or `walg`, and the pre-deploy backup uses pgBackRest. | Run `spinup backup now`, then `spinup deploy --skip-backup`. |
| `/opt/<app>/backups` does not exist | The VM is not set up. | Run `spinup server bootstrap --env production`. |

## See also

- [backup restore](backup-restore.md): verify, restore, and prune
- [backup schedule](backup-schedule.md): back up on a timer
- [Backups with WAL-G](../backups-walg.md) and [Backups with pg_dump](../backups-pgdump.md)
- [Monitoring](../monitoring.md): backup metrics and alerts
- Flag reference: [backup](../site/commands/backup.md), [backup now](../site/commands/backup-now.md), [backup list](../site/commands/backup-list.md), [backup status](../site/commands/backup-status.md)
