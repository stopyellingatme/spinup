---
title: backup schedule — back up on a timer
parent: Command guides
---

# backup schedule: back up on a timer

`spinup backup schedule` installs four systemd timers on the VM.
They create full and differential backups, verify backups, and prune backups.
Run it once after your first deploy, and the VM backs itself up without your help.

```sh
spinup backup schedule --env production
```

Check what the command installs before you connect to the VM.
`--plan` prints the rendered unit files and changes nothing:

```console
$ spinup new todo --api-only --module example.com/todo --modules ci,deploy,backups --no-git --non-interactive
...
$ cd todo
$ printf '\n[env.production]\nhost = "app.example.com"\nuser = "deploy"\n' >> spinup.toml
$ spinup backup schedule --env production --plan
# deploy/systemd/spinup-todo-backup-full.service
# Managed by spinup.
...
OnCalendar=Sun *-*-* 03:00:00
...
```

## Before you start

The VM needs these items. The spinup binary is not one of them.

- Docker Compose and Python 3
- `flock`
- systemd as PID 1
- The app deployed once, because the timers use the Compose files of the current release
- For pgBackRest and WAL-G, the storage secrets pushed (see [backup](backup.md#set-up-pgbackrest-backups))
- A VM set up by `spinup server bootstrap`, which grants the sudo rights that the timers need

If the VM has no systemd, the command fails with a `Try:` line.
Run `/opt/<app>/backups/run.sh` from another scheduler instead.

## Install the schedule

```console
$ spinup backup schedule --env production --plan
...
```

<!-- doctest: skip -->
```console
$ spinup backup schedule --env production
...
```

The command checks each calendar on the VM with `systemd-analyze calendar`, then uploads the script and the units, enables the timers, and prints their schedule.
Run it again after you change a calendar, the backend, the retention, `max_age`, or the deploy user.

Check the timers on the VM:

```sh
spinup server ssh --env production   # opens a shell on the VM
systemctl list-timers 'spinup-*'     # run this on the VM
```

## Change the times

Set systemd calendar values in `spinup.toml`. These are the defaults:

```toml
[backups]
backend = "pgbackrest"
retention = "4"
schedule_full = "Sun *-*-* 03:00:00"
schedule_diff = "Mon..Sat *-*-* 03:00:00"
schedule_verify = "Sat *-*-* 04:00:00"
```

| Key | Default | Example |
| --- | --- | --- |
| `schedule_full` | `Sun *-*-* 03:00:00` | `schedule_full = "Sun *-*-* 01:30:00"` |
| `schedule_diff` | `Mon..Sat *-*-* 03:00:00` | `schedule_diff = "*-*-* 12,23:00:00"` |
| `schedule_verify` | `Sat *-*-* 04:00:00` | `schedule_verify = "Sat *-*-* 05:00:00 UTC"` |

systemd uses the VM timezone unless the calendar names one.
The default differential schedule skips Sunday, when the full backup runs.
After you edit a value, run `spinup backup schedule --env production --plan`, then run the command again to install it.

The full, differential, and verify timers run a missed occurrence after startup.
They add a random delay of up to five minutes.
Each service runs with `Nice=10` and idle I/O, so a backup does not slow the app.

## Adopt the prune timer after an upgrade

Repeat these commands for an existing VM:

```sh
spinup server bootstrap --env production
spinup backup schedule --env production
```

Bootstrap connects as a user with passwordless sudo. The `deploy` user does not have general sudo. So for the bootstrap run, set `user` of the environment to an administrator account with passwordless sudo. Then set `user` back to `deploy` and install the schedule.

Bootstrap installs the new sudo rule for the prune timer. An existing VM needs bootstrap again to receive this rule.
The managed backup files merge during the upgrade. No codemod is required.

The prune timer uses `Persistent=true`, `RandomizedDelaySec=0`, and `AccuracySec=1min`.
It runs daily at 00:00 UTC and five minutes after startup.
It shares the runner lock with backups. It does not need a new backup to apply retention.

For `pgdump`, pruning removes dumps outside the count or at or before the `max_age` cutoff.
Pruning always keeps the newest dump, even when it is older than the age cutoff.
An omitted or empty `max_age` leaves only the count rule.
The other backends retain their count policies. The default backend remains `pgbackrest`.
Only `pgdump` supports `max_age`.

Use `max_age = "672h"` for 28 days.
A healthy daily prune leaves margin below a 30-day requirement.
A stopped VM or scheduler can exceed this interval.
Separate copies, exports, snapshots, and storage versions need separate expiry policies.
See [Limit the age of dumps](backup.md#limit-the-age-of-dumps).

Run `spinup doctor --remote --env production` to inspect the inventory and the prune schedule.
With `max_age` enabled, `remote-backup-retention` reports expired dumps and schedule failures. It performs no deletion.

## Remove the schedule

`--remove` stops and disables each timer before it deletes any unit file.
It checks each timer with unprivileged `systemctl show --property=ActiveState --value`.
If a disable command fails, removal stops and keeps every unit file.
It also keeps every unit file if a timer still runs or its state cannot be confirmed.
The error names the timer and ends with a `Try:` line.

It keeps your backups, the metrics, and the script.
If a timer is absent, its disable command can fail. Removal then keeps every remaining unit file.
`--remove --plan` shows the steps first.

```console
$ spinup backup schedule --env production --remove --plan
sudo -n systemctl disable --now spinup-todo-backup-full.timer spinup-todo-backup-diff.timer spinup-todo-backup-verify.timer spinup-todo-backup-prune.timer
remove /etc/systemd/system/spinup-todo-backup-{full,diff,verify,prune}.{service,timer}
sudo -n systemctl daemon-reload
```

<!-- doctest: skip -->
```console
$ spinup backup schedule --env production --remove
```

## Where the files go

`spinup backup schedule` renders the unit files from `deploy/systemd/` and the script `deploy/backups/run.sh` in your project. The VM gets these files:

| File on the VM | Purpose |
| --- | --- |
| `/etc/systemd/system/spinup-<app>-backup-{full,diff,verify,prune}.{service,timer}` | The four timers and their services. They run as the `user` of the environment (default `deploy`). |
| `/opt/<app>/backups/run.sh` | The script that each timer runs. It does not need the spinup binary. |
| `/opt/<app>/backups/backend` | The backend name that the script reads. |

## What the timers do

| Timer | Does | Default time |
| --- | --- | --- |
| `full` | A full backup | Sunday 03:00 |
| `diff` | A differential backup (pgBackRest and WAL-G). With `pgdump`, every run is a full dump. | Monday to Saturday 03:00 |
| `prune` | Applies retention without creating a backup. | Daily 00:00 UTC and five minutes after startup |
| `verify` | pgBackRest: `pgbackrest verify` of the repository. `pgdump`: lists the contents of the newest dump with `pg_restore`. WAL-G: restores the newest backup into a throwaway container. | Saturday 04:00 |

With pgBackRest and `pgdump`, the scheduled verify finds repository and dump errors but does not restore a database.
For a full restore test with a measured restore time, run [`backup verify`](backup-restore.md#verify-a-backup).

Two runs never overlap. A second run waits until the first one ends.
The default retention is four full backups for pgBackRest and seven dumps for `pgdump`.
The `pgdump` backend keeps its dumps in `/opt/<app>/backups/pgdump`.
A prune does not advance the metrics for successful backups.
The other actions write their backup metrics. See [Monitoring](../monitoring.md#backup-metrics).

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| `--env is missing` | The command needs an environment. | Pass `--env production`. |
| A sudo check fails before the upload | The deploy user lacks the sudo rights for the backup units. | Run `spinup server bootstrap --env production` again. |
| A calendar is rejected | `systemd-analyze calendar` cannot parse it. | Test the value on the VM with `systemd-analyze calendar '<value>'`. |
| The first scheduled run fails | The app is not deployed, or a storage secret is missing. | Run `spinup deploy`, and push the secrets. |

## See also

- [backup](backup.md): take and list backups
- [backup restore](backup-restore.md): verify and restore
- [Monitoring](../monitoring.md#backup-metrics): metrics and alerts for backups
- Flag reference: [backup schedule](../site/commands/backup-schedule.md)
