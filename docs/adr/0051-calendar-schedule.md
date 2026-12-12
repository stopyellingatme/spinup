# ADR 0051: A schedule by the calendar in the jobs package

Status: accepted (owner, 2026-12-12).
Revised: 2026-12-10, after the review REV-ADR4 (findings 6, 7, and 8: sections 4.2, 4.9, 4.10, 5.3, 5.4, 5.10, 6.3, and 7.5).
Date: 2026-12-10
Extends: ADR 0047 (tenant jobs and the fan-out, sections 1 to 3)
Related: ADR 0028 (the kit migration space, section 1.4), ADR 0043 (tenancy)

## Context

`Worker.Periodic` of `kit/jobs` runs a job at a fixed interval. The interval starts again at each start of the leader.
An app cannot say "each day at 08:00 in the time zone of the tenant" with it, and a restart at 07:59 moves the run by one interval.
ADR 0047 section 3.6 left the schedule by the calendar to a later ADR. This is that ADR.

The owner fixed these points before this ADR. They are not open here.

- A missed occurrence runs one time after a restart, inside a stated limit.
- Two workers never run one occurrence twice.
- A tenant has its schedule in its own time zone.
- A test moves the clock. It does not sleep.

The pinned River version is 0.49.0. Each River fact of this ADR was read in that source (appendix A).

## Decisions

### 1. Promise and limits

1.1 The promise. For each occurrence of a schedule, the job table gets at most one job. This holds across restarts, with two workers, and at a change of the leader.

1.2 An occurrence that no worker inserted at its time is inserted later, one time, when it is not older than `CatchUpLimit` (23 hours). An older occurrence is lost.
Reason: the guard against a second insert is the unique key of the job row (section 4). River deletes a finished row after 24 hours. A catch-up over a longer time could insert an occurrence that ran before.

1.3 After a stop of each worker, only the last due occurrence runs. An hourly schedule that missed five hours runs one job, not five.
The occurrence that is still ahead is not a missed occurrence. It runs at its time.
Reason: the owner asked for one run. A job that must cover the missed time reads its own data. The occurrence in its arguments tells it where it is.

1.4 The promise is about the insert. The run of a job follows the rules of River: a job that fails is tried again, so the function of a job must be safe to run twice.

1.5 This ADR adds no table, no migration, and no environment variable.
Reason: the `jobs` pack has no kit migration, and ADR 0028 section 1.4 demands a move of the pack for the first one. That move changes each app. The job rows of River hold all the state that the promise needs (section 6).

### 2. The calendar type

The file is new: `kit/jobs/calendar.go`.

```go
// CatchUpLimit is the maximum age of an occurrence that a schedule inserts late.
const CatchUpLimit = 23 * time.Hour

// Calendar is a rule that names instants by the wall clock of one time zone.
// The zero value is not valid. Make a value with Hourly, Daily, or Weekly.
type Calendar struct {
	// unexported fields
}

// Hourly is the rule "each hour at this minute". It panics when minute is not in 0 to 59.
func Hourly(minute int) Calendar

// Daily is the rule "each day at hour:minute". It panics when hour is not in 0 to 23 or minute is not in 0 to 59.
func Daily(hour, minute int) Calendar

// Weekly is the rule "each week on day at hour:minute". It panics on a value out of range.
func Weekly(day time.Weekday, hour, minute int) Calendar

// In returns the rule in the zone loc. A rule with no zone is in UTC. It panics when loc is nil.
func (c Calendar) In(loc *time.Location) Calendar

// Next returns the first occurrence after t. An occurrence at t is not after t.
func (c Calendar) Next(t time.Time) time.Time

// Prev returns the last occurrence that is not after t.
func (c Calendar) Prev(t time.Time) time.Time
```

2.1 `Next` and `Prev` are pure functions. They read no clock and no database. Each result is in UTC and has no part below one minute.
Reason: the unique key of section 4 uses the minute of the occurrence. A pure function is tested with a table and with no wait.

2.2 The type has three forms and no expression language.
Reason: the first user needs "each day" and "each week". A cron expression has cases with no clear answer at a clock change, and each one would need a rule here.

2.3 The rule of `Daily` and `Weekly` at a clock change. The occurrence of a local date is the first instant of that date whose wall clock is at or after `hour:minute`. A local date that the zone does not have gives no occurrence.

