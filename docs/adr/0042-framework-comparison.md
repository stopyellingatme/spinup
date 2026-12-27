# ADR 0042: Framework comparison benchmark contract

## Status

Accepted on 2026-11-28. The owner approved this ADR and the separate public repository of section 3.

Date: 2026-11-28
Extends: ADR 0034 (web performance, baseline, and receipts), ADR 0040 (open source terms), ADR 0041 (remove Node)

This ADR is the contract of epic #79 (issue #80). It fixes every rule before the first framework run. Nobody can tune a rule after the numbers are known.

## Context

Epic #79 measures spinup and similar frameworks on one CPU core and on two CPU cores. The machine is an Apple M1 Max with Docker Desktop. The Docker VM has 10 vCPUs and 12.16 GiB (`docker info`, server 27.4.0, read in the first step on 2026-11-28). Check these numbers at the start of each session.

The existing perf loop (ADR 0034) runs a host binary and a host load generator on all 10 cores. Its baseline is `perf/baseline/apple-m1-max.md`. That baseline holds 66,938 req/s for `GET /healthz` and 4,555 req/s for the authenticated list, both at 32 connections. It cannot compare frameworks, because it does not limit the CPU and it does not use one data contract.

A design critique found 26 problems in the first plan of the study. The issues #81 to #103 hold the fixes. This ADR holds the fixes that touch the contract. The most serious problems were these:
- A spinup cache and the choice of a spinup-shaped JSON contract flatter spinup.
- The `--cpus` flag does not give a fixed number of cores. The vCPU placement on the M1 Max is a hidden factor.
- Closed-loop latency suffers from coordinated omission.
- The load generator and PostgreSQL can limit the fast frameworks without a label.
- The tuning effort, the repeat count, and the review step were not fixed.

### The first step (issue #84, draft pull request #105)

The first step measured spinup alone with the old load generator. It proves the method on this machine. The numbers are preliminary, because the machine was busy (host load1 6.7 to 11.8).

| Item | Value |
| --- | --- |
| Layout | App vCPU 2 (one core) or 2 and 3 (two cores). PostgreSQL vCPUs 4 to 6. Load generator vCPUs 7 to 9. |
| Load | 64 connections, 5 s warm-up, 20 s window, 5 repeats, 0 errors |
| `GET /healthz`, 1 core | 53,324 req/s |
| `GET /healthz`, 2 cores | 80,764 req/s (the app used 87 percent of its cpuset) |
| `GET /api/notes?limit=50`, 1 core | 6,003 req/s, app CPU 166 us for each request |
| `GET /api/notes?limit=50`, 2 cores | 9,650 req/s, app CPU 193 us for each request |
| Memory peak | 27 MiB (1 core) and 33 MiB (2 cores) |
| Six load generator vCPUs | The same 2-core healthz result (about 78,000 req/s) |
| Calibration loop on all 10 vCPUs | 804 to 822 ms for the fixed loop |

The method works. A generated app runs as a linux/arm64 binary. The containers use a user-defined network with no published port. The harness pins them with `--cpuset-cpus` and reads the cgroup `cpu.stat` file.

The first step raised two open questions:
1. The 2-core healthz result is a lower bound. The app used only 87 percent of its two vCPUs. Six load generator vCPUs gave the same result, so the number of load generator vCPUs is not the cause. The cause is not known. One candidate is network stack work that the kernel bills outside the app cpuset. Another is the non-app share on the app vCPUs. A third is the clock speed of the M1 Max with two active cores.
2. The scaling is below 2.0. The ratio of 2 cores to 1 core is 1.51 for healthz and 1.61 for the list. The list ratio may come from PostgreSQL CPU, from the pool size (the kit default is 20, `DefaultMaxConns` in `kit/db/open.go`), from the non-app share, or from the clock. The issue #84 requires a check of these items when the ratio is below 1.5. The ceiling issue (#83) and the pilot (#99) answer both questions before the full run.

Section 14, item 14 holds the rule that follows from question 2.

### The development check of the tools (2026-11-28)

The foundation step ran the tools once against a real spinup app (the scenario app of `scripts/perf`). This was not a measurement: the app ran on the host, and PostgreSQL published a loopback port.
- The seed driver signed up 100 users and loaded 10,000 notes. The template restored in 0.14 s.
- The conformance checker passed: 2 statements for each W2 request (the session lookup and the list query with its `count(*)` subquery), 1 WAL byte for each request (read only).
- Each W2 body is about 16.4 kB. Spinup sends it with chunked framing, not with `Content-Length`.
- The load generator held 1,500 req/s in open-loop mode with the cookie file and the expect file: 7,500 requests, 0 errors, 0 body mismatches.
- The harness started T1 with the app as a container. `verify` showed one effective vCPU, `nproc` 1, and a burn of 1.00 cores. An open-loop W1 run held 19,996 req/s with 0 errors. `down` left no `fwbench-` container.

## Decision

### 1. Purpose and how to read the results

1. The study measures the cost of a request on one machine, in one topology, with one workload family.
2. The study does not rank frameworks in general. No sentence of the report, the docs page, or a commit message may say that one framework is better or worse in general.
3. The report leads with the facts and the limits. It states the limits of section 22 on the first page.
4. A number is valid for the commit of the harness, the commit of the framework apps, the session, and the label that sit beside it. A number with no commit is not cited.
5. The numbers are not comparable with the native baseline of ADR 0034 (topology T0, section 5).
6. Numbers of other projects (TechEmpower, the README of corten) are context only. They come from other hardware and other workloads. The report cites them with the URL and the date, and never in one table with our numbers.

### 2. Change control

