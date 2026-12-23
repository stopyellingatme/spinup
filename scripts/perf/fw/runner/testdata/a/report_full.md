# Framework benchmark result

- Commit: 105622ff105622ff105622ff105622ff105622ff
- Machine: Apple M1 Max, macOS.
- Started: 2026-11-28T12:00:00Z. Finished: 2026-11-28T13:00:00Z.
- Docker: {"MemTotal": 12884901888, "NCPU": 10, "ServerVersion": "27.4.0"}.
- Layout: {"app": [6, 7], "lg": [4, 5], "pg": [2, 3], "system": [0, 1]}.
- Calibration: {"drift_flag": false, "spread": 0.02}.
- Order seed: 105622ff.
- Frozen rates: {"A": {"1": 2000, "2": 4000}, "A_source": "pilot", "A_suggestion": {"1": 3000, "2": 6000}}.
- Mode: full. Host checks: strict.
- cross-check: not run (ADR 12.9, follow-up F2)

This result covers one laptop, one VM, and one workload family. Placement and clock speed can affect scaling.
This result measures cost on this setup. It cannot rank frameworks in general.

| Framework | Cores | Workload | Frozen rates |
|---|---|---|---|
| spinup | 1 | W1 | {"B": 6000, "B_capped": false, "own": 12000} |
| spinup | 1 | W2 | {"A": 2000, "A_capped": false, "B": 3000, "B_capped": false, "C": 4800, "C_capped": false, "below_A": false, "own": 6000} |
| spinup | 2 | W1 | {"B": 12000, "B_capped": false, "own": 24000} |
| spinup | 2 | W2 | {"A": 4000, "A_capped": false, "B": 6000, "B_capped": false, "C": 9600, "C_capped": false, "below_A": false, "own": 12000} |
| spinup_cacheoff | 1 | W1 | {"B": 6000, "B_capped": false, "own": 12000} |
| spinup_cacheoff | 1 | W2 | {"A": 2000, "A_capped": false, "B": 3000, "B_capped": false, "C": 4800, "C_capped": false, "below_A": false, "own": 6000} |
| spinup_cacheoff | 2 | W1 | {"B": 12000, "B_capped": false, "own": 24000} |
| spinup_cacheoff | 2 | W2 | {"A": 4000, "A_capped": false, "B": 6000, "B_capped": false, "C": 9600, "C_capped": false, "below_A": false, "own": 12000} |

| Framework | Cores | Cool-down seconds | Passes | Timeouts |
|---|---|---|---|---|
| spinup | 1 | 300 | 0 | 0 |
| spinup | 2 | 300 | 0 | 0 |
| spinup_cacheoff | 1 | 300 | 0 | 0 |
| spinup_cacheoff | 2 | 300 | 0 | 0 |

## W2: authenticated list

| Framework | Data path | 1 core req/s | 2 core req/s | Scaling | App CPU/request us (1c / 2c) | Sustainable rate, p99 < 100 ms (1c / 2c) | p99 at rate A ms (1c / 2c) | p99 at rate B ms (1c / 2c) | Idle / warm memory MiB (1c / 2c) | Start time ms (1c / 2c) | Statements/request | Writes/request (WAL bytes) | Repeats | Label |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| spinup | idiomatic | 6,020 (6,000-6,040) | 12,020 (12,000-12,040) | 2.00x, per core 6,020 / 6,010 | 158 / 158 | 3,000 one run / 6,000 one run | 1.00 / 1.00 | 1.00 / 1.00 | 5.72 / 6.68 / 5.72 / 6.68 | 25.0 / 25.0 | 2.00 / 2.00 | 0.00 / 0.00 | 5 / 5 | CPU bound, non-app share |
| spinup_cacheoff | idiomatic | 6,020 (6,000-6,040) | 12,020 (12,000-12,040) | 2.00x, per core 6,020 / 6,010 | 158 / 158 | 3,000 one run / 6,000 one run | 1.00 / 1.00 | 1.00 / 1.00 | 5.72 / 6.68 / 5.72 / 6.68 | 25.0 / 25.0 | 2.00 / 2.00 | 0.00 / 0.00 | 5 / 5 | CPU bound, non-app share |

## W1: a floor measure

W1 measures the HTTP server and the default middleware. Go net/http has the thinnest floor (ADR 9.1.5).

