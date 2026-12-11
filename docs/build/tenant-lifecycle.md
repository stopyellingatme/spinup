---
title: Tenant lifecycle
parent: Build your app
nav_order: 30
---

# Tenant lifecycle

## Enable the worker

The lifecycle needs both `auth` and `jobs`.
With no `jobs`, the app has no lifecycle routes, data page, removal banner, mark buttons, hooks, or `tenants` command.
The operator list still works.
The `auth` module does not require `jobs`.

```console
$ spinup new sample --module example.com/sample --modules auth,jobs --no-git --non-interactive
...
```

If the app already has auth, run `spinup module add jobs`.
The command creates the pages.
The API and worker programs are scaffold files.
Add the wiring below when those programs already exist.

## Mark and cancel

A tenant admin opens `/settings/data`.
The admin types the exact tenant name and a reason with 10 to 500 characters after trimming spaces.
The mark starts a wait of 14 days by default.
`TENANT_DELETE_WAIT_DAYS` changes that wait.
The server returns the exact removal date after the mark.

Each member sees the removal date in a banner.
Only the tenant admin gets the cancel button.
The page helpers use the default admin role, `manager`.
If `[auth] admin_role` differs, change `lifecycleAdminRole` in `web/src/lib/tenant-lifecycle.ts`.
The API always checks the actual membership role.

| State | Access | Next step |
| --- | --- | --- |
| `active` | Members can read and write. | An admin or operator marks the tenant. |
| `marked` | Members can read, export, cancel, sign out, and switch tenants. Other writes fail. | Cancel the mark or wait for removal. |
| `removing` | Sessions and API keys stop working. | The worker removes the tenant. |

A marked tenant cannot accept an invitation or store a new connection grant.
Texts, number purchases, and model calls require an active tenant.
Vendor events and reconciliation continue until cleanup ends.
A user account remains because the user can belong to another tenant.

| Route | Access |
| --- | --- |
| `POST /api/tenant/delete` | Tenant admin with a browser session. Body: `name` and `reason`. |
| `DELETE /api/tenant/delete` | Tenant admin with a browser session. Cancels a mark. |
| `POST /api/admin/tenants/{id}/delete` | Operator outside an entry. Body: `reason`. |
| `DELETE /api/admin/tenants/{id}/delete` | Operator outside an entry. Cancels a mark. |

The operator page `/admin/tenants` has the mark and cancel buttons.
An operator entry cannot use these routes.
API keys cannot manage the lifecycle.
The pages show API errors as text, including the `Try:` line.

With billing, the tenant route calls `billing.Service.DeleteCheck` inside the mark transaction.
A renewing subscription blocks the mark.
Cancel the subscription in the billing portal, then mark the tenant again.
The operator route and app command skip this check.

## Wire an existing API

Create the service after the services of the enabled modules.
The package paths are `kit/x/tenants` and `kit/x/retention`.
Pass `tenants.WithAudit()` when audit is enabled.
Keep the existing `WithEntry` and `WithPlans` options of the operator list.

```go
// Add this option when billing is enabled.
tenants.WithMarkCheck(func(ctx context.Context, q tenants.Querier, tenantID int64) error {
    return billingSvc.DeleteCheck(ctx, q, tenantID)
})
```

Add the following routes and commands to `app.New`:

```go
app.WithRoutes(tenantAdmin.Routes(authn)),
app.WithRoutes(func(mux *http.ServeMux) { tenantAdmin.AdminRoutes(mux, authn) }),
app.WithCommand("tenants", tenantAdmin.Command()),
app.WithCommand("retention", reg.Command()),
```

Replace the existing call of `AdminRoutes` instead of mounting it twice.
With API keys, add these prefixes to the existing `apikeys.WithSessionOnly` option:

```go
apikeys.WithSessionOnly("/api/tenant/delete", "/api/tenant/exports")
```

Keep the existing session prefixes in that option.
Register the hooks below in both programs before `tenantAdmin.Work`.
The API command needs the same hooks as the worker.

## Removal and hooks

The due scan runs hourly at minute seven.
It changes each due tenant to `removing`, removes sessions and API keys, and ends operator entries.
It inserts one live removal job for each unfinished removal.
A discarded removal job receives a replacement at the next scan.

The removal job waits five minutes, or twice `REQUEST_TIMEOUT` when that is longer.
It also waits for every running job of the tenant.
A purchase that passed admission can finish during this drain.
The number hook then finds and releases its new number.
A second purchase fails with `db.ErrTenantNotActive`.

