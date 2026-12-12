---
title: Doctor checks
parent: Reference
nav_order: 3
---

# Doctor checks

`spinup doctor` runs a list of checks on your machine and your app. Each check has an ID, a status, and a short message.
When a check fails, the line after it starts with `Try:` and gives the fix. This page explains every check.

<!-- doctest: skip -->
```console
$ spinup doctor
skip	audit-wired	no audit module
ok	compose-security	Compose security lint passed.
ok	docker	Docker daemon is available
ok	env-file	.env exists
ok	git-version	2.56.0
ok	go-version	go version go1.27.2 darwin/arm64
ok	lock-valid	spinup.lock is valid
fail	plaintext-secrets	tracked private file: .env
Try: encrypt secrets with sops, remove private files from Git with git rm --cached, and add .env, .env.*, and *.agekey to .gitignore
...
Error: Doctor checks failed
  a local health check failed
  Try: correct the reported failures and run spinup doctor
```

The first column is the status. The second is the check ID. The third is the message.

## Statuses

| Status | Meaning | Exit code |
| --- | --- | --- |
| `ok` | The check passed. | 0 |
| `warn` | The check found a problem that does not block you. | 0 |
| `fail` | The check found a problem that you must fix. | 1 |
| `skip` | The check does not apply. For example, the app has no audit module. | 0 |

## Run the checks

| Command | What runs |
| --- | --- |
| `spinup doctor` | Every local check. |
| `spinup doctor --quick` | Only the fast checks, marked "quick" below. `spinup dev` runs these first. |
| `spinup doctor --remote --env production` | The remote checks on the VM of one environment. |
| `spinup doctor --json` | The same results as a JSON list. Each item has `id`, `status`, `message`, and `try`. |

```console
$ spinup doctor --help
Check local application health
...
```

Outside an app folder, the checks that need an app show `skip`.
If your app uses an [executable plugin](../plugins-exec.md), the plugin can add its own checks to the list.

## Local checks

