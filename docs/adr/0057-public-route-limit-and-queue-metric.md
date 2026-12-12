# ADR 0057: A limit for public routes, the division by replicas, and the queue metric with its alert

Status: accepted (owner, 2026-12-12).
Date: 2026-12-10
Extends: ADR 0016 (auth rate limit), sections 1 to 5 and 7, ADR 0044 (signed webhooks), sections 2 and 6.1, ADR 0010 (monitoring), ADR 0047 (tenant jobs), and ADR 0051 (calendar schedule), section 6.2
Related: ADR 0043 (tenancy) section 9 (the invitation routes), ADR 0049 (connected accounts) section T2.1 (the voice tool route), ADR 0009 (production Compose)

## Context

ADR 0044 mounts routes with no session through `app.WithPublicRoute`. ADR 0044 decided "no rate limit on the public route" and named a later step. ADR 0016 limits the auth routes in the memory of each API process. Production runs two API processes (`[replicas] api = 2` in `deploy/environments/production.toml`), and Caddy sends the requests round robin. So a client gets about two times each number of ADR 0016.

The job queue has no metric. A worker that stops, or a job kind that fails each try, is not seen until a user reports it.

## Decisions

### Part A: the public limit

#### 1. The store

1.1 The state stays in the memory of each process. Each process divides each limit by the count of API processes.
Reason: ADR 0016 section 1 requires that a refused request makes no database call. A count in PostgreSQL costs one write for each request, also for a flood. That is the cost that the limit must stop.

1.2 The count of processes. The variable `SPINUP_API_REPLICAS` holds it, an integer from 1 to 64. The default is 1. The deploy pack sets it to `${API_REPLICAS:-1}` on the service `api` (ADR 0058 section 5). A value that does not parse, or a value outside the range, stops the start with the name of the variable and a `Try:` line.

1.3 The division. For each class with `Burst` B and `Every` E, each process uses `Burst = ceil(B / N)` (at least 1) and `Every = E * N`. The infrastructure bucket of ADR 0016 section 3 is divided in the same way.

1.4 The stated error, with N processes:

- Caddy sends the requests of one client round robin (`lb_policy round_robin` in `deploy/Caddyfile.tmpl`). The client then gets about the full limit.
- When one process gets each request of a client, for example while the other process restarts, the client gets 1/N of the limit.
- A deploy starts new processes with empty buckets. A client gets a new burst at each switch of color.
- No case gives a client more than the full limit plus one burst for each process.

Reason: a lower limit for a short time is the safe side. A flood never gets more than the limit.

1.5 The division also applies to the classes of ADR 0016. This changes ADR 0016 section 7: "With N replicas a client can pass about N times the numbers" is no longer true. The invitation routes of ADR 0043 (`/api/auth/invitations/lookup` and `/api/auth/invitations/accept`) keep the class `reset_confirm` of the auth limiter, and the division fixes their count.

#### 2. The code

2.1 The limiter and the client address move to new: `kit/internal/ratelimit/` with no change of behavior. The package holds the GCRA buckets, the eviction, the sweep, the refund, the proxy set of ADR 0016 section 3, the IPv6 buckets of /64 and /48, the parse of `burst=<n>,every=<duration>`, and the division of 1.3.
`kit/auth` keeps its exported names (`Limit`, `RateLimits`, `WithRateLimits`, `WithTrustedProxies`) and its classes, and it uses the new package.
Reason: two limiters with one client rule must not drift apart. One package is the only copy.

2.2 The API of `kit/app`:

```go
// PublicLimit is the limit of one class of public routes.
type PublicLimit struct {
	// Burst is the count of requests that pass at once. 1 to 10000.
	Burst int
	// Every is the time for one more request after the burst. 1 ms to 24 h.
	Every time.Duration
	// Off turns the class off.
	Off bool
	// FailuresOnly makes a request take a token only when the handler calls CountPublicFailure.
	// The check never refuses such a request before the handler (2.4).
	FailuresOnly bool
}

// PublicRateLimit puts a public route into a class. A route with no class is in the class "public".
// The class name matches ^[a-z][a-z0-9_]{0,31}$.
func PublicRateLimit(class string) PublicOption

// NoPublicRateLimit takes a public route out of the limit. The docs page names the risk.
func NoPublicRateLimit() PublicOption

// WithPublicLimit sets the limit of one class. A class that a route names and no option sets
// has the limit of the class "public".
func WithPublicLimit(class string, l PublicLimit) Option

// WithPublicTrustedProxies sets the trusted proxies of the public limit.
// The default is the value of AUTH_TRUSTED_PROXIES, and then "private" (ADR 0016 section 3).
func WithPublicTrustedProxies(items ...string) Option

// CountPublicFailure takes one token from the bucket of the client of r, for a route of a
// FailuresOnly class. A handler calls it for a request that fails a check, such as a signature.
// It returns true when the bucket of the client was empty. The handler then answers with
// WritePublicRateLimited in place of its own error answer.
// It does nothing and returns false for a route of another class, and for a request that is
// not on a public route.
func CountPublicFailure(r *http.Request) (limited bool)

// WritePublicRateLimited writes the 429 answer of 2.8 for the class of the route of r.
func WritePublicRateLimited(w http.ResponseWriter, r *http.Request)

// WithPublicMaxInFlight sets the count of requests on public routes that one process
// handles at the same time (2.5). The default is the value of PUBLIC_MAX_IN_FLIGHT, and then 64.
func WithPublicMaxInFlight(n int) Option
```

2.3 The kit classes:

| Class | Burst | Every | `FailuresOnly` | Routes |
|---|---|---|---|---|
| `public` | 60 | 1 s | no | each public route with no class |
| `webhook` | 20 | 3 s | yes | `webhooks.Pattern` of ADR 0044 and the voice tool route of ADR 0049 section T2.1 |

Reason for `FailuresOnly` on vendor routes: a vendor sends a burst of valid events from a few addresses, and a refusal loses or delays them. A request with a valid signature never takes a token, and it is never refused by the limit, also when the failures of other requests from the same address emptied the bucket. A sender with no secret can only fail, so each of its failures after the burst gets 429 in place of 400.

2.4 Where the check runs. The wrapper of `WithPublicRoute` runs the check first, before the body limit and before the handler. A refused request reads no body and makes no database call. For a `FailuresOnly` class, the check before the handler never refuses. The handler verifies the request first. Only a request that fails the check calls `CountPublicFailure`, and only such a request gets 429.
Reason: the limit must never refuse a request with a valid signature. The kit can know that only after the verification.

2.5 The bound of the work in flight. Each request on a public route takes one slot of a semaphore of the process before the check of 2.4 and before the body read. It gives the slot back when the handler returns. The size is `PUBLIC_MAX_IN_FLIGHT` (default 64, range 1 to 4096). It is for each process, and the division of 1.3 does not apply. When no slot is free, the request does not wait: the answer is 503 with `Retry-After: 1`, `Cache-Control: no-store`, and problem JSON with the type suffix `public_busy` and the detail "The server is busy. Try: send the request again after the time in Retry-After.". The request reads no body.
Reason: the HTTP server of Go has no limit on the requests in flight. A request of a `FailuresOnly` class reads its body before the failure is known, so many slow bodies at the same time could each hold a buffer of the body limit. With the semaphore, the memory of the public bodies is at most the size times the body limit. The answer is 503 and not 429, because the cause is the load of the server and not one client. A vendor sends an event again after a 5xx answer.
The `ReadTimeout` of 30 seconds of `kit/app` bounds the time that one slow body holds a slot.

2.6 The handlers that count a failure:

- `webhooks.Module.ServeHTTP` (ADR 0044 section 6.1) calls `app.CountPublicFailure` for an unknown source (404), a body over the limit (413), a body that cannot be read (400), and a failed signature (400). When it returns true, the answer is the 429 of `WritePublicRateLimited`, in place of the status in the brackets.
- A body with a valid signature and no readable type or key is not a failure. It is stored with the code `meta_error` and gets 204, as ADR 0044 section 6.3 states. A duplicate of a valid event is not a failure, and it gets 204 (ADR 0044 section 6.2). This ADR changes no status and no storage rule of ADR 0044.
- The voice tool handler of ADR 0049 section T2.1 calls it for a failed signature, with the same rule for the answer.
- The billing webhook route of ADR 0032 stays inside the middleware of the app (ADR 0044, Not done) and has no public limit. This is an open point (Not done).

2.7 The environment. The names follow ADR 0016 section 4. The code option wins over the environment, and the environment wins over the default.

| Name | Secret | Default | Meaning |
|---|---|---|---|
| `PUBLIC_RATE_LIMIT` | no | `on` | `off` turns each public class off. |
| `PUBLIC_RATE_LIMIT_<CLASS>` | no | the table of 2.3 | `off`, or `burst=<n>,every=<duration>`. `<CLASS>` is the class name in upper case. |
| `PUBLIC_RATE_LIMIT_CLIENTS` | no | `65536` | The maximum count of entries for all public classes, 1024 to 4194304. |
| `PUBLIC_MAX_IN_FLIGHT` | no | `64` | The count of requests on public routes that one process handles at the same time (2.5), 1 to 4096. |
| `SPINUP_API_REPLICAS` | no | `1` | The count of API processes (1.2). |

A value that does not parse stops the start. The error names the variable and ends with a `Try:` line. A `PUBLIC_RATE_LIMIT_<CLASS>` variable for a class that no route names writes one `Warn` line at the start.

2.8 The 429 answer follows ADR 0016 section 5: problem JSON with the type suffix `rate_limited`, `Retry-After` in whole seconds (at least 1), and `Cache-Control: no-store`. The `detail` is "Too many requests from this address to this route. Try again in N seconds." It holds no address, no key, and no class name.

2.9 The signals. One `Warn` line each minute with the count of refusals for each class, and never an address. The counter `app.public_rate_limited` with the attribute `class` (Prometheus `app_public_rate_limited_total`).

#### 3. Tests

3.1 Unit tests of new: `kit/internal/ratelimit` keep each test of the limiter of `kit/auth`, moved with the code, and add the division: with N = 2, B = 5, and E = 1 s, one process passes 3 requests at once and then one each 2 s. With N = 1 the numbers are those of ADR 0016.

3.2 The tests of `kit/app`, with a fake clock and no socket:

- A public route with no option is in the class `public`. The 61st request at once gets 429 with each header of 2.8, and the handler does not run. A request from another client passes.
- A refused request reads no byte of the body: the test body is a reader that fails the test when it is read.
- A `FailuresOnly` route: 1000 requests whose handler does not call `CountPublicFailure` all pass. After 20 calls of `CountPublicFailure` for one client, the next call returns true, and the handler answers 429. A request of that client whose handler does not count a failure still passes. A request of another client passes.
- The semaphore: with `WithPublicMaxInFlight(4)`, four requests whose bodies block hold the slots. The fifth request gets 503 with `Retry-After: 1`, and its body is not read. After one blocked request ends, the next request passes. A route that is not public takes no slot.
- `NoPublicRateLimit` and `PUBLIC_RATE_LIMIT=off` turn the check off.
- Each invalid value of 2.7 stops `app.New` with the variable name and a `Try:` line.

3.3 The test with two processes. The test binary starts itself two times as a child process (the `TestMain` helper form), with `SPINUP_API_REPLICAS=2`, `PUBLIC_RATE_LIMIT_PUBLIC=burst=10,every=1h`, and `AUTH_TRUSTED_PROXIES=none`. Each child mounts one public route and listens on a port of 127.0.0.1. The test sends requests in turn to the two children:

- Round robin: exactly 10 requests pass in total, then each one gets 429.
- Each request to one child: exactly 5 pass.

Reason for `every=1h`: no token comes back during the test, so the counts are exact with a real clock. The test needs a bound socket.

3.4 The test of the webhooks module, with PostgreSQL, because each valid event is stored: from one client, an invalid signature gets 400 twenty times, and then 429. After that, a valid event from the same client gets 204 and is stored, 500 times in a row. A valid body with no readable type gets 204 and is not counted as a failure.

### Part B: the queue metric and its alert

#### 4. The metrics

4.1 `kit/jobs` adds three gauges when `telemetry.Enabled()` is true. Only the `Worker` registers them, so only the worker process reads the queue. The names follow the rule of ADR 0010: OpenTelemetry names with dots, and Prometheus names after the export.

| OpenTelemetry name | Unit | Attributes | Prometheus name | Value |
|---|---|---|---|---|
| `jobs.queue.jobs` | `{job}` | `queue`, `state` | `jobs_queue_jobs` | The count of rows in the states `available`, `scheduled`, `retryable`, `running`, and `pending` |
| `jobs.queue.oldest_age` | `s` | `queue` | `jobs_queue_oldest_age_seconds` | The age of the oldest row in the state `available` whose `scheduled_at` is past. 0 when the queue has no such row. |
| `jobs.queue.failed` | `{job}` | `queue` | `jobs_queue_failed` | The count of rows in the state `discarded` with `finalized_at` in the last 24 hours |

Each queue of `WithQueue` and the queue `default` has a value, also 0. Each state of the first row has a value for each queue, also 0.
Reason for the zeros: an alert on a series that does not exist never fires.

4.2 The source. The gauges read a cache. A read refreshes the cache when it is older than 30 seconds. The read is one transaction with `SET TRANSACTION READ ONLY` and `SET LOCAL statement_timeout = '5s'`, with three queries:

```sql
SELECT queue, state, count(*) FROM river_job
 WHERE state IN ('available', 'scheduled', 'retryable', 'running', 'pending')
 GROUP BY queue, state;
SELECT queue, extract(epoch FROM $1 - min(scheduled_at)) FROM river_job
 WHERE state = 'available' AND scheduled_at <= $1
 GROUP BY queue;
SELECT queue, count(*) FROM river_job
 WHERE state = 'discarded' AND finalized_at > $1 - interval '24 hours'
 GROUP BY queue;
```

`$1` is the clock of the worker (ADR 0051 section 7).

4.3 The cost. The first two queries use the River index `river_job_prioritized_fetching_index` on `(state, queue, priority, scheduled_at, id)`. The third uses `river_job_state_and_finalized_at_index` on `(state, finalized_at)`. The work grows with the count of rows in the queue, not with the rows that are finished. One read each 30 seconds for each worker process is the cost. The OTLP reader of ADR 0010 reads the gauges each 30 seconds, so the cache saves no query in the usual case. It bounds the reads when a test or a second reader collects more often.

4.4 A failed read writes one `Warn` line each 10 minutes at most, with the error class and no SQL value. It adds 1 to the counter `jobs.queue.read_errors` (Prometheus `jobs_queue_read_errors_total`). The gauges then report no value for that collection.
Reason: a stale value would hide a stopped queue. A missing sample does not keep an alert active: the alert `JobsQueueStalled` then stops. So the rule `JobsQueueMetricsMissing` of 5.2 fires when the gauge has no sample for 10 minutes. This covers a failed read, each worker that stops, and a worker that cannot send its metrics.

4.5 This narrows ADR 0051 section 6.2. That section says: "The kit reads no River table with its own SQL." From this ADR: the kit writes no River table with its own SQL, and it reads `river_job` with its own SQL only for the three counts of 4.2.
Reason: River 0.49 has no count function. A list of each row through `JobListTx` costs more than a count, and it grows with the queue.

