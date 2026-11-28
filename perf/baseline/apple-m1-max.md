# spinup performance result

- Commit: 184d9adeb09ff08fa76863c4539d8f2c5dea6d87
- Started: 2026-11-28T00:16:03-06:00; finished: 2026-11-28T00:54:13-06:00
- Machine: Apple M1 Max, 10 cores, 64 GiB, macOS 26.4.1 (arm64)
- Go: go version go1.27.4 darwin/arm64; GOFLAGS: `-p=4`; os.nice(10) for the whole perf process
- Repository: 184d9adeb09f (HEAD)
- Scenario: 20 resources; cli suite `new --api-only --modules ci,jobs,mail`; app suite `new --modules ci,auth,jobs,mail`
- Load gate: wait while load1 >= 4.5 (at most 900 s for one series, 3600 s for the run)

## CLI suite

Load before: 4.11, after: 4.09; duration 53.4 s

| metric | unit | better | median | p90 | n |
|---|---|---|---|---|---|
| cli_binary_size | MB | lower | 21.6 |  | 1 |
| help_time | ms | lower | 13.0 | 14.0 | 30 |
| version_time | ms | lower | 13.0 | 14.2 | 30 |
| new_time | ms | lower | 45.6 | 51.7 | 10 |
| gen_one_resource_nodb_time | ms | lower | 107 | 118 | 10 |
| gen_resources_nodb_time | s | lower | 3.69 | 3.87 | 3 |
| upgrade_noop_time | ms | lower | 42.8 | 45.1 | 10 |
| db_migrate_time | ms | lower | 378 | 814 | 5 |
| peak_rss_new | MiB | lower | 25.6 | 26.3 | 5 |

<details><summary>Notes</summary>

- **cli_binary_size**: the stripped CLI (go build -trimpath -ldflags '-s -w' ./cmd/spinup)
- **help_time**: spinup --help, process wall time; n=30 after 1 warm-up discarded; load 4.11 -> 4.11
- **version_time**: spinup version, process wall time; n=30 after 1 warm-up discarded; load 4.11 -> 4.11
- **new_time**: spinup new --api-only --modules ci,jobs,mail --no-git in an empty dir; n=10 after 1 warm-up discarded; load 4.11 -> 4.11
- **gen_one_resource_nodb_time**: spinup g resource todo title:string done:bool due:date? priority:enum:low\|normal\|high --api-only in a new API-only app (the app is created before the timer); generation only: the .env files are hidden and DATABASE_URL is unset, so `g resource` skips its database post-steps; n=10 after 1 warm-up discarded; load 4.11 -> 4.11
- **gen_resources_nodb_time**: spinup g resource --api-only for the 20 resources of scripts/perf/resources.txt, summed process time (the app is created before the timer); generation only: the .env files are hidden and DATABASE_URL is unset, so `g resource` skips its database post-steps; n=3 after 1 warm-up discarded; load 4.11 -> 4.24
- **upgrade_noop_time**: spinup upgrade --offline on a new git app with no template change; n=10 after 1 warm-up discarded; load 4.24 -> 4.24
- **db_migrate_time**: spinup db migrate on the 20-resource API-only app, a new database for each sample. It runs `go run ./cmd/api migrate up`, so the link is included (the build cache is warm after the warm-up); n=5 after 1 warm-up discarded; load 4.27 -> 4.09
- **peak_rss_new**: maximum resident set size of spinup new --api-only, /usr/bin/time (children included); n=5 after 1 warm-up discarded; load 4.09 -> 4.09

</details>

## Generated app suite

Load before: 4.09, after: 4.45; duration 1596.2 s

