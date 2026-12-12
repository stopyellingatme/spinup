---
title: App binary commands
parent: Reference
nav_order: 4
---

# App binary commands

The API of your app is one program, `api/cmd/api`. It serves HTTP when you start it with no arguments.
With an argument, it runs a command instead, such as `migrate up` or `user list`.
This page lists those commands. They are different from the `spinup` commands.

```console
$ spinup new todo --api-only --module example.com/todo --no-git --non-interactive
...
$ cd todo
$ spinup db migrate up --dry-run
go run ./cmd/api migrate up
```

`spinup db migrate up` is a shortcut for the app command `migrate up`.

## Which commands your app has

The commands depend on the modules that are on.

| Command | Needs the module | What it does |
| --- | --- | --- |
| *(no argument)* | always | Serves the HTTP API. |
| [`healthcheck`](#healthcheck) | always | Asks the running server for `/healthz`. |
| [`migrate`](#migrate) | always | Runs the database migrations. |
| [`jobs-migrate`](#jobs-migrate) | `jobs` | Runs the migrations of the job queue. |
| [`user`](#user) | `auth` | Creates accounts, changes roles and members, and names operators. |
| [`audit`](#audit) | `audit` | Reads, exports, and prunes the audit trail. |
| [`apikeys`](#apikeys) | `apikeys` | Makes, lists, and revokes API keys, and sets plans. |
| [`flags`](#flags) | `flags` | Lists and changes feature flags. |
| [`billing`](#billing) | `billing` | Checks the Stripe setup, and shows and syncs the billing state of a tenant. |
| [`crypt`](#crypt) | `connect` | Shows the key IDs of the sealed values, and seals each value again with the primary key. |
| [`webhooks`](#webhooks) | `webhooks` | Lists, shows, replays, and prunes the stored vendor events, and prints the address of each source. |
| [`sms`](#sms) | `sms` | Lists the texts, shows the consent of a number, prunes old texts, and lists and closes the number orders. |
| [`tenants`](#tenants) | `auth` and `jobs` | Marks, cancels, exports, and replays tenant removals. |
| [`retention`](#retention) | `auth` and `jobs` | Lists and runs the retention rules. |
| [`mail-worker`](#mail-worker) | `mail` and `jobs` | Runs a worker that only sends mail. |

If you give an unknown command, the program lists the commands that your app has:

<!-- doctest: skip -->
```console
$ go run ./cmd/api nope
cannot run command "nope": unknown command. Available commands: audit, jobs-migrate, mail-worker, migrate, user.
Try: use a listed command, or omit the command to serve HTTP
```

## Run a command in development

Run the commands from the `api/` folder. The program reads `DATABASE_URL` from the `.env` file of your app.

<!-- doctest: skip -->
```console
$ cd api
$ go run ./cmd/api user list
ada@example.com	operator	1	ada@example.com	manager
```

`spinup dev` starts PostgreSQL first. Start it before you run a command that uses the database.

## Run a command on the server

A deployed API runs in a container. Open a shell on the VM and run the command in that container:

<!-- doctest: skip -->
```console
$ spinup server ssh --env production
$ docker exec -i "$(docker ps --filter name=api --format '{{.Names}}' | head -n 1)" /api user list
ada@example.com	operator	1	ada@example.com	manager
```

The container already has the database settings. The program inside is `/api`.
For a command that reads a password, add `-i` and pipe the password in, as the `user create` example shows below.

{: .note }
You do not run `migrate up` by hand on the server. `spinup deploy` runs it for you before it switches traffic.

## healthcheck

Asks the server on the same machine for `/healthz`. It succeeds when the answer is 200 within two seconds.
The container health check uses it, because the image has no shell and no `curl`.

<!-- doctest: skip -->
```console
$ docker exec "$(docker ps --filter name=api --format '{{.Names}}' | head -n 1)" /api healthcheck
```

If it fails, the message says if the server is down or answered with another status.

## migrate

Runs the SQL migrations of the app. It takes one subcommand.
The app migrations are in `api/db/migrations/`. The kit migrations are in `api/db/kit/`.
The two directories have separate version numbers. See [Kit migrations](../concepts.md#kit-migrations).

| Subcommand | What it does | Example |
| --- | --- | --- |
| `up` | Applies every pending migration. It applies the kit migrations first. | `migrate up` |
| `down` | Rolls back the last app migration. | `migrate down` |
| `status` | Lists each migration as `applied` or `pending`. It lists the kit migrations first. | `migrate status` |
| `redo` | Rolls back the last app migration and applies it again. | `migrate redo` |
| `to <version>` | Moves the app migrations up or down to one version. | `migrate to 3` |
| `version` | Prints the highest applied app version. It prints `0` when none is applied. | `migrate version` |
| `kit <subcommand>` | Runs `up`, `down`, `status`, `to <version>`, or `version` on the kit migrations only. | `migrate kit to 0` |

<!-- doctest: skip -->
```console
$ go run ./cmd/api migrate status
applied  kit 00002_create_auth.sql
pending  kit 00003_password_resets.sql
applied  kit 00005_users_role.sql
applied  00001_init.sql
$ go run ./cmd/api migrate up
migrate: 1 pending
applied  kit 00003_password_resets.sql
```

The kit lines show the prefix `kit`. A kit migration and an app migration can have the same number.
The command `migrate kit` is the way to roll back a kit migration. From the project, `spinup db migrate kit ...` runs it for you. The commands `spinup db migrate <up|down|status>` and `spinup db to` work on the app migrations only.

A lock in PostgreSQL stops two runners from migrating at the same time.
With the jobs module, `migrate up` also runs the job queue migrations.

{: .warning }
`migrate down` and `migrate to` with a lower version can delete data. From your machine, `spinup db migrate down` asks you to confirm with `--i-know`.

## jobs-migrate

Runs only the migrations of the [job queue](../build/jobs.md). It takes `up`, `down`, or `status`.
You need it only when you want to move the queue on its own.

<!-- doctest: skip -->
```console
$ go run ./cmd/api jobs-migrate status
applied  river 001 create river migration
applied  river 002 initial schema
...
```

## user

Manages accounts, their memberships, and the operator mark. See [Roles](../build/roles.md), [Teams](../build/teams.md), and [Accounts and sign-in](../auth.md).
Each account has a personal tenant. A role belongs to a membership: one account can have a different role in each tenant.
An operator is a member of your staff. Only an operator can open the pages under `/admin/`.

| Action | What it does |
| --- | --- |
| `user create --email E --role R --password-stdin` | Makes an account. The password comes from standard input. |
| `user set-role --email E --role R [--tenant ID]` | Changes the role of an account in its personal tenant. With `--tenant`, it changes the role in that tenant. |
| `user add-member --email E --tenant ID --role R` | Adds an account to a tenant with a role. |
| `user remove-member --email E --tenant ID` | Removes an account from a tenant. |
| `user set-operator --email E [--off]` | Makes an account an operator. With `--off`, it removes the mark. |
| `user list` | Prints one line for each membership of each account: the email, the operator mark, the tenant ID, the tenant name, and the role. |
| `user backfill` | Gives `default_role` to each account with no role. It prints the count. |

Each action that changes data also takes `--reason TEXT`. With the [audit trail](../audit.md), the text goes in the event.
The actions `add-member` and `remove-member` need `--tenant`. `user list` shows the tenant IDs.

The columns of `user list` are the email, the operator mark (`operator` or `-`), the tenant ID, the tenant name, and the role in that tenant.
An account with no membership has one line with `-`, `-`, and `(none)`.
A membership with no stored role shows the role that applies, with `(default)`. A role that `[auth]` no longer declares shows `(undeclared)`.

<!-- doctest: skip -->
```console
$ printf '%s' 'correct horse battery' | go run ./cmd/api user create --email ada@example.com --role manager --password-stdin
created ada@example.com	manager
$ go run ./cmd/api user set-operator --email ada@example.com --reason 'support lead'
operator on ada@example.com
$ go run ./cmd/api user add-member --email bo@example.com --tenant 1 --role staff
added bo@example.com to tenant 1	staff
$ go run ./cmd/api user list
ada@example.com	operator	1	ada@example.com	manager
bo@example.com	-	1	ada@example.com	staff
bo@example.com	-	2	bo@example.com	manager
$ go run ./cmd/api user set-role --email ada@example.com --role staff --tenant 1 --reason 'moved to support'
user set-role: the change would remove the last account with role "manager" from tenant 1.
Try: give the role "manager" to another member of the tenant first.
$ go run ./cmd/api user remove-member --email bo@example.com --tenant 1
removed bo@example.com from tenant 1
```

The password needs at least 12 characters. The command never prompts for it, so pipe it in.

## audit

Reads the [audit trail](../audit.md). It has three actions.

| Action | What it does | Example |
| --- | --- | --- |
| `audit list --resource TABLE` | Prints the events of one table. Filters: `--id`, `--tenant`, `--actor`, `--action`, `--since`, `--until`, `--unattributed`, `--limit`. Add `--json` for one JSON object on each line. | `audit list --resource notes --tenant 7 --limit 20` |
| `audit export --since D --until D --format jsonl\|csv` | Writes the events of a date range. Add `--out FILE` to write a file. The command prints the number of events and a SHA-256 hash of the output. | `audit export --since 2026-01-01 --until 2026-02-01 --format csv --out jan.csv` |
| `audit prune --before D --reason TEXT --yes` | Deletes the events before a date. | `audit prune --before 2025-01-01 --reason 'retention policy' --yes` |

Dates are `YYYY-MM-DD`. The end date of a range is not included.
Without `--tenant`, `audit list` prints the events of each tenant. An event of a shared table or a flag has no tenant, so only a list without `--tenant` shows it.

<!-- doctest: skip -->
```console
$ go run ./cmd/api audit list --resource users
2026-11-01 18:22  operator:ada  create #1  email: ada@example.com, password_hash: changed (value hidden), role: manager
```

{: .warning }
`audit prune` deletes events for good. It refuses to run without `--yes`.

## apikeys

Manages the [API keys](../build/api-keys.md) and plans. The command never prompts and needs no web server.
It writes to the database. A revoke or a plan change acts on the next key request.

| Action | What it does |
| --- | --- |
| `apikeys list [--tenant ID] [--json]` | Prints one line for each tenant: the tenant ID, the name, the plan, the number of keys, and today's use. `--json` prints the accounts with their keys. |
| `apikeys create EMAIL [--tenant ID] --name N [--scope read\|write] [--role R] [--expires-days D]` | Makes a key for the user in the tenant and prints the token one time. Without `--tenant`, the key goes into the personal tenant of the user. The default scope is `read`. `--expires-days` is 0 to 365. |
| `apikeys revoke ID` | Revokes the key with this ID in any tenant. |
| `apikeys plan PLAN --tenant ID` | Sets the plan of a tenant. The plan must be declared in `spinup.toml`. |
| `apikeys usage --tenant ID [--days 30] [--json]` | Prints the stored counts of the tenant as day, key ID, and count. |
| `apikeys prune --days N --yes` | Deletes usage rows and revoked keys older than N days. |

<!-- doctest: skip -->
```console
$ go run ./cmd/api apikeys create ada@example.com --name reports --scope read
todo_Q3n8...
This token cannot be shown again.
$ go run ./cmd/api apikeys plan pro --tenant 1
updated tenant 1	pro
$ go run ./cmd/api apikeys prune --days 90
apikeys prune: --yes is required.
Try: apikeys prune --days <n> --yes
```

With the [audit trail](../audit.md), each change writes an event. The actor is the operator of the shell.
`apikeys prune` is the only action that deletes rows for good.

## flags

Lists and changes the [feature flags](../build/flags.md). The command never prompts and needs no web server.
It writes to the database, and each running process reads the change within `FLAGS_REFRESH`.

| Action | What it does |
| --- | --- |
| `flags list [--json]` | Prints one line for each flag. `--json` prints the entries with the declared roles. |
| `flags enable KEY` | Turns the global switch on. |
| `flags disable KEY` | Turns the global switch off. |
| `flags set KEY [--roles a,b] [--percent N] [--operators=true\|false]` | Sets the roles, the percentage, or the operator rule. One of the three flags is required. `--roles ""` clears the roles. `--percent 0` clears the percentage. |
| `flags user KEY --email E (--on \| --off \| --clear)` | Sets or removes the rule of one account. Exactly one of the three flags is required. |
| `flags tenant KEY --tenant ID (--on \| --off \| --clear)` | Sets or removes the rule of one tenant. Exactly one of the three flags is required. |
| `flags prune --yes` | Deletes the rows that have no declaration. |

The columns of `flags list` are the key, the state, the roles, the percentage, the number of user rules, the number of tenant rules, and notes.
The notes are `operators`, `public`, `default on`, `expires` or `expired` with a date, and `stale`.
A stale row has no declaration in `spinup.toml`. A role that `[auth]` no longer declares shows `(undeclared)`.

<!-- doctest: skip -->
```console
$ go run ./cmd/api flags list
KEY           STATE  ROLES    PERCENT  USERS  TENANTS  NOTES
new_checkout  on     manager  50       1      0        public,expires 2027-03-31
$ go run ./cmd/api flags disable new_checkout
updated new_checkout	off
$ go run ./cmd/api flags prune
flags prune: --yes is required, because the command deletes rows.
Try: flags prune --yes
```

With the [audit trail](../audit.md), each change writes an event. The actor is the operator of the shell.
`flags prune` is the only action that deletes a row. It never deletes a declared flag.

## billing

Checks the [billing](../build/billing.md) setup and acts for one tenant. The tenant is the Stripe customer. The command never prompts.

| Action | What it does |
| --- | --- |
| `billing check` | Checks the Stripe key, the prices, the meters, and the webhook secret. It prints `ok`, `warn`, or `FAIL` on each line, and fails when a check fails. |
| `billing status --tenant ID` | Prints the tenant, its Stripe customer, each subscription, and the entitlement. |
| `billing sync --tenant ID` | Reads the subscriptions of the customer of the tenant from Stripe again, then prints the plan. |
| `billing report-usage` | Sends the API key usage of the metered plans to Stripe, then prints the number of meter events. |

`status` and `sync` take `--tenant ID` in place of an email. `user list` shows the tenant IDs.

<!-- doctest: skip -->
```console
$ go run ./cmd/api billing status --tenant 1
tenant	1	ada@example.com
customer	cus_123
subscription	sub_123	active	team	team_monthly	period_end=2027-01-01T00:00:00Z	cancel_at_period_end=false
entitlement	team	status=active	features=reports
$ go run ./cmd/api billing sync --tenant 1
synced tenant 1	cus_123	plan=team
$ go run ./cmd/api billing status ada@example.com
billing status: unexpected argument ada@example.com: the action takes --tenant <id> in place of an email, and user list shows the tenant IDs.
Try: billing check | billing status --tenant <id> | billing sync --tenant <id> | billing report-usage
```

## crypt

Shows and rotates the sealed values of [encryption at rest](../build/encryption.md). The command never prompts.
The module `connect` mounts it. An app with its own sealed column adds its rotator to that call.

| Action | What it does |
| --- | --- |
| `crypt status` | Prints the primary key ID, then one line for each rotator and key ID with the number of values. With no `DATA_KEYS`, it prints that no key is set, and it still counts. |
| `crypt rotate` | Seals each value that does not use the primary key again, and prints `<name>: <changed> changed, <failed> failed` for each rotator. It fails when a value did not open. With no `DATA_KEYS`, it fails. |

`crypt rotate` is safe to run two times and safe to stop. A second run changes only what is left.
For each value that does not open, it prints the table, the row ID, and the column. It never prints a value.

<!-- doctest: skip -->
```console
$ go run ./cmd/api crypt status
primary key: k2
connect k2: 4
connect k1: 2
$ go run ./cmd/api crypt rotate
connect: 2 changed, 0 failed
```

## webhooks

Reads and replays the events of the [webhooks](../build/webhooks.md) module. The command never prompts.
It is the only way to read the payload of an event. No HTTP route returns a payload.

| Action | What it does |
| --- | --- |
| `webhooks list [--status S] [--source NAME] [--limit N]` | Prints one line for each event, newest first: the ID, the source, the type, the status, the tries, and the arrival time. |
| `webhooks show ID [--payload]` | Prints the fields of one event. With `--payload`, it also prints the raw payload. It fails for an event with no payload. |
| `webhooks replay ID [--force]` | Sets the event to `pending` and queues a job in one transaction, then prints `replayed ID`. With no `--force`, it refuses a `pending` and a `done` event. It refuses an event with no payload. |
| `webhooks prune --before DURATION` | Removes the payload of each event in a terminal status that arrived before that age, such as `720h`. It keeps each row, and prints `pruned N payloads`. |
| `webhooks urls` | Prints one line for each source: the name and the address that the vendor calls. |

A replay runs the handler again with the stored bytes. It does not check the signature again.
The worker also removes old payloads one time each hour, after `WEBHOOKS_RETENTION_DAYS`.

<!-- doctest: skip -->
```console
$ go run ./cmd/api webhooks urls
example	http://localhost:8080/api/webhooks/example
$ go run ./cmd/api webhooks show 12
id	12
source	example
type	item_updated
key	evt_1
tenant_id	1
status	failed
attempts	8
last_error_code	handler_error
last_error	the handler failed
has_payload	true
received_at	2026-01-02T03:04:05Z
processed_at	-
$ go run ./cmd/api webhooks replay 12
replayed 12
```

## sms

Reads the texts and the consent ledger of the [sms](../build/texts.md) module. The command never prompts.
No output holds the body of a text, and `sms list` prints no number.

| Action | What it does |
| --- | --- |
| `sms list [--tenant ID] [--status S] [--limit N]` | Prints one line for each text, newest first: the row ID, the tenant, the status, the code, the provider ID, and the times. The status is `sending`, `sent`, `failed`, or `unknown`. The default limit is 50, and the largest is 1000. |
| `sms consent --tenant ID --number NUMBER` | Prints the consent state of the number in the tenant, then each ledger row: the ID, the kind, the source, the reference, and the time. |
| `sms prune --before DURATION` | Removes the body and the number of each finished text that is older than that age, such as `720h`. It keeps each row, and prints `pruned N texts`. |
| `sms numbers [--tenant ID]` | Prints one line for each number order, newest first: the order ID, the tenant, the number, the status, the code, the provider ID, the time of `RouteCalls`, and the times. It never prints the key of an order. With no order it prints nothing. |
| `sms numbers fail ORDER_ID [--owned]` | Closes an `unknown` order as `failed` with the code `closed_by_operator`, and prints the new state. It refuses an order that is not `unknown`, and an order that is younger than 1 hour. It reads the number at the vendor first. With no flag the account must not have the number. With `--owned` the account must have the number, and you state that a person takes care of it. |

The worker also prunes one time each hour, after `SMS_RETENTION_DAYS`.
The worker settles each open number order each 15 minutes. For an `unknown` order that is older than 1 hour, it logs one error line each day that names `sms numbers fail`.
A sender number is the number of a business, not of a person, so `sms numbers` prints it.
Each error ends with a `Try:` line.

<!-- doctest: skip -->
```console
$ go run ./cmd/api sms list --status unknown
41 tenant=3 status=unknown code=lost provider_id=- created=2026-12-10T09:00:00Z finished=2026-12-10T09:02:00Z pruned=-
$ go run ./cmd/api sms consent --tenant 3 --number +15555550123
state: allowed (opt_in at 2026-12-10T09:00:00Z)
1 opt_in source=call ref=call_1 at=2026-12-10T09:00:00Z
$ go run ./cmd/api sms prune --before 720h
pruned 0 texts
$ go run ./cmd/api sms numbers --tenant 3
7 tenant=3 number=+12015550101 status=unknown code=not_found_yet provider_id=- calls_routed=- created=2026-12-10T09:00:00Z updated=2026-12-10T09:15:00Z
$ go run ./cmd/api sms numbers fail 7
order 7: failed (closed_by_operator)
```

## mail-worker

Runs a worker for the `mail` queue only. Use it when you want mail capacity that is separate from the other jobs.
The standard `cmd/worker` program also sends mail, so most apps do not need this command.
See [Mail](../mail.md).

<!-- doctest: skip -->
```console
$ go run ./cmd/api mail-worker
```

## The worker program

With the jobs module, your app also has a second program, `api/cmd/worker`. It runs all background jobs.
It is not a command of `cmd/api`. `spinup dev` starts it for you. A deploy runs it as the `worker` service.
See [Background jobs](../build/jobs.md).

## Settings from the environment

The API reads its settings from environment variables. The full list is in [The kit library](kit.md#config).
The ones you meet most:

| Variable | Default | What it does |
| --- | --- | --- |
| `DATABASE_URL` | none | The PostgreSQL connection string. `DATABASE_URL_FILE` reads it from a file. |
| `PORT` | `8080` | The HTTP port. |
| `SPINUP_ENV` | `production` | If it is unset or `dev`, the program also reads the `.env` file. `dev` turns on the `/_dev` page. |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, or `error`. |
| `APIKEYS_FLUSH` | `5s` | With the `apikeys` module: how often a process writes its day counts to the database. A longer time lets a user go further over the day limit. |
| `FLAGS_REFRESH` | `10s` | With the `flags` module: how often a process reads the flags from the database. The lowest value is `1s`. |
| `WEBHOOK_ORIGIN` | see [the configuration](configuration.md#the-webhooks-module) | With the `webhooks` module: the address that a vendor calls. `webhooks urls` prints it. |
| `WEBHOOKS_MAX_BODY` | `1048576` | With the `webhooks` module: the body limit in bytes of each source with no limit of its own. |
| `WEBHOOKS_RETENTION_DAYS` | `30` | With the `webhooks` module: the age at which the worker removes the payload of a finished event. `0` keeps each payload. |
| `DATA_KEYS` | none | The data keys of [encryption at rest](../build/encryption.md). In dev, a public dev key. It is a secret: set it with `spinup secrets`. |

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| `cannot run command "x": unknown command` | The module for the command is off. | Run `spinup module add <name>`, or use a listed command. |
| `DATABASE_URL` error | The database URL is missing. | Run from `api/` with a `.env` file, or export `DATABASE_URL`. |
| `user create: --password-stdin is required` | The command does not prompt. | Pipe the password in and add `--password-stdin`. |
| `the change would remove the last account with role` | The command would leave a tenant with no administrator. | Give the role to another member of the tenant first. |
| `--tenant is required` | The action acts on one tenant. | Run `user list` to see the tenant IDs. |
| `audit prune: --yes is required` | A prune is permanent. | Check the date, then add `--yes`. |
| `healthcheck: ... connection refused` | The server is not running. | Start the server, or read the container logs. |

## See also

- [Accounts and sign-in](../auth.md): the `user` command in use
- [Audit trail](../audit.md): the `audit` command in use
- [Teams](../build/teams.md): tenants, members, and invitations
- [Move an app to tenants](../upgrade/tenancy.md): the operator step after the upgrade
- [Background jobs](../build/jobs.md): the worker and its queue
- [The db command guide](../commands/db.md): `spinup db migrate` and related commands
- [The kit library](kit.md): the packages behind these commands

## tenants

The command is present only with both auth and jobs.
The command actor is `command:<login>`.
A reason has 10 to 500 characters after trimming spaces.

| Command | Effect |
| --- | --- |
| `tenants status --tenant ID` | Shows the state, removal date, and last job error. |
| `tenants mark --tenant ID --reason TEXT` | Starts the configured wait. |
| `tenants mark --tenant ID --reason TEXT --now --i-know` | Marks with no wait. The worker still drains running work. |
| `tenants cancel --tenant ID --reason TEXT` | Cancels a marked tenant. |
| `tenants skip-hook --tenant ID --hook NAME --reason TEXT --i-know` | Records manual cleanup for one hook of a removing tenant. |
| `tenants export --tenant ID --out FILE --reason TEXT` | Creates an archive with mode 0600 and no size limit. |
| `tenants replay-deletions --file FILE` | Removes restored data for the tenant IDs in the delete list. |

The command mark skips the billing check of the browser route.
A skipped hook does not remove rows from a table without cascade.
See [Tenant lifecycle](../build/tenant-lifecycle.md) before using either operation.

## retention

```sh
./api retention list
./api retention run
```

The list prints the registered rules and tenant tables without a table rule.
The run command applies each rule once within its batch and time limits.
The worker also schedules the registry daily at 03:30 UTC.
See [Retention](../build/retention.md) for the rules and wiring for existing apps.