| Framework | Data path | 1 core req/s | 2 core req/s | Scaling | App CPU/request us (1c / 2c) | Sustainable rate, p99 < 100 ms (1c / 2c) | p99 at rate A ms (1c / 2c) | p99 at rate B ms (1c / 2c) | Idle / warm memory MiB (1c / 2c) | Start time ms (1c / 2c) | Statements/request | Writes/request (WAL bytes) | Repeats | Label |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| spinup | idiomatic | 12,020 (12,000-12,040) | 24,020 (24,000-24,040) | 2.00x, per core 12,020 / 12,010 | 79.0 / 79.1 | n/a (W2 only) / n/a (W2 only) | n/a (W1 has no rate A) / n/a (W1 has no rate A) | 1.00 / 1.00 | 5.72 / 6.68 / 5.72 / 6.68 | 25.0 / 25.0 | 0.00 / 0.00 | 0.00 / 0.00 | 5 / 5 | CPU bound, non-app share |
| spinup_cacheoff | idiomatic | 12,020 (12,000-12,040) | 24,020 (24,000-24,040) | 2.00x, per core 12,020 / 12,010 | 79.0 / 79.1 | n/a (W2 only) / n/a (W2 only) | n/a (W1 has no rate A) / n/a (W1 has no rate A) | 1.00 / 1.00 | 5.72 / 6.68 / 5.72 / 6.68 | 25.0 / 25.0 | 0.00 / 0.00 | 0.00 / 0.00 | 5 / 5 | CPU bound, non-app share |

## Sign-in tables

not run: W3 needs a POST body option in the load generator (follow-up F1)

## Open-loop latency

| Framework | Cores | Workload | Rate | Target req/s | Repeat p50 ms | Repeat p99 ms | Merged p50 ms | Merged p99 ms | Merged p99.9 ms | Samples | Errors |
|---|---|---|---|---|---|---|---|---|---|---|---|
| spinup | 1 | W1 | B | 6,000 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 150,000 | 0 |
| spinup | 1 | W2 | A | 2,000 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 50,000 | 0 |
| spinup | 1 | W2 | B | 3,000 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 75,000 | 0 |
| spinup | 1 | W2 | C | 4,800 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 120,000 | 0 |
| spinup | 2 | W1 | B | 12,000 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 300,000 | 0 |
| spinup | 2 | W2 | A | 4,000 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 100,000 | 0 |
| spinup | 2 | W2 | B | 6,000 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 150,000 | 0 |
| spinup | 2 | W2 | C | 9,600 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 240,000 | 0 |
| spinup_cacheoff | 1 | W1 | B | 6,000 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 150,000 | 0 |
| spinup_cacheoff | 1 | W2 | A | 2,000 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 50,000 | 0 |
| spinup_cacheoff | 1 | W2 | B | 3,000 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 75,000 | 0 |
| spinup_cacheoff | 1 | W2 | C | 4,800 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 120,000 | 0 |
| spinup_cacheoff | 2 | W1 | B | 12,000 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 300,000 | 0 |
| spinup_cacheoff | 2 | W2 | A | 4,000 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 100,000 | 0 |
| spinup_cacheoff | 2 | W2 | B | 6,000 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 150,000 | 0 |
| spinup_cacheoff | 2 | W2 | C | 9,600 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 240,000 | 0 |

Latency starts at the scheduled send time. This reduces coordinated omission.
Closed-loop latency can hide queues. Merged percentiles can differ from the median of repeat percentiles.

## Tuning sweeps

