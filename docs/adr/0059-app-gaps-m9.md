# ADR 0059: Connection cleanup, tenant mail, database copies, deploy preview, and backup age

Status: accepted (owner, 2026-12-12).
Date: 2026-12-10
Extends: ADR 0056 (tenant lifecycle), ADR 0049 (connected accounts), ADR 0013 (mail), ADR 0011 (backups), and ADR 0058 (deploy configuration)
Related: ADR 0004 (backup backends), ADR 0028 (kit migrations), and ADR 0047 (tenant jobs)

## Context

Five core gaps prevent the remaining app checks. These gaps concern connection cleanup, queued mail, database copies, deploy preview, and backup expiry.

G1 to G4 are closed. This ADR does not change their contracts.

The integration source already contains ADRs 0055 to 0058. This ADR extends their contracts without repeating their implementation.

These changes apply directly before v1. They introduce no behavior-version gate.

Existing public mail calls remain valid. Managed files use the existing three-way merge. Section 2.8 names the codemod for a scaffold file.

All public examples use synthetic data. Public documentation must contain no private app name, business detail, new vendor brand, or price.

## Decisions

### 1. G5: Revoke connections before the tenant cascade

#### Decision and reason

1.1 Keep `connect.Service.RemoveTenantStrict(ctx, tenantID) (int, error)`. Change its successful result from immediate row deletion to completed credential cleanup.

Reason: an app can retain a connection reference until the tenant deletion. That reference must not prevent token revocation.

1.2 Preserve the existing account lock, row lock, share rule, revoke timeout, and sanitized errors.

1.3 After a successful revoke, update the connection in the same database transaction:

- Set `status='revoked'`.
- Clear `access_token` and `refresh_token`.
- Clear `expires_at`, `retry_at`, and `refreshed_at`.
- Clear `reason`.
- Advance `generation` once.
- Set `updated_at` from the service clock.
- Record `connect.removed` once.

Do not delete the connection row in this hook.

1.4 The existing exceptions remain valid: a shared account, absent tokens, or `ErrNoRevoke` permits credential cleanup without a confirmed revoke.

A provider failure preserves the row and sealed tokens. The transaction must not record a successful removal.

1.5 Return the number of connections that this call newly sanitizes. A repeated call returns zero for connections already sanitized.

A connection already marked revoked, with no tokens or expiry data, needs no further update or event.

#### Exact contract

1.6 Change `kit/x/connect/remove_strict.go`. Update its documentation and the assertions in `kit/x/connect/lifecycle_test.go`.

Keep `connect.Service.Remove` and `RemoveTenant` unchanged.

1.7 Retain the current error form:

```text
connect: cannot remove the connections because <safe reason>
Try: repair the connection cleanup and retry the tenant removal.
```

Do not retain provider text, account identifiers, or tokens through error wrapping.

1.8 The final deletion remains in `kit/x/tenants/worker.go`, through `deleteTenant`.

The current catalog check finds direct foreign keys to `tenants(id)` whose delete action is not `CASCADE`. Preserve that check and `tableBlocked`.

The catalog check does not prove that every indirect reference permits deletion. A database test must prove the connection reference case.

1.9 Test two synthetic app tables with these relationships:

```sql
tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
FOREIGN KEY (tenant_id, connection_id)
    REFERENCES connect_connections(tenant_id, id)
```

The composite references use the default `NO ACTION`. Both tables retain their rows during the hook.

The final `DELETE FROM tenants` must remove the tenant, its app rows, and its connection rows in one statement.

Do not weaken an app foreign key or remove app history before the cascade.

### 2. G6: Tenant mail with a durable submission key

#### Decision and reason

2.1 Add `kit/mail/queue`. Give each tenant submission a durable ledger entry and a tenant job.

Reason: River uniqueness expires with job retention. It cannot preserve a submission key for the lifetime of a tenant.

2.2 Keep `mail.Mailer`, `mail.Message`, and the existing generated `Send*` methods unchanged.

Use the new queue explicitly for tenant mail. Password resets and other account mail retain their existing path.