| metric | unit | better | median | p90 | n |
|---|---|---|---|---|---|
| app_cold_build | s | lower | 12.5 | 12.6 | 2 |
| app_incremental_build | s | lower | 1.29 | 1.34 | 5 |
| app_release_build_time | s | lower | 11.8 |  | 1 |
| app_release_binary_size | MB | lower | 28.4 |  | 1 |
| app_start_to_healthz | ms | lower | 14.5 | 15.6 | 20 |
| app_rps_healthz | req/s | higher | 66,938 | 71,508 | 3 |
| app_latency_p50_healthz (info) | ms | lower | 0.36 | 0.39 | 3 |
| app_latency_p90_healthz (info) | ms | lower | 0.93 | 1.00 | 3 |
| app_latency_p99_healthz (info) | ms | lower | 2.10 | 2.35 | 3 |
| app_latency_p999_healthz (info) | ms | lower | 3.73 | 4.60 | 3 |
| app_rps_list | req/s | higher | 4,555 | 4,934 | 3 |
| app_latency_p50_list (info) | ms | lower | 6.66 | 6.94 | 3 |
| app_latency_p90_list (info) | ms | lower | 9.06 | 9.33 | 3 |
| app_latency_p99_list (info) | ms | lower | 13.6 | 14.2 | 3 |
| app_latency_p999_list (info) | ms | lower | 34.9 | 42.4 | 3 |
| app_idle_rss | MiB | lower | 22.3 | 22.4 | 3 |
| app_rss_after_load | MiB | lower | 47.2 | 47.9 | 3 |
| app_login_latency | ms | lower | 46.3 | 47.7 | 20 |

<details><summary>Notes</summary>

- **app_cold_build**: go build -o <bin> ./cmd/api with a new empty GOCACHE (the standard library compiles too); the modules are already downloaded. No warm-up, because a warm-up is another cold build; n=2 after 0 warm-up discarded; load 4.0 -> 9.17
- **app_incremental_build**: go build after a one-string edit in api/internal/routes/perf_mark.go: the routes package compiles again, and the binary links again; n=5 after 1 warm-up discarded; load 4.49 -> 4.97
- **app_release_build_time**: cold release build as the Dockerfile builds it: CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" with a new GOCACHE. One sample: the binary is also the one of the runtime metrics; n=1 after 0 warm-up discarded; load 4.27 -> 6.83
- **app_release_binary_size**: the binary of app_release_build_time (stripped, the host target)
- **app_start_to_healthz**: release binary, SPINUP_ENV=production, a migrated database; spawn to the first 200 from /healthz, polled every 2 ms with a new connection; n=20 after 1 warm-up discarded; load 4.33 -> 4.47
- **app_rps_healthz**: GET /healthz. scripts/perf/loadgen -c 32 -d 5s -warmup 1s (keep-alive, the client runs on all cores of the same machine) against the release binary; one new server for each sample; n=3 after 1 warm-up discarded; load 4.47 -> 12.88
- **app_latency_p50_healthz**: GET /healthz, 32 concurrent. scripts/perf/loadgen -c 32 -d 5s -warmup 1s (keep-alive, the client runs on all cores of the same machine) against the release binary; one new server for each sample
- **app_latency_p50_healthz** is informational: the same load run as the req/s metric; latency percentiles are noisy on a shared machine
- **app_latency_p90_healthz**: GET /healthz, 32 concurrent. scripts/perf/loadgen -c 32 -d 5s -warmup 1s (keep-alive, the client runs on all cores of the same machine) against the release binary; one new server for each sample
- **app_latency_p90_healthz** is informational: the same load run as the req/s metric; latency percentiles are noisy on a shared machine
- **app_latency_p99_healthz**: GET /healthz, 32 concurrent. scripts/perf/loadgen -c 32 -d 5s -warmup 1s (keep-alive, the client runs on all cores of the same machine) against the release binary; one new server for each sample
- **app_latency_p99_healthz** is informational: the same load run as the req/s metric; latency percentiles are noisy on a shared machine
- **app_latency_p999_healthz**: GET /healthz, 32 concurrent. scripts/perf/loadgen -c 32 -d 5s -warmup 1s (keep-alive, the client runs on all cores of the same machine) against the release binary; one new server for each sample
- **app_latency_p999_healthz** is informational: the same load run as the req/s metric; latency percentiles are noisy on a shared machine
- **app_rps_list**: GET /api/notes?limit=50 with the session cookie of the perf user: one session lookup and a list of 50 rows as JSON (100 seeded rows of that user). scripts/perf/loadgen -c 32 -d 5s -warmup 1s (keep-alive, the client runs on all cores of the same machine) against the release binary; one new server for each sample
- **app_latency_p50_list**: GET /api/notes?limit=50 with the session cookie of the perf user: one session lookup and a list of 50 rows as JSON (100 seeded rows of that user). scripts/perf/loadgen -c 32 -d 5s -warmup 1s (keep-alive, the client runs on all cores of the same machine) against the release binary; one new server for each sample
- **app_latency_p50_list** is informational: the same load run as the req/s metric; latency percentiles are noisy on a shared machine
- **app_latency_p90_list**: GET /api/notes?limit=50 with the session cookie of the perf user: one session lookup and a list of 50 rows as JSON (100 seeded rows of that user). scripts/perf/loadgen -c 32 -d 5s -warmup 1s (keep-alive, the client runs on all cores of the same machine) against the release binary; one new server for each sample
- **app_latency_p90_list** is informational: the same load run as the req/s metric; latency percentiles are noisy on a shared machine
- **app_latency_p99_list**: GET /api/notes?limit=50 with the session cookie of the perf user: one session lookup and a list of 50 rows as JSON (100 seeded rows of that user). scripts/perf/loadgen -c 32 -d 5s -warmup 1s (keep-alive, the client runs on all cores of the same machine) against the release binary; one new server for each sample
- **app_latency_p99_list** is informational: the same load run as the req/s metric; latency percentiles are noisy on a shared machine
- **app_latency_p999_list**: GET /api/notes?limit=50 with the session cookie of the perf user: one session lookup and a list of 50 rows as JSON (100 seeded rows of that user). scripts/perf/loadgen -c 32 -d 5s -warmup 1s (keep-alive, the client runs on all cores of the same machine) against the release binary; one new server for each sample
- **app_latency_p999_list** is informational: the same load run as the req/s metric; latency percentiles are noisy on a shared machine
- **app_idle_rss**: ps RSS 2 s after the first 200 from /healthz, before any load
- **app_rss_after_load**: ps RSS right after the two load runs (the Go runtime may keep freed pages). The server never ran a login, so the argon2id buffer is not in this number
- **app_login_latency**: POST /api/auth/login for the perf user, sequential, one keep-alive connection, the release binary (one argon2id check each; the loopback client is exempt from the rate limit); n=20 after 1 warm-up discarded; load 4.45 -> 4.45