- A time that does not exist. In `America/New_York` the clocks go from 02:00 to 03:00 on 2026-03-08. `Daily(2, 30)` gives 03:00 local on that date, which is `2026-03-08T07:00:00Z`. The job runs one time, 30 minutes late by the wall clock.
- A time that occurs twice. In the same zone the clocks go from 02:00 back to 01:00 on 2026-11-01. `Daily(1, 30)` gives the first 01:30, which is `2026-11-01T05:30:00Z`. The second 01:30 gives no occurrence.

Reason: each local date gets exactly one run. A rule that skips a missing time loses one day of work. A rule that runs at both instants of a repeated time sends two digests.

2.4 The rule of `Hourly`. An occurrence is each instant with second 0 whose wall-clock minute in the zone is `minute`. An hour that occurs twice runs twice, and an hour that does not exist does not run. In a zone whose clock change is a whole hour, the time between two occurrences is always one real hour.
Reason: an hourly job measures real time. The zone matters only for a zone whose offset is not a whole hour.

2.5 The implementation does not trust `time.Date` at a clock change. The Go documentation gives no promise about which of the two offsets it picks. The implementation checks the wall clock of each candidate and moves to the correct instant.

2.6 `kit/jobs` imports `time/tzdata`. The package is part of the Go standard library, so this adds no dependency.
Reason: an image with no zone files would fail each `time.LoadLocation` call. Go uses the zone files of the host when they exist, and the embedded copy when they do not.

### 3. The schedule of the app

```go
// CalendarJob adds a schedule by the calendar: one job of kind T at each occurrence of cal.
// args gets the occurrence and returns the arguments of the job.
// Call it before Worker.Start. It panics after Start, on a zero cal, on a nil args,
// and on a second calendar schedule for the kind T.
func CalendarJob[T Args](w *Worker, cal Calendar, args func(occurrence time.Time) T, opts ...InsertOption)
```

3.1 The schedule is a River periodic job. Its `river.PeriodicSchedule` is the `Next` function of `cal`. Its options hold `RunOnStart: true` and the ID `calendar:<kind>`.

3.2 The constructor of the periodic job is one function for the start and for each occurrence. It reads the clock of the worker (section 7) as `now`. It takes `occurrence = cal.Prev(now + 1 second)`. When `now - occurrence` is more than `CatchUpLimit`, it returns no job. If not, it returns `args(occurrence)` with the insert options of section 4.
Reason for the one second: River can call the constructor up to 100 ms before the occurrence. Without the second, `Prev` would name the occurrence before it.
Reason for one function: River calls the same constructor at a start, at an occurrence, and one time for each occurrence that a paused process missed. In each case the answer is the last occurrence, and the unique key removes each repeat.

3.3 The catch-up is the call at the start. River calls the constructor at each start of the leader. The last occurrence is then inserted when no job row holds its key. In the usual case the row exists and River skips the insert.

3.4 The first start of a new schedule also inserts the last occurrence, when it is not older than the limit. A schedule `Daily(8, 0)` that is deployed at 10:00 runs one time at 10:00.
Reason: the kit cannot tell a new schedule from a schedule whose worker was down. An app that must not run late compares the occurrence in its arguments with the clock and returns.

3.5 `args` is called in the leader, outside a transaction. It does no input or output. The function of the job reads the occurrence from its arguments. It does not read the scheduled time of the row.
Reason: River changes the scheduled time of a row at each new try.

3.6 The options of the caller are applied first. Then the schedule sets the run time and the unique options. `RunAt` and `UniqueByArgs` in `opts` have no effect, and the doc comment says so. `Queue`, `Priority`, and `MaxAttempts` work.

### 4. One job for each occurrence

4.1 Each insert of a schedule, for a job of the app and for a fan-out job, carries these River options.

```go
river.InsertOpts{
	ScheduledAt: occurrence,
	UniqueOpts: river.UniqueOpts{
		ByArgs:   true,
		ByPeriod: time.Minute,
		ByState: []rivertype.JobState{
			rivertype.JobStateAvailable, rivertype.JobStateCancelled, rivertype.JobStateCompleted,
			rivertype.JobStateDiscarded, rivertype.JobStatePending, rivertype.JobStateRetryable,
			rivertype.JobStateRunning, rivertype.JobStateScheduled,
		},
	},
}
```