Reason: the kit cannot infer a tenant from an email address or an arbitrary context.

#### Schema and ownership

2.3 Reserve kit migration `00030_mail_submissions.sql`:

```text
internal/templates/packs/mail/files/api/db/kit/00030_mail_submissions.sql
```

Declare it as `managed` in the mail pack:

```toml
[[files]]
path = "api/db/kit/00030_mail_submissions.sql"
source = "files/api/db/kit/00030_mail_submissions.sql"
class = "managed"
when = "modules contains 'jobs' && modules contains 'auth'"
```

Create this table:

```sql
CREATE TABLE mail_submissions (
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    key text NOT NULL,
    message_sha256 bytea NOT NULL,
    job_id bigint,
    created_at timestamptz NOT NULL DEFAULT now(),
    sent_at timestamptz,
    PRIMARY KEY (tenant_id, key),
    CHECK (key ~ '^[A-Za-z0-9][A-Za-z0-9._:/-]{0,199}$'),
    CHECK (octet_length(message_sha256) = 32)
);
```

`job_id` has no foreign key to River. River can remove a completed job while the submission key remains.

The ledger stores no recipient, subject, or body. It needs no audit trigger.

2.4 The private arguments implement `jobs.TenantArgs`:

```go
type sendArgs struct {
    TenantID int64        `json:"tenant_id"`
    Key      string       `json:"key"`
    Message  mail.Message `json:"message"`
}

func (sendArgs) Kind() string    { return "mail.send_tenant" }
func (a sendArgs) Tenant() int64 { return a.TenantID }
```

Use queue `mail` and ten attempts. River arguments and metadata must both contain `tenant_id`.

The existing tenant drain and job deletion therefore cover queued, completed, cancelled, and discarded tenant mail.

#### API and retry behavior

2.5 Export only this queue API:

```go
func New(pool *pgxpool.Pool) (*Queue, error)

func (q *Queue) Enqueue(
    ctx context.Context,
    tenantID int64,
    key string,
    message mail.Message,
) error

func (q *Queue) Register(w *jobs.Worker, transport mail.Mailer)
```

`New` rejects a nil pool. `Register` follows the existing registration rules and runs before `Worker.Start`.

2.6 `Enqueue` performs these operations in one transaction:

1. Lock the tenant row with `FOR SHARE`.
2. Refuse a missing or removing tenant.
3. Validate the key and message.
4. Hash the JSON encoding of `mail.Message`.
5. Insert the ledger entry and tenant job.
6. Store the returned job ID.
7. Commit both records.

A marked tenant remains eligible, as with `jobs.RegisterTenant`.

A repeated tenant-and-key pair with the same hash returns success without another job. A different hash returns:

```text
mail: cannot queue the message because the submission key already identifies another message
Try: reuse the original message, or use a key for a different submission.
```

Keys must contain no recipient, token, or personal data. An example is `weekly-report/2026-12-07`.

2.7 Register delivery with `jobs.RegisterTenant`. Lock the tenant before the ledger row, using the same order as enqueue.

Hold the ledger row lock while calling the transport. If `sent_at` exists, return success without another transport call.

After a successful transport call, commit `sent_at` before returning to River. A later River retry then finds the receipt.

A failed transport call leaves `sent_at` empty. An absent ledger entry cancels the job with a sanitized error and a `Try:` line.

Keep submission keys until tenant deletion. Do not expire them with River jobs.

A discarded job requires an operator retry of that job. Repeating `Enqueue` does not create a replacement job.

#### Generated files and adoption

2.8 Add a managed file:

```text
internal/templates/packs/mail/files/api/internal/mail/tenant.go.tmpl
```

It generates `api/internal/mail/tenant.go` only with `auth` and `jobs`. It provides:

```go
func (m *Mailers) RegisterTenant(w *jobs.Worker, pool *pgxpool.Pool) error
```

This method constructs the queue and registers `m.transport`.

The standard worker template calls it after `mailers.Register(w)`. `WorkerCommand(pool)` also calls it.

Keep the scaffold `mailers.go` unchanged. It needs no new field or constructor argument.

