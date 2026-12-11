---
title: Tenant mail upgrade
parent: Upgrade
nav_order: 3
---

# Tenant mail upgrade

Register the worker for tenant mail while preserving existing mail calls.

Tenant mail needs the `auth`, `mail`, and `jobs` modules.
The managed file `api/internal/mail/tenant.go` provides `Mailers.RegisterTenant`.
The scaffold file `api/internal/mail/mailers.go` needs no change.

The migration `0011_tenant_mail_worker` runs after the template merge.
It adds registration to a recognized `newWorker` function in `api/cmd/worker/main.go`.
It preserves the existing statements, comments, imports, and file permissions.
It leaves an existing tenant registration unchanged.
Apps without all three modules need no change.

`TenantMailWorkerSince` identifies the first template release with this registration.
The release process stamps this boundary before publication.
The boundary selects the upgrade migration. It does not select runtime behavior.

<!-- doctest: skip -->
```console
$ spinup upgrade --plan
$ spinup upgrade --yes
```

## Manual registration

The migration recognizes the standard worker and edits that preserve its construction and registration statements.
It requires the standard names `newWorker`, `pool`, `w`, and `mailers`.
A missing worker or an unrecognized worker produces this report:

```text
Manual step: add error-checked mailers.RegisterTenant(w, pool) after mailers.Register(w). The worker is missing or unrecognized. See docs/upgrade/tenant-mail.md.
```

If this report appears, add the registration to the worker that serves mail.
Use the mailers, worker, and database pool of that worker.
Return the registration error before the worker starts.
For a function that returns `(*jobs.Worker, error)`, use this pattern:

<!-- doctest: skip -->
```go
mailers.Register(w)
if err := mailers.RegisterTenant(w, pool); err != nil {
    return nil, err
}
```

For a function that returns only `error`, use `return err` in the error branch.
The managed `Mailers.WorkerCommand(pool)` already registers tenant mail for the dedicated worker.

## Legacy jobs

Existing `mail.send` jobs contain a message without a tenant identifier.
The upgrade never infers their tenant or converts them to tenant mail jobs.
The ordinary registration continues to serve those jobs.
Keep `mailers.Register(w)` while those jobs remain.

Use the generated `Queue<Name>` methods for new tenant mail.
Pass an explicit tenant identifier and a stable submission key.
Legacy jobs do not acquire the durable receipt guarantee of tenant mail.

See the [upgrade guide](../upgrading.md) and [ADR 0059](../adr/0059-app-gaps-m9.md#generated-files-and-adoption).