4.2 How River uses them. River builds a key from the kind, the encoded arguments, and the scheduled time cut to the period, in UTC. It stores a hash of the key in the column `unique_key` of the job row. The partial unique index `river_job_unique_idx` covers each row whose state is in the list. A second insert with the same key finds the row. River then inserts nothing and marks the result as a skipped duplicate.
River uses the full encoded arguments only when no field of the arguments type has the struct tag `river:"unique"`. With such a tag on a field at any depth, River uses only the tagged fields. Rule 4.9 closes that case.

4.3 The period of one minute makes the occurrence a part of the key. So the arguments do not need a date, and the rule of ADR 0047 section 3.7 about fixed arguments is met by the period.
Reason: an occurrence has no part below one minute (2.1), and two occurrences of one schedule are at least one hour apart.

4.4 The list holds `cancelled` and `discarded`. The default list of River does not.
Reason: an occurrence whose job failed each try, or that an operator cancelled, did run. The next start of the leader must not insert it again.

4.5 Two workers. River elects one leader, and only the leader runs the schedules. At a change of the leader, the new leader calls each constructor (3.3). Two processes can also believe for a short time that they lead. In each case both inserts carry the same key, and the index lets one row exist.

4.6 One calendar schedule for one kind. The second call for a kind panics.
Reason: two schedules with one kind and equal arguments would share keys, and one would hide the other.

4.7 The life of a key. `kit/jobs` now sets the three retention times of River in `config.river()`: `CompletedJobRetentionPeriod` 24 hours, `CancelledJobRetentionPeriod` 24 hours, and `DiscardedJobRetentionPeriod` 7 days. These are the defaults of River 0.49.0, so the behavior does not change. No option changes them.
Reason: the catch-up is safe only while each finished row of an occurrence still exists. A job does not run before its occurrence, so its row exists until at least 24 hours after the occurrence. The limit of 23 hours is below that with one hour of margin. A new default of a later River version must not make that false in silence.

4.8 A test compares the constants: `CatchUpLimit` plus one hour is not more than the smallest of the three retention times. A person who changes one of them sees the test fail.

4.9 No selective key. `CalendarJob` and `CalendarTenants` panic at registration when the arguments type `T` has a field with the struct tag `river:"unique"`. The check reads the type with the package `reflect`. It follows each struct field, each embedded struct, each pointer, and the element type of each slice, array, and map, and it visits each type one time. The panic text names the kind and the field.
Reason: with such a tag River builds the key from the tagged fields only (4.2). A tag that leaves out the tenant, or a field of the occurrence, gives two different jobs one key. The second job is then lost in silence. A panic at registration shows the defect at the first start, before a job is lost.
The check is the code of the kit. It does not import the tag package of River, because `kit/go.mod` has that module only as an indirect requirement.

4.10 The key of a tenant job always holds the tenant. For each insert, the fan-out of section 5 encodes the arguments as River does, decodes the result into a new value of `T`, and compares `Tenant()` of that value with the tenant ID of the insert. When they are not equal, the fan-out job fails with an error that names the kind, and its transaction inserts nothing.
Reason: with rule 4.9 the key holds the full encoded arguments. A type that keeps its tenant out of the encoded form, for example with the tag `json:"-"`, would still give two tenants one key. The check proves that the encoded form holds the tenant, and that the job worker reads the tenant that the fan-out meant. The cost is one encode and one decode for each insert.

### 5. The schedule of each tenant

```go
// TenantZone is one tenant of a calendar fan-out with the IANA name of its time zone.
type TenantZone struct {
	TenantID int64
	Zone     string
}

// TenantZoneSource returns the tenants of a calendar fan-out, in ascending order of the tenant ID.
type TenantZoneSource func(ctx context.Context, tx pgx.Tx) ([]TenantZone, error)

// AllTenantsIn returns the source of each row of the kit table tenants, each with the zone name zone.
func AllTenantsIn(zone string) TenantZoneSource

// CalendarTenants adds a schedule by the calendar for each tenant of source: one job of kind T
// at each occurrence of cal in the zone of the tenant.
// cal has no zone. It panics on a cal with a zone, and in each case in which CalendarJob panics.
func CalendarTenants[T TenantArgs](w *Worker, cal Calendar, source TenantZoneSource, args func(tenantID int64, occurrence time.Time) T, opts ...InsertOption)
```

5.1 Where the zone of a tenant is. The kit table `tenants` has no zone column, and this ADR adds none. The app holds the zone in its own table and writes the source. That statement carries the annotation `-- spinup:tenant-scope resolver: <reason>` of ADR 0043 section 8.3, as each source of ADR 0047 section 3.5 does.
Reason: a zone is a setting of the product. An app with one zone for each tenant passes `AllTenantsIn`.

