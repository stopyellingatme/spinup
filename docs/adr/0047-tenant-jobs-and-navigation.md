# ADR 0047: Tenant jobs, and navigation for custom pages

Status: accepted (owner, 2026-12-12).
It was proposed and revised on 2026-12-10 after the review of the main loop, which accepted all ten findings.
Date: 2026-12-10
Extends: ADR 0043 (tenancy), ADR 0007 section 5 (jobs), ADR 0015 section 3 (navigation and home)
Related: ADR 0044 (signed webhooks)

This ADR holds two small contracts. They share one ADR because each is one unit, and both close a gap that the first app with tenants meets at its first custom feature. They do not depend on each other.

## Context

### Jobs

After ADR 0043 each request has an active tenant. A job has none. The context of a job holds only the audit actor (`kit/jobs/worker.go`).
A job that works for one tenant must get the tenant from its arguments. A job that forgets the tenant must not run for all tenants.
Work on a schedule, for example a report for each tenant, needs one job for each tenant. `Worker.Periodic` inserts one fixed set of arguments.

The owner fixed this decision before this ADR: jobs have no ambient tenant. The job arguments carry the tenant ID, and scheduled work inserts one job for each tenant.

### Navigation

The sidebar reads `web/src/lib/nav.gen.ts`. `spinup g resource` and `spinup destroy resource` build that file from the top-level route folders that hold a resource (`internal/gen/resource/nav.go`).
A page that `spinup g page` makes, and a page that the owner writes, get no entry. The docs tell the owner to edit the sidebar component by hand.
An app with a custom page as its main page therefore has a menu that the generator does not know, and a `home` value that points at the wrong page.

## Decisions

The decisions have two parts. Part 1 is sections 1 to 4. Part 2 is sections 5 to 8.

### Part 1: Tenant jobs

### 1. The arguments

1.1 `kit/jobs` gets these names. The file is new: `kit/jobs/tenant.go`.

```go
// TenantArgs are the arguments of a job that works for one tenant.
type TenantArgs interface {
	Args
	// Tenant returns the tenant ID of the job.
	Tenant() int64
}

// ErrNoTenant marks tenant arguments whose tenant ID is not positive.
var ErrNoTenant = errors.New("jobs: the job arguments hold no tenant")
```

The usual arguments have a field `TenantID int64` with the JSON name `tenant_id`, and the method returns it:

```go
type DigestArgs struct {
	TenantID int64 `json:"tenant_id"`
}

func (DigestArgs) Kind() string    { return "send_digest" }
func (a DigestArgs) Tenant() int64 { return a.TenantID }
```

1.2 The method name is `Tenant`, not `TenantID`. Reason: a Go type cannot have a field and a method with one name, and the field keeps the name that generated code uses.

1.3 `Client.Insert` and `Client.InsertTx` refuse `TenantArgs` whose `Tenant()` is not positive. The error wraps `ErrNoTenant` and ends with a `Try:` line. Reason: the mistake shows at the insert, in the request or the test that made it, not later in a worker log.

### 2. The worker function

```go
// RegisterTenant is Register for a tenant job. fn gets the tenant ID of the arguments.
// A job whose arguments hold no tenant is cancelled with ErrNoTenant, and fn does not run.
func RegisterTenant[T TenantArgs](w *Worker, fn func(ctx context.Context, tenantID int64, job Job[T]) error)
```

2.1 The tenant is a parameter of the function. The context of the job gets no tenant value. Reason: ADR 0043 makes the tenant explicit in each query. A parameter cannot be forgotten in silence, and a context value can.

2.2 A job with no tenant is cancelled, and it is not tried again. Reason: a job row that was written before the check of 1.3 existed, or by SQL, must fail closed. A new try cannot give it a tenant.

2.3 `RegisterTenant` does not check that the tenant exists. Reason: `kit/jobs` does not depend on the `auth` pack. A job for a tenant that was deleted finds no rows, and its function must accept that.

2.4 Each query of the function carries the tenant predicate with `tenantID`, as each handler query does. The audit actor of the context is unchanged, and the tenant of an audit event comes from the row (ADR 0043 section 6).

2.5 `Register` does not change. A job for the whole app, for example a cleanup of a kit table, still uses it.

### 3. The fan-out

```go
// TenantSource returns the IDs of the tenants of a fan-out, in ascending order.
type TenantSource func(ctx context.Context, tx pgx.Tx) ([]int64, error)

// AllTenants is the TenantSource of each row of the kit table tenants.
func AllTenants(ctx context.Context, tx pgx.Tx) ([]int64, error)

// FanOutTx inserts one job for each tenant of source, in tx. It returns the number of jobs that it inserted.
// A job that UniqueByArgs skipped does not count.
func (c *Client) FanOutTx(ctx context.Context, tx pgx.Tx, source TenantSource, args func(tenantID int64) TenantArgs, opts ...InsertOption) (int, error)

// PeriodicTenants adds a schedule that fans out at each interval: one job of kind T for each tenant of source.
// Call it before Worker.Start. It follows the rules of Worker.Periodic.
func PeriodicTenants[T TenantArgs](w *Worker, every time.Duration, source TenantSource, args func(tenantID int64) T, opts ...InsertOption)

// PeriodicTenantsOnStart is PeriodicTenants, and it also fans out one time when the worker starts.
// It follows the rules of Worker.PeriodicOnStart.
func PeriodicTenantsOnStart[T TenantArgs](w *Worker, every time.Duration, source TenantSource, args func(tenantID int64) T, opts ...InsertOption)
```

