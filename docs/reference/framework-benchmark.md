---
title: Framework benchmark
parent: Reference
nav_order: 10
---

# Framework benchmark

**Preliminary.** The run status is paused (8 of 50 units). Some rows are not verified. Labels mark this result as not for publication.

Placeholder fixture. These synthetic numbers are not for publication.

W2 measures an authenticated list request on 1 core and on 2 cores.
See [ADR 0042](https://github.com/stopyellingatme/spinup/blob/105622ff105622ff105622ff105622ff105622ff/docs/adr/0042-framework-comparison.md#21-reporting) for the test design.
The machine uses Apple M1 Max and macOS.
This result measures cost on this setup. It does not rank frameworks in general.

Numbers from commit 105622ff1056 (2026-11-28).

| Framework | Data path | W2 req/s 1 core | W2 req/s 2 cores | Scaling | p99 ms at rate A (1 core / 2 cores) | Label |
|---|---|---|---|---|---|---|
| spinup | idiomatic | 6,020 (6,000-6,040) | 12,020 (12,000-12,040) | 2.00x, per core 6,020 / 6,010 | 1.00 / 1.00 | CPU bound, non-app share |
| django | idiomatic | 6,020 (6,000-6,040) | not run (core count) | not run (both core counts required) | 1.00 / not run (core count) | 1c: CPU bound, non-app share, 2c: none |
| spinup_cacheoff | idiomatic | 6,020 (6,000-6,040) | 12,020 (12,000-12,040) | 2.00x, per core 6,020 / 6,010 | 1.00 / 1.00 | CPU bound, non-app share |
| rails | failed: conformance_failed | failed: conformance_failed | failed: conformance_failed | failed: conformance_failed | failed: conformance_failed | conformance failed: no number |

![W2 requests per second on 1 and 2 cores, commit 105622ff1056](framework-benchmark-w2.svg)

W2 requests per second from commit 105622ff1056.

![p99 latency at rate A, commit 105622ff1056](framework-benchmark-latency.svg)

Commit 105622ff1056. Rate A: 2,000 req/s on 1 core, 4,000 req/s on 2 cores.

## Limits

1. One laptop. A Linux VM on Apple silicon. One workload family.
2. A network inside the VM. Network stack work uses vCPUs outside the app cpuset.
3. macOS chooses the vCPU placement. Calibration and rotation reduce this effect. They do not remove it.
4. The M1 Max clock speed depends on the number of active cores. Scaling mixes the core count and the clock speed. There is no sustained-frequency data without powermetrics.
5. The load generator is the spinup tool. A cross-check with wrk2 can limit its bias. Check the session notes for its status.
6. ASP.NET Core and Spring Boot may be missing. Claims about the field are limited.
7. Some rows use hand-written parts or custom topologies. Their labels identify them.
8. The result measures cost on this setup. It cannot rank frameworks in general.

## Full report

Read the [full report](https://github.com/stopyellingatme/spinup/blob/105622ff105622ff105622ff105622ff105622ff/perf/baseline/frameworks/apple-m1-max.md) for commit 105622ff1056.