5.2 The tick. The schedule is a River periodic job that fires at each quarter of an hour in UTC, with `RunOnStart: true` and the ID `calendar_tenants:<kind>`. It inserts one fan-out job of the kit kind `jobs_calendar_fanout` with the arguments `{"kind": "<kind of T>", "to": "<tick plus 15 minutes, RFC 3339, UTC>"}`. The tick is the last quarter at or before `now + 1 second`. The insert carries the options of section 4 with the tick as the occurrence.
Reason: each zone offset in use is a multiple of 15 minutes, and the fan-out looks one tick ahead (5.3). So each tenant job is in the table before its time, and River runs it at its time.

5.3 The fan-out job. Its worker reads the clock of the worker (section 7) one time, as `now`. This is the time of the run. It is not the tick, and it is not `to`. The worker then opens a transaction and does these steps in it.

1. It reads the lower limit (section 6): the `to` value of the newest completed fan-out job of the same kind `T`. With no such job, the lower limit is the zero time.
2. It reads the source.
3. For each tenant it loads the zone and takes two values. `due = cal.In(zone).Prev(now)` is the last due occurrence. `ahead = cal.In(zone).Prev(to)` is the occurrence of the window.
4. It keeps `due` when `due` is after the lower limit and `now - due` is not more than `CatchUpLimit`. It keeps `ahead` when `ahead` is after `now`.
5. It inserts one job for each kept value, with `args(tenantID, occurrence)` and the options of section 4, after the check of 4.10.
6. It marks the fan-out job as completed with `river.JobCompleteTx`, and commits.

Reason for one transaction: ADR 0047 section 3.2. The tenant jobs and the completion exist together or not at all, so the lower limit of the next fan-out is always true.
Reason for two values: one value cannot be the last due occurrence and the next occurrence. At 07:50 an hourly rule has the due occurrence 07:00 and the window occurrence 08:00. A fan-out that takes only `Prev(to)` inserts 08:00 and never inserts the missed 07:00. That breaks rule 1.2.

5.4 A tenant gets at most two jobs from one fan-out job: its last due occurrence, and its occurrence ahead. Each older occurrence is not inserted. This is rule 1.3 for a tenant.

5.5 Two fan-out jobs can overlap, for example when one waits for a new try and the next tick runs. Both can name the same occurrence of a tenant. The key of section 4 lets one row exist. The fan-out counts only the jobs that it inserted.

5.6 A zone name that `time.LoadLocation` refuses, an empty name, and the name `Local` skip that tenant. The fan-out goes on. It writes one warning for each skipped tenant with the tenant ID and the kind, and with no zone text.
Reason: one bad row must not stop each tenant. An empty name must not mean UTC in silence, and `Local` is the zone of the host, not of the tenant. The zone text is input of a person, so it stays out of the log.

5.7 `args` runs in the transaction of the fan-out. It does no input or output. A panic in it fails the fan-out job, and River tries the job again.

5.8 The worker of `jobs_calendar_fanout` uses the insert code of `Client.FanOutTx`. It does not call `FanOutTx`, because each tenant has its own run time. The check of ADR 0047 section 1.3 (a positive tenant ID) holds for each insert.

5.9 The cost. Each schedule writes 96 small job rows for each day, and River deletes each one after 24 hours. Each fan-out job reads the source one time.
Reason for no smaller tick count: a schedule that fires only at the occurrences of each zone would need the zone list in the leader. The fixed tick keeps the leader free of database reads.

5.10 An overdue fan-out job. A fan-out job is overdue when its `to` is not after `now`. This occurs when the leader inserted the ticks and no worker ran them for some time. An overdue fan-out job has no occurrence ahead, because `Prev(to)` is not after `now`. It inserts only `due`, and it reads `due` against the time of its run. So each fan-out job that waited in the queue names the same last due occurrence of a tenant, and the key of section 4 lets one row exist.
Reason: fan-out jobs with different old `to` values that each take `Prev(to)` insert one job for each missed occurrence. The keys do not join them, because the occurrences are different. That breaks rule 1.3.

### 6. Where the last occurrence is stored

6.1 The store is the job table of River. There is no other store.

| Question | Answer | Kept for |
|---|---|---|
| Did the occurrence X of a schedule run? | A job row with the unique key of X exists (section 4). | 24 hours after the job finished, 7 days for a discarded job |
| Up to which time did the fan-out of a kind insert tenant jobs? | The `to` argument of the newest completed row of the kind `jobs_calendar_fanout` with that `kind` argument. | 24 hours after that row finished |