</details>

## Go benchmarks suite

Load before: 4.45, after: 5.38; duration 386.7 s

| metric | unit | better | median | p90 | n |
|---|---|---|---|---|---|
| internal/devloop BenchmarkWatcherPoll ns/op | ns/op | lower | 423,695 | 426,949 | 6 |
| internal/devloop BenchmarkWatcherPoll B/op (deterministic) | B/op | lower | 64,728 | 64,730 | 6 |
| internal/devloop BenchmarkWatcherPoll allocs/op (deterministic) | allocs/op | lower | 475 | 475 | 6 |
| internal/gen/openapi BenchmarkBundleTwentyResources ns/op | ns/op | lower | 1,187,696 | 1,211,623 | 6 |
| internal/gen/openapi BenchmarkBundleTwentyResources B/op (deterministic) | B/op | lower | 593,208 | 593,224 | 6 |
| internal/gen/openapi BenchmarkBundleTwentyResources allocs/op (deterministic) | allocs/op | lower | 2,560 | 2,560 | 6 |
| internal/manifest BenchmarkLockReadValidateWrite ns/op | ns/op | lower | 6,290,349 | 6,471,759 | 6 |
| internal/manifest BenchmarkLockReadValidateWrite B/op (deterministic) | B/op | lower | 302,324 | 303,851 | 6 |
| internal/manifest BenchmarkLockReadValidateWrite allocs/op (deterministic) | allocs/op | lower | 2,448 | 2,450 | 6 |
| internal/render BenchmarkRenderAPI ns/op | ns/op | lower | 670,472 | 677,616 | 6 |
| internal/render BenchmarkRenderAPI B/op (deterministic) | B/op | lower | 1,155,205 | 1,155,375 | 6 |
| internal/render BenchmarkRenderAPI allocs/op (deterministic) | allocs/op | lower | 5,022 | 5,022 | 6 |
| internal/vfs BenchmarkDiff40 ns/op | ns/op | lower | 1,874,338 | 1,896,650 | 6 |
| internal/vfs BenchmarkDiff40 B/op (deterministic) | B/op | lower | 146,386 | 146,394 | 6 |
| internal/vfs BenchmarkDiff40 allocs/op (deterministic) | allocs/op | lower | 1,546 | 1,546 | 6 |
| internal/vfs BenchmarkApply40 ns/op | ns/op | lower | 30,577,968 | 32,459,743 | 6 |
| internal/vfs BenchmarkApply40 B/op (deterministic) | B/op | lower | 1,571,068 | 1,571,163 | 6 |
| internal/vfs BenchmarkApply40 allocs/op (deterministic) | allocs/op | lower | 2,452 | 2,453 | 6 |
| kit/app BenchmarkMiddlewareChain/generated ns/op | ns/op | lower | 2,862 | 2,878 | 6 |
| kit/app BenchmarkMiddlewareChain/generated B/op (deterministic) | B/op | lower | 2,194 | 2,194 | 6 |
| kit/app BenchmarkMiddlewareChain/generated allocs/op (deterministic) | allocs/op | lower | 26.0 | 26.0 | 6 |
| kit/app BenchmarkMiddlewareChain/provided ns/op | ns/op | lower | 2,542 | 2,555 | 6 |
| kit/app BenchmarkMiddlewareChain/provided B/op (deterministic) | B/op | lower | 2,162 | 2,162 | 6 |
| kit/app BenchmarkMiddlewareChain/provided allocs/op (deterministic) | allocs/op | lower | 25.0 | 25.0 | 6 |
| kit/app BenchmarkHealth ns/op | ns/op | lower | 2,085 | 2,092 | 6 |
| kit/app BenchmarkHealth B/op (deterministic) | B/op | lower | 2,704 | 2,704 | 6 |
| kit/app BenchmarkHealth allocs/op (deterministic) | allocs/op | lower | 29.0 | 29.0 | 6 |
| kit/app BenchmarkSPAAsset ns/op | ns/op | lower | 34,505 | 36,708 | 6 |
| kit/app BenchmarkSPAAsset B/op (deterministic) | B/op | lower | 135,322 | 135,326 | 6 |
| kit/app BenchmarkSPAAsset allocs/op (deterministic) | allocs/op | lower | 48.0 | 48.0 | 6 |
| kit/app BenchmarkSPAIndex ns/op | ns/op | lower | 5,156 | 5,227 | 6 |
| kit/app BenchmarkSPAIndex B/op (deterministic) | B/op | lower | 4,270 | 4,270 | 6 |
| kit/app BenchmarkSPAIndex allocs/op (deterministic) | allocs/op | lower | 48.0 | 48.0 | 6 |
| kit/app BenchmarkSPAAssetBrotli ns/op | ns/op | lower | 5,357 | 5,536 | 6 |
| kit/app BenchmarkSPAAssetBrotli B/op (deterministic) | B/op | lower | 4,230 | 4,230 | 6 |
| kit/app BenchmarkSPAAssetBrotli allocs/op (deterministic) | allocs/op | lower | 48.0 | 48.0 | 6 |
| kit/app BenchmarkSPAIndexBrotli ns/op | ns/op | lower | 5,358 | 5,422 | 6 |
| kit/app BenchmarkSPAIndexBrotli B/op (deterministic) | B/op | lower | 4,286 | 4,286 | 6 |
| kit/app BenchmarkSPAIndexBrotli allocs/op (deterministic) | allocs/op | lower | 50.0 | 50.0 | 6 |
| kit/auth BenchmarkTake ns/op | ns/op | lower | 22.6 | 22.6 | 6 |
| kit/auth BenchmarkTake B/op (deterministic) | B/op | lower | 1.00 | 1.00 | 6 |
| kit/auth BenchmarkTake allocs/op (deterministic) | allocs/op | lower | 0.00 | 0.00 | 6 |
| kit/auth BenchmarkSessionDecode/Gob ns/op | ns/op | lower | 9,583 | 9,635 | 6 |
| kit/auth BenchmarkSessionDecode/Gob B/op (deterministic) | B/op | lower | 8,392 | 8,392 | 6 |
| kit/auth BenchmarkSessionDecode/Gob allocs/op (deterministic) | allocs/op | lower | 190 | 190 | 6 |
| kit/auth BenchmarkSessionDecode/Cached ns/op | ns/op | lower | 123 | 124 | 6 |
| kit/auth BenchmarkSessionDecode/Cached B/op (deterministic) | B/op | lower | 336 | 336 | 6 |
| kit/auth BenchmarkSessionDecode/Cached allocs/op (deterministic) | allocs/op | lower | 2.00 | 2.00 | 6 |
| kit/auth BenchmarkSessionDecode/CachedParallel ns/op | ns/op | lower | 234 | 235 | 6 |
| kit/auth BenchmarkSessionDecode/CachedParallel B/op (deterministic) | B/op | lower | 336 | 336 | 6 |
| kit/auth BenchmarkSessionDecode/CachedParallel allocs/op (deterministic) | allocs/op | lower | 2.00 | 2.00 | 6 |
| kit/httpx BenchmarkDecodeJSON/Resource/DecodeJSON ns/op | ns/op | lower | 846 | 852 | 6 |
| kit/httpx BenchmarkDecodeJSON/Resource/DecodeJSON MB/s | MB/s | higher | 325 | 326 | 6 |
| kit/httpx BenchmarkDecodeJSON/Resource/DecodeJSON B/op (deterministic) | B/op | lower | 112 | 112 | 6 |
| kit/httpx BenchmarkDecodeJSON/Resource/DecodeJSON allocs/op (deterministic) | allocs/op | lower | 3.00 | 3.00 | 6 |
| kit/httpx BenchmarkDecodeJSON/Resource/UnmarshalRead ns/op | ns/op | lower | 785 | 786 | 6 |
| kit/httpx BenchmarkDecodeJSON/Resource/UnmarshalRead MB/s | MB/s | higher | 350 | 350 | 6 |
| kit/httpx BenchmarkDecodeJSON/Resource/UnmarshalRead B/op (deterministic) | B/op | lower | 112 | 112 | 6 |
| kit/httpx BenchmarkDecodeJSON/Resource/UnmarshalRead allocs/op (deterministic) | allocs/op | lower | 3.00 | 3.00 | 6 |
| kit/httpx BenchmarkDecodeJSON/Resource/UnmarshalDecode ns/op | ns/op | lower | 1,511 | 1,529 | 6 |
| kit/httpx BenchmarkDecodeJSON/Resource/UnmarshalDecode MB/s | MB/s | higher | 182 | 183 | 6 |
| kit/httpx BenchmarkDecodeJSON/Resource/UnmarshalDecode B/op (deterministic) | B/op | lower | 6,080 | 6,080 | 6 |
| kit/httpx BenchmarkDecodeJSON/Resource/UnmarshalDecode allocs/op (deterministic) | allocs/op | lower | 14.0 | 14.0 | 6 |
| kit/httpx BenchmarkDecodeJSON/Resource/V1 ns/op | ns/op | lower | 1,517 | 1,562 | 6 |
| kit/httpx BenchmarkDecodeJSON/Resource/V1 MB/s | MB/s | higher | 181 | 183 | 6 |
| kit/httpx BenchmarkDecodeJSON/Resource/V1 B/op (deterministic) | B/op | lower | 1,578 | 1,578 | 6 |
| kit/httpx BenchmarkDecodeJSON/Resource/V1 allocs/op (deterministic) | allocs/op | lower | 12.0 | 12.0 | 6 |
| kit/httpx BenchmarkDecodeJSON/64KiB/DecodeJSON ns/op | ns/op | lower | 50,622 | 50,810 | 6 |
| kit/httpx BenchmarkDecodeJSON/64KiB/DecodeJSON MB/s | MB/s | higher | 1,295 | 1,302 | 6 |
| kit/httpx BenchmarkDecodeJSON/64KiB/DecodeJSON B/op (deterministic) | B/op | lower | 65,732 | 65,762 | 6 |
| kit/httpx BenchmarkDecodeJSON/64KiB/DecodeJSON allocs/op (deterministic) | allocs/op | lower | 4.00 | 4.00 | 6 |
| kit/httpx BenchmarkDecodeJSON/64KiB/UnmarshalRead ns/op | ns/op | lower | 49,920 | 49,978 | 6 |
| kit/httpx BenchmarkDecodeJSON/64KiB/UnmarshalRead MB/s | MB/s | higher | 1,313 | 1,318 | 6 |
| kit/httpx BenchmarkDecodeJSON/64KiB/UnmarshalRead B/op (deterministic) | B/op | lower | 65,740 | 65,766 | 6 |
| kit/httpx BenchmarkDecodeJSON/64KiB/UnmarshalRead allocs/op (deterministic) | allocs/op | lower | 4.00 | 4.00 | 6 |
| kit/httpx BenchmarkDecodeJSON/64KiB/UnmarshalDecode ns/op | ns/op | lower | 63,500 | 64,110 | 6 |
| kit/httpx BenchmarkDecodeJSON/64KiB/UnmarshalDecode MB/s | MB/s | higher | 1,032 | 1,036 | 6 |
| kit/httpx BenchmarkDecodeJSON/64KiB/UnmarshalDecode B/op (deterministic) | B/op | lower | 201,952 | 201,953 | 6 |
| kit/httpx BenchmarkDecodeJSON/64KiB/UnmarshalDecode allocs/op (deterministic) | allocs/op | lower | 22.0 | 22.0 | 6 |
| kit/httpx BenchmarkDecodeJSON/64KiB/V1 ns/op | ns/op | lower | 149,344 | 150,579 | 6 |
| kit/httpx BenchmarkDecodeJSON/64KiB/V1 MB/s | MB/s | higher | 439 | 441 | 6 |
| kit/httpx BenchmarkDecodeJSON/64KiB/V1 B/op (deterministic) | B/op | lower | 197,343 | 197,362 | 6 |
| kit/httpx BenchmarkDecodeJSON/64KiB/V1 allocs/op (deterministic) | allocs/op | lower | 20.0 | 20.0 | 6 |
| kit/httpx BenchmarkCheckJSONBody ns/op | ns/op | lower | 1,046 | 1,050 | 6 |
| kit/httpx BenchmarkCheckJSONBody MB/s | MB/s | higher | 263 | 265 | 6 |
| kit/httpx BenchmarkCheckJSONBody B/op (deterministic) | B/op | lower | 1,000 | 1,000 | 6 |
| kit/httpx BenchmarkCheckJSONBody allocs/op (deterministic) | allocs/op | lower | 8.00 | 8.00 | 6 |
| kit/httpx BenchmarkWriteJSON ns/op | ns/op | lower | 796 | 806 | 6 |
| kit/httpx BenchmarkWriteJSON B/op (deterministic) | B/op | lower | 1,400 | 1,400 | 6 |
| kit/httpx BenchmarkWriteJSON allocs/op (deterministic) | allocs/op | lower | 15.0 | 15.0 | 6 |
| kit/logx BenchmarkAccessLine/Plain ns/op | ns/op | lower | 1,388 | 1,395 | 6 |
| kit/logx BenchmarkAccessLine/Plain B/op (deterministic) | B/op | lower | 144 | 144 | 6 |
| kit/logx BenchmarkAccessLine/Plain allocs/op (deterministic) | allocs/op | lower | 4.00 | 4.00 | 6 |
| kit/logx BenchmarkAccessLine/URL ns/op | ns/op | lower | 3,164 | 3,200 | 6 |
| kit/logx BenchmarkAccessLine/URL B/op (deterministic) | B/op | lower | 322 | 323 | 6 |
| kit/logx BenchmarkAccessLine/URL allocs/op (deterministic) | allocs/op | lower | 10.0 | 10.0 | 6 |
| kit/x/flags BenchmarkResolve ns/op | ns/op | lower | 55.8 | 56.2 | 6 |
| kit/x/flags BenchmarkResolve B/op (deterministic) | B/op | lower | 0.00 | 0.00 | 6 |
| kit/x/flags BenchmarkResolve allocs/op (deterministic) | allocs/op | lower | 0.00 | 0.00 | 6 |
| kit/x/flags BenchmarkEnabled/no_override ns/op | ns/op | lower | 65.1 | 65.7 | 6 |
| kit/x/flags BenchmarkEnabled/no_override B/op (deterministic) | B/op | lower | 0.00 | 0.00 | 6 |
| kit/x/flags BenchmarkEnabled/no_override allocs/op (deterministic) | allocs/op | lower | 0.00 | 0.00 | 6 |
| kit/x/flags BenchmarkEnabled/override_table_active ns/op | ns/op | lower | 75.0 | 75.6 | 6 |
| kit/x/flags BenchmarkEnabled/override_table_active B/op (deterministic) | B/op | lower | 0.00 | 0.00 | 6 |
| kit/x/flags BenchmarkEnabled/override_table_active allocs/op (deterministic) | allocs/op | lower | 0.00 | 0.00 | 6 |
| kit/x/live BenchmarkFanout1000 ns/op | ns/op | lower | 41,984 | 42,202 | 6 |
| kit/x/live BenchmarkFanout1000 B/op (deterministic) | B/op | lower | 0.00 | 0.00 | 6 |
| kit/x/live BenchmarkFanout1000 allocs/op (deterministic) | allocs/op | lower | 0.00 | 0.00 | 6 |

