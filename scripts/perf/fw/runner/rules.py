"""Pure rules for framework benchmark sessions."""
import dataclasses
import math
import statistics

from fw.harness import fwlib

LABELS = ("CPU bound", "pool or I/O limited", "limited by load generator or PostgreSQL",
          "custom topology", "preliminary", "memory limit", "non-app share",
          "PostgreSQL backend limit", "dial limit", "overload", "writes on each request",
          "warm-up not settled", "rate capped by load generator", "cross-check failed",
          "no sweep winner", "no sweep (control)", "winner check failed")
CHECK_CLASSES = {"calibration": "noise", "gate": "noise", "noise": "noise", "placement": "noise",
                 "memory": "memory", "app_alive": "app", "harness": "harness",
                 "overload": "window", "dial": "window"}


@dataclasses.dataclass(frozen=True)
class Params:
    quick: bool = False
    repeats: int = 5
    rate_repeats: int = 5
    sat_window_s: int = 30
    quick_window_s: int = 5
    lg_warmup_s: int = 0
    warmup_chunk_s: int = 5
    warmup_min_s: int = 60
    warmup_compare_s: int = 10
    warmup_step_s: int = 30
    warmup_max_s: int = 180
    pause_s: int = 30
    gate_quiet_s: int = 10
    gate_timeout_s: int = 900
    cool_min_s: int = 60
    cool_max_s: int = 600
    cool_tol: float = .03
    calib_session_runs: int = 5
    calib_window_runs: int = 3
    burn_s: int = 6
    strict: bool = True
    max_reruns: int = 3
    sweep_pcts: tuple[int, ...] = tuple(range(10, 121, 10))
    sweep_window_s: int = 30
    start_warmups: int = 1
    start_samples: int = 20
    drift_points: tuple[str, ...] = ("middle", "end")
    relaxed: bool = False
    roles_tolerance: float = .05
    roles_retry_tolerance: float | None = None
    smoke: bool = False


def params(quick: bool, smoke: bool = False):
    """The rules profile. A smoke run uses the quick profile plus `smoke` (ADR 0042 amendment A).

    A smoke layout has its own tolerance (15 percent), so it has no retry tolerance.
    """
    if smoke:
        return dataclasses.replace(params(True), smoke=True, relaxed=True, roles_retry_tolerance=None)
    if not quick:
        return Params()
    return Params(quick=True, repeats=1, rate_repeats=1, sat_window_s=5, warmup_min_s=10,
                  warmup_compare_s=5, warmup_step_s=0, warmup_max_s=20, pause_s=2,
                  gate_quiet_s=3, gate_timeout_s=60, cool_min_s=5, cool_max_s=60,
                  calib_session_runs=1, calib_window_runs=1, burn_s=2, strict=False,
                  max_reruns=0, sweep_pcts=(40, 80, 120), sweep_window_s=5,
                  start_samples=3, drift_points=("end",), relaxed=True, roles_retry_tolerance=.25)


def rate(share: float, saturation: float, cap: int) -> tuple[int, bool]:
    target = math.floor(share * saturation)
    return min(target, cap), target > cap


def freeze_rates(sat: dict[str, list[float]], rate_a: int | None, cap: int):
    out = {}
    for workload in ("W1", "W2"):
        if not sat.get(workload):
            continue
        own = statistics.median(sat[workload])
        b, capped = rate(.5, own, cap)
        record = {"own": own, "B": b, "B_capped": capped}
        if workload == "W2":
            c, c_capped = rate(.8, own, cap)
            record.update(A=min(rate_a, cap) if rate_a is not None else None,
                          A_capped=rate_a is not None and rate_a > cap,
                          below_A=rate_a is not None and own < rate_a, C=c, C_capped=c_capped)
        out[workload] = record
    return out


def rate_a_suggestion(saturations: list[float]):
    return math.floor(.5 * min(saturations) / 50) * 50 if saturations else None


def open_window_s(rate: float, p: Params):
    return p.quick_window_s if p.quick else min(120, max(30, 30000 / rate)) if rate > 0 else 120


def p999_shown(samples: int) -> bool:
    return samples >= 10000