6.2 The fan-out reads the second answer with `JobListTx` of River in its transaction: the kind `jobs_calendar_fanout`, the state `completed`, a `Where` clause on the argument `kind`, the order by ID from high to low, and one row.
Reason: this is the public read function of River. The kit reads no River table with its own SQL.

6.3 Each completed row gives a correct lower limit, also when it is not the newest. A completed fan-out job with the value `to` handled each occurrence that is not after `to`: it inserted the last due occurrence and the occurrence ahead, and rule 1.3 drops each older one. A lower limit that is too old makes the window larger, and the keys of section 4 remove each repeat. So the read needs no lock.

6.4 When the row is gone, the worker was down for more than 24 hours. The lower limit is then the zero time, and the limit of 23 hours bounds the window.

6.5 A fan-out job that fails each try is discarded. The next fan-out job covers its window, because the lower limit moves only at a completion.
Reason: a lost fan-out job must not lose the occurrences of its window.

### 7. The clock and the tests

```go
// WithClock sets the clock that the calendar schedules of a worker read. The default is time.Now.
// It is for tests.
func WithClock(now func() time.Time) Option

// InsertDue does what the leader does at a start, for each calendar schedule of w:
// it builds the job of each schedule with the clock of w and inserts it.
// It returns the number of jobs that it inserted. A skipped duplicate does not count.
// It is for tests, and it works before Start and after Start.
func (w *Worker) InsertDue(ctx context.Context) (int, error)
```

7.1 A test sets a clock, calls `InsertDue`, moves the clock, and calls `InsertDue` again. It uses the constructor of 3.2 and the tick of 5.2 with the real unique keys in the database. It needs no leader, no timer, and no sleep.

7.2 A test that also runs the jobs starts the worker and waits on a channel that the job function closes. The clock of the test must be in the real past. A job whose occurrence is in the real future does not run.
Reason: River compares the scheduled time of a row with the clock of the database. The examples of this ADR use dates of 2026 for that reason.

7.3 The clock is not the timer of River. `WithClock` changes what the constructors and the fan-out read. It does not change when River fires.

7.4 Tests with no database (`calendar_test.go`):

- the two cases of 2.3, and the same two cases for `Europe/Berlin` (2026-03-29 and 2026-10-25),
- `Hourly` in `Asia/Kolkata` and in `Australia/Lord_Howe`, whose clock change is 30 minutes,
- `Weekly` across a change of the year,
- a property test: for each day of 2026 and each zone of a fixed list, `Prev(Next(t))` equals `Next(t)`, `Next(t)` is after `t`, and each local date has one occurrence of a `Daily` rule,
- each panic of section 2,
- the constants of 4.8.

7.5 Tests with PostgreSQL:

- `InsertDue` two times with one clock value inserts one job. This is the test of two workers: two `Worker` values on one database, one call each, one job row.
- A start after 3 missed hours of an `Hourly` schedule inserts one job (1.3).
- An occurrence that is 24 hours old is not inserted (1.2).
- A job in the state `discarded` and a job in the state `cancelled` stop a second insert (4.4).
- A tenant fan-out with the fixture `TwoTenants` of ADR 0043 and two zones: each tenant gets a job with its own occurrence, and a second fan-out job with the same `to` inserts none.
- A restart in the last quarter of an hour: an `Hourly(0)` tenant schedule, the newest completed fan-out job has the `to` value 06:45, and the clock is 07:50. The tenant gets the job of 07:00 and the job of 08:00, and no other job (5.3).
- Several fan-out jobs in the queue: fan-out jobs with the `to` values 05:15 to 07:45 run with the clock at 07:50. Each tenant gets one job, the job of 07:00 (5.10).
- A tenant that the source returns for the first time after its occurrence gets no late job, because the lower limit is after that occurrence (5.3).
- An arguments type with the tag `river:"unique"` on a field, and one with the tag on a field of an embedded struct: `CalendarJob` and `CalendarTenants` panic, and the text names the kind and the field (4.9).
- An arguments type whose encoded form holds no tenant: the fan-out job fails, no tenant job exists, and the error names the kind (4.10).
- A fan-out job that fails, then the next tick: the tenant of the failed window gets its job (6.5).
- A test hook makes the fan-out worker return an error after its commit: the fan-out job is `completed` and each tenant has one job (ADR 0047 section 4.2).
- A tenant with a bad zone name is skipped, the other tenant gets its job, and the log holds no zone text (5.6).
- A source that needs the table `tenants` in a database with no such table: the error ends with a `Try:` line.

