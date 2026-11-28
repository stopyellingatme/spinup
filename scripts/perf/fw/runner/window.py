"""Build facts and checks from one measured window."""
import copy
import datetime
import re
from ..harness import fwlib
from . import rules


def monitor_facts(samples, ids, cpus, start_ns, end_ns) -> dict:
    inner = sorted(fwlib.inner_samples(samples, start_ns, end_ns), key=lambda s: s["t_ns"])
    gaps = [(b["t_ns"] - a["t_ns"]) / 1e9 for a, b in zip(inner, inner[1:])]
    facts = {"samples": len(inner), "app_cpuset_seen": sorted({(s.get("cg", {}).get(ids["app"]) or {}).get("cpuset", "") for s in inner}),
             "gap_min_s": min(gaps) if gaps else None, "gap_max_s": max(gaps) if gaps else None,
             "first_after_start_s": (inner[0]["t_ns"] - start_ns) / 1e9 if inner else None,
             "last_before_end_s": (end_ns - inner[-1]["t_ns"]) / 1e9 if inner else None,
             "non_app_share": None}
    for role in ("app", "pg", "lg"):
        facts[role + "_cores"] = facts[role + "_share"] = None
        if len(inner) >= 2 and all(ids[role] in s.get("cg", {}) and s["cg"][ids[role]] is not None for s in inner):
            used = fwlib.cgroup_cores(inner[0], inner[-1], ids[role])
            facts[role + "_cores"] = used
            facts[role + "_share"] = used / len(cpus[role]) if cpus[role] else None
    if facts["app_cores"] is not None:
        try:
            facts["non_app_share"] = fwlib.non_app_share(inner[0], inner[-1], cpus["app"], ids["app"])
        except (KeyError, TypeError):
            pass
    return facts


def parse_pid_stat(text: str):
    ticks = {}
    for line in text.splitlines():
        if not line.strip():
            continue
        try:
            prefix, rest = line.rsplit(")", 1)
            pid = int(prefix.split("(", 1)[0].strip())
            fields = rest.split()
            ticks[pid] = int(fields[11]) + int(fields[12])
        except (ValueError, IndexError) as exc:
            raise ValueError("process counters failed because a stat line is invalid\nTry: read each complete process stat file") from exc
    return ticks


def backend_max_cores(t0: dict, t1: dict, span_s: float, hz: int = fwlib.USER_HZ) -> float:
    if span_s <= 0:
        return 0.0
    return max((max(0, value - t0.get(pid, t0.get(str(pid), 0))) / hz / span_s for pid, value in t1.items()), default=0.0)


def pg_facts(before: dict, after: dict, requests: int, span_s: float) -> dict:
    facts = {}
    for source, key in (("app_calls", "statements_per_req"), ("app_rows", "rows_per_req"),
                        ("xacts", "xacts_per_req"), ("wal_bytes", "wal_bytes_per_req")):
        facts[key] = (after[source] - before[source]) / requests if requests and source in before and source in after else None
    facts["max_backend_cores"] = backend_max_cores(before.get("backend_ticks", {}), after.get("backend_ticks", {}), span_s)
    return facts


def memory_at(samples: list, cid: str, t_ns: int):
    for sample in sorted(samples, key=lambda s: s["t_ns"]):
        if sample["t_ns"] < t_ns:
            continue
        cg = sample.get("cg", {}).get(cid)
        if not cg:
            return None
        source = "mem_peak" if cg.get("mem_peak") is not None else "mem_max_sampled"
        memstat = cg.get("mem_stat", {})
        anon = memstat.get("anon")
        return {"current": cg.get("mem_current"), "anon": anon + memstat.get("shmem", 0) if anon is not None else None,
                "peak": cg.get(source), "peak_source": source if cg.get(source) is not None else None}
    return None


def pg_idle(samples: list, pg_id: str, limit: float = .05, run: int = 3):
    streak = 0
    for a, b in zip(samples, samples[1:]):
        if not a.get("cg", {}).get(pg_id) or not b.get("cg", {}).get(pg_id):
            streak = 0
            continue
        streak = streak + 1 if b["t_ns"] > a["t_ns"] and fwlib.cgroup_cores(a, b, pg_id) < limit else 0
        if streak >= run:
            return True
    return False