def windows_for(phase: str, frozen: dict | None, workloads: list[str], p: Params):
    windows = []
    for workload in ("W1", "W2"):
        if workload in workloads:
            windows.append({"name": workload.lower() + "_sat", "workload": workload, "mode": "closed",
                            "rate_name": None, "target_rate": None, "capped": False, "length_s": p.sat_window_s})
    if phase == "rate":
        return windows
    for workload, name in (("W2", "A"), ("W2", "B"), ("W2", "C"), ("W1", "B")):
        f = (frozen or {}).get(workload, {})
        target = f.get(name)
        if workload not in workloads or target is None or (name == "A" and f.get("below_A")):
            continue
        windows.append({"name": f"{workload.lower()}_open_{name.lower()}", "workload": workload,
                        "mode": "open", "rate_name": name, "target_rate": target,
                        "capped": f.get(name + "_capped", False), "length_s": open_window_s(target, p)})
    return windows


def sweep_steps(own_w2: float, p: Params):
    return [{"pct": pct, "rate": math.floor(pct / 100 * own_w2)} for pct in p.sweep_pcts]


MAX_STEP_RATES = 12


def fixed_steps(rates, own_w2: float):
    """The plan of sweep --step-rates: fixed rates in ascending order.

    The pct field is the share of the own W2 saturation, for information only.
    """
    return [{"pct": round(rate / own_w2 * 100, 1), "rate": rate, "fixed": True} for rate in rates]


def step_label(step: dict):
    """The window name part and the RetryBook key part of a step. A fixed step cannot collide with a pct step."""
    return f"r{step['rate']}" if step.get("fixed") else step["pct"]


def step_passes(lg: dict | None):
    return bool(lg is not None and lg.get("latency_ms", {}).get("p99", math.inf) < 100
                and lg.get("errors") == 0 and not lg.get("overload", True))


def sustainable(steps: list[dict]):
    last, stopped = {}, None
    for step in steps:
        if not step.get("passed", False):
            stopped = step["pct"]
            break
        last = step
    out = {"rate": last.get("rate"), "pct": last.get("pct"), "stopped_at_pct": stopped,
           "all_passed": bool(steps) and stopped is None, "note": "one run"}
    if any(step.get("fixed") for step in steps):
        out["fixed"] = True
        out["stopped_at_rate"] = next((step["rate"] for step in steps if not step.get("passed", False)), None)
    return out


def sweep_winner(points: list[dict]):
    eligible = [(i, pt) for i, pt in enumerate(points) if (pt.get("score") or 0) > 0]
    return min(eligible, key=lambda pair: (-pair[1]["score"], pair[1].get("connections", math.inf), pair[0]))[0] if eligible else None


def winner_holds(sweep_score: float, now_score: float, tol: float = .05):
    return sweep_score > 0 and abs(now_score - sweep_score) / sweep_score <= tol


def ratio_holds(ref: float, now: float, tol: float = .05):
    if ref <= 0:
        return False
    diff = abs(now - ref) / ref
    return diff <= tol or math.isclose(diff, tol, rel_tol=1e-12)


def warmup_next(chunks_rps: list[float], p: Params):
    elapsed = len(chunks_rps) * p.warmup_chunk_s
    required = p.warmup_min_s + 2 * p.warmup_compare_s
    if elapsed < required:
        return "more", math.ceil((required - elapsed) / p.warmup_chunk_s)
    n = p.warmup_compare_s // p.warmup_chunk_s
    a, b = statistics.mean(chunks_rps[-2*n:-n]), statistics.mean(chunks_rps[-n:])
    if max(a, b) == 0 or abs(a - b) / max(a, b) <= .05:
        return "settled", 0
    if elapsed >= p.warmup_max_s:
        return "not settled", 0
    return "more", min(p.warmup_step_s, p.warmup_max_s - elapsed) // p.warmup_chunk_s


def time_to_steady(chunks_rps: list[float], chunk_s: float, final_rps: float):
    return next(((i + 1) * chunk_s for i, value in enumerate(chunks_rps) if value >= .9 * final_rps), None)


def app_cpus(app_pool: list[int], cores: int, repeat: int):
    return [app_pool[repeat % 2]] if cores == 1 else app_pool[:2]


