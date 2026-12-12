---
title: Background jobs
parent: Build your app
nav_order: 8
---

# Background jobs

A background job is work that your API starts but does not wait for.
Examples are sending an email, building a report, or calling a slow service.
The handler inserts a job and answers at once. A separate worker process runs the job later.
Jobs use [River](https://riverqueue.com) and your PostgreSQL database, so you need no extra server.

Create an app with the `jobs` module, then add a job:

```console
$ spinup new todo --api-only --module example.com/todo --modules ci,jobs --no-git --non-interactive
...
$ cd todo
$ spinup g job send_digest --dry-run
create api/internal/jobs/register_gen.go (managed)
create api/internal/jobs/send_digest.go (scaffold)
create api/internal/jobs/send_digest_test.go (scaffold)
$ spinup g job send_digest
Created 3, updated 0 files
Next: cd api && go test ./internal/jobs/...
Next: cd api && go run ./cmd/worker
```

The job code lives in `api/internal/jobs/send_digest.go`.
The generated function only logs a line. Replace its body with your work.

## How it works

1. Your API inserts a row into the River tables of your database, with the job arguments as JSON.
2. The worker (`api/cmd/worker`) reads new rows, and runs the function that is registered for the job kind.
3. If the function returns an error, River keeps the job and tries again later.

The API and the worker are two programs that share one database.
Because the job is a database row, you can insert it in the same transaction as your data.
The worker sees the job only after that transaction commits.

## Define a job

Open the generated file. A job has three parts:

```go
// The arguments. River stores them as JSON, so use exported fields with json tags.
type SendDigestArgs struct {
	UserID int64 `json:"user_id"`
}

// The kind. Never change it after jobs of this kind exist.
func (SendDigestArgs) Kind() string { return "send_digest" }

// The work. Return an error to retry the job.
func SendDigest(d Deps) func(ctx context.Context, job jobs.Job[SendDigestArgs]) error {
	return func(ctx context.Context, job jobs.Job[SendDigestArgs]) error {
		slog.InfoContext(ctx, "job send_digest", "job_id", job.ID, "attempt", job.Attempt)
		// Use d.DB and job.Args.UserID here.
		return nil
	}
}
```

`Deps` in `api/internal/jobs/deps.go` holds what your jobs need, such as the database pool or a service client.
Add a field there, and set it where `api/cmd/worker/main.go` builds `jobsapp.Deps`.
The name can be snake, kebab, or camel case. `send_digest`, `send-digest`, and `SendDigest` make the same job.

The generator also writes `register_gen.go`.
It registers every job in the package, so you never edit it. It is rewritten on each run.

## Insert a job from a handler

The API needs an insert-only client.
Create it once in `api/cmd/api/main.go`, and pass it to your handlers:

```go
jobsClient, err := jobs.New(pool) // jobs is github.com/stopyellingatme/spinup/kit/jobs
if err != nil {
	return err
}
```

Then insert a job in a handler:

```go
id, err := jobsClient.Insert(ctx, jobsapp.SendDigestArgs{UserID: user.ID})
```

To insert the job together with your data, use `InsertTx` with the same transaction:

```go
tx, err := pool.Begin(ctx)
// ... write your rows with tx ...
_, err = jobsClient.InsertTx(ctx, tx, jobsapp.SendDigestArgs{UserID: user.ID})
err = tx.Commit(ctx)
```

If the transaction rolls back, the job is never created.

Encoded job arguments have a default limit of 1 MiB (1,048,576 bytes).
Both `Insert` and `InsertTx` reject larger arguments before inserting a row.
Arguments at the limit are accepted.
The worker also checks stored arguments before decoding them.
An oversized stored job fails its attempt and follows the configured retry policy.
The same limit applies to periodic inserts.

Use `jobs.WithMaxPayloadBytes(bytes)` to change the limit on both `jobs.New` and `jobs.NewWorker`.
Nonpositive values restore the default limit.
Use references to stored data when a job needs large content.

Pass insert options after the arguments:

| Option | Effect | Example |
| --- | --- | --- |
| `jobs.Queue(name)` | Use a queue other than `default`. | `jobs.Queue("mail")` |
| `jobs.Priority(n)` | 1 is the highest and the default, 4 is the lowest. | `jobs.Priority(3)` |
| `jobs.RunAt(t)` | Run at time `t` or later. | `jobs.RunAt(time.Now().Add(time.Hour))` |
| `jobs.MaxAttempts(n)` | Give up after `n` tries. | `jobs.MaxAttempts(5)` |
| `jobs.UniqueByArgs()` | Skip the insert if the same kind with the same arguments waits, runs, or completed in the last 24 hours. | `jobs.UniqueByArgs()` |

River keeps a completed job for 24 hours, and `UniqueByArgs` counts it.
So a unique job with the same arguments does not run again during that time.
Use `UniqueByArgs` for work that must run once, such as a fetch of one document.
For work that must run again when new data arrives, insert without it, or put a changing value such as a date in the arguments.

## Run a job on a schedule

Call `Periodic` in `newWorker` of `api/cmd/worker/main.go`.
The interval is a `time.Duration`. There are no cron expressions.

```go
w.Periodic(time.Hour, jobsapp.SendDigestArgs{})
```

Add the call before `w.Start`.
Only one worker process inserts periodic jobs, so more worker processes do not give more jobs.
For a fixed time of day, use a [calendar schedule](#run-a-job-by-the-calendar).

### Restarts reset the schedule

River keeps the schedule in memory only. When a worker starts, River sets the first run to one interval from that moment.
The database does not store the time of the last run.
A restart therefore begins the interval again.

- A `Periodic(24*time.Hour, ...)` job never runs when the worker restarts more often than once a day. Each deploy restarts the worker.
- In `spinup dev`, `air` restarts the worker on every code change. An hourly job rarely runs.

To insert one job when the worker starts, call `PeriodicOnStart` instead of `Periodic`.
The job then comes at start and after each interval.

```go
w.PeriodicOnStart(24*time.Hour, jobsapp.SendDigestArgs{})
```

Only the leader inserts the start job. Each restart of the leader inserts one more job.
For a long interval, add a guard in the function so that a repeat run does nothing.
For example, write a row with the date when the job finishes. At the start of the job, return if the row for today exists.

## Run a job by the calendar

`Periodic` counts an interval from the start of the worker.
To run a job at a wall-clock time, call `jobs.CalendarJob` in `newWorker`, before `w.Start`.
The job gets one run at each occurrence of a calendar rule:

```go
type DigestArgs struct {
	Occurrence time.Time `json:"occurrence"`
}

func (DigestArgs) Kind() string { return "send_daily_digest" }
```

```go
berlin, err := time.LoadLocation("Europe/Berlin")
if err != nil {
	return nil, err
}
jobs.CalendarJob(w, jobs.Daily(8, 0).In(berlin), func(occurrence time.Time) jobsapp.DigestArgs {
	return jobsapp.DigestArgs{Occurrence: occurrence}
})
```

| Rule | Occurrences |
| --- | --- |
| `jobs.Hourly(minute)` | Each hour at this minute of the wall clock. |
| `jobs.Daily(hour, minute)` | Each local date at `hour:minute`. |
| `jobs.Weekly(day, hour, minute)` | Each week on `day` at `hour:minute`. |

A rule with no `In` uses UTC. `Next` and `Prev` of a rule give its occurrences, so a test can read them with no clock.

At a clock change, each local date of a `Daily` or `Weekly` rule gets exactly one run.
These are the two cases in `America/New_York`:

| Case | Example | Occurrence |
| --- | --- | --- |
| The time does not exist. The clocks go from 02:00 to 03:00 on 2026-03-08. | `Daily(2, 30)` | 03:00 local, which is `2026-03-08T07:00:00Z`. The job runs one time, 30 minutes late by the wall clock. |
| The time occurs two times. The clocks go from 02:00 back to 01:00 on 2026-11-01. | `Daily(1, 30)` | The first 01:30, which is `2026-11-01T05:30:00Z`. The second 01:30 gives no run. |

An `Hourly` rule measures real time. An hour that occurs two times runs two times, and an hour that does not exist does not run.

### One job for each occurrence

The job table gets at most one job for each occurrence.
This is true across restarts, with more than one worker process, and at a change of the leader.
The unique key of the job holds the kind, the encoded arguments, and the minute of the occurrence.
So the arguments need no date. Do not put the struct tag `river:"unique"` on a field of the arguments, because `CalendarJob` then panics.

At each start, the leader inserts the last occurrence when no job of it exists.
It does this only when the occurrence is not older than `jobs.CatchUpLimit`, which is 23 hours. An older occurrence is lost.
After a stop, only the last occurrence runs. An hourly job that missed five hours runs one time, not five times.

The first start of a new schedule also inserts the last occurrence.
A schedule `Daily(8, 0)` that you deploy at 10:00 runs one time at 10:00.
If a job must not run late, compare the occurrence in its arguments with the clock, and return:

```go
jobs.Register(w, func(ctx context.Context, job jobs.Job[DigestArgs]) error {
	if time.Since(job.Args.Occurrence) > time.Hour {
		return nil // too late for this occurrence
	}
	return sendDigest(ctx, job.Args.Occurrence)
})
```

The function of the job reads the occurrence from its arguments.
It does not read the scheduled time of the job row, because River changes that time at each new try.
The function that you give to `CalendarJob` runs in the leader. It does no input or output.
`jobs.Queue`, `jobs.Priority`, and `jobs.MaxAttempts` work in the options. `jobs.RunAt` and `jobs.UniqueByArgs` have no effect.
Each kind can have one calendar schedule. A second schedule for the kind panics.

### A calendar schedule for each tenant

Each tenant can have its own time zone. The `tenants` table has no zone column, so keep the zone in a table of your app.
Write a source that lists each tenant with the IANA name of its zone, in ascending order of the tenant ID.
The query lists tenants and has no tenant filter, so mark it as a resolver:

```sql
-- name: TenantZones :many
-- spinup:tenant-scope resolver: the calendar fan-out lists each tenant with its zone
SELECT tenant_id, time_zone FROM tenant_settings ORDER BY tenant_id;
```

The arguments of the job are tenant arguments with the occurrence:

```go
type TenantDigestArgs struct {
	TenantID   int64     `json:"tenant_id"`
	Occurrence time.Time `json:"occurrence"`
}

func (TenantDigestArgs) Kind() string    { return "send_tenant_digest" }
func (a TenantDigestArgs) Tenant() int64 { return a.TenantID }
```

Call `jobs.CalendarTenants` with a rule that has no zone:

```go
zones := func(ctx context.Context, tx pgx.Tx) ([]jobs.TenantZone, error) {
	rows, err := store.New(tx).TenantZones(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]jobs.TenantZone, len(rows))
	for i, r := range rows {
		out[i] = jobs.TenantZone{TenantID: r.TenantID, Zone: r.TimeZone}
	}
	return out, nil
}
jobs.CalendarTenants(w, jobs.Daily(8, 0), zones, func(tenantID int64, occurrence time.Time) jobsapp.TenantDigestArgs {
	return jobsapp.TenantDigestArgs{TenantID: tenantID, Occurrence: occurrence}
})
```

If all tenants use one zone, pass `jobs.AllTenantsIn("Europe/Berlin")` as the source.
Register the function of the job with `jobs.RegisterTenant`.

At each quarter of an hour in UTC, the leader inserts one job of the kind `jobs_calendar_fanout`.
That job reads the source and inserts the job of each tenant before its time, in one transaction.
The rules of `CalendarJob` apply to each tenant: one job for each occurrence, and the limit of 23 hours.
A tenant that the source lists for the first time after its occurrence gets no late job.
A tenant with an empty zone name, the name `Local`, or a name that Go does not know gets no job.
The worker logs a warning with the tenant ID and the kind, and it continues with the other tenants.

The encoded arguments must hold the tenant. If the tenant field has `json:"-"`, the fan-out job fails, and no tenant gets a job.
Each schedule writes 96 small fan-out rows each day. River deletes each row after 24 hours.

### Test a calendar schedule

`jobs.WithClock` sets the clock that the schedules read.
`InsertDue` does what the leader does at a start, and it returns the number of jobs that it inserted.
It needs no leader, no timer, and no sleep:

```go
func TestDigestSchedule(t *testing.T) {
	pool := testkit.DB(t)
	// InsertDue writes to the River tables.
	if err := jobs.MigrationHook().AfterUp(t.Context(), testkit.URL(t, pool)); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	w, err := jobs.NewWorker(pool, jobs.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	jobs.CalendarJob(w, jobs.Daily(8, 0), func(occurrence time.Time) DigestArgs {
		return DigestArgs{Occurrence: occurrence}
	})
	if n, err := w.InsertDue(t.Context()); err != nil || n != 1 {
		t.Fatalf("InsertDue = %d, %v, want 1", n, err)
	}
	if n, err := w.InsertDue(t.Context()); err != nil || n != 0 {
		t.Fatalf("a second InsertDue = %d, %v, want 0", n, err)
	}
}
```

The clock does not change when River fires. A test that also starts the worker uses a clock in the real past.
River starts a job only when its time is in the past by the clock of the database.

## Jobs for a tenant

Generate a job for one tenant with `--tenant`:

```console
$ spinup new tenant-jobs --api-only --module example.com/tenant-jobs --modules ci,jobs --no-git --non-interactive
...
$ cd tenant-jobs
$ spinup g job send_digest --tenant
Created 3, updated 0 files
Next: cd api && go test ./internal/jobs/...
Next: cd api && go run ./cmd/worker
```

The scaffold includes `TenantID`, the `Tenant()` method, and a handler with a tenant parameter.
The generator uses `jobs.RegisterTenant` and writes a test that passes the tenant ID.
To replace this scaffold, use `spinup g job send_digest --tenant --force`.
The generator refuses a replacement when the requested kind differs from the existing handler.
The refusal changes no files.

A job has no active tenant, as a request has.
A job that works for one tenant states the tenant in its arguments.
For example, add a period to the generated arguments:

```go
type SendDigestArgs struct {
	TenantID int64  `json:"tenant_id"`
	Period   string `json:"period"` // for example "2026-12-10"
}

func (SendDigestArgs) Kind() string    { return "send_digest" }
func (a SendDigestArgs) Tenant() int64 { return a.TenantID }
```

With the method, the arguments are `jobs.TenantArgs`.
`Insert` and `InsertTx` refuse them when the tenant ID is 0 or negative.
The error wraps `jobs.ErrNoTenant` and names the job kind.

Register the function with `jobs.RegisterTenant` instead of `jobs.Register`.
The function gets the tenant ID as a parameter:

```go
jobs.RegisterTenant(w, func(ctx context.Context, tenantID int64, job jobs.Job[SendDigestArgs]) error {
	// Put tenant_id = tenantID into each query of the job.
	return nil
})
```

The context of the function holds the audit actor of the job, and no tenant.
A job row with no tenant, for example a row that SQL wrote, is cancelled, and the function does not run.
`RegisterTenant` does not check that the tenant exists. A job for a deleted tenant finds no rows.

### One job for each tenant

`FanOutTx` inserts one job for each tenant in your transaction.
It returns the number of jobs that it inserted.
After the commit all jobs exist, or none.

```go
n, err := jobsClient.FanOutTx(ctx, tx, jobs.AllTenants, func(tenantID int64) jobs.TenantArgs {
	return jobsapp.SendDigestArgs{TenantID: tenantID, Period: today}
})
```

`jobs.AllTenants` reads each row of the `tenants` table, in ascending order. The `auth` module makes the table.
For a part of the tenants, write your own `jobs.TenantSource`.
Its SQL lists tenants and has no tenant filter, so mark it with `-- spinup:tenant-scope resolver: <reason>`.

### A schedule for each tenant

Call `jobs.PeriodicTenants` in `newWorker`, before `w.Start`:

```go
jobs.PeriodicTenants(w, 24*time.Hour, jobs.AllTenants, func(tenantID int64) jobsapp.SendDigestArgs {
	return jobsapp.SendDigestArgs{TenantID: tenantID, Period: time.Now().UTC().Format(time.DateOnly)}
}, jobs.UniqueByArgs())
```

At each interval the leader inserts one job of the kind `jobs_tenant_fanout`.
That job reads the tenants, inserts one `send_digest` job for each tenant, and completes in the same transaction.
When the source fails, the fan-out job fails and River tries it again. No tenant job exists.
The rules of `Periodic` apply, and a restart begins the interval again.
`jobs.PeriodicTenantsOnStart` also fans out when the worker starts, as `PeriodicOnStart` does.
Each kind can have one tenant schedule. A second schedule for the kind panics.

Do not pass `jobs.UniqueByArgs()` when the arguments are the same at each interval.
River keeps a completed job for 24 hours, and the option counts it.
With fixed arguments the option stops each fan-out inside those 24 hours.
To get at most one job for each tenant and each period, put the period into the arguments, as `Period` above, and pass `jobs.UniqueByArgs()`.

## Queue metrics

The worker exports queue metrics when `telemetry.Enabled()` is true.
Set `OTEL_EXPORTER_OTLP_ENDPOINT` before the worker starts to enable telemetry.
The API client does not read the queue for metrics.

| OpenTelemetry name | Unit | Attributes | Prometheus name | Value |
| --- | --- | --- | --- | --- |
| `jobs.queue.jobs` | `{job}` | `queue`, `state` | `jobs_queue_jobs` | The count in each state: `available`, `scheduled`, `retryable`, `running`, and `pending`. |
| `jobs.queue.oldest_age` | `s` | `queue` | `jobs_queue_oldest_age_seconds` | The age of the oldest `available` job whose `scheduled_at` is past. |
| `jobs.queue.failed` | `{job}` | `queue` | `jobs_queue_failed` | The count of `discarded` jobs finalized in the last 24 hours. |

Each queue from `jobs.WithQueue` and the `default` queue has samples, including zero values.
Each listed state has a count, including zero.
The age is zero when no available job is due.
The age and the 24-hour window use the worker clock from `jobs.WithClock`.

The gauges share a cache for 30 seconds.
A refresh reads only `river_job` in one read-only transaction, with three queries.
Each statement has a five-second timeout.
The worker also limits the whole read to five seconds.
The kit does not write River tables through its own SQL.

A failed read suppresses all queue gauges for that collection.
It increments `jobs.queue.read_errors` (`jobs_queue_read_errors_total` in Prometheus).
The worker logs the error class at most once every 10 minutes.
The log contains no SQL values.

The `monitoring` pack adds `monitoring/prometheus/rules/jobs.yml` when the `jobs` module is enabled with the `lite` or `full` profile.
The `none` profile omits this file.
`JobsQueueStalled` fires when the oldest due job stays above 600 seconds for 10 minutes.
It combines worker samples into one alert for each queue.
`JobsQueueMetricsMissing` fires when no worker sends an age sample for 10 minutes.
It also fires when no sample has ever arrived.

If either alert fires, check that the worker runs.
Read the worker log for job failures or queue read errors.
For more alerts and custom rules, see [Monitoring](../monitoring.md#alert-rules).

## Retries

A job that returns an error is tried again, with a longer wait after each failure.
River's default is 25 attempts. After the last attempt, River discards the job.

| Setting | Where | Example |
| --- | --- | --- |
| One job | Insert option | `jobs.MaxAttempts(5)` |
| All jobs | Worker option | `jobs.NewWorker(pool, jobs.WithMaxAttempts(10))` |

The function gets `job.Attempt`, which starts at 1.
A job can run more than once, so write it to be safe to repeat.
For example, check whether the email went out before you send it again.

## Stop retries

Some input can never succeed, for example a file that is not valid XML.
Retries only waste time. Return `jobs.Cancel(err)` to end the job at once.
River sets the state to `cancelled` and never runs the job again, even when attempts remain.

```go
if err := parse(job.Args.Path); err != nil {
	return jobs.Cancel(err) // errors.Is and errors.As still find err
}
```

If you pass `nil`, the job is still cancelled, with a generic message.

## Time limit

River cancels the context of a job after one minute.
This is the default for every job. A job that needs more time must raise the limit.
Set a new default for all jobs in `newWorker`:

```go
jobs.NewWorker(pool, jobs.WithJobTimeout(15*time.Minute))
```

A negative value means no limit. Zero keeps the default of one minute.
To change the limit of one job kind, add a `Timeout` method to its arguments:

```go
func (BackfillArgs) Timeout() time.Duration { return 30 * time.Minute }
```

The method replaces the default for that kind. It has the same rules: zero is the default, and a negative value is no limit.
When the limit passes, the function must stop. Check `ctx.Done()` in long loops.

## Queues and limits

All jobs use the `default` queue, and a worker runs up to 10 of them at once.
Give slow or fragile work its own queue, so it cannot use all the workers.
In `newWorker`:

```go
jobs.NewWorker(pool, jobs.WithQueue(jobs.DefaultQueue, 10), jobs.WithQueue("ocr", 2))
```

Then insert with `jobs.Queue("ocr")`. At most two `ocr` jobs run at once in each worker process.
The mail module adds a `mail` queue the same way.
If you name any queue with `WithQueue`, name the `default` queue too, or the worker will not take `default` jobs.

## Run the worker

In development, `spinup dev` starts the worker with the API and restarts it when Go files change.
Use `--no-worker` to leave it out.

<!-- doctest: skip -->
```console
$ spinup dev
$ spinup dev --no-worker
```

To run it by hand, apply the migrations and start it:

<!-- doctest: skip -->
```console
$ spinup db migrate up
$ cd api && go run ./cmd/worker
```

In deploy, the generated `deploy/compose.yml` has a `worker` service that runs the same image as the API.
It gets the same database secret and the same OpenTelemetry settings.
Set the number of workers per environment in `deploy/environments/<env>.toml`:

```toml
[replicas]
worker = 2
```

The default is 1. More workers share the queue.
On SIGINT or SIGTERM the worker stops taking new jobs and waits for running jobs.
It waits `SHUTDOWN_TIMEOUT` (default 20 seconds) and then cancels them.
So make a long job check `ctx.Done()`.

With the monitoring module, the worker sends its logs, Go runtime metrics, and database traces to Alloy as `<app>-worker`.
The worker also writes JSON logs to stderr. Without `OTEL_EXPORTER_OTLP_ENDPOINT`, it does not export telemetry.
See [Monitoring](../monitoring.md#how-the-data-flows) for the signals that each service sends.

## See failed jobs

The worker logs each failed attempt. In development, the log appears in the `spinup dev` output.

To see the state of every job, query the `river_job` table.
A job that failed and waits for its next try has the state `retryable`.
A job that ran out of attempts has the state `discarded`.

<!-- doctest: skip -->
```console
$ psql "$DATABASE_URL" -c "select id, kind, state, attempt, errors from river_job where state in ('retryable', 'discarded') order by id desc limit 5"
```

To run a failed job again, insert a new job with the same arguments.

## Migrations

River keeps its own tables in your database.
`spinup db migrate up` applies your migrations first, then the River migrations.
`spinup db migrate down` does not roll River back. Use the app command for that:

<!-- doctest: skip -->
```console
$ cd api && go run ./cmd/api jobs-migrate status
$ cd api && go run ./cmd/api jobs-migrate down
```

## Test a job

The generated test `send_digest_test.go` runs your function against a test database with the kit `testkit` package.
Run it with `go test ./internal/jobs/...` in `api/`.
It needs `DATABASE_URL`.

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| `the app has no jobs module` | The app was made without `jobs`. | Run `spinup module add jobs`. |
| `jobs: insert a "..." job` with a missing table | The River migrations are not applied. | Run `spinup db migrate up`. |
| Jobs stay `available` | No worker runs, or the job is on a queue the worker does not take. | Start the worker. Check the queue names. |
| The worker logs `no job is registered` | The `jobs` package has no job yet. | Run `spinup g job <name>`. |
| A job stops after one minute | The default time limit of a job is one minute. | Set `jobs.WithJobTimeout`, or add a `Timeout` method to the job arguments. |
| A periodic job never runs | The worker restarts before the first interval ends, because River keeps the schedule in memory. | Call `PeriodicOnStart`, and guard the job against a repeat run. |
| A calendar job runs at the first start of the worker | The leader inserts the last occurrence when it is not older than 23 hours. | Compare the occurrence in the arguments with the clock, and return. |
| `jobs: insert a "..." job` with no tenant | Tenant arguments hold a tenant ID of 0. | Set `TenantID` to the ID of the tenant. |
| A job is cancelled at shutdown | It ran longer than `SHUTDOWN_TIMEOUT`. | Make it check `ctx.Done()`, or raise the timeout. |

## See also

- [Generate a job](../commands/generate-job.md) and the [flag reference](../site/commands/generate-job.md)
- [Sidecar services](../services.md#hand-slow-work-to-a-job) for slow calls from a job
- [Mail](../mail.md), which sends through the `mail` queue
- [Audit trail](../audit.md) for the actor of a job