### 8. Stability and docs

8.1 `kit/jobs` is a stable package. The unit adds the names of sections 2, 3, 5, and 7 and changes none. The main loop adds the lines to `kit/api/current.txt`.

8.2 `docs/build/jobs.md` gets a section "Run a job by the calendar" after "Run a job on a schedule". It shows `CalendarJob`, `CalendarTenants` with a source of the app, the two rules of 2.3 in one table, the limit of 23 hours with rule 3.4, and a test with `WithClock` and `InsertDue`.

8.3 `Worker.Periodic` and `PeriodicTenants` do not change. The usage pass of the billing module stays on its interval of 15 minutes.

## Not done, with the reason

- No cron expression and no "each month" form (2.2). Reason: a day that a month does not have needs one more rule, and no user needs it yet.
- No kit table for schedule state, and no move of the `jobs` pack (1.5).
- No catch-up over more than 23 hours, and no run for each missed occurrence (1.2, 1.3).
- No zone column in `tenants` (5.1).
- No option for the retention times of River (4.7). Reason: a shorter time would break the promise of 1.1.
- No command that lists schedules. Reason: the job table shows each inserted occurrence, and `spinup` has no worker connection.

## Consequences

- A daily or weekly job runs at a wall-clock time and survives a restart.
- An app with tenants in many zones writes one source and one call.
- Each schedule of a tenant form costs 96 small rows for each day.
- The retention times of River are now a part of the contract of `kit/jobs`.
- A worker that is down for more than 23 hours loses the occurrences of that time, and no log line says so. The kit cannot tell that case from a new schedule.

## Notes on acceptance

- The guarantee is one insertion for each occurrence, with bounded recovery (sections 1.1–1.3).
- A job can still run more than once (section 1.4).
- ADR 0056 section 2.4 restricts the default tenant source to active tenants.
- ADR 0057 section 4.5 permits direct queue reads for metrics.

## Appendix A: Verification of the claims

| Claim | Evidence (base `2f020d59`, River 0.49.0 in the module cache, read 2026-12-10) |
|---|---|
| A schedule is an interface with `Next(time.Time) time.Time` | River `periodic_job.go` (`PeriodicSchedule`) |
| The constructor can return no job | River `periodic_job.go` (`PeriodicJobConstructor`) |
| The leader calls each `RunOnStart` constructor at its start, and it keeps no state between starts | River, the file `periodic_job_enqueuer.go` of the maintenance package |
| River sets the scheduled time only when the options hold none | the same file |
| The key holds the kind, the arguments, and the scheduled time cut to the period in UTC | River, the file `db_unique.go` of the package `dbunique` |
| With a field tag `river:"unique"`, the key holds only the tagged fields, and the walk follows fields at each depth | the same file (`buildUniqueKeyString`), and the file `struct_tag.go` of the package `structtag` of the River shared module |
| The River shared module is an indirect requirement of the kit | `kit/go.mod` |
| The default state list does not hold `cancelled` and `discarded`, and a custom list must hold the four required states | River `insert_opts.go` |
| The retention defaults are 24 hours, 24 hours, and 7 days | River `client.go` (`CompletedJobRetentionPeriod` and the two others) |
| `JobListTx` filters by kind, state, and a `Where` clause, and orders by ID | River `client.go`, `job_list_params.go` |
| `kit/jobs` sets no retention time today | `kit/jobs/jobs.go` (`config.river`) |
| `Periodic` keeps the schedule in memory | `kit/jobs/worker.go` (`addPeriodic`) |
| The `jobs` pack has no kit migration and requires only `api` | `internal/templates/packs/jobs/pack.toml` |
| Each zone offset in use is a multiple of 15 minutes | not verified against the zone database. The property test of 7.4 runs over a fixed zone list. A zone with another offset gets its job up to 15 minutes late, and never twice. |
| `time.Date` gives no promise at a clock change | the Go documentation of `time.Date` |

## Appendix B: Units

- M6c-1: the calendar type, `CalendarJob`, `CalendarTenants`, the retention times, the clock, and the docs section. It depends on the tenant jobs unit of ADR 0047 (M2c-3), which is merged. It depends on no other unit of this step.
