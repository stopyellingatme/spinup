---
title: Retention
parent: Build your app
nav_order: 31
---

# Retention

The package `kit/x/retention` removes old rows in bounded batches.
The worker schedules its rules daily at 03:30 UTC.
The generated lifecycle registry needs both `auth` and `jobs`.
The engine itself can serve other apps with a jobs worker.

## Wire the registry

Use the same rules in the API command and the worker.
Create the registry after the tenant service.
The engine passes `retention:<rule>` as the marker reason.
The marker uses that value as its actor and reason.

```go
reg := retention.New(pool, retention.WithMarker(func(ctx context.Context, tenantID int64, reason string) error {
    _, err := tenantAdmin.Mark(ctx, tenantID, reason, reason)
    if errors.Is(err, tenants.ErrNotActive) { return nil }
    return err
}))
tenantAdmin.Retention(reg)
```

Add the app rules before the worker starts.
Check the schema before scheduling the registry:

```go
if err := reg.Check(ctx); err != nil { return err }
reg.Schedule(worker, jobs.Daily(3, 30))
tenantAdmin.Work(worker)
```

`Work` registers the due scan, removal job, and export job.
`Retention` registers `tenants.exports`, `tenants.export_artifacts`, and `tenants.audit_files`.
The export rule deletes archive rows and their parts after `TENANT_EXPORT_DAYS`.
The artifact rule removes abandoned temporary artifacts.
The audit rule removes old audit files after `TENANT_AUDIT_FILE_DAYS`.
A value of zero omits the audit rule.

The API registers the command with `app.WithCommand("retention", reg.Command())`.
The API and worker programs are scaffold files.
Existing apps must add these lines after enabling jobs.

## Add a rule

A rule has a stable name and a period of at least one hour.
`Delete` removes a row. `Clear` sets the named columns to NULL.
`MarkTenants` marks active tenants and needs a marker.
A function rule supplies `Func` instead of a table action.

```go
reg.Add(retention.Rule{
    Name: "app.old_entries",
    Table: "entries",
    TimeColumn: "created_at",
    Period: 30 * 24 * time.Hour,
    Action: retention.Delete,
})
```

`Check` verifies tables, columns, types, and nullable columns for `Clear`.
The time column must have the type `timestamptz` or `date`.
A `Where` clause is trusted app code. Never fill it with user input.
`TenantPeriod` can return a different period for each tenant.
Each override must be between one hour and 3650 days.

Each batch uses a transaction and `FOR UPDATE SKIP LOCKED`.
An advisory lock permits only one process to run a rule at a time.
The default batch has 1000 rows. The default run budget is ten minutes.
`WithBatch` and `WithBudget` change those bounds.
The job has a limit of one hour.
The counters `retention.rows` and `retention.runs` show progress and failures.

## Mark after a subscription ends

An app can mark tenants whose subscriptions ended at least fourteen days ago:

```go
reg.Add(retention.Rule{
    Name: "app.ended_subscriptions",
    Table: "billing_subscriptions",
    TimeColumn: "current_period_end",
    Where: "status = 'canceled' AND NOT EXISTS (SELECT 1 FROM billing_subscriptions AS other WHERE other.tenant_id = billing_subscriptions.tenant_id AND other.status <> 'canceled')",
    Period: 14 * 24 * time.Hour,
    Action: retention.MarkTenants,
})
```

This rule is an app choice. The templates do not add it.
A non-active tenant is skipped.
With the default wait, removal starts within 29 days and one hour after the subscription ends.
That bound includes the daily run and hourly due scan.
A hook failure can delay completion.

The marker owns its transaction.
A source row can change between selection and marking.
A failed marker can leave earlier marks in place.
An admin can cancel a mark during the wait.

## Review and run

```sh
./api retention list
./api retention run
```

The list includes each rule and the tenant tables that no table rule names.
Review that list for missing app policies.
The doctor cannot identify personal data or decide the correct period.
A function rule does not name every table it might visit.

## Existing module cleanup

| Module | Cleanup | Why it stays separate |
| --- | --- | --- |
| Webhooks | Payload prune after `WEBHOOKS_RETENTION_DAYS` | The job also reconciles events. |
| Voice | `Storage.Days` at the vendor | The engine reaches no vendor. |
| Texts | Body and number prune after `SMS_RETENTION_DAYS` | The job also redacts vendor content. |
| Billing | Usage keys after 90 days, hook objects after nine days, hook rows after thirty days | Each pass owns its bounded cleanup. |
| Language models | Usage prune after `LLM_USAGE_RETENTION_DAYS` | The job also moves old reservations. |
| Number orders | No time rule | Orders remain until tenant removal releases the numbers. |

Do not replace those jobs with direct table deletion.
A direct delete can lose the IDs required for vendor cleanup.
See [Tenant lifecycle](tenant-lifecycle.md) for hooks, exports, audit files, and delete replay.