3.1 `FanOutTx` reads the source and inserts each job in the transaction of the caller. All jobs exist after the commit, or none. Reason: a fan-out that stops in the middle would leave some tenants with no job, and a repeat would give the others two.

3.2 The schedule uses one job kind of the kit, `jobs_tenant_fanout`, with the arguments `{"kind": "<kind of T>"}`. The schedule inserts that one job. The worker that runs it opens a transaction, calls `FanOutTx`, marks the fan-out job as completed in the same transaction with `river.JobCompleteTx`, and commits. Reason: the read of the tenant list then runs as a job with a try count and an error in the job table, not inside the scheduler of the leader.

The completion is in the transaction of the inserts. Reason: with a commit first and the completion after it, a stop of the process between the two would leave the fan-out job in the state `running`. River would run it again, and each tenant would get a second job. With one transaction, the tenant jobs and the completion exist together or not at all. An error that the worker function returns after the commit changes nothing: River keeps the committed completion.

3.3 Two schedules for one kind `T` are a programming error. The second call panics, as a kind that is registered twice does.

3.4 `AllTenants` runs `SELECT id FROM tenants ORDER BY id`. An app without the `auth` pack has no such table. The error then says so and ends with a `Try:` line.

3.5 An app that fans out to a part of its tenants writes its own source. In the sqlc files of the app that statement carries the annotation `-- spinup:tenant-scope resolver: <reason>` of ADR 0043 section 8.3. Reason: the statement lists tenants. It has no tenant predicate by design.

3.6 The limits of `Periodic` hold. The schedule is in the memory of the leader, and each start begins a new interval. `PeriodicTenantsOnStart` fans out again at each start of the leader, so the function of the job must be safe to run twice. A schedule by the calendar is a later ADR.

3.7 `UniqueByArgs()` and a fan-out. Do not pass `UniqueByArgs()` when `args` returns the same value for a tenant at each interval. Reason: River also holds a completed job as a match, for 24 hours. With fixed arguments the option would stop the second start, and it would also stop each later interval inside those 24 hours. A caller that wants at most one job for each tenant and each period puts the period into the arguments, for example the date, and then passes `UniqueByArgs()`. The doc comments of `PeriodicTenants` and `FanOutTx` state this rule.

### 4. Stability, tests, and docs

4.1 `kit/jobs` is a stable package. The unit adds the names of sections 1 to 3 and changes none. The main loop adds the lines to `kit/api/current.txt`.

4.2 The tests need PostgreSQL. They use the fixture `TwoTenants` of ADR 0043 for the fan-out. Two tests guard the rules that the review of 2026-12-10 added.

- The completion. A test hook makes the worker function of the fan-out job return an error after its commit. The fan-out job has the state `completed`, it does not run again, and each tenant has one job.
- Two intervals with `UniqueByArgs()`. With a period value in the arguments that differs between the two fan-outs, each tenant has two jobs. With the same arguments, the second fan-out inserts no job and returns 0.

4.3 `docs/build/jobs.md` gets a section "Jobs for a tenant" with the arguments, `RegisterTenant`, and a schedule with `PeriodicTenants`.

4.4 This part adds no environment variable.

### Part 2: Navigation for custom pages

### 5. The marker

5.1 A page gets a menu entry with one marker line in its `+page.svelte`:

```svelte
<!-- spinup:nav label="Call log" order=20 -->
```