No tuning sweep in this session (the pilot, issue #99)

## Spinup cache rows

The seed has 100 users, so the cache hit rate is 100 percent by design.
The decode cache is a kit feature. Each request still reads the database session.
Other frameworks may have no equivalent cache.

- cache on: 6,020 (6,000-6,040) / 12,020 (12,000-12,040) req/s
- cache off: 6,020 (6,000-6,040) / 12,020 (12,000-12,040) req/s

## Ceilings

| Workload | 1 core req/s | 2 core req/s | Body bytes |
|---|---|---|---|
| W1 | 100,000 | 180,000 | 2.00 |
| W2 | 20,000 | 35,000 | 16,400 |

- Ceiling commit: 105622ff.
- Measured at: 2026-11-28T11:00:00Z.
- Open-loop maximum: 60,000 req/s.
- Details: {"body_bytes": {"W1": 2, "W2": 16400}, "loadgen": {"jitter_ms": 0.1}, "pgbench": {"tps": 20000}}.

## Configuration appendix

PostgreSQL settings: {"fsync": "on", "shared_buffers": "128MB", "synchronous_commit": "on"}.

### spinup

- Version and source: {"source": "https://example.com/release", "value": "105622ff"}.
- Image: {"id": "spinup-image", "proof": {"passed": true}, "size_bytes": 20000000}.
- Image build: {"ref": "spinup:local"}.
- Command: [].
- Environment: {"DATABASE_MAX_CONNS": "40"}.
- Workers: {"1": {"GOMAXPROCS": "1"}, "2": {"GOMAXPROCS": "2"}}.
- Pool and knobs: {"connections": 40, "knobs": {}}.
- Middleware: "request ID, recovery, session".
- Configuration sheet: "https://example.com/config".
- Conformance statements and EXPLAIN: {"explain": "Index Scan", "flags": {"writes_each_request": false}, "passed": true, "protocol": "extended", "statements": ["SELECT id FROM notes"], "statements_per_request": 2}.
- Verified: yes.
- Review links: pending (issue #100)

| Cores | Phase | Index | Image | Environment |
|---|---|---|---|---|
| 1 | repeats | 0 | spinup:local | {"DATABASE_MAX_CONNS": "40", "GOMAXPROCS": "1"} |
| 1 | repeats | 1 | spinup:local | {"DATABASE_MAX_CONNS": "40", "GOMAXPROCS": "1"} |
| 1 | repeats | 2 | spinup:local | {"DATABASE_MAX_CONNS": "40", "GOMAXPROCS": "1"} |
| 1 | repeats | 3 | spinup:local | {"DATABASE_MAX_CONNS": "40", "GOMAXPROCS": "1"} |
| 1 | repeats | 4 | spinup:local | {"DATABASE_MAX_CONNS": "40", "GOMAXPROCS": "1"} |
| 2 | repeats | 0 | spinup:local | {"DATABASE_MAX_CONNS": "40", "GOMAXPROCS": "2"} |
| 2 | repeats | 1 | spinup:local | {"DATABASE_MAX_CONNS": "40", "GOMAXPROCS": "2"} |
| 2 | repeats | 2 | spinup:local | {"DATABASE_MAX_CONNS": "40", "GOMAXPROCS": "2"} |
| 2 | repeats | 3 | spinup:local | {"DATABASE_MAX_CONNS": "40", "GOMAXPROCS": "2"} |
| 2 | repeats | 4 | spinup:local | {"DATABASE_MAX_CONNS": "40", "GOMAXPROCS": "2"} |

### spinup_cacheoff

- Version and source: {"source": "https://example.com/release", "value": "105622ff"}.
- Image: {"id": "spinup_cacheoff-image", "proof": {"passed": true}, "size_bytes": 20000000}.
- Image build: {"ref": "spinup:local"}.
- Command: [].
- Environment: {"DATABASE_MAX_CONNS": "40"}.
- Workers: {"1": {"GOMAXPROCS": "1"}, "2": {"GOMAXPROCS": "2"}}.
- Pool and knobs: {"connections": 40, "knobs": {}}.
- Middleware: "request ID, recovery, session".
- Configuration sheet: "https://example.com/config".
- Conformance statements and EXPLAIN: {"explain": "Index Scan", "flags": {"writes_each_request": false}, "passed": true, "protocol": "extended", "statements": ["SELECT id FROM notes"], "statements_per_request": 2}.
- Verified: yes.
- Review links: pending (issue #100)

| Cores | Phase | Index | Image | Environment |
|---|---|---|---|---|
| 1 | repeats | 0 | spinup:local | {"DATABASE_MAX_CONNS": "40", "GOMAXPROCS": "1"} |
| 1 | repeats | 1 | spinup:local | {"DATABASE_MAX_CONNS": "40", "GOMAXPROCS": "1"} |
| 1 | repeats | 2 | spinup:local | {"DATABASE_MAX_CONNS": "40", "GOMAXPROCS": "1"} |
| 1 | repeats | 3 | spinup:local | {"DATABASE_MAX_CONNS": "40", "GOMAXPROCS": "1"} |
| 1 | repeats | 4 | spinup:local | {"DATABASE_MAX_CONNS": "40", "GOMAXPROCS": "1"} |
| 2 | repeats | 0 | spinup:local | {"DATABASE_MAX_CONNS": "40", "GOMAXPROCS": "2"} |
| 2 | repeats | 1 | spinup:local | {"DATABASE_MAX_CONNS": "40", "GOMAXPROCS": "2"} |
| 2 | repeats | 2 | spinup:local | {"DATABASE_MAX_CONNS": "40", "GOMAXPROCS": "2"} |
| 2 | repeats | 3 | spinup:local | {"DATABASE_MAX_CONNS": "40", "GOMAXPROCS": "2"} |
| 2 | repeats | 4 | spinup:local | {"DATABASE_MAX_CONNS": "40", "GOMAXPROCS": "2"} |

## Limits

1. One laptop. A Linux VM on Apple silicon. One workload family.
2. A network inside the VM. Network stack work uses vCPUs outside the app cpuset.
3. macOS chooses the vCPU placement. Calibration and rotation reduce this effect. They do not remove it.
4. The M1 Max clock speed depends on the number of active cores. Scaling mixes the core count and the clock speed. There is no sustained-frequency data without powermetrics.
5. The load generator is the spinup tool. A cross-check with wrk2 can limit its bias. Check the session notes for its status.
6. ASP.NET Core and Spring Boot may be missing. Claims about the field are limited.
7. Some rows use hand-written parts or custom topologies. Their labels identify them.
8. The result measures cost on this setup. It cannot rank frameworks in general.

## Run status

Status: complete.
Difference between sessions: one session in this result (issue #102)
Placement spread is the absolute difference between the medians for A and B.
The placement flag compares this difference with the largest range inside either group.

| Metric | Minimum | Median | Maximum | Flag |
|---|---|---|---|---|
| spinup/1/W1/app_us_per_req | 78.9 | 79.0 | 79.2 | none |
| spinup/1/W1/lg_us_per_req | 24.9 | 25.0 | 25.0 | none |
| spinup/1/W1/memory/idle_anon | 6,000,000 | 6,000,000 | 6,000,000 | none |
| spinup/1/W1/memory/idle_current | 10,000,000 | 10,000,000 | 10,000,000 | none |
| spinup/1/W1/memory/peak | 12,000,000 | 12,000,000 | 12,000,000 | none |
| spinup/1/W1/memory/warm_anon | 7,000,000 | 7,000,000 | 7,000,000 | none |
| spinup/1/W1/memory/warm_current | 11,000,000 | 11,000,000 | 11,000,000 | none |
| spinup/1/W1/non_app_share | 0.05 | 0.05 | 0.05 | none |
| spinup/1/W1/open/B/p50 | 1.00 | 1.00 | 1.00 | none |
| spinup/1/W1/open/B/p99 | 1.00 | 1.00 | 1.00 | none |
| spinup/1/W1/pg_share | 0.20 | 0.20 | 0.20 | none |
| spinup/1/W1/pg_us_per_req | 33.2 | 33.3 | 33.3 | none |
| spinup/1/W1/rows_per_req | 0.00 | 0.00 | 0.00 | none |
| spinup/1/W1/saturation | 12,000 | 12,020 | 12,040 | none |
| spinup/1/W1/start_ms | 24.0 | 25.0 | 26.0 | none |
| spinup/1/W1/statements_per_req | 0.00 | 0.00 | 0.00 | none |
| spinup/1/W1/time_to_steady_s | 5.00 | 5.00 | 5.00 | none |
| spinup/1/W1/wal_bytes_per_req | 0.00 | 0.00 | 0.00 | none |
| spinup/1/W1/xacts_per_req | 0.00 | 0.00 | 0.00 | none |
| spinup/1/W2/app_us_per_req | 157 | 158 | 158 | none |
| spinup/1/W2/lg_us_per_req | 49.7 | 49.8 | 50.0 | none |
| spinup/1/W2/memory/idle_anon | 6,000,000 | 6,000,000 | 6,000,000 | none |
| spinup/1/W2/memory/idle_current | 10,000,000 | 10,000,000 | 10,000,000 | none |
| spinup/1/W2/memory/peak | 12,000,000 | 12,000,000 | 12,000,000 | none |
| spinup/1/W2/memory/warm_anon | 7,000,000 | 7,000,000 | 7,000,000 | none |
| spinup/1/W2/memory/warm_current | 11,000,000 | 11,000,000 | 11,000,000 | none |
| spinup/1/W2/non_app_share | 0.05 | 0.05 | 0.05 | none |
| spinup/1/W2/open/A/p50 | 1.00 | 1.00 | 1.00 | none |
| spinup/1/W2/open/A/p99 | 1.00 | 1.00 | 1.00 | none |
| spinup/1/W2/open/B/p50 | 1.00 | 1.00 | 1.00 | none |
| spinup/1/W2/open/B/p99 | 1.00 | 1.00 | 1.00 | none |
| spinup/1/W2/open/C/p50 | 1.00 | 1.00 | 1.00 | none |
| spinup/1/W2/open/C/p99 | 1.00 | 1.00 | 1.00 | none |
| spinup/1/W2/pg_share | 0.20 | 0.20 | 0.20 | none |
| spinup/1/W2/pg_us_per_req | 66.2 | 66.4 | 66.7 | none |
| spinup/1/W2/rows_per_req | 50.0 | 50.0 | 50.0 | none |
| spinup/1/W2/saturation | 6,000 | 6,020 | 6,040 | none |
| spinup/1/W2/start_ms | 24.0 | 25.0 | 26.0 | none |
| spinup/1/W2/statements_per_req | 2.00 | 2.00 | 2.00 | none |
| spinup/1/W2/time_to_steady_s | 5.00 | 5.00 | 5.00 | none |
| spinup/1/W2/wal_bytes_per_req | 0.00 | 0.00 | 0.00 | none |
| spinup/1/W2/xacts_per_req | 1.00 | 1.00 | 1.00 | none |
| spinup/2/W1/app_us_per_req | 79.0 | 79.1 | 79.2 | none |
| spinup/2/W1/lg_us_per_req | 12.5 | 12.5 | 12.5 | none |
| spinup/2/W1/memory/idle_anon | 6,000,000 | 6,000,000 | 6,000,000 | none |
| spinup/2/W1/memory/idle_current | 10,000,000 | 10,000,000 | 10,000,000 | none |
| spinup/2/W1/memory/peak | 12,000,000 | 12,000,000 | 12,000,000 | none |
| spinup/2/W1/memory/warm_anon | 7,000,000 | 7,000,000 | 7,000,000 | none |
| spinup/2/W1/memory/warm_current | 11,000,000 | 11,000,000 | 11,000,000 | none |
| spinup/2/W1/non_app_share | 0.05 | 0.05 | 0.05 | none |
| spinup/2/W1/open/B/p50 | 1.00 | 1.00 | 1.00 | none |
| spinup/2/W1/open/B/p99 | 1.00 | 1.00 | 1.00 | none |
| spinup/2/W1/pg_share | 0.20 | 0.20 | 0.20 | none |
| spinup/2/W1/pg_us_per_req | 16.6 | 16.7 | 16.7 | none |
| spinup/2/W1/rows_per_req | 0.00 | 0.00 | 0.00 | none |
| spinup/2/W1/saturation | 24,000 | 24,020 | 24,040 | none |
| spinup/2/W1/start_ms | 24.0 | 25.0 | 26.0 | none |
| spinup/2/W1/statements_per_req | 0.00 | 0.00 | 0.00 | none |
| spinup/2/W1/time_to_steady_s | 5.00 | 5.00 | 5.00 | none |
| spinup/2/W1/wal_bytes_per_req | 0.00 | 0.00 | 0.00 | none |
| spinup/2/W1/xacts_per_req | 0.00 | 0.00 | 0.00 | none |
| spinup/2/W2/app_us_per_req | 158 | 158 | 158 | none |
| spinup/2/W2/lg_us_per_req | 24.9 | 25.0 | 25.0 | none |
| spinup/2/W2/memory/idle_anon | 6,000,000 | 6,000,000 | 6,000,000 | none |
| spinup/2/W2/memory/idle_current | 10,000,000 | 10,000,000 | 10,000,000 | none |
| spinup/2/W2/memory/peak | 12,000,000 | 12,000,000 | 12,000,000 | none |
| spinup/2/W2/memory/warm_anon | 7,000,000 | 7,000,000 | 7,000,000 | none |
| spinup/2/W2/memory/warm_current | 11,000,000 | 11,000,000 | 11,000,000 | none |
| spinup/2/W2/non_app_share | 0.05 | 0.05 | 0.05 | none |
| spinup/2/W2/open/A/p50 | 1.00 | 1.00 | 1.00 | none |
| spinup/2/W2/open/A/p99 | 1.00 | 1.00 | 1.00 | none |
| spinup/2/W2/open/B/p50 | 1.00 | 1.00 | 1.00 | none |
| spinup/2/W2/open/B/p99 | 1.00 | 1.00 | 1.00 | none |
| spinup/2/W2/open/C/p50 | 1.00 | 1.00 | 1.00 | none |
| spinup/2/W2/open/C/p99 | 1.00 | 1.00 | 1.00 | none |
| spinup/2/W2/pg_share | 0.20 | 0.20 | 0.20 | none |
| spinup/2/W2/pg_us_per_req | 33.2 | 33.3 | 33.3 | none |
| spinup/2/W2/rows_per_req | 50.0 | 50.0 | 50.0 | none |
| spinup/2/W2/saturation | 12,000 | 12,020 | 12,040 | none |
| spinup/2/W2/start_ms | 24.0 | 25.0 | 26.0 | none |
| spinup/2/W2/statements_per_req | 2.00 | 2.00 | 2.00 | none |
| spinup/2/W2/time_to_steady_s | 5.00 | 5.00 | 5.00 | none |
| spinup/2/W2/wal_bytes_per_req | 0.00 | 0.00 | 0.00 | none |
| spinup/2/W2/xacts_per_req | 1.00 | 1.00 | 1.00 | none |
| spinup_cacheoff/1/W1/app_us_per_req | 78.9 | 79.0 | 79.2 | none |
| spinup_cacheoff/1/W1/lg_us_per_req | 24.9 | 25.0 | 25.0 | none |
| spinup_cacheoff/1/W1/memory/idle_anon | 6,000,000 | 6,000,000 | 6,000,000 | none |
| spinup_cacheoff/1/W1/memory/idle_current | 10,000,000 | 10,000,000 | 10,000,000 | none |
| spinup_cacheoff/1/W1/memory/peak | 12,000,000 | 12,000,000 | 12,000,000 | none |
| spinup_cacheoff/1/W1/memory/warm_anon | 7,000,000 | 7,000,000 | 7,000,000 | none |
| spinup_cacheoff/1/W1/memory/warm_current | 11,000,000 | 11,000,000 | 11,000,000 | none |
| spinup_cacheoff/1/W1/non_app_share | 0.05 | 0.05 | 0.05 | none |
| spinup_cacheoff/1/W1/open/B/p50 | 1.00 | 1.00 | 1.00 | none |
| spinup_cacheoff/1/W1/open/B/p99 | 1.00 | 1.00 | 1.00 | none |
| spinup_cacheoff/1/W1/pg_share | 0.20 | 0.20 | 0.20 | none |
| spinup_cacheoff/1/W1/pg_us_per_req | 33.2 | 33.3 | 33.3 | none |
| spinup_cacheoff/1/W1/rows_per_req | 0.00 | 0.00 | 0.00 | none |
| spinup_cacheoff/1/W1/saturation | 12,000 | 12,020 | 12,040 | none |
| spinup_cacheoff/1/W1/start_ms | 24.0 | 25.0 | 26.0 | none |
| spinup_cacheoff/1/W1/statements_per_req | 0.00 | 0.00 | 0.00 | none |
| spinup_cacheoff/1/W1/time_to_steady_s | 5.00 | 5.00 | 5.00 | none |
| spinup_cacheoff/1/W1/wal_bytes_per_req | 0.00 | 0.00 | 0.00 | none |
| spinup_cacheoff/1/W1/xacts_per_req | 0.00 | 0.00 | 0.00 | none |
| spinup_cacheoff/1/W2/app_us_per_req | 157 | 158 | 158 | none |
| spinup_cacheoff/1/W2/lg_us_per_req | 49.7 | 49.8 | 50.0 | none |
| spinup_cacheoff/1/W2/memory/idle_anon | 6,000,000 | 6,000,000 | 6,000,000 | none |
| spinup_cacheoff/1/W2/memory/idle_current | 10,000,000 | 10,000,000 | 10,000,000 | none |
| spinup_cacheoff/1/W2/memory/peak | 12,000,000 | 12,000,000 | 12,000,000 | none |
| spinup_cacheoff/1/W2/memory/warm_anon | 7,000,000 | 7,000,000 | 7,000,000 | none |
| spinup_cacheoff/1/W2/memory/warm_current | 11,000,000 | 11,000,000 | 11,000,000 | none |
| spinup_cacheoff/1/W2/non_app_share | 0.05 | 0.05 | 0.05 | none |
| spinup_cacheoff/1/W2/open/A/p50 | 1.00 | 1.00 | 1.00 | none |
| spinup_cacheoff/1/W2/open/A/p99 | 1.00 | 1.00 | 1.00 | none |
| spinup_cacheoff/1/W2/open/B/p50 | 1.00 | 1.00 | 1.00 | none |
| spinup_cacheoff/1/W2/open/B/p99 | 1.00 | 1.00 | 1.00 | none |
| spinup_cacheoff/1/W2/open/C/p50 | 1.00 | 1.00 | 1.00 | none |
| spinup_cacheoff/1/W2/open/C/p99 | 1.00 | 1.00 | 1.00 | none |
| spinup_cacheoff/1/W2/pg_share | 0.20 | 0.20 | 0.20 | none |
| spinup_cacheoff/1/W2/pg_us_per_req | 66.2 | 66.4 | 66.7 | none |
| spinup_cacheoff/1/W2/rows_per_req | 50.0 | 50.0 | 50.0 | none |
| spinup_cacheoff/1/W2/saturation | 6,000 | 6,020 | 6,040 | none |
| spinup_cacheoff/1/W2/start_ms | 24.0 | 25.0 | 26.0 | none |
| spinup_cacheoff/1/W2/statements_per_req | 2.00 | 2.00 | 2.00 | none |
| spinup_cacheoff/1/W2/time_to_steady_s | 5.00 | 5.00 | 5.00 | none |
| spinup_cacheoff/1/W2/wal_bytes_per_req | 0.00 | 0.00 | 0.00 | none |
| spinup_cacheoff/1/W2/xacts_per_req | 1.00 | 1.00 | 1.00 | none |
| spinup_cacheoff/2/W1/app_us_per_req | 79.0 | 79.1 | 79.2 | none |
| spinup_cacheoff/2/W1/lg_us_per_req | 12.5 | 12.5 | 12.5 | none |
| spinup_cacheoff/2/W1/memory/idle_anon | 6,000,000 | 6,000,000 | 6,000,000 | none |
| spinup_cacheoff/2/W1/memory/idle_current | 10,000,000 | 10,000,000 | 10,000,000 | none |
| spinup_cacheoff/2/W1/memory/peak | 12,000,000 | 12,000,000 | 12,000,000 | none |
| spinup_cacheoff/2/W1/memory/warm_anon | 7,000,000 | 7,000,000 | 7,000,000 | none |
| spinup_cacheoff/2/W1/memory/warm_current | 11,000,000 | 11,000,000 | 11,000,000 | none |
| spinup_cacheoff/2/W1/non_app_share | 0.05 | 0.05 | 0.05 | none |
| spinup_cacheoff/2/W1/open/B/p50 | 1.00 | 1.00 | 1.00 | none |
| spinup_cacheoff/2/W1/open/B/p99 | 1.00 | 1.00 | 1.00 | none |
| spinup_cacheoff/2/W1/pg_share | 0.20 | 0.20 | 0.20 | none |
| spinup_cacheoff/2/W1/pg_us_per_req | 16.6 | 16.7 | 16.7 | none |
| spinup_cacheoff/2/W1/rows_per_req | 0.00 | 0.00 | 0.00 | none |
| spinup_cacheoff/2/W1/saturation | 24,000 | 24,020 | 24,040 | none |
| spinup_cacheoff/2/W1/start_ms | 24.0 | 25.0 | 26.0 | none |
| spinup_cacheoff/2/W1/statements_per_req | 0.00 | 0.00 | 0.00 | none |
| spinup_cacheoff/2/W1/time_to_steady_s | 5.00 | 5.00 | 5.00 | none |
| spinup_cacheoff/2/W1/wal_bytes_per_req | 0.00 | 0.00 | 0.00 | none |
| spinup_cacheoff/2/W1/xacts_per_req | 0.00 | 0.00 | 0.00 | none |
| spinup_cacheoff/2/W2/app_us_per_req | 158 | 158 | 158 | none |
| spinup_cacheoff/2/W2/lg_us_per_req | 24.9 | 25.0 | 25.0 | none |
| spinup_cacheoff/2/W2/memory/idle_anon | 6,000,000 | 6,000,000 | 6,000,000 | none |
| spinup_cacheoff/2/W2/memory/idle_current | 10,000,000 | 10,000,000 | 10,000,000 | none |
| spinup_cacheoff/2/W2/memory/peak | 12,000,000 | 12,000,000 | 12,000,000 | none |
| spinup_cacheoff/2/W2/memory/warm_anon | 7,000,000 | 7,000,000 | 7,000,000 | none |
| spinup_cacheoff/2/W2/memory/warm_current | 11,000,000 | 11,000,000 | 11,000,000 | none |
| spinup_cacheoff/2/W2/non_app_share | 0.05 | 0.05 | 0.05 | none |
| spinup_cacheoff/2/W2/open/A/p50 | 1.00 | 1.00 | 1.00 | none |
| spinup_cacheoff/2/W2/open/A/p99 | 1.00 | 1.00 | 1.00 | none |
| spinup_cacheoff/2/W2/open/B/p50 | 1.00 | 1.00 | 1.00 | none |
| spinup_cacheoff/2/W2/open/B/p99 | 1.00 | 1.00 | 1.00 | none |
| spinup_cacheoff/2/W2/open/C/p50 | 1.00 | 1.00 | 1.00 | none |
| spinup_cacheoff/2/W2/open/C/p99 | 1.00 | 1.00 | 1.00 | none |
| spinup_cacheoff/2/W2/pg_share | 0.20 | 0.20 | 0.20 | none |
| spinup_cacheoff/2/W2/pg_us_per_req | 33.2 | 33.3 | 33.3 | none |
| spinup_cacheoff/2/W2/rows_per_req | 50.0 | 50.0 | 50.0 | none |
| spinup_cacheoff/2/W2/saturation | 12,000 | 12,020 | 12,040 | none |
| spinup_cacheoff/2/W2/start_ms | 24.0 | 25.0 | 26.0 | none |
| spinup_cacheoff/2/W2/statements_per_req | 2.00 | 2.00 | 2.00 | none |
| spinup_cacheoff/2/W2/time_to_steady_s | 5.00 | 5.00 | 5.00 | none |
| spinup_cacheoff/2/W2/wal_bytes_per_req | 0.00 | 0.00 | 0.00 | none |
| spinup_cacheoff/2/W2/xacts_per_req | 1.00 | 1.00 | 1.00 | none |

| Placement | Spread | Repeat spread | Flag |
|---|---|---|---|
| spinup/1/W1 | 0.00 | 40.0 | False |
| spinup/1/W2 | 0.00 | 40.0 | False |
| spinup/2/W1 | not run (both placements required) | not run (both placements required) | n/a (both placements required) |
| spinup/2/W2 | not run (both placements required) | not run (both placements required) | n/a (both placements required) |
| spinup_cacheoff/1/W1 | 0.00 | 40.0 | False |
| spinup_cacheoff/1/W2 | 0.00 | 40.0 | False |
| spinup_cacheoff/2/W1 | not run (both placements required) | not run (both placements required) | n/a (both placements required) |
| spinup_cacheoff/2/W2 | not run (both placements required) | not run (both placements required) | n/a (both placements required) |

The errors count every answer that is not good in the kept windows: transport errors, status codes other than 2xx, and body mismatches with the expect file. Saturation req/s counts only the good answers.

| Row | Errors |
|---|---|
| spinup/1/W1 | 0 |
| spinup/1/W2 | 0 |
| spinup/2/W1 | 0 |
| spinup/2/W2 | 0 |
| spinup_cacheoff/1/W1 | 0 |
| spinup_cacheoff/1/W2 | 0 |
| spinup_cacheoff/2/W1 | 0 |
| spinup_cacheoff/2/W2 | 0 |

Drift flag: False.

No dropped or marked windows.