| ID | Quick | What it checks | Fails or warns when |
| --- | --- | --- | --- |
| [`git-version`](#git-version) | yes | Your Git is version 2.44 or newer. | Git is missing or too old. |
| [`go-version`](#go-version) | yes | Go is version 1.27 or newer. | Go is missing or too old. |
| [`bun`](#bun) | yes | Bun runs, at the `npm.bun` pin or newer. | `bun` is not on `PATH`, or it is too old. |
| [`web-server-files`](#web-server-files) | yes | `web/` has no SvelteKit server file. | `web/` has a server file (fails), or only `web/node-removed/` (fails, but warns in quick mode). |
| [`docker`](#docker) | yes | The Docker daemon answers. | Docker is not running. |
| [`ports`](#ports) | yes | The development ports are free. | Another program uses port 8080, or port 5173 for an app with a web app. |
| [`env-file`](#env-file) | yes | The file `.env` exists. | `.env` is missing. |
| [`compose-security`](#compose-security) | yes | The Compose files follow safe settings. | A service has an unsafe setting. |
| [`tenant-filter`](#tenant-filter) | no | Each sqlc statement has the required tenant boundary. | A tenant predicate or an annotation is missing. |
| [`tenant-schema`](#tenant-schema) | no | App migrations follow the tenant schema rules. | A table, key, or foreign key breaks a rule. |
| [`roles-drift`](#roles-drift) | yes | The roles file matches `[auth]`. | The two differ. |
| [`audit-wired`](#audit-wired) | yes | The audit module is wired into the API. | `main.go` or a migration lacks the wiring. |
| [`connect-wired`](#connect-wired) | yes | The connect module is wired into the API. | A route, the keyring, the session prefix, or a module file is missing (fails). `Providers` returns no provider, or the `crypt` command is missing (warns). |
| [`webhooks-wired`](#webhooks-wired) | yes | The webhooks module is wired into the API and the worker. | The public route, the worker call, or a module file is missing (fails). `Bindings` returns no binding (warns). |
| [`sms-wired`](#sms-wired) | yes | The sms module is wired into the API and the worker. | A `Binding` call in the API or the worker, the worker call `Work`, or a module file is missing (fails). |
| [`lock-valid`](#lock-valid) | no | `spinup.lock` is valid. | The file is damaged. |
| [`cli-version`](#cli-version) | yes | The CLI version fits the version that wrote `spinup.lock`. | The CLI is older, or much newer. |
| [`managed-missing`](#managed-missing) | no | Every managed file exists. | You deleted a managed file. |
| [`kit-version`](#kit-version) | no | The kit version matches the CLI version. | The major or minor versions differ. |
| [`openapi-drift`](#openapi-drift) | no | The OpenAPI bundle and Go types match their sources. | A generated file is stale. |
| [`sqlc-drift`](#sqlc-drift) | no | The generated store matches the SQL sources. | A generated file is stale. |
| [`client-drift`](#client-drift) | no | The TypeScript client matches the API. | The client is stale or its tool fails. |
| [`web-bundle`](#web-bundle) | no | The built web app meets its size limits. | The JavaScript and CSS exceed a limit. |
| [`deploy-env`](#deploy-env) | yes | Each deploy environment has valid plain variables. | A key, value, secret overlap, or Compose entry is invalid. An unreadable secrets file gives a warning. |
| [`plaintext-secrets`](#plaintext-secrets) | no | No secret is in Git as plain text. | A key file or a plain secrets file is tracked. |
| [`services`](#services) | no | The `[[services]]` tables and files are complete. | A service file or secret is missing. |

### git-version

spinup uses Git for upgrades. It needs Git 2.44 or newer.
**Fix:** install a newer Git. On macOS, run `brew install git`.

### go-version

The API builds with Go 1.27 or newer.
**Fix:** install Go from [go.dev](https://go.dev/dl/), then run `spinup doctor` again.

### bun

The check runs `bun --version` in `web/`. It skips an app without a web app.
It fails when bun is older than the `npm.bun` pin of `stackversions.yaml`. An older bun can write an incomplete build.
**Fix:** run `bun upgrade`, or install the pinned version with the command in the `Try:` line.

### web-server-files

The Go binary serves the web app as static files, so a SvelteKit server file never runs.
The check fails when `web/` has one of these:

- `src/hooks.server.ts` or `src/hooks.server.js`
- `src/instrumentation.server.ts` or `src/instrumentation.server.js`
- the directory `src/lib/server/`
- a `+page.server.*`, `+layout.server.*`, or `+server.*` file under `src/routes/`
- the directory `node-removed/`, where the upgrade puts the server files of an old app

The message lists each path.
spinup refuses every `+server.*` file, also a file with `export const prerender = true`. Move that code to the Go API.
In quick mode, `web/node-removed/` alone gives a warning, so `spinup dev` still starts. The full `spinup doctor` fails on it.
`spinup build` runs the same check and refuses to build the web app when `web/` has a server file.
The check skips an app without a web app.
**Fix:** follow the guide [Remove Node](../upgrade/remove-node.md). Move the server code into the Go API, then delete the files.

### docker

The check runs `docker info`. `spinup dev` needs Docker for PostgreSQL.
**Fix:** start Docker Desktop or the Docker service.

### ports

The check opens port 8080 (API) and, for an app with a web app, port 5173 (web) to see if they are free.
The ports can come from `.spinup/dev.json`. A port that your own app already uses is not a problem.
**Fix:** stop the other program, or run `spinup dev`. It chooses free ports.

### env-file

`spinup dev` reads `.env`. A new app has `.env.example`.
**Fix:** run `cp .env.example .env`.

### compose-security

The check reads `deploy/compose*.yml` and reports unsafe service settings. Each finding has a rule name:

| Rule | It reports | Fix |
| --- | --- | --- |
| `privileged` | A service runs in privileged mode. | Remove `privileged`. |
| `docker-socket` | A service mounts the Docker socket. | Remove the mount. |
| `host-namespace` | A service shares the namespace of the host. | Use an isolated namespace. |
| `dangerous-cap` | A service adds a risky Linux capability. | Remove the capability. |
| `unconfined` | A service turns off a security profile. | Use the default profile. |
| `public-port` | A service publishes a port to the world. | Bind the port to `127.0.0.1`. |
| `unpinned-image` | An image has no `@sha256` digest. | Pin the image by digest. |
| `literal-secret` | A service sets a secret as plain text. | Use a variable or a `_FILE` variable. |

If a setting is safe on purpose, add a comment above it. The comment must give a reason:

```yaml
image: ${API_IMAGE} # spinup:allow unpinned-image spinup deploy sets the release tag
```

A comment with no reason is itself a finding (`bad-suppression`).

### tenant-filter

This local check reads `api/db/queries/*.sql`, app migrations, and `spinup.resources.toml`.
It checks each statement after a `-- name:` line.
A table has tenant scope when its list entry says `tenant` or its migration adds `tenant_id`.

Each table name or alias in a read, update, or delete needs a tenant predicate.
The predicate must appear in `WHERE` or a join `ON` clause.
It must compare `tenant_id` with a bound argument.
The accepted arguments are `$1`, `sqlc.arg(tenant_id)`, `sqlc.narg(tenant_id)`, and `@tenant_id`.
Either side can appear first.
A join can instead equate its tenant column with another name that has a bound predicate.

An insert must include `tenant_id` in its column list.
An update must not change `tenant_id`, including through a tuple assignment.
A modifying CTE needs its own tenant predicate.
An alias resolves only within its statement scope.
The check reads `FROM ONLY`, comma joins, `DELETE ... USING`, and `UPDATE ... FROM`.

An `ON CONFLICT ... DO UPDATE` action needs its own bound tenant predicate.
Its conflict target must include the plain `tenant_id` column.
Its assignments must not change `tenant_id`.
An `ON CONFLICT ... DO NOTHING` action needs no update predicate.

A shared table needs an `operator` annotation for each write.
Reads of shared tables need no annotation.
A statement on a manual table gives a warning.

Place an annotation directly after the statement name.
Use `resolver` when the statement finds the tenant itself.
Use `operator` when an operator guard protects the route.
Give a reason with at least 10 characters.
The annotation permits a tenant query without a bound predicate, including a literal or a change to `tenant_id`.

```sql
-- name: FindNoteByShareToken :one
-- spinup:tenant-scope resolver: the share token finds the tenant before a session exists
SELECT id, tenant_id, title FROM notes WHERE share_token = $1;

-- name: CountNotesOfAllTenants :one
-- spinup:tenant-scope operator: the admin dashboard counts across tenants
SELECT count(*) FROM notes;
```

Only actual line comments can name a statement or give an annotation.
The comment must start its line after only whitespace.
Text inside strings and block comments has no effect.
The check reads escape strings, dollar quotes, and doubled quotes as complete values.

The success message counts the annotated statements.
An unknown annotation, a missing reason, a short reason, or another position fails the check.

This text check proves only that a bound predicate exists.
It does not prove that the argument contains the active tenant.
It does not evaluate clause logic, including an `OR` beside the predicate.
The generated isolation test checks the behavior.
The check does not prove that an operator guard protects an annotated route.
A reviewer must check that guard.

An unsupported statement fails with `cannot check this statement`.
These forms include relation functions, `LATERAL`, grouped relations, `MERGE`, `TABLE`, set operations, and multiple statements under one name.
Named conflict constraints and conflict expressions also need simpler SQL or an annotation.
Unfinished strings, comments, or parentheses cannot pass the check.

**Fix:** add the tenant filter, use simpler SQL, or add an annotation with a reason.
For a shared write, add the `operator` annotation and protect the route with an operator guard.

### tenant-schema

This local check reads only the `Up` parts of `api/db/migrations/*.sql` in file order.
It builds the final schema from the forms that the generator and tenancy migration write.
It does not check kit tables as app tables.

Each app table needs an entry in `spinup.resources.toml`.
A tenant table needs `tenant_id bigint NOT NULL` with a foreign key to `tenants(id)`.
It also needs a unique key on exactly `(tenant_id, id)`.
A foreign key between tenant tables must use `(<ref>, tenant_id) REFERENCES <parent> (id, tenant_id)`.
A shared table must have no `tenant_id` column.
A table that a later migration drops needs no entry.

The check reads unlogged tables, `IF NOT EXISTS`, and names with a schema prefix.
Temporary tables create no entry.
An unsupported table declaration gives a warning with the file and line.
These declarations include `AS SELECT`, `LIKE`, inherited tables, and partitions.

A manual table gives a warning.
Both tenant checks read constraint drops, additions with `NOT VALID`, and `VALIDATE CONSTRAINT`, including actions separated by commas.
An unsupported constraint change gives a warning with the file and line.
This text check cannot verify an arbitrary SQL form.
Use `testkit.AssertTenantSchema` to check the schema in a database.

Both tenant checks skip an app without the auth module or `api/db/migrations`.
Neither check runs with `spinup doctor --quick`.
Both checks run during the verification of `spinup upgrade`.
If the lock has the auth pack but lacks `api/db/kit/00012_tenants.sql`, each check gives one warning.
The warning tells you to run `spinup upgrade`.
This rule uses the lock entry and compares no version.

**Fix:** run `spinup g tenancy` and review `spinup.resources.toml`.
Then correct the schema with an app migration.
If the list does not parse, correct the error that the check reports.

### roles-drift

The file `api/internal/roles/roles.gen.go` comes from `[auth]` in `spinup.toml`. The check also reads `api/cmd/api/main.go` for `auth.WithRoles`.
It skips an app without the auth module.
**Fix:** run `spinup g roles`. If `main.go` lacks the calls, see [Roles](../build/roles.md).

### audit-wired

The audit trail needs `audit.Command` and `authsink` in `api/cmd/api/main.go`. It also needs a trigger on `user_identities` when that table exists.
It skips an app without the audit module.
**Fix:** add the wiring that [Audit trail](../audit.md) shows. For the trigger, run `spinup g audit user_identities` and then `spinup db migrate up`.

### apikeys-drift

The files `api/internal/apikeys/apikeys.gen.go` and `web/src/lib/apikeys.gen.ts` come from the `[apikeys]` tables in `spinup.toml`.
It skips an app without the apikeys module. It warns when:

- `spinup.toml` has an invalid `[apikeys]` table.
- A generated file is missing or differs from `spinup.toml`.

**Fix:** run `spinup g apikeys`. See [API keys and plans](../build/api-keys.md).

### apikeys-wired

The apikeys module needs wiring in `api/cmd/api/main.go`: `apikeys.NewStore`, `auth.WithBearer` with the store, `Start`, the middleware after the auth middleware, `Routes`, the `apikeys` command, and `Close`.
It skips an app without the apikeys module. It reports the first missing call.
If the app also has the audit module, it warns when the audit functions did not exist when the apikeys migration ran.

**Fix:** add the line that `Try:` shows. For the audit triggers, see [API keys and plans](../build/api-keys.md#the-audit-trail).

### mcp-wired

The mcp module needs wiring in `api/cmd/api/main.go`: `New` from the app package `api/internal/mcp`, `Routes` of the server inside `app.New`, and `apikeys.WithRPCPath` in the `apikeys.NewStore` call.
Without `WithRPCPath`, the apikeys middleware refuses every POST of a read key, so a read key cannot call a read-only tool.
It skips an app without the mcp module. It reports the first missing call.

**Fix:** add the line that `Try:` shows. See [MCP server](../build/mcp.md).

### billing-drift

The files `api/internal/billing/billing.gen.go` and `web/src/lib/billing.gen.ts` come from the `[billing]` table in `spinup.toml`.
It skips an app without the billing module. It warns when:

- `spinup.toml` has an invalid `[billing]` table.
- A generated file is missing or differs from `spinup.toml`.

**Fix:** run `spinup g billing`. See [Billing with Stripe](../build/billing.md).

### billing-wired

The billing module needs wiring in `api/cmd/api/main.go` and `api/cmd/worker/main.go`: `kitbilling.New` with `WithJobs`, `WithWebhookSecrets`, and `WithPublicOrigin`, `Routes` and the `billing` command in the API, and `Register` in the worker.
With the apikeys module, it also checks `apikeys.WithSessionOnly` and `kitbilling.WithAPIKeys`. With the deploy pack, it checks the two Stripe secrets in `deploy/compose.yml`.
It skips an app without the billing module. It reports the first missing line.

**Fix:** add the line that `Try:` shows. See [Billing with Stripe](../build/billing.md).

### flags-drift

The files `api/internal/flags/flags.gen.go` and `web/src/lib/flags.gen.ts` come from the `[flags.KEY]` tables in `spinup.toml`.
It skips an app without the flags module. It warns when:

- `spinup.toml` has an invalid flag table.
- A generated file is missing or differs from `spinup.toml`.
- A flag has an `expires` date before today (UTC).

**Fix:** run `spinup g flags`. For an expired flag, remove its table and its uses, run `spinup g flags`, and then run `flags prune --yes`. See [Feature flags](../build/flags.md).

### flags-wired

The flags module needs wiring in `api/cmd/api/main.go`: `flags.New` with `flags.WithDeclared`, `Start`, the middleware after the auth middleware, `Routes`, the `flags` command, and `Close`.
It skips an app without the flags module. It reports the first missing call.
If the app also has the audit module, it warns when the audit functions did not exist when the flags migration ran.

**Fix:** add the line that `Try:` shows. For the audit triggers, see [Feature flags](../build/flags.md#the-audit-trail).

### webhooks-wired

The webhooks module needs wiring in the API and in the worker. The check reads each Go file under `api/cmd/` and `api/internal/`, so a wiring in a helper package counts.
It skips an app without the webhooks module. It fails when:

- No Go file under `api/cmd/api/` or `api/internal/` calls `app.WithPublicRoute` with `kitwebhooks.Pattern`.
- A Go file mounts the path `/api/webhooks/` with `WithRoutes` or `mux.Handle`. That mount is inside the session and API key middleware.
- No Go file under `api/cmd/worker/` or `api/internal/` calls the method `Work` of the module.
- The file `api/internal/webhooks/webhooks.go` or the file `api/db/kit/00019_webhook_events.sql` is missing.

It warns when `Bindings` in `api/internal/webhooks/webhooks.go` returns no binding. A new app has no source yet, so the warning is correct there.

**Fix:** add the line that `Try:` shows. To end the warning, add a binding. See [Signed webhooks](../build/webhooks.md).

### connect-wired

The connect module needs wiring in the API. The check reads each Go file under `api/cmd/api/` and `api/internal/`, so a wiring in a helper package counts.
It skips an app without the connect module. It fails when:

- The file `api/internal/connect/connect.go` or the file `api/db/kit/00020_connect.sql` is missing.
- A Go file mounts a path under `/api/connect/` with `app.WithPublicRoute`. That mount has no session.
- No Go file passes the method `Routes` of the connect service to `app.WithRoutes`.
- No Go file calls `crypt.Load`, so the service has no data key.
- The app has the apikeys module, and no Go file passes `kitconnect.SessionPrefix` to `apikeys.WithSessionOnly`.

It warns when `Providers` in `api/internal/connect/connect.go` returns no provider. A new app has no provider yet, so the warning is correct there.
It also warns when no Go file mounts the app command `crypt`.

**Fix:** add the line that `Try:` shows. To end the warning, declare a provider. See [Connected accounts](../build/connected-accounts.md).

### sms-wired

The sms module needs wiring in the API and in the worker. The check reads each Go file under `api/cmd/` and `api/internal/`, so a wiring in a helper package counts.
It skips an app without the sms module. It reads no variable and no secret. It fails when:

- No Go file under `api/cmd/api/` or `api/internal/` calls the method `Binding` of the kit service. Then no reply reaches the ledger, and a `STOP` does nothing.
- No Go file under `api/cmd/worker/` or `api/internal/` calls the method `Binding`. The worker runs the handler of a reply, so it needs the same binding.
- No Go file under `api/cmd/worker/` or `api/internal/` calls the method `Work` of the kit service. Then no text is pruned.
- The file `api/internal/sms/sms.go` or the file `api/db/kit/00021_sms.sql` is missing.

The binding of the texts is in `main.go`, not in `Bindings` of `api/internal/webhooks/webhooks.go`. So `webhooks-wired` can still warn that `Bindings` returns no binding.

**Fix:** add the line that `Try:` shows. See [Texts](../build/texts.md).

### lock-valid

`spinup.lock` records what spinup rendered. The check parses it.
**Fix:** restore the file from Git. Do not edit it by hand.

### cli-version

The check compares the CLI version with the version that wrote `spinup.lock`.
It warns when the CLI is older, or much newer.
It says `spinup <cli> is older than <pin>, the version that wrote spinup.lock` when the CLI is older.
It says `spinup <cli> is newer than <pin>, the version that wrote spinup.lock` when the CLI is much newer.
**Fix:** run `spinup self-update`, or run `spinup upgrade --plan`.
The notice uses `SPINUP_NO_PIN_NOTICE=1` as its switch.

### managed-missing

A managed file is one that spinup owns. If you delete one, the upgrade cannot merge it.
This check only warns.
**Fix:** run `spinup restore <path>`.

### kit-version

The CLI and the kit must share the major and minor version. Patch versions can differ.
The check skips an app that points the kit at a local folder.
A development build of the CLI renders the templates of its checkout. These templates can import kit packages that the released kit lacks.
If a development CLI finds no local kit folder in `api/go.mod`, the check warns.
**Fix for a release build:** run `spinup upgrade`.
**Fix for a development build:** set `SPINUP_KIT_REPLACE=<checkout>/kit` when you run `spinup new`. In an existing app, run `go mod edit -replace` in `api/`, as the `Try:` line shows. See [Support policy](../policy/support.md).

### openapi-drift

This local check is not quick. It compares the OpenAPI bundle with the files in `api/openapi/`, byte for byte.
When the bundle has paths, it generates Go types with the app's `oapi-codegen.yaml` and compares the configured output.
It writes the temporary config and output outside the app. It fails when a generated file is stale.
It skips without `api/openapi/`, or when the Go toolchain or cached modules are unavailable.
It also skips for a new app that has no routes and no `bundle.gen.yaml` yet.
**Fix:** run `spinup g openapi`.

### sqlc-drift

This local check is not quick. It runs `sqlc diff` in `api/` and compares the generated store with its SQL sources.
It fails when the files differ and shows the first 20 lines of the diff. It does not change the app.
It skips without `api/sqlc.yaml`, without `.sql` files in `api/db/queries`, or when the tool cannot run.
The generated config needs no database for this check.
**Fix:** run `spinup db sqlc`.

### client-drift

The web app calls the API through a generated TypeScript client. The check builds a fresh client from `api/openapi/bundle.gen.yaml` and compares.
It fails when the client is stale or the tool fails. A tool failure includes the tool message.
It skips an app without a web app, and an app where `web/node_modules` does not exist.
**Fix:** run `spinup g client`.

### web-bundle

This local check is not quick. It sums the client JavaScript and CSS in `web/build`, with raw and brotli sizes.
The default limits are 1,500,000 bytes raw and 400,000 bytes brotli. The file `web/bundle-budget.json` can override these limits.
It warns above either limit. It skips without a build. See [Web bundle](../web-bundle.md).

### deploy-env

The check reads each `deploy/environments/*.toml` file.
It fails for an unknown key or invalid TOML.
It also fails for an invalid name, type, or value in `[env]`.
It refuses reserved names, secret names, and `_API_BASE` names in production.
A non-empty `[env]` requires `env_file: [app.env]` on `api` in `deploy/compose.yml`.

The check reads names in `secrets/<env>.enc.yaml` without decryption.
It fails when a name also appears in `[env]`.
If it cannot parse the secrets file, it warns. The deploy checks the overlap after decryption.

**Fix:** follow each `Try:` line. See [Plain variables](../deploy/environments.md#plain-variables).

### plaintext-secrets

The check lists the files in Git (`git ls-files`). It fails for each of these:

- A tracked `.env` or `.env.*` file, except `.env.example`.
- A tracked `*.agekey` private key.
- A tracked `secrets/*.yaml` file that is not encrypted with sops.
- A `.gitignore` that does not exclude `.env` files.

The check also fails when the folder is not a Git repository. The message is `tracked files could not be inspected`.
**Fix:** run `git rm --cached <file>` for a tracked file. Encrypt secrets with `spinup secrets`. Add `.env`, `.env.*`, and `*.agekey` to `.gitignore`.

### services

The check validates each `[[services]]` table, the `Dockerfile`, the OpenAPI file, the generated Go client, and the secret names in `secrets/<env>.enc.yaml`.
A missing file is a failure. A missing client or secret is a warning.
**Fix:** follow the `Try:` line under each finding. See [Sidecar services](../services.md).

## Remote checks

`spinup doctor --remote --env production` connects to the VM over SSH and runs these checks.
It does not change anything on the VM.

<!-- doctest: skip -->
```console
$ spinup doctor --remote --env production
ok	remote-backup-age	The newest backup is less than 26 hours old.
ok	remote-certs	The TLS certificate has at least 30 days remaining.
ok	remote-clock	The VM clock is synchronized.
ok	remote-deploy-lock	No deploy lock is held.
warn	remote-disk	Disk use on /var/lib/docker is 84%.
Try: Free disk space before deployment.
ok	remote-docker	Docker and the application stack are running.
ok	remote-monitoring	The monitoring stack is running.
ok	remote-secrets-dir	The secrets directory has safe permissions.
ok	remote-unattended-upgrades	Unattended upgrades are enabled.
```

| ID | Warns when | Fails when | Fix |
| --- | --- | --- | --- |
| `remote-backup-age` | The newest backup is older than 26 hours, or the VM has no readable backup metric. | The newest backup is older than 48 hours. | Run `spinup backup now --env <env>`. |
| `remote-backup-retention` | The prune timer is absent, disabled, inactive, or failed. The prune service failed or cannot be inspected. | An expired dump remains, the inventory is unreadable or invalid, or the age policy is invalid. | Inspect `spinup backup prune --env <env> --plan`. Repeat bootstrap and schedule installation. |
| `remote-certs` | The certificate expires in less than 30 days. | The certificate expires in less than 7 days, or the chain or host name is wrong. | Check the public URL. Caddy renews certificates on its own. |
| `remote-clock` | The VM clock is not synchronized. | | Turn on NTP, for example `timedatectl set-ntp true`. |
| `remote-deploy-lock` | A lock has expired or is damaged. | | Run `spinup deploy unlock --force --env <env>` after you check that no deploy runs. |
| `remote-disk` | `/` or `/var/lib/docker` is more than 80% full. | A path is more than 90% full. | Remove old releases with `spinup releases prune`. Remove unused Docker images. |
| `remote-docker` | | Docker is not running, or the app stack is not up. | Run `spinup deploy status --env <env>`. |
| `remote-monitoring` | | The monitoring stack is not running. | Run `spinup deploy --env <env>`. The deploy starts the stack. |
| `remote-secrets-dir` | | The secrets folder is not mode 0700, or a secret file is not mode 0600. | Run `chmod 700` and `chmod 600` on the VM, with the deploy user as owner. |
| `remote-unattended-upgrades` | Automatic security updates are off. | | Enable the `unattended-upgrades` service. |

`remote-backup-age` shows `ok` when the app has no backups module. `remote-certs` skips an environment with no `public_url`. `remote-monitoring` skips an app without monitoring.

### remote-backup-retention

The check runs only when the backups module and a non-empty `max_age` enable the age policy.
Otherwise, it reports `ok` without reading remote inventory or timer state.
It uses the shared age parser. Only `pgdump` supports this policy. The default backend remains `pgbackrest`.

The check reads the actual directory at `/opt/<app>/backups/pgdump/`.
It uses UTC creation times from dump labels, rather than file modification times or the newest-backup metric.
A dump at or before the cutoff causes failure, even when a recent dump also exists.
An unreadable, missing, or invalid inventory causes failure.
An empty readable inventory has no expired dumps and can pass this check.
The separate `remote-backup-age` check keeps its freshness thresholds of 26 and 48 hours.

The check inspects the prune timer and its service.
An absent, disabled, inactive, failed, or unreadable schedule causes a warning.
An inventory failure takes precedence over a schedule warning. The result includes both findings.
The check performs no deletion.

After an upgrade, run these commands:

```sh
spinup server bootstrap --env production
spinup backup schedule --env production
```

Bootstrap connects as a user with passwordless sudo. The `deploy` user does not have general sudo. So for the bootstrap run, set `user` of the environment to an administrator account with passwordless sudo. Then set `user` back to `deploy` and install the schedule.

An existing VM needs bootstrap again to receive the sudo rule for the prune timer.

The count and age rules can expire the final dump.
The `max_age = "672h"` example means 28 days, with margin below 30 days for a healthy daily prune.
A stopped VM or scheduler can exceed that interval. The doctor reports the breach when it runs.
Separate copies, exports, snapshots, and storage versions require separate expiry policies.
See [Limit the age of dumps](../commands/backup.md#limit-the-age-of-dumps).

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| `fail plaintext-secrets ... could not be inspected` | The folder is not a Git repository. | Run `git init`, or ignore the check in a scratch folder. |
| `fail docker` right after you start Docker | The daemon is still starting. | Wait a few seconds, then run the command again. |
| `fail ports ... busy outside this app` | A different program uses the port. | Stop it, or run `spinup dev` so it picks free ports. |
| `warn kit-version` after a spinup update | The CLI is newer than the kit in `api/go.mod`. | Run `spinup upgrade`. |
| Every remote check fails | SSH cannot reach the VM. | Check `host`, `user`, and `port` in the [environment](../deploy/environments.md). |

## See also

- [The doctor command guide](../commands/doctor.md): the command and its flags
- [Global flags](global-flags.md): exit codes and `--json`
- [Monitoring](../monitoring.md): what runs on the VM
- [Support policy](../policy/support.md): the tool versions that spinup supports
- [Flag reference of doctor](../site/commands/doctor.md)