The scaffold worker needs codemod `0011_tenant_mail_worker`. Section 7 assigns its implementation.

2.9 With `auth` and `jobs`, `spinup g mailer <name>` also generates:

```go
func (m *Mailers) Queue<Name>(
    ctx context.Context,
    q *queue.Queue,
    tenantID int64,
    key string,
    to string,
    data <Name>Data,
) error
```

It renders the existing templates and calls `q.Enqueue`. It preserves the existing `Send<Name>` signature.

The generator still returns a `vfs.Plan`. It writes no file directly.

2.10 The delivery guarantee is limited.

A recorded success prevents another send on a later job retry. The ledger also prevents duplicate enqueue after River removes the original job.

A send accepted by the server can repeat if its answer is lost. A database failure before the receipt commits can also permit another send.

This contract does not provide exactly-once SMTP delivery. The [PostgreSQL transaction contract](https://www.postgresql.org/docs/18/tutorial-transactions.html) cannot make an external SMTP transaction atomic.

### 3. G7: Dump and restore an explicit database

#### Decision and reason

3.1 Add `--database-url` and `--allow-production` to `spinup db dump` and `spinup db restore`.

Reason: an explicit URL identifies the requested copy. The existing Compose path remains available without changing existing scripts.

3.2 These examples identify separate databases:

```sh
spinup db dump copy.dump --database-url "$SOURCE_DATABASE_URL" --non-interactive
spinup db restore copy.dump --database-url "$DESTINATION_DATABASE_URL" --yes --non-interactive
```

Setting `DATABASE_URL` alone continues to have no effect on these two commands. The explicit flag selects the new path.

#### Exact contract

3.3 Add these fields to `internal/db/ops.Options`:

```go
DatabaseURL     string
AllowProduction bool
```

Keep target parsing, guards, and command construction in `internal/db/ops`. Keep Cobra wiring in `internal/cli`.

3.4 Accept `postgres://` and `postgresql://` URLs with one host and a non-empty database name.

Reject multiple hosts and query parameters that override the target, including `host`, `hostaddr`, `port`, `dbname`, and `service`.

Support the documented libpq SSL parameters and `connect_timeout`. Reject unsupported parameters instead of silently discarding them.

Never print the URL, password, or raw parser error.

3.5 Treat these hosts as local: `localhost`, `127.0.0.1`, and `::1`.

A non-local target requires `--allow-production`. An explicitly selected protected environment, or an environment named `production`, also requires that flag.

This conservative rule does not perform DNS resolution.

Use this refusal:

```text
Cannot use the database target because it is protected or is not local
Try: verify the target, then pass --allow-production.
```

For a selected protected environment, also apply `project.ConfirmProtected`. Restore still requires its existing confirmation or `--yes`.

`--yes` does not replace `--allow-production`.

3.6 The URL path invokes local PostgreSQL tools through `internal/exec`. It invokes no Compose command.

Pass credentials through a controlled libpq environment. Remove inherited `PG*` target settings before constructing that environment.

Pass the database through an explicit `--dbname` argument. Quote it as a libpq `dbname` value, so unusual names cannot become connection parameters.

Do not depend on `PGDATABASE` alone for restore. [PostgreSQL documents that limitation for `pg_restore`](https://www.postgresql.org/docs/18/app-pgrestore.html).

Use:

```text
pg_dump --format=custom --no-password --dbname=<database-only connection string>
```

Use:

```text
pg_restore --clean --if-exists --no-owner --no-acl --single-transaction --exit-on-error --no-password --dbname=<database-only connection string>
```

The archive enters restore through stdin. A [single transaction](https://www.postgresql.org/docs/18/app-pgrestore.html) prevents partial database changes after a restore error.

3.7 Preserve atomic dump publication. Use a private temporary file, mode 0600, and rename it only after success.

A failed dump preserves any existing destination file.

3.8 Dry-run performs validation and guards, but contacts no database. Its output contains no credentials.

Every error ends with a `Try:` line. A missing tool names `pg_dump` or `pg_restore` and directs the user to install matching PostgreSQL client tools.

### 4. G8: An offline deploy preview

#### Decision and reason

4.1 Add this command form:

```sh
spinup deploy --dry-run --offline --env production \
  --secret-name DATABASE_URL \
  --secret-name POSTGRES_PASSWORD \
  --json --non-interactive
```

`--secret-name` is repeatable. Supply every name required by the selected packs and sidecar declarations.

Reason: a names-only inventory permits structural validation without reading secret files or contacting a VM.

4.2 Keep the existing `--plan` and ordinary `--dry-run` behavior. They still read the VM.

`--offline` requires `--dry-run`. It cannot combine with `--resume`, `--redeploy`, or provisioning.

Use this error:

```text
Cannot preview the deploy because --offline requires --dry-run
Try: run spinup deploy --dry-run --offline --env <environment>.
```

#### Exact contract

4.3 Add `Options.Offline bool` and `Options.SecretNames []string` in `internal/deploy/flow.go`.

Dispatch offline preview before remote preflight in `internal/deploy/flow_steps.go`.

Implement it in `internal/deploy/offline.go`. Reuse the release file assembly and environment validators.

Do not copy the rules of ADR 0058 into another validator.

4.4 Offline preview:

- Reads `spinup.toml`, the selected environment TOML, and permitted deployment source files.
- Performs strict environment parsing and managed-file checks.
- Renders `app.env`, the release `.env`, sidecar Compose, and public route files.
- Checks both colors and the selected edge overlays.
- Validates the secret names and their overlap with `[env]`.
- Checks required deploy, sidecar, and statically declared backup secret names.
- Runs local Compose configuration validation.
- Removes its temporary directory on success and failure.

It does not read a repository `.env` or any file under `secrets/`. It does not decrypt secrets.

It does not invoke SSH, provisioning, builds, image inspection, image pulls, deploy hooks, or remote commands.

4.5 Validate secret names with the existing name rules. Sort and deduplicate them.

A missing required name produces:

```text
Cannot preview the deploy because required secret names are missing: <sorted names>
Try: repeat --secret-name <NAME> for each required secret.
```

This check verifies declared names only. It cannot verify installed values or secret overrides of backup configuration.

4.6 Render into a private temporary directory. Generate environment files from the selected configuration.

Reject undeclared `env_file` paths, absolute paths, symlinks, and references that escape the temporary release.

Permit only files included in the release bundle. Never satisfy a missing file with a repository `.env`.

4.7 Run these operations through `internal/exec`:

```text
docker compose --project-directory <temporary release> --env-file <temporary release>/.env -p <project> -f <files...> config --format json
```

Use the same file combinations as deploy. Enable the profiles needed to validate generated services.

Do not use `--no-env-resolution`, `--no-interpolate`, or `--no-consistency`. Those options would skip required checks.

Compose documents both [environment resolution](https://github.com/docker/compose/blob/main/internal/e2e/env_file_test.go) and the [configuration options](https://github.com/docker/compose/blob/main/docs/reference/compose_config.md).

4.8 Control the subprocess environment. An inherited Compose variable must not override the rendered release.

The command requires the Compose CLI. It requires no running Docker daemon.

The main loop runs the real Compose check. A lane uses a recording runner for static tests.

4.9 A host is not required for offline preview.

When runtime inputs are absent, use deterministic placeholders inside the temporary preview only. Record each substituted input in `unresolved`.

Do not write a placeholder into project configuration. Do not describe it as an owner choice.

Use fixed preview values for color, image references, UID, GID, and any absent public origin. Derive image suffixes from HEAD.

The JSON result contains:

```json
{
  "mode": "offline",
  "valid": true,
  "deploy_ready": false,
  "files": [],
  "secret_names": [],
  "unresolved": [],
  "unverified": [
    "remote_state",
    "images",
    "secret_values"
  ]
}
```

Sort each collection. Report relative paths and hashes, rather than temporary paths.

Structural success returns zero. Missing owner inputs keep `deploy_ready=false` and remain explicit in `unresolved`.

A validation failure returns nonzero. Neither outcome asserts that production can serve traffic.

### 5. G9: A maximum age for logical backups

#### Decision and reason

5.1 Add optional `[backups] max_age` beside `retention`:

```toml
[backups]
backend = "pgdump"
retention = "7"
max_age = "672h"
```

`retention` remains a count. `max_age` is a Go duration from `1h` through `87600h`. An omitted or empty value disables the age rule.

Reason: independent dumps permit expiry of the final old backup without breaking a dependency chain.

5.2 Support `max_age` with `pgdump` in this change. Reject it for `pgbackrest` and `walg`.

Keep pgBackRest as the default backend, as ADR 0004 requires.

Reason: pgBackRest preserves a final full backup even with explicit set expiry. Its native policy cannot establish this maximum age. See its [pinned command reference](https://pgbackrest.org/prior/2.59.3/command.html).

Do not translate `max_age` into a native time-retention setting and claim equivalent behavior.

An installation that requires this age policy selects `pgdump`. It accepts the existing lack of point-in-time restore.

#### Exact contract

5.3 Add this field to `project.Config.Backups`:

```go
MaxAge string `toml:"max_age"`
```

Add one parser in `internal/project/backups.go`:

```go
func (c *Config) BackupMaxAge() (time.Duration, error)
```

Call it from project validation, backend construction, schedule rendering, and the retention doctor check.

Use these errors:

```text
backups.max_age is invalid because it must be a duration from 1h to 87600h
Try: set [backups] max_age = "672h", or omit max_age.
```

```text
backups.max_age is unavailable for backend <backend>
Try: select [backups] backend = "pgdump", or omit max_age.
```

5.4 Extend `pgdump.PGDump` with `MaxAge time.Duration`. Continue using its injected `Now` clock.

Expire the union of:

- Dumps outside the newest configured count.
- Dumps whose creation time is at or before `Now().UTC().Add(-MaxAge)`.

Use the creation time in the validated UTC dump label. A copied file or changed mtime must not renew its age.

The age rule may delete the final dump. An empty repository is an explicit consequence of this policy.

5.5 Add `PGDump.PlanExpire`. `spinup backup prune --plan` must identify the same candidates without deleting them.

Validate labels and regular files before removal. Never remove a symlink, partial dump, unknown path, or malformed label.

Serialize expiry with the existing backup runner lock at `/opt/<app>/backups/run.lock`.

5.6 Add independent managed units:

```text
spinup-<app>-backup-prune.service
spinup-<app>-backup-prune.timer
```

Their source files are:

```text
internal/templates/packs/backups/files/deploy/systemd/backup-prune.service.tmpl
internal/templates/packs/backups/files/deploy/systemd/backup-prune.timer.tmpl
```

The service runs:

```text
/opt/<app>/backups/run.sh prune
```

The timer uses:

```ini
[Timer]
OnCalendar=*-*-* 00:00:00 UTC
OnBootSec=5m
Persistent=true
RandomizedDelaySec=0
AccuracySec=1min
```

5.7 `run.sh prune` performs retention without creating a backup. It takes the existing runner lock.

For `pgdump`, it applies the same count and age rules as the CLI. Render the validated duration as integer seconds.

For other backends, it applies their existing count policy. A non-empty unsupported age policy must already have failed validation.

A prune does not advance successful backup metrics.

5.8 Extend schedule installation, removal, status, and bootstrap sudo rules for the fourth timer.

After an upgrade, the owner runs:

```sh
spinup server bootstrap --env production
spinup backup schedule --env production
```

Existing managed backup files merge normally. The backups pack needs no codemod.

5.9 Register `remote-backup-retention` in the existing `internal/doctor/remote` package.

When `max_age` is enabled:

- Inspect the actual dump inventory.
- Report failure if an expired dump remains.
- Report a warning if the prune timer is absent, disabled, or failed.
- Report failure if the inventory cannot be checked.
- Perform no deletion.

Keep `remote-backup-age`. A recent backup and an expired old backup are different conditions.

5.10 A schedule failure does not silently satisfy the policy.

The example uses 28 days. With a healthy daily prune, it leaves margin below a 30-day requirement.

A stopped VM or scheduler can exceed that interval. The doctor reports the breach when it runs.

The policy covers only the configured backup directory. Separate copies, snapshots, exports, and storage versions require their own expiry policy.

## Tests

6.1 Write failing tests before implementation. Use synthetic identifiers and existing fakes.

6.2 G5 tests prove:

- A failed revoke preserves sealed tokens.
- A successful retry sanitizes the retained row.
- A repeat makes no new revoke or event.
- Another tenant remains unchanged.
- App `NO ACTION` references survive the hook.
- The real tenant lifecycle completes the final cascade.
- The existing non-cascade tenant guard still refuses remaining rows.

6.3 G6 tests prove:

- One tenant and key creates one job under concurrent enqueue.
- Another tenant can use the same key.
- A changed message with the same key fails.
- Enqueue and job insertion roll back together.
- A committed receipt survives worker replacement and River retry.
- Duplicate enqueue remains suppressed after River removes a completed job.
- Transport failure remains retryable.
- Tenant removal finds mail in every River state and removes the ledger.
- The default worker and dedicated mail worker register the new kind.
- Existing account mail still works.
- All supported module combinations compile.

6.4 G7 tests prove command selection, guards, redaction, atomic dumps, and restore rollback.

A PostgreSQL test must dump one database and restore into a second empty database through the actual CLI.

An unrelated database must remain unchanged. A failed restore must leave its destination unchanged.

6.5 G8 tests use callbacks that fail immediately if preview calls remote, decrypt, build, or HTTP dependencies.

Test malformed TOML, reserved variables, missing secret names, environment overlap, path escapes, and missing `env_file` inputs.

The main loop runs the real Compose CLI with a deliberately unusable Docker endpoint. Configuration validation must still succeed.

6.6 G9 tests use fixed clocks. Cover the cutoff boundary, count and age together, the final old dump, changed mtimes, malformed labels, and prune plans.

Run the scheduled prune without a new backup. Compare its results with the CLI policy fixtures.

Test installation, removal, sudo rules, timer status, and doctor findings.

## Units

| Gap | Units | Closure evidence |
|---|---|---|
| G5 | M9g-1 | Strict cleanup and tenant cascade pass with app references. |
| G6 | M9g-2 through M9g-6 | Durable queue, generated wiring, upgrade path, and deletion tests pass. |
| G7 | M9g-7 and M9g-8 | Actual CLI copy between explicit databases passes. |
| G8 | M9g-9 and M9g-10 | Offline preview passes real Compose validation without a VM. |
| G9 | M9g-11 through M9g-15 | Independent expiry and retention diagnostics pass. |

The main loop adopts the repaired core into the fixed app inputs before resuming app checks.

M8a-4 uses the new tenant queue and a stable tenant-and-period key.

M9a-4 requires G5 and G6. M9a-9 uses the explicit source and destination URL flags.

M9a-10 uses `--dry-run --offline`, a names-only secret inventory, and the supported backup age configuration.

Do not ask an app lane to modify core or bypass its fixed inputs.

## Known limits

- SMTP acceptance followed by a lost answer can produce another send.
- A receipt commit failure can produce another send.
- Submission keys remain until tenant deletion.
- Legacy mail jobs have no recoverable tenant unless the application already recorded one.
- Do not infer ownership from a recipient address.
- A local database URL can reach production through a tunnel. The CLI cannot detect that routing.
- Offline preview verifies configuration structure. It does not verify images, secret values, remote state, or application health.
- Immediate `RESTRICT` references can still prevent a tenant cascade. Preserve the database error and repair the schema deliberately.
- `max_age` supports `pgdump` only in this change.
- Backup expiry requires an operating scheduler. It does not erase separate copies or storage snapshots.
- PostgreSQL and Docker checks remain pending until their required environment is available.

## Notes on acceptance

- The runtime checks marked pending remain open (sections 6.2–6.6 and Known limits).
- The app gate, the DinD suite, and the browser suites passed on main on 2026-12-12 (section 6).
- The owner decided that age expiry must always keep the newest backup, which amends section 5.4.
- Issue #131 tracks the change to section 5.4.
