---
title: Operator entry
parent: Build your app
nav_order: 8
---

# Operator entry

An operator can find a tenant and inspect its pages through a browser session.
The entry starts in read mode and needs the `audit` module.
Each entry, view, write, and exit goes to the audit trail.

```console
$ spinup new example --module example.com/example --modules auth,audit --no-git --non-interactive
...
$ cd example
$ grep 'auth.WithEntry()' api/cmd/api/main.go
...
```

Run `spinup db migrate up` before you start the app.
Create an account through the sign-in pages.
Use the app binary to give that account the operator mark.
A membership role never gives this mark.

<!-- doctest: skip -->
This command needs a running database and an existing account.

```sh
cd api
go run ./cmd/api user set-operator --email operator@example.com --reason "Inspect the example tenant"
```

## Find and enter a tenant

Open **Tenants** in the account menu, or open `/admin/tenants`.
Search with a tenant ID, a name prefix, or an exact member email.
The email search ignores case.
Use the state filter to select `active`, `marked`, or `removing` tenants.
The list shows the name, state, member count, plan, and creation time.
Without billing, the plan is empty.

With audit enabled, select **Enter** for an active or marked tenant.
Type a reason with 10 to 500 characters.
Select 5 to 60 minutes, then submit the form.
The default is 30 minutes.
The app loads `/` with a new session token.
A removing tenant cannot receive an entry.

Without audit, the tenant list has no **Enter** button.
An API key and an MCP call cannot enter a tenant.
An entry gives the admin role for the tenant, without creating a membership.
The operator mark is false during the entry.

## Read and write

The banner shows **Operator view of** the tenant, the mode, and the minutes left.
The banner exists only during an entry.
Select **Exit** to return to the tenant list.
The session returns to the previous tenant when its membership still exists.
With no remaining membership, the API ends the session.

The default mode permits `GET`, `HEAD`, and `OPTIONS`.
Each `GET` handler must only read data.
A `GET` handler that changes data breaks the protection of read mode.
The middleware cannot detect that change.

Select **Write mode** and type another reason to permit writes.
The write period lasts 1 to 15 minutes and never exceeds the entry period.
The banner shows **write until HH:MM** in the local time.
Select **End write mode** to return to read mode.
After the write period ends, the middleware refuses writes again.

The entry ends when its time expires, the operator signs out, or the operator mark is removed.
The next request also ends the session if the tenant no longer exists.
An entry cannot renew itself.
An open live stream checks its session every 15 seconds.

## Acts that remain unavailable

Write mode does not permit these acts:

- List or change personal API keys.
- Start Checkout, open the billing portal, or request billing synchronization.
- Connect or remove an outside account, or use its callback.
- Accept or send invitations, or remove invitations.
- Change memberships, remove members, or rename the tenant.
- Delete or export the tenant, or cancel its deletion.
- Switch the active tenant through `/api/session/tenant`.
- Use other operator routes under `/api/admin/`.

Use `auth.RefuseInEntry` for an app route that requires the account owner.

<!-- doctest: skip -->
This fragment needs the handler and imports of the generated app.

```go
mux.Handle("POST /api/account-transfer", auth.RefuseInEntry(transferHandler))
```

## Read the audit trail

Outside an entry, open **Audit trail** in the account menu, or open `/admin/audit`.
Filter by tenant ID, table, record ID, action, actor email, start time, and end time.
The time fields accept RFC3339 values.
The limit and offset fields control the page.
Without a tenant filter, the list includes all tenants and events without a tenant.
The API permits this list only for an operator outside an entry.

The trail records these actions:

| Action | Meaning |
| --- | --- |
| `admin.tenants.listed` | An operator read the tenant list. |
| `admin.tenant.entered` | An operator entered a tenant with a reason and an end time. |
| `admin.tenant.viewed` | An operator requested tenant data through `GET`. |
| `admin.tenant.write_started` | An operator started write mode with a reason and an end time. |
| `admin.tenant.write` | An operator sent a write request during write mode. |
| `admin.tenant.exited` | An entry ended through exit, sign-out, or removal of the operator mark. |
| `admin.audit.listed` | An operator read the audit list. |

The view and write events record the method and path, without the query or response body.
The API records those events before it runs the handler.
If the audit write fails, the handler does not run.
The session read and entry routes do not produce view events.
An expired entry needs no exit event because its entry event records the end time.
Row changes record the operator as the actor, with the reason `entry:<id>`.

## Add the wiring to an existing app

The API entry file is a scaffold file.
An existing app can add these lines to `api/cmd/api/main.go`.
Use its existing database pool, auth value, billing service, and live hub.

<!-- doctest: skip -->
These fragments belong inside the generated API entry file and use its existing values.

```go
// Add this option to auth.New when audit is enabled.
auth.WithEntry()

// Create the tenant service after the optional billing service.
tenantAdmin, err := tenants.New(pool, tenants.WithEntry())
if err != nil {
    return err
}

// Add these options to app.New.
app.WithRoutes(func(mux *http.ServeMux) {
    tenantAdmin.AdminRoutes(mux, authn)
})
app.WithRoutes(func(mux *http.ServeMux) {
    mux.Handle("GET /api/admin/audit", authn.RequireOperator(audit.AdminHandler(pool)))
})

// Add this option to the live hub when live is enabled.
kitlive.WithStreamCheck(authn.Recheck, 15*time.Second)

// Add these prefixes to the existing API key session prefixes.
apikeys.WithSessionOnly("/api/admin/tenants", "/api/admin/entry/")
```

Import `github.com/stopyellingatme/spinup/kit/x/tenants` for the tenant service.
Without audit, omit both entry options and the audit route.
Keep the tenant list route.
With billing, add this option to `tenants.New` to show the plan.

<!-- doctest: skip -->
This option needs the billing service and the tenant service imports of the app.

```go
tenants.WithPlans(func(ctx context.Context, q tenants.Querier, ids []int64) (map[int64]string, error) {
    return billingSvc.TenantPlans(ctx, q, ids)
})
```

Keep the existing billing and connect prefixes in `apikeys.WithSessionOnly`.
Import `time` when you add the live check.
The upgrade supplies the new pages and the managed browser helpers.