#### 5. The alert

5.1 The file new: `internal/templates/packs/jobs/files/monitoring/prometheus/rules/jobs.yml` in the `jobs` pack, class `managed`, with `when = "monitoring_profile != 'none'"`. Prometheus reads each file of `rules/*.yml` (`monitoring/prometheus/prometheus.yml`), so the file needs no other change.
Reason for the `jobs` pack: an app with no jobs module has no queue, and an alert for it would only be absent.

Amendment (build): the file lives in the monitoring pack, because `monitoring_profile` exists only with that pack.

5.2 The rule:

```yaml
# Managed by spinup: `spinup upgrade` keeps this file current. Put your own rules in
# monitoring/alerts/custom.yml.
#
# The job queue alert. The worker sends the queue gauges of kit/jobs over OTLP, with the
# worker service name as the job label (<app>-worker).
groups:
  - name: jobs
    rules:
      - alert: JobsQueueStalled
        expr: max by (queue) (jobs_queue_oldest_age_seconds) > 600
        for: 10m
        labels:
          severity: warning
        annotations:
          summary: "Jobs: queue {{ $labels.queue }} has a job that waits for more than 10 minutes"
          description: "The oldest job of queue {{ $labels.queue }} waits for {{ $value | humanizeDuration }}. Check that the worker runs, and read its log for errors."

      # No worker sends the queue gauges. Each worker stopped, or the read of the queue fails.
      - alert: JobsQueueMetricsMissing
        expr: absent_over_time(jobs_queue_oldest_age_seconds[10m])
        labels:
          severity: warning
        annotations:
          summary: "Jobs: no queue metrics for 10 minutes"
          description: "No worker sent the queue gauges for 10 minutes. Check that the worker runs, and read its log for the queue read errors."
```

Reason for the second rule: when each worker stops, the gauges stop, and `JobsQueueStalled` cannot fire. `absent_over_time` is the form of the rule `APIRequestMetricsMissing` of the monitoring pack. The worker sends a value of 0 for each queue also when the queue is empty (4.1), so an idle worker does not fire the rule.
Reason for no other rule: a stopped worker, a full queue, and a job kind that holds each slot all make a job wait. The count of failed jobs is on the dashboard, and an app adds an alert for it in `monitoring/alerts/custom.yml` when it needs one.

5.3 The `promtool` test is a Go test in `internal/templates`, in the form of `TestMonitoringAbsenceAlerts`. It renders an app with the `jobs` module for the profiles `lite` and `full`, and runs `promtool test rules` with these cases:

- `jobs_queue_oldest_age_seconds{job="todo-worker",queue="default"}` at 0 for 30 minutes: no alert.
- The same series at 900 from minute 5: no alert at minute 14, and the alert with `queue="default"` and `severity="warning"` at minute 16.
- Two series for one queue from two worker processes, one at 0 and one at 900: the alert fires one time for the queue.
- No series at all: `JobsQueueMetricsMissing` fires at minute 1. The rule has no `for`, as `APIRequestMetricsMissing` has none.
- The series at 0 until minute 5, then no sample: `JobsQueueMetricsMissing` does not fire at minute 14, and it fires by minute 16. `JobsQueueStalled` does not fire.

A missing `promtool` makes the test log a skip, as the helper `promtool()` of `golden_monitoring_test.go` does.

#### 6. Tests of the metric

- With a test meter provider and PostgreSQL: rows in each state of two queues give each value of 4.1, and the zeros. The age uses the clock of the worker.
- Two reads within 30 seconds make one query. A read after 31 seconds makes a new one.
- A failed query gives no value, one log line, and a count of 1.
- With telemetry off, the worker registers no gauge and makes no query.

### 7. Docs

