#!/usr/bin/env python3
"""Result helpers of cores.sh.

usage: report.py line <cores> <workload> <repeat> <cpuset> <load1> <cpu before> <cpu after> <loadgen json>
       report.py brief            reads one result line on stdin, prints a short form
       report.py calib            reads calibration lines on stdin, prints the median for each vCPU
       report.py table <results.jsonl>
"""
import json
import statistics
import sys


def line(a):
    cores, wl, rep, cpuset, load1, c0, c1, out = a
    lg = json.loads(out)
    app0, pg0 = (int(x) for x in c0.split())
    app1, pg1 = (int(x) for x in c1.split())
    window = lg["duration_s"] + lg.get("warmup_s", 0)
    cores = int(cores)
    # The CPU counters cover the warm-up and the window. The request count covers the window only.
    share = lg["duration_s"] / window
    rec = {
        "kind": "load", "cores": cores, "workload": wl, "repeat": int(rep), "cpuset": cpuset, "host_load1": float(load1),
        "rps": lg["rps"], "requests": lg["requests"], "errors": lg["errors"], "status": lg.get("status"),
        "p50_ms": lg["latency_ms"]["p50"], "p99_ms": lg["latency_ms"]["p99"],
        "app_cpu_pct_of_cpuset": round(100 * (app1 - app0) / 1e6 / (window * cores), 1),
        "pg_cpu_cores": round((pg1 - pg0) / 1e6 / window, 2),
        "app_cpu_us_per_request": round((app1 - app0) * share / max(lg["requests"], 1), 1),
        "loadgen_gomaxprocs": lg.get("gomaxprocs"),
    }
    print(json.dumps(rec))


def brief():
    r = json.loads(sys.stdin.read())
    print(f"  {r['cores']} core  {r['workload']:8} rep {r['repeat']}  {r['rps']:>9.0f} req/s  p50 {r['p50_ms']:.2f} ms  p99 {r['p99_ms']:.2f} ms  "
          f"app CPU {r['app_cpu_pct_of_cpuset']}%  PG {r['pg_cpu_cores']} cores  errors {r['errors']}  load1 {r['host_load1']}")


def calib():
    by = {}
    for l in sys.stdin:
        r = json.loads(l)
        by.setdefault(r["vcpu"], []).append(r["ms"])
    for cpu in sorted(by):
        v = by[cpu]
        print(f"  vCPU {cpu}: median {statistics.median(v):.0f} ms  (min {min(v):.0f}, max {max(v):.0f})")


def table(path):
    load, mem = {}, {}
    for l in open(path):
        r = json.loads(l)
        if r["kind"] == "load":
            load.setdefault((r["workload"], r["cores"]), []).append(r)
        else:
            mem.setdefault(r["cores"], []).append(r)
    med = statistics.median
    print("| Workload | Cores | req/s (median) | min | max | p50 ms | p99 ms | App CPU of its cpuset | App CPU for each request | PostgreSQL CPU | Runs | Errors |")
    print("|---|---|---|---|---|---|---|---|---|---|---|---|")
    for (wl, cores) in sorted(load):
        rs = load[(wl, cores)]
        rps = [r["rps"] for r in rs]
        print(f"| {wl} | {cores} | {med(rps):,.0f} | {min(rps):,.0f} | {max(rps):,.0f} | {med([r['p50_ms'] for r in rs]):.2f} | "
              f"{med([r['p99_ms'] for r in rs]):.2f} | {med([r['app_cpu_pct_of_cpuset'] for r in rs]):.0f}% | "
              f"{med([r['app_cpu_us_per_request'] for r in rs]):.0f} us | {med([r['pg_cpu_cores'] for r in rs]):.2f} cores | {len(rs)} | {sum(r['errors'] for r in rs)} |")
    for wl in sorted({k[0] for k in load}):
        if (wl, 1) in load and (wl, 2) in load:
            a, b = med([r["rps"] for r in load[(wl, 1)]]), med([r["rps"] for r in load[(wl, 2)]])
            print(f"\n{wl}: 2 cores give {b / a:.2f} times the req/s of 1 core.")
    for cores in sorted(mem):
        print(f"memory, {cores} core: peak {med([m['peak'] for m in mem[cores]]) / 2**20:.1f} MiB, after the runs {med([m['current'] for m in mem[cores]]) / 2**20:.1f} MiB (cgroup memory.peak and memory.current)")
    loads = [r["host_load1"] for rs in load.values() for r in rs]
    print(f"host load1 during the runs: min {min(loads):.1f}, median {med(loads):.1f}, max {max(loads):.1f}")


cmd = sys.argv[1] if len(sys.argv) > 1 else ""
if cmd == "line":
    line(sys.argv[2:])
elif cmd == "brief":
    brief()
elif cmd == "calib":
    calib()
elif cmd == "table":
    table(sys.argv[2])
else:
    sys.exit(__doc__)