def placement_name(app_pool: list[int], cpus: list[int]):
    return "AB" if len(cpus) == 2 else "A" if cpus == app_pool[:1] else "B"


def needs_reseed(seeded_at_s: float, now_s: float, lifetime_s: int):
    return now_s - seeded_at_s >= lifetime_s / 2


def ceiling_for(ceilings: dict | None, workload: str, cores: int):
    return (ceilings or {}).get(workload, {}).get(str(cores))


def first_failure(checks: dict) -> dict | None:
    for cls in ("noise", "memory", "app", "harness", "window"):
        for check, category in CHECK_CLASSES.items():
            if category == cls and checks.get(check) is False:
                return {"check": check, "class": cls}
    return None


def early_overload(rec: dict, cpuset: str) -> dict:
    """Judge the noise and placement evidence of a window that the overload flag stopped early.

    The load generator stops an open-loop window when it sets the overload flag (ADR 0042 section 13). The
    sampler and the monitor then have fewer samples than a full window needs. That is not noise, so
    this function applies the same two checks to the time that the window really ran (Amendment I).
    Every other window stays as it is. The function returns the same record.
    """
    lg, facts, burn = rec.get("lg") or {}, rec.get("facts") or {}, rec.get("burn") or {}
    ran, checks = lg.get("duration_s") or 0, rec["checks"]
    if rec.get("mode") != "open" or not lg.get("overload") or not 0 < ran < rec["length_s"]:
        return rec
    noise = rec["noise"]
    if noise["error"] is None or "took too few samples" in noise["error"]:
        checks["noise"] = (len(noise["values"]) >= max(1, int(ran) // 2)
                           and not fwlib.noise_violation(noise["values"]))
    n = len(fwlib.parse_cpuset(cpuset))
    shares = [facts.get(k) for k in ("app_cores", "pg_cores", "lg_cores", "non_app_share")]
    times = [facts.get(k) for k in ("first_after_start_s", "last_before_end_s", "gap_min_s", "gap_max_s")]
    if not checks["placement"] and None not in shares + times:
        first, last, low, high = times
        checks["placement"] = bool(
            burn.get("nproc") == n and burn.get("cpuset") == cpuset and .95 * n <= burn.get("cores_used", -1) <= 1.05 * n
            and facts.get("app_cpuset_seen") == [cpuset] and facts["app_cores"] <= 1.05 * n
            and facts["samples"] >= max(2, .8 * ran) and first <= 1.5 and last <= 1.5 and .5 <= low <= high <= 2.5)
    rec["early_overload"] = {"duration_s": ran}
    rec["failure"] = first_failure(checks)
    return rec


def window_labels(facts: dict, checks: dict, mode: str, ceiling: float | None) -> list[str]:
    labels = set()
    app, pg, lg = (facts.get(key) for key in ("app_share", "pg_share", "lg_share"))
    if mode == "closed" and app is not None:
        if app < .9:
            labels.add("pool or I/O limited")
        elif pg is not None and lg is not None and pg < .7 and lg < .7:
            labels.add("CPU bound")
    # A window without load output has rps None. It gets no ceiling label (F3).
    if any(x is not None and x >= .7 for x in (pg, lg)) or (ceiling is not None and (facts.get("rps") or 0) >= .7 * ceiling):
        labels.add("limited by load generator or PostgreSQL")
    for key, threshold, label in (("non_app_share", .05, "non-app share"),
            ("max_backend_cores", .95, "PostgreSQL backend limit")):
        if facts.get(key) is not None and facts[key] >= threshold:
            labels.add(label)
    if (facts.get("wal_bytes_per_req") or 0) > 100:
        labels.add("writes on each request")
    return [label for label in LABELS if label in labels]


def row_labels(windows: list[dict], kept_repeats: int, static: list[str], book_labels: list[str],
               warmup_states: list[str], capped: bool, conformance_writes: bool) -> list[str]:
    windows = [w for w in windows if w.get("status", "kept") == "kept"]
    labels = set(static) | set(book_labels) | {label for w in windows for label in w.get("labels", [])}
    sat = [w for w in windows if w.get("mode") == "closed"]
    if not sat or not all("CPU bound" in w.get("labels", []) for w in sat) or "pool or I/O limited" in labels:
        labels.discard("CPU bound")
    for yes, label in ((kept_repeats < 5, "preliminary"), ("not settled" in warmup_states, "warm-up not settled"),
                       (capped, "rate capped by load generator"), (conformance_writes, "writes on each request")):
        if yes:
            labels.add(label)
    return [label for label in LABELS if label in labels] + sorted(
        label for label in labels if label.startswith("no sweep") and label not in LABELS)


def scaling(sat1: float | None, sat2: float | None) -> dict:
    efficiency = sat2 / sat1 if sat1 and sat2 is not None else None
    return {"efficiency": efficiency, "per_core": [sat1, sat2 / 2 if sat2 is not None else None],
            "flag": efficiency < 1.5 if efficiency is not None else None}


MAX_DEFERRALS = 4


class RetryBook:
    """The reruns of each key. Noise and rule failures have separate budgets (ADR 0042 Amendment F).

    The group "noise" holds the classes noise and harness. The group "rule" holds every other class.
    """

    NOISE_CLASSES = ("noise", "harness")

    def __init__(self, limit: int = 3):
        self.limit = limit
        self.entries = {}

    @classmethod
    def spent(cls, entry):
        """The reruns of the current attempt for each group. An older book has only the total."""
        if "spent" not in entry:
            kept = 0 if str(entry.get("action", "")).startswith("rerun") else 1  # a label or a deferral used no rerun
            end = len(entry["failures"]) - kept
            last = entry["failures"][max(0, end - entry["reruns"]):end]
            noise = sum(f.get("class") in cls.NOISE_CLASSES for f in last)
            entry["spent"] = {"noise": noise, "rule": entry["reruns"] - noise}
        return entry["spent"]

    def on_failure(self, key: tuple, failure: dict | None, strict: bool, *, immediate_defer=False):
        if failure is None:
            return "keep"
        token = tuple(key)
        entry = self.entries.setdefault(token, {"key": list(key), "failures": [], "reruns": 0, "labels": []})
        spent = self.spent(entry)
        group = "noise" if failure["class"] in self.NOISE_CLASSES else "rule"
        # Amendment G: the dial failures of earlier attempts of the unit count, so a deferral does not delay the label.
        proved = failure["check"] == "dial" and sum(f.get("check") == "dial" for f in entry["failures"]) >= self.limit
        entry["failures"].append(dict(failure))
        if failure["class"] == "conformance":
            action = "stop_framework"
        elif not strict:
            action = "keep"
        elif immediate_defer:
            action = "defer"
        elif spent[group] < self.limit and not proved:
            spent[group] += 1
            entry["reruns"] += 1
            action = "rerun_window" if failure["class"] in ("noise", "harness", "window") else "rerun_repeat"
        elif failure["class"] in ("noise", "harness"):
            action = "defer"
        elif failure["class"] == "app":
            action = "stop_framework"
        else:
            label = "memory limit" if failure["class"] == "memory" else "dial limit" if failure["check"] == "dial" else "overload"
            if label not in entry["labels"]:
                entry["labels"].append(label)
            action = "keep_with_label:" + label
        entry["action"] = action
        return action

    def unit_entries(self, key):
        fid, cores, phase, index = key
        for token, entry in self.entries.items():
            if token[:2] != (fid, cores):
                continue
            if phase in ("rate", "measured", "anchor"):
                matches = token[:4] == key
            elif phase == "w3":
                matches = token[2] == "w3" or str(token[2]).startswith("w3-r")
            else:
                matches = token[2] == {"sustainable": "sustain"}.get(phase, phase)
            if matches or token == key:
                yield entry

    def reset_unit(self, key):
        """Restore only this unit's budget. Retain its history and cumulative reruns."""
        for entry in self.unit_entries(key):
            entry["past_reruns"] = entry.get("past_reruns", 0) + entry["reruns"]
            entry["reruns"], entry["spent"] = 0, {"noise": 0, "rule": 0}

    def defer_unit(self, key):
        entry = self.entries.setdefault(key, {"key": list(key), "failures": [], "reruns": 0, "labels": []})
        entry["deferrals"] = entry.get("deferrals", 0) + 1
        return entry["deferrals"]

    def to_json(self):
        import copy
        return {"limit": self.limit, "entries": copy.deepcopy(list(self.entries.values()))}

    @classmethod
    def from_json(cls, data: dict | None, limit: int | None = None):
        """Reads a book that to_json wrote. A resumed session keeps the reruns of the earlier nights."""
        import copy
        data = data or {}
        book = cls(limit if limit is not None else data.get("limit", 3))
        for entry in data.get("entries", []):
            book.entries[tuple(entry["key"])] = copy.deepcopy(entry)
        return book


ANCHOR_TOLERANCE = .05  # the difference of an anchor to night 1 that refuses a baseline (Amendment B)


def anchor_drift(night_values: dict, spread: float | None, tolerance: float = ANCHOR_TOLERANCE):
    """Compares the anchor values of each night with night 1.

    night_values maps a night number to {"rps": number, "app_us": number or None}. spread is the
    repeat spread (maximum minus minimum) of the headline row in req/s, or None when the row has
    fewer than two repeats (ADR 15.6). tolerance is a fraction. Returns one dict for each night,
    sorted by night. diff_pct is None when night 1 has no value. A flag is None when it cannot be
    decided, and it is a bool otherwise.
    """
    base = (night_values.get(1) or {}).get("rps")
    rows = []
    for night in sorted(night_values):
        value = night_values[night]
        rps = value.get("rps")
        diff = (rps - base) / base * 100 if base and rps is not None else None
        spread_flag = None if diff is None or spread is None else abs(rps - base) > spread
        rows.append({"night": night, "rps": rps, "app_us": value.get("app_us"), "diff_pct": diff,
                     "flag_spread": spread_flag,
                     "flag_tolerance": None if diff is None else abs(diff) > tolerance * 100})
    return rows


def night_of(rep: dict):
    """The night of a repeat record. An anchor index is 2 * (night - 1), so night = index // 2 + 1."""
    if isinstance(rep.get("night"), int):
        return rep["night"]
    return rep.get("index", 0) // 2 + 1


def anchor_table(result: dict):
    """The anchor comparison of a result: [(framework, cores, workload, [anchor_drift row])]."""
    tolerance = (result.get("meta", {}).get("params") or {}).get("roles_tolerance", ANCHOR_TOLERANCE)
    out = []
    for fw_id, fw in sorted(result.get("frameworks", {}).items()):
        for core_id, core in sorted((fw.get("cores") or {}).items()):
            values = {}
            for rep in core.get("anchors") or []:
                for w in rep.get("windows", []):
                    facts = w.get("facts") or {}
                    if w.get("mode") == "closed" and w.get("status") == "kept" and facts.get("rps"):
                        values.setdefault(w["workload"], {})[night_of(rep)] = {"rps": facts["rps"],
                                                                                  "app_us": facts.get("app_us_per_req")}
            for workload, nights in sorted(values.items()):
                sat = ((core.get("summary") or {}).get(workload) or {}).get("saturation") or {}
                spread = sat["max"] - sat["min"] if sat.get("n", 0) >= 2 else None
                out.append((fw_id, core_id, workload, anchor_drift(nights, spread, tolerance)))
    return out


REFERENCE_MIN_READINGS = 8  # a vCPU needs this many calibrations for the reference of a night (Amendment H)


def night_reference(anchors, base: dict, pool):
    """The calibration reference of one night (Amendment H), or None when a pool vCPU has too few readings.

    `anchors` are the accepted anchor repeats of the night. `base` maps each vCPU to its time of night 1.
    The reference of a vCPU is the median of its calibrations before and after each anchor window.
    """
    readings = {v: [] for v in pool}
    for rep in anchors:
        for w in rep.get("windows", []):
            for side in ("calib_before", "calib_after"):
                ms = (w.get(side) or {}).get("ms") or {}
                for v in pool:
                    if ms.get(str(v)):
                        readings[v].append(ms[str(v)])
    if not readings or min(len(found) for found in readings.values()) < REFERENCE_MIN_READINGS:
        return None
    ms = {v: statistics.median(found) for v, found in readings.items()}
    diffs = [abs(ms[v] - base[v]) / base[v] * 100 for v in pool]
    return {"ms": {str(v): t for v, t in ms.items()}, "readings": min(len(found) for found in readings.values()),
            "max_diff_pct": round(max(diffs), 3)}


def _records(value):
    if isinstance(value, dict):
        yield value
        for child in value.values():
            yield from _records(child)
    elif isinstance(value, list):
        for child in value:
            yield from _records(child)


def refusals(result: dict):
    meta = result.get("meta", {})
    records = list(_records(result))
    preflight = meta.get("preflight", {})
    # Every record counts: kept and dropped windows, the steps of a sustainable sweep with their
    # window records, and the R1 idle waits (the restore records) of every container start.
    failed_gate = any((isinstance(r.get("gate"), dict) and r["gate"].get("timed_out")) or r.get("checks", {}).get("gate") is False
                      or (r.get("failure") or {}).get("check") == "gate" for r in records)
    failed_gate |= any(r.get("timed_out") is True for r in records)
    noisy = any(any(r.get("checks", {}).get(k) is False for k in ("calibration", "noise", "placement"))
                or (r.get("failure") or {}).get("class") == "noise"
                for r in records)
    proof_missing = False
    for fw_id, fw in result.get("frameworks", {}).items():
        desc = fw.get("descriptor", {}).get("body", {})
        if desc.get("variant") in ("cacheoff", "cache-off") or fw_id == "spinup_cacheoff":
            proof = meta.get("images", {}).get(fw_id, {}).get("proof", {})
            proof_missing |= proof.get("passed") is not True
    tests = [(meta.get("repo", {}).get("dirty"), "dirty tree"), (meta.get("quick"), "quick run"),
             (meta.get("smoke") or preflight.get("smoke"), "smoke run"),
             (meta.get("relaxed") or preflight.get("relaxed") or meta.get("layout_relaxed") or meta.get("allow_containers") or preflight.get("allow_containers") or preflight.get("allowed_containers"), "relaxed host checks"),
             (meta.get("status") != "complete" or meta.get("stop_reason"), "session not complete"),
             (failed_gate, "a load gate failed"), (noisy, "a window failed a noise check"),
             (not meta.get("repo", {}).get("sha") or not meta.get("machine", {}).get("cpu"), "no commit or no CPU name"),
             (proof_missing, "cache-off proof missing")]
    return [text for failed, text in tests if failed] + _night_refusals(result)


def _night_refusals(result: dict):
    """The refusals of a session over several nights (Amendment B). A one night result has none."""
    meta = result.get("meta", {})
    nights = meta.get("nights") or []
    out = []
    if any(n.get("dirty") for n in nights):
        out.append("a night ran on a dirty tree")
    if len({n.get("harness_sha") for n in nights if n.get("harness_sha")}) > 1:
        out.append("the harness commit changed between nights")
    limit = 100 * (meta.get("tolerance") or ANCHOR_TOLERANCE)
    for n in nights[1:]:
        cal = n.get("calibration")
        if not cal:
            out.append(f"night {n.get('n')} has no calibration against night 1")
        elif cal.get("offenders") or (cal.get("max_diff_pct") or 0) > limit:
            out.append(f"night {n.get('n')} did not pass the calibration against night 1")
    for n in nights:
        if ((n.get("reference") or {}).get("max_diff_pct") or 0) > limit:
            out.append(f"the calibration reference of night {n.get('n')} differs too much from night 1")
    for key, what in (("seed_digests", "the dataset digest"), ("expect_sha256", "the expect hash")):
        for fw_id in sorted({f for n in nights for f in (n.get(key) or {})}):
            if len({(n.get(key) or {}).get(fw_id) for n in nights if (n.get(key) or {}).get(fw_id)}) > 1:
                out.append(f"{what} of {fw_id} differs between nights")
    for fw_id, cores, workload, rows in anchor_table(result):
        for row in rows:
            if row["flag_tolerance"] and row["night"] != 1:
                out.append(f"anchor drift between nights: {fw_id} c{cores} {workload} night {row['night']} "
                           f"differs by {abs(row['diff_pct']):.1f} percent")
    if len(nights) > 1 and not (meta.get("anchors") or {}).get("ids"):
        out.append("a session over several nights needs anchors")
    return out