- `docs/build/webhooks.md` gets the section "Public limit" (the class `webhook`, the failures rule, and the 429 answer).
- new: `docs/build/public-routes.md` explains the classes, the options, the replica division with the stated error of 1.4, and a public form with its own class.
- `docs/build/auth-security.md` gets the division of 1.5.
- `docs/build/jobs.md` gets the section "Queue metrics" with the table of 4.1 and the alert.
- `docs/monitoring.md` names the alert.
- `docs/reference/configuration.md` gets the rows of 2.7.

## Not done, with the reason

- No shared store for the limit. Reason: 1.1.
- No limit for each tenant. Reason: a public route has no tenant before its handler runs.
- No public limit for the billing webhook route. Reason: ADR 0044 keeps it inside the middleware, and a move is a separate change. It is an open point.
- No alert for failed jobs. Reason: 5.2.
- No metric for each job kind. Reason: a kind label grows with the app, and the queue is the unit that the worker serves.

## Consequences

- A flood on a public route ends at the check, with no body read and no query.
- A vendor with a valid secret is never refused by the limit. It can get 503 when the semaphore of 2.5 is full.
- An app with two API processes gets the numbers of ADR 0016, not two times them.
- A queue that stops shows in the alerts after 20 minutes at most. A worker that stops, or a queue read that fails, shows after 10 minutes with no sample.
- A public route answers 503 when 64 requests on public routes are in flight in one process (2.5).
- The kit reads one River table with its own SQL. A River upgrade that changes the column names fails the test of section 6.

## Notes on acceptance

- Section 4.5 has one narrow exception: restore replay may cancel stale running job rows of a removed tenant (ADR 0056 section 8.4.1).
- The build amendment places the alert file in the monitoring pack (section 5.1).

## Appendix A: Verification of the claims

| Claim | Evidence (read 2026-12-10) |
|---|---|
| ADR 0044 has no limit on the public route | `docs/adr/0044-signed-webhooks.md` (Not done) |
| `WithPublicRoute` and `PublicMaxBody` wrap the handler outside the app middleware | `kit/app/options.go` |
| The limiter, the classes, and the client address are in `kit/auth` | `kit/auth/ratelimit.go`, `kit/auth/clientip.go` |
| The invitation routes use the class `reset_confirm` | `kit/auth/ratelimit.go` (the route table) |
| Production has two API processes, and Caddy sends round robin | `internal/templates/packs/deploy/files/deploy/environments/production.toml.tmpl`, `internal/templates/packs/deploy/files/deploy/Caddyfile.tmpl` |
| The Compose file reads `API_REPLICAS` from the release `.env` | `internal/templates/packs/deploy/files/deploy/compose.yml.tmpl`, `internal/deploy/flow_release.go` |
| The worker exports with the service name `<app>-worker` | `internal/templates/packs/deploy/files/deploy/compose.yml.tmpl` |
| Prometheus reads each file of `rules/*.yml` | `internal/templates/packs/monitoring/files/monitoring/prometheus/prometheus.yml.tmpl` |
| The two River indexes exist in the version of the kit | the module cache, `riverpgxv5@v0.49.0/migration/main/002_initial_schema.up.sql` |
| The promtool tests are Go tests that skip with no `promtool` | `internal/templates/golden_monitoring_test.go` |

## Appendix B: Units

- M9c-10: the move to new: `kit/internal/ratelimit` and the division in `kit/auth` (sections 1 and 2.1). The tests of `kit/auth` need PostgreSQL. After M9c-2, because both units edit `kit/auth`.
- M9c-11: the public limit and the semaphore in `kit/app`, and the failure count in `kit/x/webhooks` and the voice tool handler (sections 2.2 to 2.9 and 3). The test of 3.3 binds a socket. The test of 3.4 needs PostgreSQL. After M9c-10 and M9c-9, because the voice tool handler is in `kit/x/voice`.
- M9c-12: the gauges in `kit/jobs`, the rule file, and the `promtool` test (Part B). It needs PostgreSQL. After M9c-3.