| Order | Hook | Cleanup |
| --- | --- | --- |
| 100 | `billing.customer` | Deletes the vendor customer and ends its subscriptions. |
| 200 | `connect.accounts` | Revokes grants with `RemoveTenantStrict`, then deletes the connection rows. |
| 300 | `voice.agent` | Calls the app recipe on the [voice page](voice.md#remove-the-agents-of-a-tenant). |
| 400 | `sms.numbers` | Releases the numbers and deletes the order rows. |
| 410 | `sms.vendor` | Removes text bodies when `SMS_VENDOR_STORAGE=remove`. |
| 500 | An app hook | Removes the outside data of the app. |

Register only the hooks of modules that are enabled:

```go
tenantAdmin.AddHook(tenants.Hook{Name: "billing.customer", Order: 100, Run: billingSvc.RemoveTenant})
tenantAdmin.AddHook(tenants.Hook{Name: "connect.accounts", Order: 200, Run: func(ctx context.Context, tenantID int64) error {
    _, err := connectSvc.RemoveTenantStrict(ctx, tenantID)
    return err
}})
tenantAdmin.AddHook(tenants.Hook{Name: "sms.numbers", Order: 400, Run: func(ctx context.Context, tenantID int64) error {
    _, err := smsSvc.ReleaseTenantNumbers(ctx, tenantID)
    return err
}})
tenantAdmin.AddHook(tenants.Hook{Name: "sms.vendor", Order: 410, Run: func(ctx context.Context, tenantID int64) error {
    _, err := smsSvc.PurgeTenant(ctx, tenantID)
    return err
}})
```

The templates do not register `voice.agent` because the app owns the table of agents.
The worker creates the connect service with the same providers and data keys as the API.
Keep those providers identical in both programs.

A failed hook stops the removal before any later step.
A failed revoke keeps the connection row and its sealed tokens.
The next try revokes again before deleting the row.
Every hook must permit another call after a success or a partial failure.
An absent vendor object must count as success.

The removal job has ten attempts and a limit of thirty minutes.
Logs and River retain only the tenant ID, step, and fixed error code.
They do not retain vendor error text.
The counter `tenants.removal.failures` records failures by hook.

## Data surfaces

After the hooks, the worker deletes tenant jobs and appends the delete list.
One transaction records the unfinished removal and deletes the tenant row.
Foreign keys then delete the tenant rows.
The audit export and prune finish the removal.

| Surface | Result |
| --- | --- |
| App tables, memberships, invitations, and module tables with cascading tenant keys | The tenant delete removes them. |
| `sms_number_orders` and other tables without cascade | Hooks must delete the rows. Remaining rows block removal. |
| Sessions, API keys, and operator entries | The due scan stops access first. The cascade removes the remaining tenant rows. |
| Tenant jobs, including queued and finished jobs | The removal deletes them through the jobs client. |
| Jobs without a tenant, including queued mail | They remain. The usual queue retention applies. |
| Tenant webhook events | The cascade removes them. Unresolved events use the normal payload retention. |
| Billing customers and subscriptions | The hook removes the vendor customer. Vendor invoices remain under vendor rules. |
| `billing_events` and `sms_inbound_keys` | These shared identifiers remain for deduplication. |
| Model usage and reservations | The cascade removes them. |
| Text bodies at the vendor | The `remove` policy removes them. The `keep` policy preserves them under vendor rules. |
| Tenant live feeds and patches | The cascade removes them. Shared feeds and user feeds remain. |
| Voice agents | The app hook removes them. Vendor calls follow the configured storage days. |
| Audit events | The worker exports them to a file, then prunes them. |
| Export rows and archive parts | The cascade removes them. |
| User accounts | They remain. |
| Logs, traces, and app files | Their own policies apply. Add an app hook for files. |
| Backups | Retention and delete replay apply. |

Legacy live feeds can have a NULL tenant ID until their next publish.
Publish once to each tenant feed after the upgrade when its patches contain personal data.

## A hook that cannot finish

First, complete the cleanup in the vendor console.
Then record the manual cleanup:

```sh
./api tenants skip-hook --tenant 41 --hook sms.numbers --reason 'Vendor cleanup verified' --i-know
```

Skipping a hook does not delete rows from a table without cascade.
For a verified release of the numbers, an operator can use these statements in the database console:

```sql
DELETE FROM sms_numbers WHERE tenant_id = 41;
DELETE FROM sms_number_orders WHERE tenant_id = 41;
```

Run them only after verifying every number at the vendor.
The next removal attempt can then finish.

## Export

The admin requests an export on `/settings/data`.
`POST /api/tenant/exports` returns `202` and queues `tenants.export`.
`GET /api/tenant/exports` lists its state and expiry date.
The refresh button reads the list again.
A ready export has a download link at `/api/tenant/exports/{id}/download`.
Only one export can be queued or running for a tenant.

The archive uses `tar` and `gzip`.
It includes a manifest, the tenant, memberships, and selected tenant tables from the database catalog.
The export reads one consistent database snapshot.
It excludes credentials, raw webhook payloads, short-lived flow state, queue positions, and the export tables.
It omits `bytea` columns and columns whose names indicate credentials or sealed values.
The manifest lists the omitted columns.

Use `tenants.ExcludeTable` and `tenants.ExcludeColumns` for app-specific exclusions.
The default size limit is 256 MiB.
A large export fails with an instruction to use the app command.
The command has no archive size limit and refuses an existing output file:

```sh
./api tenants export --tenant 41 --out /tmp/tenant-41.tar.gz --reason 'Synthetic export request'
```

The command creates the file with mode 0600.
Archive parts remain in the database for seven days by default.
The retention registry deletes expired exports and their parts.

## The delete list and restore

`TENANT_DELETE_LIST` names a file outside the database volume.
Compose uses `/run/deletions/tenants.jsonl` and the host directory `/opt/<app>/deletions`.
The worker appends and syncs the line before deleting the tenant.
A removal outside dev fails when this path is empty.
In dev, an empty path only writes a warning.

Audit files use `<dir>/audit/tenant-<id>.jsonl.gz`, beside the list.
They have mode 0600 and can contain personal data.
`TENANT_AUDIT_FILE_DAYS` controls their life.
The default is 365 days. A value of zero keeps every audit file.

Keep database backups for less time than the deletion promise.
The doctor does not check that policy.
Keep a copy of the delete list outside the VM:

```sh
spinup backup deletions pull --env production
spinup backup deletions push --env production
```

Pull merges the lists. Push appends missing lines.
Neither operation removes a line.
Deploy attempts a pull after a successful release.
A failed pull gives a warning.

An in-place restore replays the list after migrations and before the live app starts.
A failed replay stops the restore.
A restore into a new destination prints the replay command for the owner.
For a manual restore, run the command before serving traffic:

```sh
./api tenants replay-deletions --file /run/deletions/tenants.jsonl
```

Replay validates the whole list before changing data.
It advances the tenant sequence and skips a newer tenant that reused an old ID.
It stops restored access and deletes restored tenant data without vendor hooks or a drain.
The original removal already completed vendor cleanup.

A lost VM can lose removals made after the last pull.
Replay does not cover vendor data, app files, or logs.
Other restore tools do not replay the list automatically.

## Test the app

Create tenants A and B with `authtest.TwoTenants`.
Fill the tables of both tenants.
Use each vendor fake with its in-process transport.
Take a snapshot of B before marking A.

```go
kept := testkit.SnapshotTenant(t, pool, fixture.TenantB)
if err := tenantAdmin.MarkNow(ctx, fixture.TenantA, "command:test", "Synthetic removal"); err != nil {
    t.Fatal(err)
}
// Set the worker clock to a past hourly occurrence at minute seven.
if _, err := worker.InsertDue(ctx); err != nil {
    t.Fatal(err)
}
```

Register `tenantAdmin.Work(worker)` before calling `InsertDue`.
Start the worker and wait for the due job to set `removing`.
Advance the service clock past the drain, then wait for the removal job to finish.
Use the jobs client to delete its finished River row before the final assertion.
The removal keeps its own running row until River finalizes it.

```go
err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
    _, err := jobsClient.DeleteTenantJobs(ctx, tx, fixture.TenantA, 0)
    return err
})
if err != nil { t.Fatal(err) }
testkit.AssertTenantRemoved(t, pool, fixture.TenantA, kept)
```

Also verify that every fake received cleanup only for A.
Make the revoke fail once, then verify that the retry retains and uses the sealed tokens.
Block an admitted purchase, run the due scan, and verify that removal waits before releasing its new number.
See [Retention](retention.md) for the worker schedule and the app rules.