1. The owner approved this ADR on 2026-11-28. Before that date, no framework app ran a measured window.
2. After the approval, only the pilot (issue #99) may add numbers to the contract. These numbers are the vCPU layout, rate A, and the sweep winners. The pilot writes them in an amendment of this ADR. The owner approves the amendment before the full run.
3. Rate A, the layout, and the sweep budget do not change after the amendment. A re-run, a late framework, or a failed framework does not change them.
4. If a rule must change after the first measured window, write an amendment with the reason. Get the approval of the owner. Run every affected row again.
5. A framework result that failed conformance is never published as a number. The same holds for a window that failed a noise check. The noise checks are calibration, load gate, host noise, and vCPU placement (section 15, item 4).
6. A row is not published when its configuration holds a value that nobody verified (the app issues keep a configuration sheet with a source URL for each value).

### 3. Location of the framework apps (decided)

The owner decided on 2026-11-28:
1. The framework apps live in the separate public repository https://github.com/stopyellingatme/spinup-framework-bench. Each app is in `apps/<framework>/`. The license is MIT. It holds pinned lockfiles, the Dockerfiles, the environment, and the configuration sheets.
2. The harness lives in `scripts/perf/fw/` of this repository. It runs the apps as images and does not need their source.
3. The reasons are these:
   - Old lockfiles of other stacks would raise Dependabot alerts here. The alerts are on for this repository (ADR 0040 section 7).
   - Each app that ships third-party files adds license work (ADR 0040 section 3).
   - AdonisJS and Next.js need Node and npm. ADR 0041 removed them from this repository, and the exit rule test of `internal/repocheck` fails on any tracked line that uses them.
4. The community review (section 20) needs a public place that holds only the apps and the method.

The repository exists. The framework issues (#88 to #97) add their apps there, with one pull request for each app.

### 4. The CPU limit method

1. Docker Desktop for Mac runs every container in one Linux VM. The VM has 10 vCPUs.
2. The flag `--cpus` is a CFS time quota over all vCPUs of the VM. The Docker page says it is the same as `--cpu-period` and `--cpu-quota`. A runtime that reads the host CPU count starts 10 threads, and the quota throttles them in periods of 100 ms. Source: https://docs.docker.com/engine/containers/resource_constraints/.
3. The study never uses `--cpus`. It uses `--cpuset-cpus`. The container then sees exactly 1 or 2 CPUs in `nproc`, in `sched_getaffinity`, and in `cpuset.cpus.effective`.
4. Go 1.25 reads the CFS quota for `GOMAXPROCS`. The Go blog does not describe cpuset. Source: https://go.dev/blog/container-aware-gomaxprocs. So the harness does not trust auto detection.
5. The harness sets every worker count by hand from one table: `GOMAXPROCS`, `TOKIO_WORKER_THREADS`, the Erlang `+S` flags, `WEB_CONCURRENCY`, and the other counts of section 19. The result file records each value. A test or a check inside the container verifies each value.
6. The network stack work of a veth pair is billed mostly to the sender vCPU. Part of the network cost therefore lands outside the app cpuset. The limits section says so.
7. macOS has no CPU affinity API. The host decides where the vCPU threads run. The M1 Max has 8 performance cores and 2 efficiency cores, so 10 vCPUs cannot all run on fast cores. Section 6 handles this with a calibration.
8. The Docker Desktop settings stay fixed for the whole study. The result file records them (https://docs.docker.com/desktop/settings-and-maintenance/settings/).

### 5. Topologies and container flags

PostgreSQL, the app, the load generator, and the probe use one user-defined bridge network, `fwbench-net`. The monitor and the burn container use `--network none`. No container publishes a port. The load generator talks to the app by its network name. Every container name starts with `fwbench-`.

| Container | Flags |
| --- | --- |
| App | `--cpuset-cpus=<set> --memory=2g --memory-swap=2g --network fwbench-net` |
| PostgreSQL | `--cpuset-cpus=<PostgreSQL set> --memory=2g --network fwbench-net` |
| Load generator | `--cpuset-cpus=<load generator set> --memory=1g --network fwbench-net` |
| Monitor | pinned to the system vCPUs, `--network none`, `--cgroupns=host`, `/sys/fs/cgroup` mounted read-only |
| Probe and setup containers | pinned to the system vCPUs |

The topologies are these:
- T1 (one core): the app runs on one vCPU of the app pool.
- T2 (two cores): the app runs on the two vCPUs of the app pool. PostgreSQL and the load generator do not move.
- T0 (native context, not part of the comparison): the host run of `scripts/perf` (ADR 0034). It stays the regression baseline. The report cites it as context only. The Docker numbers are lower and are not comparable with it.

Rules for all topologies:
1. No other container runs. The harness refuses to start when another container runs. It prints the names and stops. It never removes a container that has no `fwbench-` prefix.
2. The app has no proxy in front (no Thruster, no Nginx, no Caddy). Every framework answers HTTP/1.1 on its own port. The report states this once. A variant with a proxy is a later study.
3. Each framework scales in its own recommended way (section 19). Node frameworks use the cluster module with the scheduling policy `none`, or two processes with `SO_REUSEPORT`. The wrapper source is published, and the row is labelled `custom topology`.
4. The monitor never uses `docker exec` in a window. An exec process would join the app cpuset.
5. Every image is linux/arm64. The preflight checks `docker image inspect` and the ELF machine type of the main binary. A session stops when one image or binary is not arm64, because an emulated image runs 2 to 5 times slower with no error.

### 6. vCPU roles and calibration

1. The harness calibrates all 10 vCPUs at session start. The calibration is a fixed integer loop of about 1 s, a static Go program, run 5 times, and the median counts.
2. vCPU 0 and the slowest other vCPU form the system role. vCPU 0 is the default target of device interrupts and timers in Linux. The monitor, the probe, and the setup containers run on the system vCPUs.
3. The other 8 vCPUs form the pools. The default layout is: app pool 2 vCPUs, PostgreSQL 3 vCPUs, load generator 3 vCPUs. The harness assigns the vCPU ids in id order after the system vCPUs: first the app pool, then PostgreSQL, then the load generator.
4. A vCPU that is more than 5 percent slower than the median of all 10 calibration results does not enter a pool.
5. If a vCPU fails, the load generator pool gives up vCPUs first, then the PostgreSQL pool. The app pool always keeps 2 vCPUs, and PostgreSQL keeps at least 2. If more than 2 vCPUs fail, the session stops. The harness prints the fallback: Docker Desktop with 8 vCPUs, the number of performance cores. The pilot writes the layout of the fallback in an amendment before anybody uses it.
6. For one core, the app vCPU alternates between the two vCPUs of the app pool from one repeat to the next. The report shows the spread by placement. It flags a framework when its spread by placement is larger than its repeat spread.
7. The harness runs the calibration on the pool vCPUs before and after every window. It rejects the window when either run differs by more than 5 percent from the session start. It repeats the calibration in the middle and at the end of the session as a drift check.
8. After each container start, the harness waits until the calibration is within 3 percent of the session start, for at most 10 minutes. The session stops if it does not recover. The minimum pause is a fixed 60 s.
9. The pilot may change the layout if a role limits a result. It writes the final layout in the amendment (section 2).

### 7. Verification of each window

The runner proves these facts for every window. It reads the counters from the monitor. The monitor and the load generator run in the VM and share its clock. The load generator writes `start_ns` and `end_ns` (Unix time in nanoseconds) of the measured window, after the warm-up. The runner selects the monitor lines inside this window.

1. `cpuset.cpus.effective`, `nproc`, and a 4-thread burn inside a container with the same cpuset. The burn must use 100 percent of N cores and not more.
2. The calibration before and after the window (section 6, item 7).
3. In saturation windows, the app uses at least 90 percent of its cpuset. The PostgreSQL cpuset and the load generator cpuset stay below 70 percent. In open-loop windows, only the 70 percent limits on PostgreSQL and the load generator apply, and the app stays at or below its cpuset.
4. The non-app share of busy time (user, system, irq, softirq) on the app vCPUs is below 5 percent. The source is `/proc/stat`.
5. No single PostgreSQL backend uses 100 percent of one vCPU.
6. Host noise: a sampler reads the host CPU outside the Docker VM each second. A window fails when the value stays above 10 percent for 3 seconds in a row.
7. Load gate before each window: the host CPU outside the Docker VM stays under 10 percent for 10 s. The runner waits for at most 15 minutes, then the repeat fails (section 15, item 4). The old gate of load1 4.5 is too loose for this study.
8. Memory: `memory.peak` exists in the VM kernel. If it does not exist, the harness uses a sampler at 100 ms as the fallback.

A saturation window that fails check 3 because of a pool wait or a lock wait is not discarded. The runner keeps it with the label `pool or I/O limited, not CPU bound`. It is not used for a CPU cost claim.

A result at 70 percent or more of a ceiling gets the label `limited by load generator or PostgreSQL`. The ceilings come from issue #83 (section 12).

### 8. Cross-unit contracts

These contracts bind the units of the foundation step (the load generator, the harness, and the dataset). The sections 9 to 12 refer to them.

#### 8.1 Directory layout

1. `scripts/perf/fw/` holds the new Python code. `scripts/perf/fw/__init__.py` is an empty file.
2. The harness unit owns `scripts/perf/fw/harness/` and `scripts/perf/fw/calib/`. The dataset unit owns `scripts/perf/fw/dataset/`.
3. Each Python directory is a package. Python uses the standard library only. The command `python3 -I -B -m unittest discover -s scripts/perf -p 'test_*.py'` finds the tests.
4. The load generator stays in `scripts/perf/loadgen/` and uses the Go standard library only.
5. Results go to `perf/baseline/frameworks/<cpu-slug>.json` and `perf/baseline/frameworks/<cpu-slug>.md`. They follow the baseline rules of ADR 0034 section 7 (section 14, item 18).

#### 8.2 Container names

1. The prefix of every container is `fwbench-`. The name of the network is `fwbench-net`.
2. A harness command that removes containers removes only names with this prefix.

#### 8.3 PostgreSQL of the benchmark

1. The image and the digest come from `internal/stackversions/stackversions.yaml` (key `postgres`: tag `18.6-trixie`).
2. The harness unit starts PostgreSQL with these flags:

```text
-c shared_preload_libraries=pg_stat_statements
-c pg_stat_statements.track=all
-c pg_stat_statements.track_utility=on
```

3. All other settings stay at the defaults of the image. The default `max_connections` of 100 fits the cap of 40 connections for each framework. The result file prints `fsync`, `synchronous_commit`, `wal_level`, and the checkpoint and autovacuum settings, so a reader sees them.
4. The dataset unit only connects. The monitor session uses a different role. The statement counts exclude that role.

#### 8.4 Cookie file

The dataset unit writes the file. The option `-cookie-file` of the load generator reads it.
1. The encoding is UTF-8. There is one session for each line. The line ends are LF.
2. Each line is the full value of a `Cookie` request header, for example `spinup_session=abc`.
3. Empty lines and lines that start with `#` are ignored.
4. The order is the user order. The load generator uses the lines in round-robin order.

#### 8.5 Expect file

The dataset unit writes the file. The option `-expect-file` of the load generator reads it.
1. There is one line for each cookie, in the same order as the cookie file.
2. Each line has this form: `<status> <body length in bytes> <CRC-32 IEEE of the body as 8 lowercase hex digits>`. One space separates the three fields.
3. Empty lines and lines that start with `#` are ignored.
4. The load generator compares the status, the length, and the CRC of every response with the line of the cookie that it sent. It counts a mismatch as an error. It does not decode the JSON.

#### 8.6 The dataset

1. The table `notes` has these columns: `id` bigint identity, `user_id` bigint, `title` text, `body` text, `created_at` timestamptz, and `updated_at` timestamptz. The index is on `(user_id, id)`.
2. The seed inserts 100 notes with a body of 200 characters for each of 100 users. This gives 10,000 rows. The timestamps are fixed, so the data is the same on every run.
3. The seed driver calls the sign-up and the sign-in of the framework for 100 users with the same password. The secret keys are fixed values that the measured container shares. The driver writes the cookie file and stops the container. The driver runs once for each framework, not in each repeat. The database template `bench_seed` holds the schema, the 100 users with their sessions, and the 10,000 notes. It restores in under 5 seconds.

#### 8.7 Setup tools

1. The seed driver and the conformance checker need Python 3 and `psql`. They reach the app and PostgreSQL only on `fwbench-net`, because no container publishes a port.
2. The image of PostgreSQL has `psql` but no Python. The image `python:3.12-slim` has Python but no `psql`. The runner (issue #86) therefore builds one local image `fwbench-tools:local` from a pinned Python image and the Debian package `postgresql-client`. The build needs the network once, before a session. The preflight checks that the image is in the local store, and a run never pulls.
3. The tools container runs on the system vCPUs, mounts `scripts/perf` read-only, and never runs during a measured window.
4. The pin of the Python image goes to `internal/stackversions/stackversions.yaml` with the runner change.

### 9. Workloads

The workloads share these rules: HTTP/1.1, keep-alive, 64 connections in saturation mode, no `Accept-Encoding` header, no proxy, no TLS.

#### 9.1 W1: health check (a floor measure)

1. Request: `GET /healthz` with no cookie.
2. The answer is 200 with a body of at most 64 bytes and no `Set-Cookie` header.
3. The handler runs no SQL statement. The conformance step proves this with `pg_stat_statements`: the delta of calls for the app role is 0 over 1,000 requests.
4. Every framework keeps its default production middleware stack for this route. The author may turn off request logging below the warn level, and nothing else. The appendix of the report lists the middleware that the route passes.
5. W1 measures the HTTP server plus the default middleware. Go `net/http` has the thinnest floor. The report never shows W1 beside W2 without a note that says so.

#### 9.2 W2: authenticated list (the main workload)

1. Request: `GET /api/notes?limit=50` with a `Cookie` header that holds a session of one of 100 seeded users. The load generator sends the 100 cookies in round-robin order.
2. The answer is 200 with `Content-Type: application/json`.
3. The body is a JSON object with the key `items`. The value holds exactly 50 objects. Other top-level keys are allowed (spinup also sends `total`). The size rule of item 7 limits them. They are the notes of the cookie owner, ordered by `id` ascending.
4. Each object has exactly five fields: `id` (integer), `title` (string), `body` (string of 200 characters), `created_at` and `updated_at` (strings).
5. The shape is neutral. It does not follow the spinup golden file. The spinup response is checked against the same shape. No framework adapts to a spinup wire format.
6. A timestamp may use any RFC 3339 form, with any number of fraction digits and any offset. The checker compares timestamps as instants. Key order and whitespace are free.
7. The body size stays within 10 percent of the reference body size. The reference is the length in the same line of the spinup expect file. The checker enforces this rule when it gets the option `--reference-expect`.
8. Without a cookie, the app answers 401.
9. The session store is a table in PostgreSQL. Each framework keeps its own first-party session authentication unchanged. The number of statements can differ.
10. A framework that runs more than 6 statements for each request fails conformance. A framework that writes on each request (a sliding session update) gets a label.
11. The plan of the list query must be an index scan on `(user_id, id)` with `LIMIT 50`. The runner stores the normalised SQL and the `EXPLAIN` output of each framework. It records the protocol (prepared or simple).
12. The checker measures statements, transactions, rows, and written WAL bytes for each request. The sources are `pg_stat_statements` (statements and rows), `pg_stat_database`, and `pg_stat_wal`. The runner prints these values beside every result.

#### 9.3 W3: sign-in (reported apart)

1. Request: `POST /api/auth/login` with the JSON body `{"email":"<user>","password":"<password>"}`. The password has 16 characters and is the same for every framework.
2. The answer is 200 with a `Set-Cookie` session header and a JSON body that holds the user id.
3. The auth rate limit is off (`AUTH_RATE_LIMIT=off` for spinup, ADR 0016).
4. Table 1 (equal parameters): argon2id with `m=65536` KiB, `t=3`, and `p=4`. These are the spinup defaults (`defaultParams` in `kit/auth/password.go`). Every framework uses them where its library can set them. A test asserts the parallelism that the library really used.
5. If a library supports only `p=1` (a libsodium backend), the row says so. The runner then adds a `p=1` row for spinup.
6. Table 2 (native defaults): each framework with its own default hash and cost (for example bcrypt with cost 12 for Rails).
7. Run (a): one keep-alive connection, sequential, 5 warm-up hashes, then 20 samples. The first-hash latency is recorded apart.
8. Run (b): 8 keep-alive connections, closed loop, 30 s. The result is sign-ins for each second at saturation.
9. The app container has a memory limit of 4 GiB in W3 only (`--memory=4g --memory-swap=4g`), because 8 hashes of 64 MiB need 512 MiB.
10. Every row names the library, the backend, the version, and the parallelism. Each result prints the CPU-seconds for each sign-in. The report notes that hash code has different arm64 support in each library.
11. W3 runs last, in its own container start, on a database that the runner restores afterward, because each sign-in adds a session row.
12. W3 compares hash implementations as much as frameworks. The report says so beside both tables.

#### 9.4 W4: create (stretch)

1. Request: `POST /api/notes` with the JSON body `{"title":"note","body":"<200 characters>"}` and a session cookie.
2. The answer is 201 with the created row as JSON in the W2 object shape.
3. The CSRF protection of the framework stays on when the framework turns it on for write routes. The load generator sends the needed token or header.
4. The runner restores the database before each repeat, because the table grows.
5. W4 runs only after W1 to W3 are stable. The commit fsync inside the Docker VM adds noise that is the same for every framework.

### 10. Fairness rules

1. Use one machine and one session for each result. Use the same Docker Desktop settings, PostgreSQL image, settings, schema, data, and load generator build for every framework.
2. Each framework runs alone on the app vCPUs and in its recommended production mode. The mode has these parts:
   - no debug mode, no code reload, and the production environment variable
   - eager loading, and cached routes and configuration
   - OPcache on with timestamp validation off, and YJIT on
   - release builds for Rust and Go, and a `mix release` for the BEAM
3. Use the same hot path: no proxy, no TLS, HTTP/1.1, no response compression, no tracing, and no telemetry. Request logging stays at the warn level or off. The default production middleware stack stays in place for every route. The appendix lists it.
4. The process model follows the vendor advice for the core count (section 19). The harness sets every count by hand and verifies it inside the container.
5. The connection budget is a tuning knob with one cap: each framework may use up to 40 PostgreSQL connections in total, at both core counts. The sweep chooses the number. The report prints the real number. A blocking runtime can then fill one core, and the report shows how well each runtime hides database waits. A row that does not reach 90 percent of its cpuset keeps the label `pool or I/O limited` and is not ranked on CPU cost.
6. Two data paths. The headline row of each framework uses its normal data path: the ORM where the framework has one (ActiveRecord, Eloquent, the Django ORM, Ecto, Lucid, SeaORM, or Pop). Spinup uses `sqlc` and `pgx`, which is its normal path, and the row says so. Each Tier 1 framework also gets a labelled raw SQL row on its own database driver with the same query. For Tier 2 the raw SQL row is optional. The Go control is a raw SQL row by design.
7. First-party session authentication that stores the session in PostgreSQL stays unchanged. The benchmark adds no cache. Caches that ship with a framework stay on. A framework that offers only signed cookie sessions gets a database session table in its usual way, or its row is labelled as a different session model.
8. Serializer layers (Jbuilder, API Resources, DRF) are not allowed, unless every framework in the table has an equal layer. Each framework uses its plain way: `render json`, `JsonResponse`, or `Jason`.
9. The password hash follows the two tables of section 9.3. The hash never enters W1 or W2, because the sessions exist before the measured start. A framework that overrides its default hash runs a non-default configuration, and Table 2 shows the default.
10. Equal tuning effort: the same sweep budget, the same time box, and the same winner rule for every framework, including spinup (section 16). A hand-written part (the session layer of Loco, the whole app of corten, a Node cluster wrapper) is labelled in the table.
11. The same memory limit for every app container: 2 GiB with no swap. W3 uses 4 GiB. Each runtime gets its recommended memory settings in the sweep. Examples are the Node heap size, `MALLOC_ARENA_MAX`, jemalloc, `memory_limit`, the BEAM allocator flags, and `GOGC` and `GOMEMLIMIT` for the Go rows. The report prints them beside the memory numbers.
12. The same warm-up rule for all (section 14, item 10). The report shows the time to steady state, because a slow start is a real cost.
13. A support role must not limit a result without a label (section 7 and section 12).
14. The omissions are stated. ASP.NET Core and Spring Boot are pending candidates (section 18). The report says that this limits any claim about the field.
15. The Go control does not claim the cost of the kit unless a profile supports the claim.

### 11. Metrics

| Metric | Definition |
| --- | --- |
| Throughput at saturation | Closed loop, 64 keep-alive connections, a window of 30 s after the warm-up, for W1 and W2. The report shows the median of 5 repeats with the minimum and the maximum. |
| App CPU for each request | The delta of `usage_usec` in the app `cpu.stat`, divided by the request count of the window. The report prints the PostgreSQL CPU and the load generator CPU for each request beside it. This is the cost metric and it needs no CPU bound proof. |
| Statements for each request | The delta of `calls` in `pg_stat_statements` for the app role and the run database, divided by the request count. `track_utility` is on, so BEGIN and COMMIT show. `pg_stat_statements_reset` runs before the window. |
| Transactions, rows, and WAL | Transactions for each request (`pg_stat_database` after a pause of 1.5 s), rows for each request, and WAL bytes for each request (`pg_stat_wal`). A framework that writes on each request gets a label. |
| Open-loop latency | p50, p90, p99, p99.9 (only with 10,000 samples or more), and the error count, for W2 and W1, at the rates of section 13. The report shows the median of the repeats and the percentiles of the merged histogram. The uncorrected service time is stored and is not in the main table. |
| Sustainable rate | The highest step of the sustainable-rate sweep (section 14, item 11), in steps of 10 percent of the frozen own saturation, where p99 stays under 100 ms and the errors stay at zero. It comes from one run and the table says so. The limit of 100 ms is written beside it. |
| Scaling efficiency | The saturation at 2 cores divided by the saturation at 1 core, and the req/s for each core. |
| Sign-in | The latency of one hash (W3 run a) and the sign-ins for each second at 8 connections (W3 run b). The library, the backend, the version, the parameters, and the CPU-seconds for each sign-in sit beside the number. |
| Memory | Anon (`memory.stat` anon plus shmem) and `memory.current`. Both are read at idle (2 s after the first healthy answer, after a drop of the VM page cache) and after the warm-up. The report also shows the peak (`memory.peak`, or the maximum of the 100 ms sampler) and the image size. |
| Start time | Measured inside the VM on one clock. The start is `StartedAt` from `docker inspect`. The end is the first 200 from `/healthz`, polled every 2 ms with a new connection by a probe container on the system vCPUs. The probe calls the app by its network name. 20 samples after 1 warm-up, with the migrations already applied. |
| Time to steady state | The first window of 5 s of closed-loop W2 load that reaches 90 percent of the final saturation. |
| Resource use | The CPU of the app, of PostgreSQL (and its maximum backend), and of the load generator during every window, the non-app share, the maximum in flight, the dial counts, and the response framing. |
| Run status | The errors, the mismatches, the load gate state, the calibration spread before and after each window, the vCPU placement, the label, and the number of repeats. |

The closed-loop latency of the saturation windows is informational. It suffers from coordinated omission. The report says so beside every closed-loop latency number.

### 12. Load generator and ceilings

The unit of issue #81 extends `scripts/perf/loadgen` and keeps the Go standard library only. Today the flags are `-url`, `-c`, `-n`, `-d`, `-warmup`, `-cookie`, `-expect`, `-timeout`, `-header`, and `-expect-body`.

1. Build: a static binary with `GOOS=linux GOARCH=arm64 CGO_ENABLED=0`. It runs in a container on the load generator pool.
2. A fixed-size histogram (HdrHistogram style, written in the repository) replaces the latency slice. `httptrace` leaves the hot path. The tool sets `GOGC` and a memory limit for itself. It writes the histogram to its output, so the runner can merge the histograms of the repeats.
3. `-rate R` starts the open-loop mode (section 13).
4. `-cookie-file` reads the cookie file of section 8.4. `-expect-file` reads the expect file of section 8.5.
5. A wrapped dialer counts dials, redials after a server close, and connection reuse. The tool records the response framing (content-length or chunked). The window fails when the dials exceed the connections by more than 5 (section 13, item 12 defines the connections in open-loop mode). The window also fails when server-closed connections exceed 0.5 percent of the requests. Smaller counts are printed and labelled.
6. The old flags, the JSON fields, and the exit codes do not change. The unit adds new fields only. A golden test of the JSON keys guards this.
7. Saturation mode stays the closed loop with `-c 64`.
8. Validation: a stub server stalls for 1 s every 1,000 requests. In open-loop mode, the tool must give a p99.9 of about 1 s. The uncorrected view must give a low p99.9. The dispatcher must hold 60,000 req/s against a fast stub with low jitter. This is at least 50 percent of the highest expected W1 saturation. W1 rate B never exceeds the rate that the tool held in this test. If it would, the runner caps the rate and labels the row `rate capped by load generator`.
9. Cross-check: for at least one framework of each runtime family (Go, Ruby, PHP, Python, BEAM, Node), a saturation run agrees within 5 percent with wrk2 built for linux/arm64. If the difference is larger, the report labels the load generator numbers of that family `cross-check failed`. The report publishes the differences. The first cross-check uses spinup. Source of the wrk2 method: https://github.com/giltene/wrk2.

Ceilings (issue #83):
1. Run the load generator against a static server twice. The W1 ceiling uses a body of at most 64 bytes. The W2 ceiling uses a body of the W2 size (about 16.4 kB, the length of the spinup W2 body in its expect file). Use a plain Go server and an Nginx container as two peers. Measure the ceiling in saturation mode and the highest open-loop rate with a low jitter.
2. Run `pgbench` with a custom script of the two W2 queries (the session lookup and the list of 50 rows) at 40 clients on the PostgreSQL vCPUs. Record the transaction rate and the CPU use.
3. Write both ceilings as W1 and W2 req/s in the result file and the report, for T1 and T2. Write the body size beside each ceiling.
4. The labelling rule of section 7 uses these ceilings.

### 13. Open-loop method and rates

1. The dispatcher schedules request `i` at `start + i/R` on an absolute monotonic clock. On each wake it sends all due requests.
2. The latency of a request is the completion time minus the scheduled time (the method of wrk2).
3. The pool of workers starts at 64 and grows to 512. The tool prints the maximum in flight.
4. The tool reports the uncorrected service time, the achieved rate, the sample count, the inter-send jitter, and the overload flag. It sets the flag when the backlog exceeds 5 s of the rate. It also sets the flag when the pool stays at its cap for 1 s while requests wait. The run stops when the flag is set.
5. The tool prints p99.9 only when the window has 10,000 samples or more. It prints the maximum only as an observation.
6. The runner merges the histograms of the repeats. It reports the percentiles of the merged histogram beside the median of the repeats.
7. Window length: an open-loop window lasts `max(30 s, 30,000 / rate)` and at most 120 s. At a rate of 83 req/s or less, a window of 120 s has fewer than 10,000 samples, so the report shows no p99.9.
8. Rates:
   - Rate A is one frozen common rate for W2 and each core count. It is 50 percent of the lowest pilot saturation of spinup and the Tier 1 frameworks that passed conformance, rounded down to 50 req/s. The amendment of the pilot writes the two values.
   - Rate B is 50 percent of the own saturation of the framework.
   - Rate C is 80 percent of the own saturation of the framework. It is required.
9. Frozen rates: the own saturation is the median saturation of the 5 repeats of a rate-setting round. The round runs the saturation windows only, for each framework, each core count, and each workload (W1 and W2). The runner computes B and C once from these medians and writes them to the result file. All 5 measured repeats use these frozen rates.
10. A framework below rate A is reported with no open-loop row at A. Rate A does not change for it.
11. W1 runs open loop at rate B only. There is no W1 rate A.
12. Connections in open-loop mode: the number of connections is the maximum pool size that the tool reached. The dial rule of section 12 counts only redials after a server close and dials above that maximum.

### 14. Run protocol

1. Preflight, once for each session. Record `docker info` (CPUs, memory, server version), the VM manager, the macOS version, the power source, and the thermal state. Require the power adapter, Low Power Mode off, and `caffeinate -dimsu` for the whole session. The manual steps (Spotlight off for the build and data directories, Time Machine off, automatic updates off, and `powermetrics` with sudo as an optional prerequisite) go into `docs/contributing` (issue #82).
2. Stop all other containers. Close other applications.
3. Calibrate and assign the roles (section 6). Record the calibration, the layout, and the vCPU count of Docker Desktop.
4. Build once and run offline. Build every image with pinned base image digests and committed lockfiles. Record the versions and the image digests. Pull nothing during a run.
5. Load gate (section 7, item 7).
6. Once for each framework, before the first repeat: run the setup container of the framework with the seed driver (section 8.6). Stop it. The driver makes the template `bench_seed`.
7. Restore the database for each repeat: `CREATE DATABASE run_db TEMPLATE bench_seed STRATEGY file_copy`. Then run `pg_prewarm` on `notes`, its indexes, the sessions table, and the users table. Then run `CHECKPOINT`. Then wait until PostgreSQL is idle.
8. Run `sync` and drop the page cache of the VM from a privileged helper. Start the measured container as a fresh start. The probe records the start time. The monitor records idle memory 2 s after the first 200.
9. Conformance, on the fresh measured container (section 9). Each of the 100 cookies returns 200 and matches the contract. W2 without a cookie answers 401. W1 runs 0 statements. W3 signs in. Statements for each request are at most 6. The `EXPLAIN` shows the index scan. The checker records the body length and the CRC-32 of each cookie in the expect file. A failed conformance stops the run. The runner never records a zero.
10. Warm-up: closed loop on W2 at 64 connections for 60 s. Then compare two windows of 10 s. If the rate differs by more than 5 percent, continue in steps of 30 s up to 180 s. If the rate still differs after 180 s, label the row `warm-up not settled`. Record the warm-up time and the memory after the warm-up.
11. Window order in one container start: W1 saturation (30 s), W2 saturation (30 s), W2 open loop at rates A, B, and C, then W1 open loop at rate B. Pause 30 s between windows. The rate-setting round (section 13, item 9) runs before the 5 measured repeats.
    The sustainable-rate sweep runs once after the repeats, in one container start. It runs W2 open-loop windows of 30 s at 10, 20, 30, and so on up to 120 percent of the frozen own saturation. It stops at the first step where p99 is 100 ms or more or an error occurs. The table shows this value as `one run`.
12. Before and after every window, run the calibration (section 6, item 7). The runner takes all counters from the monitor.
13. W3 runs last (section 9.3). W3 has 5 repeats for run (b) and one series of 20 samples for run (a).
14. Scaling check: if the saturation at 2 cores is below 1.5 times the saturation at 1 core, the runner flags the row. The report explains the cause (PostgreSQL CPU, pool size, non-app share) before the row is public.
15. Cool-down: section 6, item 8.
16. Record these items:
    - The result JSON for each window (the load generator JSON plus the monitor counters).
    - The app log tail.
    - The calibration numbers and the placement.
    - The normalised SQL and the `EXPLAIN`.
    - The statements for each request.
    - The git commit of the harness.
17. The runner never leaves a container behind, also after an error. A failed gate or a failed noise check marks the window in the result file.
18. The runner refuses to write a baseline in these cases (ADR 0034 section 7): a dirty tree, a run with a failed gate, or a run with a window that failed a noise check. The result file drops the host name and the repository path.

### 15. Run order, repeats, and labels

1. Every row of the headline table has 5 repeats, in Tier 1 and in Tier 2. A row with fewer repeats is labelled `preliminary`.
2. Each repeat is a new container start and a new database. For one core, the app vCPU alternates in the app pool between repeats.
3. The report shows the median, the minimum, and the maximum of the repeats. It flags a coefficient of variation above 5 percent. If the flag stays after 5 repeats, the report says so.
4. Do not drop a repeat for being slow. A failed check has the result in this table:

   | Check | Result of a failure |
   | --- | --- |
   | Calibration, load gate, host noise, vCPU placement | Drop the repeat and run it again. At most 3 re-runs for each repeat, then the session stops. |
   | Conformance | Stop the framework. Fix the app and start again. |
   | Memory failure: the container hits the 2 GiB limit, or `memory.peak` and the sampler are missing | Drop the repeat and run it again, at most 3 times. Then label the row `memory limit`. |
   | App below 90 percent of its cpuset in a saturation window | Keep the window. Label it `pool or I/O limited`. |
   | Non-app share of 5 percent or more | Keep the window. Label it `non-app share`. |
   | One PostgreSQL backend at 100 percent of a vCPU | Keep the window. Label it `PostgreSQL backend limit`. |
   | Load generator or PostgreSQL at 70 percent or more | Keep the window. Label it `limited by load generator or PostgreSQL`. |
   | Dial limit | Drop the window and run it again, at most 3 times, then label the row `dial limit`. |
   | Overload flag | Drop the window and run it again, at most 3 times, then label the row `overload`. |
5. Run in rounds. Every framework and every core count appears once in each round, in a random order. The seed is the first 8 hex digits of the harness commit. It goes to the result file.
6. A second session runs on another day, after a restart of Docker Desktop. It covers spinup and Django (W1 and W2, saturation and open loop, 5 repeats). The report shows the difference of each metric between the sessions. It flags each difference that is larger than the repeat spread (issue #102).
7. Labels: `CPU bound`, `pool or I/O limited`, `limited by load generator or PostgreSQL`, `custom topology`, `preliminary`, `memory limit`, `non-app share`, `PostgreSQL backend limit`, `dial limit`, `overload`, `writes on each request`, `warm-up not settled`, `rate capped by load generator`, and `cross-check failed`. A row can have more than one label. A row that passed check 3 of section 7 gets the label `CPU bound`.

### 16. Tuning sweep

1. Every framework gets the same budget: 6 sweep points for each core count, one run for each point.
2. Every framework gets the same time box: 2 hours of sweep work after the app passes conformance. Spinup uses the same budget and the same time box.
3. The sweep covers the concurrency knobs of the framework and its connection count up to 40 (section 19). The recommended memory settings are part of the sweep.
4. The score of a point is its sustainable rate (section 11), found with the step rule of section 14, item 11 and the saturation of that point. The winner is the point with the highest open-loop rate where p99 stays under 100 ms and the errors stay at zero. The closed-loop p99 is not used.
5. The main session repeats the winner check at its start. The check passes when the winner score is within 5 percent of the sweep score. If it fails, the next best point is checked. A tie goes to the point with the lower connection count.
6. The report publishes all sweep tables.
7. The pilot runs the sweeps and writes the winners in the amendment (section 2).

### 17. Spinup rows: caches and GC settings

The checks below read the repository at the commit `f03d03b7`.

Caches:
1. The kit keeps a decode cache for the session in `kit/auth/session_codec.go`. It caches the decoded session by the bytes of the payload. The limits are `sessionCacheMaxEntries = 4096` and `sessionCacheMaxBytes = 1024`. A payload of more than 1,024 bytes is never cached. A session with a value type other than integer, string, boolean, or float is not cached.
2. Pull request #61 added this cache. Its description says that a decode takes 357 ns and 2 allocations with the cache, against 29.9 us and 190 allocations without it. So the "session cache of PR #61" and the "decode cache" are one cache. There is no second session cache in the kit.
3. The cache does not remove the database work. Each request still reads the session row. The session store reads the session user in the same query as the session (a comment in `kit/auth/auth.go`).
4. The other frameworks of the study decode their session on each request. The report states that the cache is a kit feature and that other frameworks may have no equal.

GC and memory settings:
1. Pull request #62 sets `NODE_OPTIONS=--max-semi-space-size=16` in `deploy/Dockerfile.web`. That setting belongs to the Node web server. ADR 0041 removed that server. The file `deploy/Dockerfile.web` no longer exists in the web pack, so the setting is not active in this study. A search of `internal/templates/packs` finds no `max-semi-space`.
2. The Go API sets no GC option. The search finds no `GOGC`, `SetGCPercent`, or `SetMemoryLimit` in the kit or in the API templates. The runtime uses the Go defaults.
3. The harness sets `GOMAXPROCS` to 1 or 2. It sets `GOGC` and `GOMEMLIMIT` only as sweep knobs, the same for spinup, the Go control, and Buffalo. The result file records the environment of the container and the Go version.
4. Issue #87 names "the GC settings of PR #62". The line needs this correction: no GC setting of that pull request applies to the API.

Rows:
1. The headline row of spinup runs with the cache on (the normal path). The seed has 100 users, so the cache hit rate is 100 percent by design. The headline table also shows the cache-off row. The environment is `SPINUP_ENV=production`, `LOG_LEVEL=warn`, and `AUTH_RATE_LIMIT=off`. The pool size comes from `DATABASE_MAX_CONNS`. The kit default is 20.
2. The harness adds a labelled row with the cache off. The kit has no switch for this. The harness builds a variant from a patched copy of `kit/auth/session_codec.go` where `sessionCacheMaxBytes` is 0. Every payload is then longer than the limit, so `Decode` skips the cache. The unit checks this effect before it uses the variant. This ADR and issue #87 change no kit file.
3. The cache-on and cache-off rows exist for W2 at 1 and 2 cores.
4. Issue #87 also takes a profile of the 1-core W2 run. It lists the top 5 costs, including the share of session decode. The share of the cost in the kit is a claim only when the profile supports it.

### 18. Frameworks

#### 18.1 Join rule

A framework joins the study only with a version check and a source URL for each fact. A fact that nobody checked is marked `to verify in the app issue`. The app issue closes the mark before the pilot. No row is published with an open mark.

#### 18.2 Version check of 2026-11-28

The author of this ADR checked each version with the registry or the release page on 2026-11-28. A line marked `to verify` differs from the research or has no checked source.

Tier 1:

| Framework | Version | Source | Check |
| --- | --- | --- | --- |
| Ruby on Rails | 8.1.4.1 (security release of 2026-11-04) | https://rubyonrails.org/category/releases | Confirmed. Ruby 3.4.13 and Ruby 4.0.10 are both dated 2026-11-18 (https://www.ruby-lang.org/en/downloads/releases/). Rails 8.1 on Ruby 4.0 is not verified, so pin Ruby 3.4.13. The minimum Ruby 3.2 is to verify in issue #88. |
| Laravel with Octane | laravel/framework v13.44.1 (2026-11-24) and laravel/octane v2.26.0 (GitHub release of 2026-11-24) | https://github.com/laravel/framework/releases | Confirmed on GitHub and Packagist. Packagist dates Octane 2026-11-18, and GitHub dates the release 2026-11-24. PHP 8.3 to 8.5 is confirmed (https://laravel.com/docs/13.x/releases). |
| Django | 6.1.3 on PyPI (uploaded 2026-11-03) | https://pypi.org/pypi/Django/json | The research said 6.1.4. The PyPI JSON shows 6.1.3. To verify in issue #90. Python 3.12 or newer is confirmed (`requires_python`). |
| Phoenix | 1.8.17 (Hex, 2026-11-20) | https://hex.pm/api/packages/phoenix | Confirmed. The release guide uses Elixir 1.20.3 and OTP 29.0.3 (https://phoenix.hexdocs.pm/releases.html). Bandit as the default server is to verify in issue #91. |

Tier 2:

| Framework | Version | Source | Check |
| --- | --- | --- | --- |
| Go control (hand-written) | The Go toolchain of the session | the toolchain table of `CLAUDE.md` | No framework version. The result file records the Go version, the `pgx` version, and the `x/crypto` version. To verify in issue #92. |
| AdonisJS | @adonisjs/core 7.7.1 (2026-11-27) | https://github.com/adonisjs/core/releases | Confirmed. Node 24 or newer is confirmed (`engines`). The claim that the docs give no cluster recipe is to verify in issue #93. |
| Loco | loco-rs 1.3.1 (2026-11-06) | https://github.com/loco-rs/loco/releases/tag/v1.3.1 | Confirmed on crates.io and GitHub. The workspace `Cargo.toml` shows Rust 1.94, axum 0.8.1, and SeaORM 2.0 (https://raw.githubusercontent.com/loco-rs/loco/master/Cargo.toml). The production settings are to verify in issue #94. |
| Next.js | next 16.4.6 (2026-11-09) | https://registry.npmjs.org/next | Confirmed. Node 20.9 or newer is confirmed (`engines`). The self-hosting page confirms the shared `NEXT_SERVER_ACTIONS_ENCRYPTION_KEY` for many instances (https://nextjs.org/docs/app/guides/self-hosting). |
| Buffalo | v1.1.4 (2026-03-20) | https://api.github.com/repos/gobuffalo/buffalo/releases?per_page=5 | Confirmed. The `go` directive is 1.25.0 on the tag v1.1.4 and on main (https://raw.githubusercontent.com/gobuffalo/buffalo/main/go.mod). The plugin names and the generator flags are to verify in issue #96. |
| corten | 0.3.0 (2026-11-26) | https://github.com/corten-run/corten/releases/tag/v0.3.0 | Confirmed. The workspace `Cargo.toml` shows `rust-version = "1.89"` (https://github.com/corten-run/corten/blob/main/Cargo.toml). The thread setting is to verify in issue #97. |

Pending candidates: ASP.NET Core and Spring Boot. Issue #98 researches them. Each candidate gets a framework issue or a written reason to stay out. The result goes into an amendment of this ADR and into the limits section of the report.

#### 18.3 Production server and image

| Framework | Production server | Image |
| --- | --- | --- |
| Rails | Puma directly. No Thruster. | `ruby:3.4-slim` |
| Laravel | Octane with FrankenPHP | `dunglas/frankenphp:1-php8.5-trixie` (the research could not confirm arm64, the check confirms it) |
| Django | Gunicorn with the `gthread` worker | `python:3.13-slim-bookworm` |
| Phoenix | Bandit in a `mix release` | Builder `hexpm/elixir:1.20.3-erlang-29.0.5-debian-trixie-20260824-slim`, runner `debian:trixie-slim` |
| Go control | `net/http` | the Go toolchain image and a plain runtime image (to verify in issue #92) |
| AdonisJS | `node bin/server.js` | `node:24-slim` |
| Loco | the axum binary | `rust:1.94-bookworm` to build, `debian:bookworm-slim` or distroless to run |
| Next.js | `node server.js` of the standalone output | `node:24-bookworm-slim` |
| Buffalo | the Buffalo binary | `golang:1.25-alpine` to build, a plain runtime image |
| corten | the corten binary | `rust:1-trixie` to build, `debian:trixie-slim` to run |

The Docker Hub API on 2026-11-28 confirmed linux/arm64 for every image named above, except `debian:bookworm-slim`, the distroless image, and the plain runtime images of the Go rows. The app issues verify those.

### 19. Worker rules for 1 and 2 cores

The harness sets these values by hand. The sweep (section 16) may change a knob inside the stated range. The app issues keep the sources.

| Framework | 1 core | 2 cores | Source of the rule |
| --- | --- | --- | --- |
| Rails | `WEB_CONCURRENCY=1`, threads 3, 5, and 16 in the sweep, pool equal to the threads, YJIT on | `WEB_CONCURRENCY=2`, same threads and pool rule | https://raw.githubusercontent.com/rails/rails/main/railties/lib/rails/generators/rails/app/templates/config/puma.rb.tt (it confirms the default of 3 threads and the `WEB_CONCURRENCY` variable, the rule of one worker for each core is to verify in issue #88) |
| Laravel | `octane:start --server=frankenphp --workers=1 --max-requests=500`, sweep 1, 2, 4, and 8 workers | `--workers=2`, sweep 2, 4, 8 | https://laravel.com/docs/master/octane (confirms one worker for each core by default and 500 requests by default) |
| Django | `--workers 1 --worker-class gthread`, threads 4, 8, and 16 in the sweep, `--keep-alive 75` | `--workers 2`, same threads | https://docs.djangoproject.com/en/dev/howto/deployment/wsgi/gunicorn/ (the page answers, the claim that Gunicorn ignores cgroup limits is to verify in issue #90) |
| Phoenix | `ELIXIR_ERL_OPTIONS="+S 1:1 +A 8"` and the check of `:erlang.system_info(:schedulers_online)` | `+S 2:2 +A 8` | https://www.erlang.org/doc/apps/erts/erl_cmd.html (confirms `+S` and `+A`, `+sbwt` defaults to medium, so test `+sbwt none`) |
| Go control | `GOMAXPROCS=1` | `GOMAXPROCS=2` | https://go.dev/blog/container-aware-gomaxprocs |
| AdonisJS | one process | the cluster module with the scheduling policy `none`, or two processes with `SO_REUSEPORT` (custom topology) | https://docs.adonisjs.com/guides/getting-started/deployment |
| Loco | `TOKIO_WORKER_THREADS=1` | `TOKIO_WORKER_THREADS=2` | to verify in issue #94 |
| Next.js | one process | two `server.js` processes with the cluster module (policy `none`) or `SO_REUSEPORT`, no round-robin proxy (custom topology) | https://nextjs.org/docs/app/api-reference/config/next-config-js/output |
| Buffalo | `GOMAXPROCS=1` | `GOMAXPROCS=2` | to verify in issue #96 |
| corten | `TOKIO_WORKER_THREADS=1` | `TOKIO_WORKER_THREADS=2` | https://docs.rs/tokio/latest/tokio/runtime/struct.Builder.html#method.worker_threads (the Corten guide gives no worker advice. Checked in issue #97) |
| Spinup | `GOMAXPROCS=1` | `GOMAXPROCS=2` | ADR 0042 section 4 |

Notes for the app issues:
- Phoenix: the argon2 hash runs on dirty CPU schedulers, and `+S` may not limit them (issue #91). The result file records the scheduler count.
- Laravel: the `--max-requests` restart causes small spikes. The sweep adds one labelled run with a high value.
- Node frameworks: the sweep covers the pool size, `--max-old-space-size`, and `UV_THREADPOOL_SIZE`.
- Rails: run Puma directly, with no Thruster, and say so in the report. Warm up for at least 60 s because of YJIT. W3 keeps bcrypt cost 12 in Table 2 and adds an argon2 row for Table 1.
- Buffalo: the gorilla cookie store keeps the whole session in the cookie. The app adds a database session lookup, or the row is labelled as a cookie session.
- Loco: the session layer is custom. The report lists the hand-written parts and the reason.
- corten: the app is hand-written, and the report says it is not like for like. The row measures Rust, tokio, and `sqlx` more than a framework.

#### 18.4 Excluded

| Candidate | Reason |
| --- | --- |
| PocketBase | It uses embedded SQLite. It cannot test the same PostgreSQL path. Version: https://github.com/pocketbase/pocketbase/releases/tag/v0.40.6 (the tag exists, 2026-10-23). |
| Encore | Nobody verified its release, its PostgreSQL model, or its session authentication. Add it later if someone does. |
| Gin, Echo, Fiber, chi | These are routers or libraries. They have no generator, no session authentication, and no migrations. The Go control covers the raw Go floor. |
| TechEmpower numbers as data | The repository is archived (the API reports `archived` true, last push 2026-03-24). Hardware, database, and tuning differ from this test. Use them only as context, with the URL: https://github.com/TechEmpower/FrameworkBenchmarks. |
| Laravel Breeze and Jetstream | The Laravel release notes say they are no longer updated (https://laravel.com/docs/master/releases). Use the plain skeleton with one hand-written login controller. |

### 20. Community review

1. Before any number is public, the owner publishes the apps and the configuration sheets in the public repository of section 3. The sheets hold the Dockerfile, the environment, the worker counts, the pool sizes, and the hand-written parts.
2. The owner asks each framework community for a review in its usual place: a forum thread, a discussion, or an issue. The post holds only the public repository and the method. It holds no private data.
3. The review period ends after 14 days or when a maintainer answers, whichever comes first.
4. Every misconfiguration that a reviewer shows leads to a fix and a re-run of the affected framework. A re-run in a later session gets a session label in the table. Spinup and the calibration run again in that session, and the report shows the difference of sessions (section 15, item 6). The report appendix records each answer, each change, and each declined change with its reason.
5. No framework row is public before its review period ended. The review step is a required issue (#100).
6. Before publication, the report checks each configuration value against the official documentation and the review answers (issue #103). The owner reviews the report before it is public.

### 21. Reporting

1. Each session writes `perf/baseline/frameworks/<cpu-slug>.json` and `<cpu-slug>.md`. They name these items:
   - The commit of the harness and the machine.
   - The Docker Desktop settings, the vCPU layout, and the calibration.
   - The version of each framework with its source URL.
   - The frozen rates and the seed of the run order.
2. The Markdown report has these parts:
   1. The headline table for W2. Its columns are:
      - framework and data path (idiomatic or raw SQL)
      - 1 core req/s, 2 core req/s, and scaling efficiency
      - app CPU for each request
      - sustainable rate (p99 under 100 ms), and p99 at rates A and B
      - idle and warm memory, and start time
      - statements for each request and writes for each request
      - repeats and label
   2. The same table for W1, marked as a floor measure.
   3. The two sign-in tables with the hash library, the backend, and the parameters.
   4. The open-loop latency tables with p50, p99, and p99.9 at rates A, B, and C, with the sample counts.
   5. The tuning sweep tables.
   6. The spinup rows with the cache on and off, with the hit rate of 100 percent stated.
   7. The ceiling measurements.
   8. A configuration appendix with the middleware list, the Dockerfiles, the environment, the review links, and the check of each value against the official documentation.
   9. The limits section (section 22).
   10. The minimum, the median, and the maximum of the repeats, the spread by vCPU placement, the difference between sessions, and a flag for each window that failed a noise check.
3. A short docs page holds the headline table (with the cache-on and cache-off rows of spinup), the commit of the numbers, the limits, and a link to the report. It has one bar chart for W2 at 1 and 2 cores and one latency chart at rate A. It passes `make doctest`, `TestDocsLint`, and `TestDocsFacts`.
4. Every number in the docs names its commit (ADR 0034 section 7).
5. The Make targets `make perf-fw` (full session) and `make perf-fw-quick` (one repeat, short windows, for tests) come from issue #86. The main loop adds them.

### 22. Limits of the test

The report states these limits:
1. One laptop. A Linux VM on Apple silicon. One workload family.
2. A network inside the VM. Network stack work lands on other vCPUs than the app vCPUs.
3. macOS chooses the vCPU placement. The calibration and the rotation reduce the effect, and they do not remove it.
4. The M1 Max clock speed depends on the number of active cores. The scaling efficiency mixes the number of cores and the clock. There is no sustained-frequency data without `powermetrics`.
5. The load generator is the spinup tool. The cross-check with wrk2 limits its bias.
6. ASP.NET Core and Spring Boot may be missing. Any claim about the field is limited.
7. Some rows use hand-written parts or custom topologies. The labels say which.
8. The result ranks cost on this setup. It is not a ranking of the frameworks in general.

## Not done, with reasons

| Item | Reason |
| --- | --- |
| A ranking of frameworks in general | One setup and one workload family cannot support it. |
| Proxy, TLS, HTTP/2, multi-host, and cloud numbers | The study isolates the app on one host. A later study can add them. |
| A change of the spinup kit | Optimization work comes after the numbers, as separate issues. The cache-off row uses a patched copy. |
| A PHP-FPM with Nginx row | It is a later variant. It is the most common Laravel deployment, and it needs a proxy. |
| A variant with Thruster or a proxy | Section 5 forbids a proxy in this study. |
| `--cpus` as the limit | It is a time quota over all vCPUs. Runtimes that read the host CPU count are throttled in a way that the test cannot control. |
| A hash with the same speed in all frameworks | The libraries differ. The two tables of W3 show both the same parameters and the native defaults. |
| The W4 create workload in the first run | It is a stretch goal. It runs only when W1 to W3 are stable. |
| ASP.NET Core and Spring Boot rows | Issue #98 researches them first. |
| TechEmpower and corten README numbers as data | They come from other hardware and workloads. |
| A framework run | The runner (#86) and the pilot (#99) come first. |

## Consequences

- The harness and the load generator can be built and tested before any framework app exists. The first step (issue #84) already proves the method for spinup alone.
- The study costs a large amount of work. The effort estimates of the ten app issues add up to about 56 hours (#88 to #97), before the sweeps, the review, and the sessions. A full session runs overnight.
- The review period of 14 days sets the earliest date of publication.
- The framework apps live outside this repository (section 3). The harness needs only their images and their configuration sheets.
- The first report may state that spinup is near a ceiling of the load generator or of PostgreSQL. The label `limited by load generator or PostgreSQL` shows this.
- A cache-off row shows how much of the spinup result comes from the session decode cache. It may lower the headline claims about spinup.
- The main loop adds the ADR 0042 line to `CLAUDE.md`, a shared file.
- The Make targets `perf-fw` and `perf-fw-quick` are in the `Makefile`, a shared file. The main loop adds them.

## Unit file sets

| Issue | Unit | File set |
| --- | --- | --- |
| #80 | `adr` | `docs/adr/0042-framework-comparison.md` |
| #81 | `loadgen` | `scripts/perf/loadgen/` |
| #82 | `harness` | `scripts/perf/fw/harness/`, `scripts/perf/fw/calib/`, and the page under `docs/contributing` |
| #85 | `dataset` | `scripts/perf/fw/dataset/` |
| #83, #86 to #103 | later steps | Defined by their issues. The approval of this ADR lets them start. |

## Amendment A: native Linux hosts (Proposed)

Status: Proposed. The owner must accept this amendment.
Until the owner accepts it, section 5 rule 5 and every other rule for arm64 stay in force. They apply to every headline run.

### A.1 Context

The runner (issue #86) needs a second host for development checks. This host is a small Debian 13 amd64 machine with 4 hardware threads (2 cores, SMT on). It runs Docker Engine with no VM.
The sections above name Docker Desktop on an Apple M1 Max and linux/arm64 only.

### A.2 Proposed rules

1. Every image and every binary has the architecture of the Docker engine (amd64 or arm64). The preflight reads it from `docker info`. A session stops when one image or binary has another architecture.
2. A native Linux host with Docker Engine can run the runner. The host kernel is the measured kernel.
3. A smoke run is never a headline run. It uses `--smoke`, at least 4 vCPUs, and a calibration tolerance of 15 percent. Its result file and report say `smoke`. The baseline command refuses it. Nobody compares its numbers with another run.
4. A headline run on Linux needs the governor `performance` and roles on whole physical cores. The preflight checks the governor.
5. A result file never mixes rows of two architectures in one table.

### A.3 What this amendment does not change

- The Mac headline profile (Apple M1 Max, Docker Desktop, 10 vCPUs) keeps all rules of this ADR.
- The workloads, the fairness rules, and the metrics stay the same.
- The 5 percent calibration tolerance stays the rule for a headline run.

### A.4 Open question

A headline run on Linux needs a host with at least 8 logical CPUs and a layout on whole physical cores. The owner decides the reference host for such a run in a later amendment.

## Amendment B: multi-night sessions (Accepted)

Status: Accepted on 2026-12-09. The owner accepted this amendment.
A headline run can be one continuous session or one multi-night session that obeys these rules.

### B.1 Context

A full session needs 30 to 60 hours. One night is 8 to 10 hours on the M1 Max laptop.
Section 10 item 1 stays. A multi-night session is one session in several windows of time. It is not several sessions.

### B.2 Rules

1. Night 1 makes the plan, the seed (15.5), the layout (6), the images, the dataset, rate A, and the frozen rates. They never change after night 1.
2. The session calibration (6.1) runs on night 1 only. The runner compares every window of every night with it at 5 percent (6.7). The cool-down keeps 3 percent (6.8).
3. A night does not measure until the pool vCPUs are within 5 percent of night 1. The runner retries for at most 10 minutes (6.8). After that, it refuses the night. The session stays resumable.
4. A resume must run on the same machine. It refuses a change of the harness commit, the descriptors, the image ids, the tool binaries, the plan digest, the profile, the CPU name, the OS, the vCPU count, the dataset digest, or the expect hash. A restart of Docker Desktop is allowed.
5. A unit is one repeat, one sustainable sweep, one start series, one W3 run, one anchor repeat, or one drift check. A unit never spans a pause. The runner starts a killed unit again from its start. The retry book keeps the re-run count.
6. The runner starts a unit only if its estimate plus a reserve ends before the deadline. The estimate is 1.25 times the longest observed time of the same kind. Before the first observation, it is a static bound. The runner never kills a unit.
7. A session with status `paused`, `interrupted`, or `running` can resume. A session with status `stopped` (a rule stop, 15.4) or `complete` cannot resume. A resume does not give back a re-run. A resume does not freeze a rate again.
8. The middle drift check runs once, in the night that reaches its round. The end drift check runs on the last night.
9. Each night, the anchor frameworks run one closed-window repeat (W1 and W2 saturation) for each core count. The order is seeded and the placement is A. The runner stores the anchors apart. They never enter a headline row. Section 15.6 (a second session on another day) stays until the owner removes it.
10. The report flags a night that differs from night 1 by more than the repeat spread. The baseline command refuses a result in these cases: a difference of more than 5 percent, a night on a dirty tree or on another commit, a night without a clean calibration, a dataset change, or no anchors.
11. This amendment adds no row label (15.7). The report shows the nights, the night of each repeat, and the anchors. A paused file starts with `PARTIAL RESULT`.
12. The option `--pause-container NAME` stops a named container at the start of a night. The runner starts it again on every exit path. The night record lists the names. The public result keeps only the count.

### B.3 What this amendment does not change

- The workloads, the fairness rules, and the metrics stay the same.
- The order by round and the 5 repeats stay the same.
- The refusals of section 21 stay in force.
- Amendment A stays as it is (Proposed).

### B.4 Open questions

The owner decides these questions later. Until then, the rules of B.2 apply as they are.

1. Do the anchors replace the second session of 15.6?
2. May a pause fall inside a round, or only at the end of a round? A pause at the end of a round costs up to about 3 hours each night.
3. May the owner change `--allow-container` between nights?

## Amendment C: pilot values (Accepted)

Status: Accepted on 2026-12-12. The owner accepted this amendment before the full run (section 2, item 2).
This amendment writes the values of the pilot (issue #99): the vCPU layout, rate A, and the sweep winners. All numbers are preliminary.

### C.1 Context

The pilot has two parts. Both used the quick profile on the reference laptop (Apple M1 Max, Docker Desktop, 10 vCPUs).

1. Session 3 (2026-11-29): one session and the sweeps of spinup, Django, Rails, Laravel, and Phoenix. Each sweep point ran once.
2. The repeat night (2026-12-10 to 2026-12-11): 3 to 6 repeats of the four results that were close or unclear in session 3. The runner was at commit `c1632d14`. The fans were fixed at 75 percent. No other agent work ran in the window.

The pilot repeats count a difference only when the score ranges of the two settings do not overlap. The score is the sustainable step rate of section 16.4.

### C.2 vCPU layout

1. The default layout of section 6.3 stays: the system role, an app pool of 2 vCPUs, PostgreSQL 3 vCPUs, and the load generator 3 vCPUs.
2. Every pilot session found all 10 vCPUs within 5 percent (6.4). No session needed the fallback of 6.5 or a relaxed layout.
3. The app pool was vCPUs 1 and 2 in every session. The second system vCPU changed between sessions (vCPU 3, 4, 5, 6, 7, or 9), as rule 6.2 says.
4. No row of spinup or of a Tier 1 framework had the label `limited by load generator or PostgreSQL`. In session 3 only rows of the Go control, Corten, and Loco had it. So rule 6.9 changes nothing.

### C.3 Rate A

The owner approved rate A for W2 on 2026-11-29. It is 50 req/s at 1 core and 150 req/s at 2 cores.

| Cores | Lowest own saturation (session 3, Laravel) | 50 percent | Rate A |
| --- | --- | --- | --- |
| 1 | 167.8 | 83.9 | 50 |
| 2 | 331.8 | 165.9 | 150 |

Both values are below every sustainable rate of session 3. So no framework loses its open-loop row at A (13.10). At 50 req/s, a window of 120 s has 6,000 samples, so the report shows no p99.9 at rate A for 1 core (13.7).

### C.4 Sweep winners

The rule is section 16.4: the highest score wins, and the lower connection count breaks a tie (`rules.sweep_winner`). The score is in req/s for W2.

| Framework | Cores | Winner | Settings | Score | Evidence |
| --- | --- | --- | --- | --- | --- |
| spinup | 1 | `c10g` | `DATABASE_MAX_CONNS=10`, `GOGC=400`, `GOMEMLIMIT=1536MiB` | 5,719 | Session 3, one run. All three points with the GC settings (5,384 to 5,719) are above all three points without them (4,301 to 4,854). |
| spinup | 2 | `c40g` | `DATABASE_MAX_CONNS=40`, `GOGC=400`, `GOMEMLIMIT=1536MiB` | 10,462 | Repeat night: 11,339 against 9,187 for `c40` (+23.4 percent), 3 repeats each. The ranges do not overlap. The CV is 1.2 and 1.1 percent. |
| Django | 1 | `t16_p8` | 16 threads, pool 8 | 566 | Session 3, one run. See C.6, item 3. |
| Django | 2 | `t4_p4` | 4 threads, pool 4 | 1,121 | Session 3, one run. See C.6, item 3. |
| Rails | 1 | `t3` | `RAILS_MAX_THREADS=3` | 428 | Session 3, one run. |
| Rails | 2 | `t3` | `RAILS_MAX_THREADS=3` | 944 | Repeat night: the fixed step at 912 req/s passed in 6 of 6 repeats (p99 25 to 84 ms, no errors). So the sustainable rate at 2 cores is 912 req/s, not 456. |
| Laravel | 1 | `w8` | `OCTANE_WORKERS=8` | 192 | Repeat night: 216 against 209 for `w4` (+3.0 percent), 4 repeats each, 2 on each app vCPU. The ranges do not overlap. |
| Laravel | 2 | `w16` | `OCTANE_WORKERS=16` | 376 | Repeat night: 421 to 423 against 409 for two repeats of `w8`. The third `w8` repeat failed its 80 percent step (p99 123 ms). The ranges do not overlap. |
| Phoenix | 1 | `p20` | `POOL_SIZE=20` | 2,143 | Session 3, one run. See C.6, item 3. |
| Phoenix | 2 | `p20` | `POOL_SIZE=20` | 4,040 | Session 3, one run. |

The score column is the sweep score of session 3. The winner check uses the W2 saturation of the winner point in the same sweep (C.6, item 2). At 1 core and 2 cores, these are: spinup 7,149 and 13,078, Django 709 and 1,402, Rails 536 and 1,180, Laravel 241 and 471, Phoenix 2,679 and 5,051 req/s.

### C.5 Sweep tables (session 3)

Each cell is the saturation and the score in req/s. No sweep used more than 6 points for a core count (16.1). An empty cell means that the point did not run at that core count.

| Framework | Point | Settings | 1 core | 2 cores |
| --- | --- | --- | --- | --- |
| spinup | `c10` | `DATABASE_MAX_CONNS=10` | 5,377 / 4,301 | 7,723 / 6,178 |
| spinup | `c20` | `DATABASE_MAX_CONNS=20` | 6,068 / 4,854 | 9,212 / 7,369 |
| spinup | `c40` | `DATABASE_MAX_CONNS=40` | 5,855 / 4,683 | 10,184 / 8,147 |
| spinup | `c10g` | `c10` with `GOGC=400`, `GOMEMLIMIT=1536MiB` | 7,149 / 5,719 | 10,584 / 8,467 |
| spinup | `c20g` | `c20` with the same GC settings | 6,830 / 5,464 | 9,462 / 7,569 |
| spinup | `c40g` | `c40` with the same GC settings | 6,730 / 5,384 | 13,078 / 10,462 |
| Django | `t4_p4` | 4 threads, pool 4 | 683 / 546 | 1,402 / 1,121 |
| Django | `t8_p8` | 8 threads, pool 8 | 662 / 529 | 1,397 / 1,117 |
| Django | `t16_p16` | 16 threads, pool 16 | 695 / 555 | 1,287 / 1,029 |
| Django | `t16_p8` | 16 threads, pool 8 | 709 / 566 | 1,345 / 1,075 |
| Django | `w2_t8_p8` | 2 workers, 8 threads, pool 8 | 606 / 484 | |
| Django | `w3_t8_p8` | 3 workers, 8 threads, pool 8 | 577 / 461 | 1,330 / 1,063 |
| Django | `w5_t8_p8` | 5 workers, 8 threads, pool 8 | | 1,137 / 909 |
| Rails | `t3` | `RAILS_MAX_THREADS=3` | 536 / 428 | 1,180 / 944 |
| Rails | `t5` | `RAILS_MAX_THREADS=5` | 510 / 408 | 1,125 / 900 |
| Rails | `t16` | `RAILS_MAX_THREADS=16` | 479 / 383 | 1,073 / 858 |
| Rails | `t5_narenas2` | `t5` with `MALLOC_CONF=narenas:2` | | 1,103 / 882 |
| Laravel | `w1` | `OCTANE_WORKERS=1` | 170 / 136 | |
| Laravel | `w2` | `OCTANE_WORKERS=2` | 210 / 167 | 372 / 297 |
| Laravel | `w4` | `OCTANE_WORKERS=4` | 231 / 184 | 406 / no score |
| Laravel | `w8` | `OCTANE_WORKERS=8` | 241 / 192 | 467 / 373 |
| Laravel | `w16` | `OCTANE_WORKERS=16` | | 471 / 376 |
| Laravel | `w2_maxreq_high` | `w2` with `OCTANE_MAX_REQUESTS=1000000` | 198 / 158 | |
| Laravel | `w2_mem256` | `w2` with `PHP_MEMORY_LIMIT=256M` | 214 / 171 | |
| Laravel | `w4_maxreq_high` | `w4` with `OCTANE_MAX_REQUESTS=1000000` | | 416 / 332 |
| Laravel | `w4_mem256` | `w4` with `PHP_MEMORY_LIMIT=256M` | | 384 / 307 |
| Phoenix | `p5` | `POOL_SIZE=5` | 2,584 / 2,067 | 4,657 / 3,725 |
| Phoenix | `p10` | `POOL_SIZE=10` | 2,508 / 2,006 | 4,900 / 3,919 |
| Phoenix | `p20` | `POOL_SIZE=20` | 2,679 / 2,143 | 5,051 / 4,040 |
| Phoenix | `p40` | `POOL_SIZE=40` | 2,667 / 2,133 | 4,896 / 3,916 |
| Phoenix | `p10_sbwt_none` | `p10` with `+sbwt none +sbwtdcpu none +sbwtdio none` | 2,630 / 2,104 | 4,549 / 3,639 |
| Phoenix | `p10_aobf` | `p10` with `+MBas aobf +MHas aobf` | 2,458 / 1,966 | 4,475 / 3,580 |

Laravel `w4` at 2 cores has no score because its 40 percent step failed.

### C.6 Findings that need a decision before the full run

1. **The calibration check of 6.7 fails on most quick-profile windows.** This is not host noise. The noise check of 7.6 failed in 1 window of 71 on the repeat night.
   - The calibration before and after one window agrees well. The median difference is about 1 percent. On the repeat night, 90 percent of the differences were below 3.5 percent.
   - The session start calibration is the problem. It is one run in the quick profile. In most sessions, the window calibrations move in one direction from it.
   - Repeat night: the windows were 1.1 to 5.2 percent faster than the start (the median of each session). Session 3: the windows were 0 to 4.6 percent slower.
   - The quick profile only marks such a window. The full profile drops the repeat, runs it again at most 3 times, and then stops the session (15.4). It also compares every night with night 1 at 5 percent (Amendment B, item 2).
   - The full profile uses 5 start runs and 3 window runs. No pilot data shows if the median of 5 runs removes the offset.
   - Proposal: before night 1, run a calibration trial of about 1 hour with the full profile in a quiet window. If more than 1 window in 10 fails the calibration, the owner chooses a change of 6.7 before night 1.
   - Result (2026-12-11, 22:30 to 23:33, spinup and Django, full profile): 0 of 12 windows failed the calibration check, and 0 failed the noise check. The median difference before and after a window was 0.7 percent (90th percentile 2.4 percent). The window calibrations were within -0.4 and +2.1 percent of the session start (10th and 90th percentile).
   - Decision: rule 6.7 stays as it is. The median of 5 start runs removes the offset of the quick profile.
2. **The level moves between sessions.** On the repeat night, every score was 8 to 14 percent above session 3. The order of the settings did not change.
   - The winner check of 16.5 accepts a score within 5 percent of the sweep score. With this shift, the check fails for every framework. No rule decides what happens then.
   - Decision (the owner, 2026-12-11): the winner check compares two ratios at 5 percent. Each ratio is the W2 saturation of the framework over the W2 saturation of spinup.
   - The first ratio comes from the rate repeats of the main session. The second ratio comes from the sweep: the winner point over the spinup winner point (7,149 req/s at 1 core, 13,078 req/s at 2 cores).
   - The check uses the saturation, not the score. In all 10 sweeps of C.4, the score is 80 percent of the saturation of the point, because the sweeps used the steps 40, 80, and 120 percent. The full profile uses steps of 10 percent. One step more moves the score by 12.5 percent with no real change.
   - The sustainable rate stays the headline score. Spinup is the reference, so its ratio is always 1 and its row has no check.
   - If the check fails, the row gets the label `winner check failed`. The owner decides about a new sweep before the result is published.
3. **Three winners are inside the spread of one run.** The pilot repeats had a CV of about 1 percent in one session. A difference of less than 3 percent between two single runs is not clear.
   - Django 1 core: `t16_p8` 566, `t16_p16` 555 (2.0 percent lower), `t4_p4` 546 (3.5 percent lower).
   - Django 2 cores: `t4_p4` 1,121, `t8_p8` 1,117 (0.4 percent lower). The winner already has the lower connection count.
   - Phoenix 1 core: `p20` 2,143, `p40` 2,133 (0.5 percent lower). The winner already has the lower connection count.
   - Decision (the owner, 2026-12-11): keep the winners of C.4. A different pick in this spread moves a headline score by 3.5 percent or less.
4. **The controls have no sweep.** Session 3 swept no point of the Go control or Corten. Their session 3 rows had the label `limited by load generator or PostgreSQL`.
   - Decision (the owner, 2026-12-11): the controls run with the settings of their descriptor and the label `no sweep (control)`. They get no winner check.

### C.7 Work before the full run

These items are runner work. They change no rule of this ADR. Items 1 to 3 are done: spinup pull request #127 and bench pull request #14.

1. The `run` command measures the settings of the descriptor. It does not yet apply the winner point of each core count.
2. The `run` command does not yet run the winner check of 16.5. It writes the note `winner check: not run in this runner version (pilot #99)`.
3. The descriptors in the public repository `stopyellingatme/spinup-framework-bench` have `"winner": null`. They need the winners of C.4, with the score and the saturation of the winner point.
4. The pilot had no ceilings file (issue #83). The label `limited by load generator or PostgreSQL` used only the 70 percent CPU rule of section 7.

### C.8 What this amendment does not change

- The workloads, the fairness rules, and the metrics stay the same.
- The 5 percent calibration tolerance stays (C.6, item 1).
- Amendment A stays as it is (Proposed). Amendment B stays as it is (Accepted).
- The framework list of the full run is spinup, the Tier 1 frameworks (Django, Rails, Laravel, Phoenix), and the controls (Go control, Corten). The owner chose it on 2026-12-11.

## Amendment D: deferred units and reused rates (Proposed)

### D.1 Context

The full session ran from 2026-12-15 to 2026-12-18. Night 3 froze the rates and started the measured phase.
Then `spinup_cacheoff c2 w2_open_a` failed calibration after three reruns. One noisy unit stopped a session of 208 units.
A resume could not reuse the frozen rates or the first 76 units. These observations are preliminary.

A measured repeat has six windows. A rate repeat has two windows.
The observed failure rate per window was 5 to 25 percent. Most measured repeats therefore failed at least one window.
The window `w2_open_a` lasts 120 seconds. Single vCPU calibration drifts reached 5 to 8 percent.

Short bursts of host noise also caused failures.

### D.2 Rules

1. A noise failure reruns only the failed window in the same container. The runner waits the normal pause before each rerun.
   Memory and app failures still rerun the repeat. A PostgreSQL idle failure before the windows stays at the repeat level.
   A sustainable sweep reruns only the failed step for noise or harness failures. Dropped records remain in the result.
2. After three reruns, noise and harness failures defer the unit. A unit is one repeat, sweep, start series, W3 run, or anchor repeat.
   The runner publishes no partial unit. It records the phase, framework, cores, index, night, reason, and deferral count.
3. At the end of each phase, the runner tries its deferred units once in deferral order.
   Each attempt receives a fresh rerun budget. The retry book retains the failure history and the deferral count.
   Success removes the deferred record. Failure retains it. The report shows deferred units, deferral counts, and changes of order.
4. A resume tries deferred units in their normal plan positions. Only deferred units receive fresh rerun budgets on resume.
   This rule changes B.2 item 7 for deferred units only. The fourth deferral of a unit stops the session.
5. Four consecutive deferrals pause the night with exit 4. A successful unit resets this count.
   Pending units also pause the night with exit 4. The session remains resumable.
   The runner pauses before freezing incomplete rate units.
   The runner calls `finish()` only when no deferred unit remains.
6. A new full session can use `--rates-from FILE`. It cannot combine this option with `--resume`, `--quick`, or `--smoke`.
   The source must have frozen rates and status `stopped`, `paused`, or `interrupted`.
7. The source and destination must match the CPU, OS, vCPU count, framework set, descriptor hashes, and dataset digests.
   Rate A, knobs mode, sweep winners, rate parameters, rate cap, and rate rounds must match.
   The current tree must be clean. The source commit must precede or equal the current commit.
   The commit diff may contain only runner paths and documentation paths.

   The new session keeps the vCPU roles of the source session. It calibrates all vCPUs again.
   If a pool vCPU moves beyond the source tolerance, the runner retries as for a resume night.
   If the difference persists after these retries, the runner refuses the night.
8. The new session uses the source seed. It imports rate repeats, frozen rates, suggestions, and dropped rate records.
   It retains the source night numbers. It imports no other measurements, calibrations, or retry book.
   The result records the source basename, file hash, commit, start date, and rate nights. The report names the source.

### D.3 What this amendment does not change

- The workloads and the fairness rules stay the same.
- The noise checks and their thresholds stay the same. A window that fails a noise check is never published.
- The five repeats stay the same. Deferrals change their order only.
- The night calibration and the middle and end drift checks keep their rules.
- Infrastructure failures, the cool-down timeout, conformance failures, and app and memory outcomes keep their rules.

## Amendment E: the cool-down on a shared machine (Proposed)

### E.1 Context

The full session stopped seven times because a cool-down exceeded 600 seconds. Five of these stops were in the precheck, which has no measurement windows.
A busy core can lower the cluster clock by about 3 percent. Short spikes affected one to four pool vCPUs per pass.
The affected vCPUs changed between passes. During quiet periods, each vCPU failed about 18 percent of passes.
These numbers are preliminary. Requiring all eight vCPUs to pass together rejects short host noise.
An idle core only cools. After recovery, a later miss indicates host noise rather than heat.

### E.2 Rules

1. This amendment changes section 6 item 8. Each cool-down records recovery separately for each pool vCPU.
   A vCPU recovers when its median calibration meets the tolerance in one pass.
   Later passes calibrate only unrecovered vCPUs. A vCPU without a time remains an offender.
   The cool-down ends when all pool vCPUs recover. Sustained offsets still cause a timeout.
2. Precheck skips the cool-down in every profile because it has no windows. The conformance check stays.
3. In strict mode, a cool-down timeout immediately defers the unit as noise. The runner does not perform three repeat reruns first.
   This rule covers repeats, prepared series, sustainable sweeps, and W3.
   The runner stops the app and records the partial data as dropped. The retry book records the timeout.
   In quick mode, the runner retains the timeout label and continues.
4. This amendment changes D.2 item 4. The fourth deferral pauses the night with exit 4 and retains the deferred unit.
   A resume can retry that unit even when its count already meets the limit.
   The runner checks the limit after the attempt. Each phase retries each deferred unit at most once per night.
5. This amendment extends D.2 item 5. A PostgreSQL idle timeout during precheck pauses the night after its rerun budget ends.
   Four consecutive deferrals still pause the night. A successful unit still resets the consecutive count.
   A pause retains the session and its frozen rates for resume. The standalone sweep command retains its rule stop.
6. The result retains elapsed seconds, the pass count, and the offenders of every pass, including successful cool-downs.
   The report shows elapsed seconds, passes, and timeouts. Older results remain valid and resumable.

### E.3 What this amendment does not change

- The 3 percent tolerance, 60 s minimum, and 10 minute maximum stay the same.
- The 5 percent window calibration and the host noise gate stay the same.
- The calibration baseline and the median stay the same.
- The workloads, fairness rules, and conformance checks stay the same.
- Infrastructure and configuration failures retain their stops. App and memory outcomes retain their rules.
- The night calibration and the drift checks retain their rules.

## Amendment F: separate rerun budgets and a runner change during a session (Proposed)

### F.1 Context

The table of section 6 gives each failure type its own limit of three reruns. The runner used one budget of three reruns for all types together.
Puma closes each connection after 999 requests. The dial rule therefore fails several Rails windows on every try, and the label `dial limit` is the correct result.
These failures used the whole budget. One later noise failure in the same window then deferred the complete unit.
On one core, five of five attempts of the Rails unit ended in this way. The session had 111 of 208 units at that time.
A resume refuses another harness commit, so a correction of the runner needed a new session. A new session loses all measured units.

### F.2 Rules

1. Each window or repeat has two rerun budgets of three. The classes `noise` and `harness` use the first budget. All other failures use the second budget.
   This rule corrects the runner to the table of section 6. A label still needs a fourth failure of its own budget. A deferral still needs a fourth noise or harness failure.
   A cool-down timeout still defers the unit immediately (Amendment E item 3).
2. A result file of an older runner has only the total of the reruns. The runner derives the two budgets from the recorded failures.
3. This amendment changes Amendment B item 4. A resume with `--runner-change` accepts a later harness commit under these conditions:
   - The tree is clean.
   - The commit of night 1 and the commit of the last night are ancestors of the new commit.
   - The new commit differs from night 1 only in `rules.py`, `session.py`, `spinupimg.py`, `fwbench.py`, `fwreport.py`, the runner tests, and `docs/`.

   The file list is a limit and not a proof, because `rules.py` and `session.py` also hold measurement values.
   A review of the complete diff must confirm that no window, rate, threshold, or CPU placement changed.
4. The session keeps the spinup images and the tool binaries of night 1. Go stamps the commit into a binary, so a new build has another digest.
   If an image or a binary is missing or changed, the resume stops. It does not replace an image or a changed binary.
5. The result file records each runner commit with its night. The report shows the list.
6. A later night on the same new commit needs no flag. The runner checks the conditions of item 3 again. A return to an earlier commit is refused.

### F.3 What this amendment does not change

- The load generator, the windows, the protocol, the descriptors, and the measurement tools stay the same. A resume still compares their digests.
- The noise checks, the dial rule, and all thresholds stay the same. The labels stay the same.
- The workloads, the plan, the seed, the frozen rates, and the five repeats stay the same.
- Units that were complete before the change stay valid. The old budget was more strict, so it only deferred more units.
- The limit of four deferrals and the pause rules of Amendment E stay the same.

## Amendment G: proved dial limits and units at the deferral limit (Proposed)

### G.1 Context

Amendment F did not complete the Rails unit on one core. The cause is not host noise that only Rails has.
In this session, 28 percent of the Rails windows failed the calibration. The values for two other frameworks were 26 and 25 percent. These numbers are preliminary.
A window that breaks the dial rule needs four runs without a noise failure before it gets the label `dial limit`. A normal window needs one.
Each deferral set the dial count back to zero. One Rails window had 8 recorded dial failures and still had to prove the limit again.
The fourth deferral then paused the night. Each resume tried the same unit first, so no other unit could run.

### G.2 Rules

1. This amendment changes F.2 item 1 for the dial rule only. The runner counts the dial failures of all attempts of one unit for each window.
   After three recorded dial failures, the next one gives the label. A deferral no longer sets this count back.
   A different repeat, framework, core count, or window has its own count. All other budgets start again after a deferral, as before.
   In one attempt, the dial rule still shares its budget with the other rule failures (Amendment F).
2. A window with the label must still pass every noise check. The noise checks come before the dial rule. The runner never publishes a window that failed one.
3. This amendment changes E.2 item 4 for the phases measured, sustainable, starts, and W3. The fourth deferral no longer pauses the night.
   A unit at the limit runs only at the end of its phase, one time for each night. The other units of the phase run first.
   Four consecutive deferrals still pause the night. A session with a pending unit still pauses and never finishes.
4. At the end of a phase, the unit with the fewest deferrals runs first. This changes D.2 item 3. A pause can then not block the same unit each night.
5. The rate phase and the anchors keep the pause at the fourth deferral.

### G.3 What this amendment does not change

- The noise checks, the dial rule, and all thresholds stay the same. No measured value was a reason for these rules.
- The windows, the workloads, the frozen rates, the CPU placement, and the five repeats stay the same.
- The runner publishes the first clean window after the proof. It does not choose between windows.
- Units that were complete before the change stay valid.

## Amendment H: the calibration reference of each night

The owner approved the new reference for each round on 2026-12-26, during the full run.

### H.1 Context

The window check of 6.7 compares every window with the calibration of night 1. That calibration ran one time, on an idle virtual machine, before the containers started.
In the full run, the window calibrations moved slowly away from it. The median shift was 0.6 percent on night 1 and about 2 percent three days later. The variation from window to window stayed about the same.
In the last round before this change, more than half of the windows failed the check. The anchors showed no loss of throughput. The host noise check seldom failed.
Section C.6 item 1 described the same effect in the pilot: the calibration before and after a window agrees well, but the session start calibration has an offset.

### H.2 Rules

1. This amendment changes 6.7, 6.8, and B.2 item 2 for the windows after the anchors. The anchors of a night give the reference of that night.
   The reference of a pool vCPU is the median of its calibrations before and after every accepted anchor window of the night.
2. The tolerances stay: 5 percent for a window and 3 percent for the cool-down.
3. The runner compares the night calibration, the anchors, and the drift checks with night 1, as before. The anchors must pass at 5 percent, so the new reference is never more than 5 percent from night 1. If an anchor stays deferred, the other anchors of the night give the reference. The rules for deferred units (E.2 and G.2) decide when the night pauses.
4. If a vCPU has fewer than 8 readings, the night keeps the calibration of night 1.
5. The night record keeps the reference and its largest difference to night 1. The Nights table of the report shows the difference for a session over several nights. The baseline command refuses a reference that differs by more than the tolerance.
6. The rule is the same for every framework, and it applies only to windows after the change. Accepted windows stay accepted, and rejected windows stay rejected.

### H.3 What was known at the time of the change

This is a change of a noise rule during a run, after the failure rate was known. The report must state it.
The reason is the offset of the reference, and not the result of a framework. A recalculation of the 613 recorded windows after the anchors gave 62 failures and not 185.
The first idea was to use the calibration at the start of the night. It was not used, because it also runs on an idle virtual machine and has the same offset. On the recorded windows it removed almost no failures.

## Amendment I: a window that the overload flag stopped early (Accepted)

The owner approved this amendment and the new measurement of I.4 on 2026-12-27, during the full run.

### I.1 Context

Section 13 item 4 says that the load generator stops an open-loop window when it sets the overload flag. The noise check and the placement check of the runner still expected the samples of a full window.
A window that stopped before about half of its length therefore failed these two checks. The runner reported noise and not overload. It ran the window again, and then it deferred the unit.
A deferral removes all steps of a sustainable load sweep. An application that passes 100 percent and overloads fast at 110 percent fails in the same way at each new attempt.
Its sweep is complete only if a later attempt does worse and stops at 100 percent or lower. So the defect also selects the lower result.

### I.2 Rules

1. If an open-loop window has the overload flag and stopped before its planned length, the runner applies the noise check and the placement check to the time that the window ran.
2. The limits stay the same: three noise samples in a row above 10 percent, one noise sample for each two seconds, 80 percent of the monitor samples, and the same limits for gaps and CPU use.
3. A window that passes these checks has the failure `overload`. The overload rule of section 15 item 4 applies: the runner runs it again, at most 3 times, and then it keeps the label `overload`. In a sweep, the step does not pass, and the sweep stops there.
4. A window with real noise, a failed sampler, or lost monitor samples still fails its noise check.
5. The rule applies to every framework. It never changes a window that ran for its full length, and it can never make a step pass.

### I.3 What was known at the time of the change

This is a correction during a run, after one sweep failed in this way (Laravel on one core, at 110 percent of its saturation). The report must state it.
The reason is the conflict between section 13 item 4 and the two checks. It does not depend on the result of a framework. The highest rate that a sweep reports comes only from steps that passed, and this rule cannot add one.

### I.4 One sweep is measured again

Laravel on two cores had two attempts before the runner used this amendment.
The first attempt passed 100 percent (522 requests per second, p99 88 ms), and the early stop at 110 percent deferred it.
The second attempt missed the limit at 100 percent (p99 223 ms), so the runner kept 90 percent (469 requests per second).

1. The runner measures this sweep again with the rule of I.2. The new sweep gives the row of the report, also if it is lower.
2. The kept record moves to the discarded attempts with the action `remeasure`. The session file keeps all its steps.
3. The report names both results and the reason.
4. The decision came after both results were known. The report must state it.
5. No other sweep is measured again. The other complete sweeps had no deferred attempt with an early stop.