## web suite

Load before: 5.38, after: 5.14; duration 250.1 s

| metric | unit | better | median | p90 | n |
|---|---|---|---|---|---|
| web_bundle_raw_bytes (deterministic) | B | lower | 627,032 |  | 1 |
| web_bundle_br_bytes (deterministic) | B | lower | 172,938 |  | 1 |
| web_bundle_gz_bytes (deterministic) | B | lower | 201,289 |  | 1 |
| web_first_load_br_bytes_login (deterministic) | B | lower | 101,863 |  | 1 |
| embed_binary_size (deterministic) | B | lower | 37,395,810 |  | 1 |
| embed_index_rps | req/s | higher | 48,654 | 48,728 | 3 |
| web_build_time | s | lower | 3.45 | 3.45 | 3 |

<details><summary>Notes</summary>

- **web_bundle_raw_bytes**: scripts/perf/bundle.py measure: 39 .js and .css files under _app/immutable of the SPA build (web/build of bun --bun run build); the .br and .gz siblings are summed apart. Largest: _app/immutable/chunks/iqoEfnyT.js 126520, _app/immutable/chunks/DTcXu-vf.js 70898, _app/immutable/chunks/CAxyzEnq.js 67950, _app/immutable/assets/0.DfvsGcTZ.css 67607, _app/immutable/chunks/Dxxg3YP4.js 55789
- **web_bundle_br_bytes**: scripts/perf/bundle.py measure: 39 .js and .css files under _app/immutable of the SPA build (web/build of bun --bun run build); the .br and .gz siblings are summed apart. Largest: _app/immutable/chunks/iqoEfnyT.js 126520, _app/immutable/chunks/DTcXu-vf.js 70898, _app/immutable/chunks/CAxyzEnq.js 67950, _app/immutable/assets/0.DfvsGcTZ.css 67607, _app/immutable/chunks/Dxxg3YP4.js 55789
- **web_bundle_gz_bytes**: scripts/perf/bundle.py measure: 39 .js and .css files under _app/immutable of the SPA build (web/build of bun --bun run build); the .br and .gz siblings are summed apart. Largest: _app/immutable/chunks/iqoEfnyT.js 126520, _app/immutable/chunks/DTcXu-vf.js 70898, _app/immutable/chunks/CAxyzEnq.js 67950, _app/immutable/assets/0.DfvsGcTZ.css 67607, _app/immutable/chunks/Dxxg3YP4.js 55789
- **web_first_load_br_bytes_login**: the brotli bytes of the 21 modulepreload and script targets of index.html, which the embed binary answers for the anonymous GET /login (the plain size when a file has no .br sibling); CSS and lazy route chunks not counted
- **embed_binary_size**: api/bin/api of spinup build (modules ci,auth and the note resource; go build -tags embedweb -trimpath, not stripped) with the precompressed web files inside
- **embed_index_rps**: GET / with Accept-Encoding: br, gzip against the embed binary (SPINUP_ENV=production, LOG_LEVEL=info): index.html.br from the embedded file index. loadgen -c 32 -d 5s -warmup 1s; one server for all samples; n=3 after 1 warm-up discarded; load 4.4 -> 8.17
- **web_build_time**: bun --bun run build (bun 1.4.2: vite build with adapter-static and precompress) of the generated app after the setup build of spinup build, with the packages installed; n=3 after 0 warm-up discarded; load 4.33 -> 5.14

</details>

## Run notes

- Load gate: 18 gates, 0 timed out (the series then ran under load).