| Form | Meaning |
|---|---|
| `<!-- spinup:nav -->` | An entry with the label of the route and the order 100. |
| `label="<text>"` | The label. 1 to 40 characters. It cannot hold `'`, `"`, `\`, `<`, `>`, or a line break. |
| `order=<n>` | The sort value, 0 to 9999. |

The marker is on a line of its own. One file has at most one marker. A marker that does not parse is an error that names the file and the line, with a `Try:` line.

5.2 The marker is in the page file. Reason: the entry then lives and dies with the page. A second list file could name a page that is gone.

5.3 The label of a route with no `label` is the last plain segment in words with an upper-case first letter. That is the rule of the page title today.

### 6. The file

6.1 `web/src/lib/nav.gen.ts` stays the one file that the shell reads. Its form does not change: `NavItem` has `href` and `label`, and `home` is the `href` of the first entry, or `/` with no entry.

6.2 `resource.PlanNav` builds the entries by these rules.

- Each top-level route folder with a resource gets an entry, as today. Its order is 100, and its label is the label of today. A marker in its `+page.svelte` changes the label and the order.
- Each `+page.svelte` at any depth under `web/src/routes/` with a marker gets an entry. The `href` is the route with each group segment, such as `(app)`, removed.
- The entries are sorted by the order, then by the `href`.

An app with no marker therefore gets the same file as today.

6.3 `PlanNav` refuses these markers, each with a `Try:` line.

| Marker in | Reason |
|---|---|
| The root page `web/src/routes/+page.svelte` | The root page sends a signed-in user to `home`. |
| A route with a parameter segment, such as `[id]` | The entry would have no fixed address. |
| A route under `admin/` | The layout shows the admin links only to an operator (ADR 0043 section 14.3). The sidebar shows each entry to each signed-in user. |
| Two pages that give one `href` | One address can have one entry. |

6.4 The sidebar shows each entry to each signed-in user. A page with a role guard still refuses a user with another role. This ADR adds no role to an entry.

### 7. The commands

7.1 `spinup g page <route>` gets three flags.

| Flag | Meaning |
|---|---|
| `--nav` | Write the marker as the first line of `+page.svelte`, and build `nav.gen.ts` again in the same plan. |
| `--nav-label <text>` | The label of the marker. It needs `--nav`. |
| `--nav-order <n>` | The order of the marker. It needs `--nav`. |

Without `--nav` the output of the generator does not change.

7.2 `spinup g nav` is a new generator with no argument. It builds `nav.gen.ts` from the files on disk and writes it when it differs. The owner runs it after an edit of a marker by hand, and after a delete of a page folder by hand. It registers itself in the package `internal/gen/page`. Reason: that package is already linked into the binary, so the generator needs no new blank import.

7.3 `spinup g resource` and `spinup destroy resource` call `PlanNav` as today, so they keep each marked page.

7.4 `spinup upgrade` does not build the file. Reason: the file is `managed`, its template does not change, and the upgrade keeps the file of the app, as today.

### 8. Tests and docs

8.1 The tests need no database and no socket.

8.2 `docs/commands/generate-page.md` gets the flags. The page new: `docs/commands/generate-nav.md` covers `spinup g nav`. `docs/web.md` replaces the advice to edit the sidebar component with the marker.

8.3 This part adds no environment variable and no pack file. It needs no codemod.

## Not done, with the reason

- No tenant value in the job context (2.1).
- No flag `--tenant` for `spinup g job`. Reason: the arguments are three lines, and the docs page shows them.
- No schedule by the calendar, and no catch-up after a restart (3.6).
- No doctor check that compares `nav.gen.ts` with the markers. Reason: `spinup g nav --dry-run` shows the difference, and a check can follow when an owner loses an entry in practice.
- No role or operator filter in the sidebar (6.4).
- No nested menu. Reason: no user needs one.

## Consequences

- A tenant job states its tenant in its arguments and gets it as a parameter. A job with no tenant fails at the insert, or it is cancelled.
- Scheduled work for each tenant is one call.
- A custom page can be the first page of the app: a low order puts it first, and `home` follows.
- The sidebar component stays a scaffold file that the owner can still edit.

## Notes on acceptance

- Calendar schedules moved to ADR 0051 sections 1–5.
- ADR 0056 section 2.4 restricts the default tenant source to active tenants.
- ADR 0056 section 2.6 adds tenant-state checks and `AnyTenantState`.

## Appendix A: Verification of the claims

| Claim | Evidence (base `c1632d14` plus ADR 0043) |
|---|---|
| The job context holds only the audit actor | `kit/jobs/worker.go` (`jobContext`) |
| `Periodic` inserts fixed arguments, and the schedule is in memory | `kit/jobs/worker.go` (`addPeriodic`) |
| A job can complete in the transaction of its work, and a later error of the worker does not undo it | River 0.49.0, `job_complete_tx.go` (`JobCompleteTx`) |
| `UniqueByArgs` also matches a completed job, which River keeps for 24 hours | `kit/jobs/jobs.go` (the doc comment of `UniqueByArgs`) |
| `kit/jobs` imports `kit/audit` and `kit/db` only | `kit/jobs/worker.go`, `kit/jobs/migrate.go` |
| The jobs pack does not require `auth` | `internal/templates/packs/jobs/pack.toml` |
| Only a resource route gets an entry | `internal/gen/resource/nav.go` (`isResourceRoute`) |
| `g page` writes no entry | `internal/gen/page/page.go` |
| `destroy` builds the file again | `internal/gen/destroy/destroy.go` |
| The file is `managed` in the web pack | `internal/templates/packs/web/pack.d/shell.toml` |
| The docs tell the owner to edit the sidebar | `docs/web.md` |

## Appendix B: Units

- M2c-3: tenant jobs in `kit/jobs` (part 1). It depends on no other unit of this step.
- M2c-4: the marker, `PlanNav`, the flags of `g page`, and `spinup g nav` (part 2). It depends on no other unit of this step.