def parse_docker_time(text: str):
    match = re.fullmatch(r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?(Z|[+-]\d\d:\d\d)", text.strip())
    if not match:
        raise ValueError("container time failed because the timestamp is invalid\nTry: use an RFC 3339 timestamp with a time zone")
    try:
        dt = datetime.datetime.fromisoformat(match[1] + match[3].replace("Z", "+00:00"))
    except ValueError as exc:
        raise ValueError("container time failed because the date is invalid\nTry: use a valid RFC 3339 timestamp") from exc
    epoch = datetime.datetime(1970, 1, 1, tzinfo=datetime.timezone.utc)
    delta = dt - epoch
    return (delta.days * 86400 + delta.seconds) * 10**9 + int((match[2] or "").ljust(9, "0"))


def good_rps(lg):
    """The good answers for each second: (requests - errors) / duration. None without load output."""
    if not lg:
        return None
    rps = lg.get("rps")
    requests, errors, duration = lg.get("requests"), lg.get("errors") or 0, lg.get("duration_s")
    if requests is None or not duration:
        return rps
    if not errors:
        return rps
    return round(max(0, requests - errors) / duration, 1)


def build(raw: dict, p, ceiling: float | None):
    lg = raw.get("lg")
    start, end = (lg.get("start_ns", 0), lg.get("end_ns", 0)) if lg else (0, 0)
    facts = monitor_facts(raw["samples"], raw["ids"], raw["cpus"], start, end)
    span = (end - start) / 1e9
    requests = lg.get("requests", 0) if lg else 0
    before, after = raw.get("pg_before", {}), dict(raw.get("pg_after", {}))
    if "xacts" in after:
        after["xacts"] -= raw.get("pg_runner_xacts", 0)
    facts.update(pg_facts(before, after, requests, span))
    # The load generator counts every answer in rps, also transport errors, non-2xx answers, and
    # expect mismatches. Fast failures must not raise the rate, so rps counts the good answers only
    # (F11). answers_rps keeps the rate of all answers.
    facts["rps"] = good_rps(lg)
    facts["answers_rps"] = lg.get("rps") if lg else None
    facts["errors"] = lg.get("errors") if lg else None
    for role in ("app", "pg", "lg"):
        used = facts[role + "_cores"]
        facts[role + "_us_per_req"] = used * 1e6 / facts["rps"] if used is not None and facts["rps"] else None
    for key, source in (("max_in_flight", "max_in_flight"), ("framing", "framing")):
        facts[key] = lg.get(source) if lg else None
    facts["dials"] = lg.get("connections", {}).get("dials") if lg else None
    burn, container = raw.get("burn") or {}, raw.get("container", {})
    n = raw["cores"]
    expected = fwlib.cpuset_str(raw["cpus"]["app"])
    coverage = (facts["samples"] >= max(2, .8 * raw["length_s"])
                and facts["first_after_start_s"] <= 1.5 and facts["last_before_end_s"] <= 1.5
                and facts["gap_min_s"] is not None and .5 <= facts["gap_min_s"] <= facts["gap_max_s"] <= 2.5)
    placement = (burn.get("nproc") == n and burn.get("cpuset") == expected
                 and .95*n <= burn.get("cores_used", -1) <= 1.05*n
                 and facts["app_cpuset_seen"] == [expected] and coverage
                 and all(facts[role + "_cores"] is not None for role in ("app", "pg", "lg"))
                 and facts["non_app_share"] is not None)
    if raw["mode"] == "open":
        placement = placement and facts["app_cores"] <= 1.05*n
    peaks = [memory_at([sample], raw["ids"]["app"], sample["t_ns"]) for sample in fwlib.inner_samples(raw["samples"], start, end)]
    peaks = [m["peak"] for m in peaks if m and m["peak"] is not None]
    facts["mem_peak"] = max(peaks) if peaks else None
    limit = container.get("mem_limit_bytes")
    checks = {"calibration": not raw["calib_before"]["offenders"] and not raw["calib_after"]["offenders"],
              "gate": not raw["gate"]["timed_out"] and not raw["gate"]["foreign"],
              "noise": raw["noise"]["error"] is None and not fwlib.noise_violation(raw["noise"]["values"]),
              "placement": bool(placement), "memory": bool(not container.get("oom_killed") and peaks and limit is not None and max(peaks) < limit - 2**20),
              "app_alive": container.get("running") is True, "harness": lg is not None,
              "overload": lg is not None and not lg.get("overload", False),
              "dial": lg is not None and not lg.get("window_failed", False)}
    # Missing load output has no measured interval. Keep the harness cause explicit.
    if lg is None:
        checks["placement"] = True
        checks["memory"] = not container.get("oom_killed", False)
    # A dead app has no samples after its death, so placement cannot hold. Keep the memory or app
    # cause explicit: an OOM kill is a memory failure, not noise (design section 9, test_protocol).
    if container.get("oom_killed") or container.get("running") is False:
        checks["placement"] = True
    labels = rules.window_labels(facts, checks, raw["mode"], ceiling)
    if raw.get("conformance_writes") and "writes on each request" not in labels:
        labels = [label for label in rules.LABELS if label in labels or label == "writes on each request"]
    record = {key: copy.deepcopy(raw.get(key)) for key in
              ("name", "workload", "mode", "rate_name", "target_rate", "capped", "length_s", "attempt",
               "gate", "burn", "calib_before", "calib_after", "noise", "lg")}
    record.update(status="kept", facts=facts, checks=checks, failure=rules.first_failure(checks), labels=labels)
    return record
