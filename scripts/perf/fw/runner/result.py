"""Construct, aggregate, validate, and publish framework benchmark results."""
import copy
import json
import math
import os
import re
import tempfile
from pathlib import Path
import lib
import perf
from . import order, rules, stats

SCHEMA = "fwbench-result/1"


def new_result(meta: dict, plan: dict):
    meta = json.loads(json.dumps(meta))
    meta.setdefault("status", "running")
    meta.setdefault("stop_reason", None)
    meta.setdefault("label_notes", [])
    meta.setdefault("ceilings", None)
    notes = meta["label_notes"]
    cross_check = "cross-check: not run (ADR 12.9, follow-up F2)"
    no_ceilings = "no ceilings file (issue #83): the ceiling part of `limited by load generator or PostgreSQL` is not applied"
    if not any(note.startswith("cross-check:") for note in notes):
        notes.append(cross_check)
    if meta["ceilings"] is None and no_ceilings not in notes:
        notes.append(no_ceilings)
    meta.setdefault("order", {"seed": plan["seed"], "digest": order.plan_digest(plan)})
    return {"schema": SCHEMA, "kind": "session", "meta": meta, "plan": copy.deepcopy(plan),
            "frameworks": {}, "w3": {"status": "not run", "reason": "W3 needs a POST body option in the load generator (follow-up F1)"},
            "sweeps": {}, "events": [], "retry_book": {}, "deferred": []}


def new_framework(descriptor: dict, sha256: str):
    return {"descriptor": {"sha256": sha256, "body": copy.deepcopy(descriptor)}, "status": "ok",
            "failure": None, "discarded_windows": 0, "seed": {}, "precheck": {}, "cores": {}, "scaling": {}}


def _core(res, fw_id, cores):
    return res["frameworks"][fw_id].setdefault("cores", {}).setdefault(str(cores),
        {"frozen": {}, "rate_repeats": [], "repeats": [], "dropped": [], "sustainable": None, "starts": None, "summary": {}})


def add_repeat(res, fw_id, cores, phase, rep):
    key = {"rate": "rate_repeats", "anchor": "anchors"}.get(phase, "repeats")
    _core(res, fw_id, cores).setdefault(key, []).append(copy.deepcopy(rep))


def add_dropped(res, fw_id, cores, attempt):
    _core(res, fw_id, cores)["dropped"].append(copy.deepcopy(attempt))


def set_frozen(res, fw_id, cores, frozen):
    _core(res, fw_id, cores)["frozen"] = copy.deepcopy(frozen)


def set_applied(res, fw_id, cores, applied):
    _core(res, fw_id, cores)["applied"] = copy.deepcopy(applied)


def set_sustainable(res, fw_id, cores, sweep):
    _core(res, fw_id, cores)["sustainable"] = copy.deepcopy(sweep)


def set_starts(res, fw_id, cores, samples_ms, warmup_ms, extra=None):
    """extra holds the gate and the restore record of the series (F17, F24)."""
    rec = copy.deepcopy(extra or {})
    rec.update(samples_ms=list(samples_ms), warmup_ms=warmup_ms, summary=stats.summary(samples_ms))
    _core(res, fw_id, cores)["starts"] = rec


def fail_framework(res, fw_id, step, detail, conformance=None, log_tail=None):
    fw = res["frameworks"][fw_id]
    discarded = fw.get("discarded_windows", 0) + sum(len(rep.get("windows", []))
        for core in fw.get("cores", {}).values() for key in ("rate_repeats", "repeats") for rep in core.get(key, []))
    status = {"conformance": "conformance_failed", "app": "app_crashed", "app_alive": "app_crashed",
              "app_crashed": "app_crashed", "build": "not_built", "not_built": "not_built"}.get(step, "setup_failed")
    kept = {key: copy.deepcopy(fw.get(key, {})) for key in ("seed", "precheck")}
    fw.clear()
    fw.update(kept, status=status, failure={"step": step, "detail": detail,
              "conformance": copy.deepcopy(conformance), "log_tail": copy.deepcopy(log_tail or [])}, discarded_windows=discarded)


SUMMARY_WORKLOADS = ("W1", "W2")
MEASURED_PHASES = ("rate", "measured")


def entry_workload(key):
    """The workload of a RetryBook key (id, cores, phase, index, window), or None.

    A key without a window name is a repeat key. Its label is in the kept window that got it.
    A key outside the measured phases (sustain, sweep, restore) labels no headline row.
    """
    if len(key) < 5 or key[2] not in MEASURED_PHASES or not isinstance(key[4], str):
        return None
    prefix = key[4].split("_", 1)[0].upper()
    return prefix if prefix in SUMMARY_WORKLOADS else None


def _summary(items, key):
    return stats.summary([item[key] for item in items if item.get(key) is not None])


def _median(value):
    return value.get("median") if isinstance(value, dict) else None


def aggregate(res):
    """Rebuild summaries from kept measured windows. Return the same result."""
    for fw_id, fw in res.get("frameworks", {}).items():
        if fw.get("status") != "ok":
            continue
        desc = fw.get("descriptor", {}).get("body", {})
        for core_id, core in fw.get("cores", {}).items():
            core["summary"] = {}
            reps = core.get("repeats", [])
            workloads = desc.get("workloads", sorted({w["workload"] for rep in reps for w in rep.get("windows", [])}))
            # Only W1 and W2 have closed and open windows in the repeats. W3 has its own section (F22).
            for workload in [w for w in workloads if w in SUMMARY_WORKLOADS]:
                windows = [w for rep in reps for w in rep.get("windows", [])
                           if w["workload"] == workload and w.get("status", "kept") == "kept"]
                sat = [w for w in windows if w["mode"] == "closed"]
                satfacts = [w.get("facts", {}) for w in sat]
                matching = [rep for rep in reps if any(w in sat for w in rep.get("windows", []))]
                s = {"repeats": len(matching), "saturation": _summary(satfacts, "rps"), "open": {}}
                s["errors"] = sum(w.get("lg", {}).get("errors") or 0 for w in windows if w.get("lg"))
                for key in ("app_us_per_req", "pg_us_per_req", "lg_us_per_req", "statements_per_req",
                            "wal_bytes_per_req", "xacts_per_req", "rows_per_req", "pg_share", "non_app_share"):
                    s[key] = _summary(satfacts, key)
                for rate_name in ("A", "B", "C"):
                    opened = [w for w in windows if w.get("rate_name") == rate_name and w["mode"] == "open" and w.get("lg")]
                    if not opened:
                        continue
                    hists = [w["lg"]["histogram"] for w in opened if w["lg"].get("histogram")]
                    histogram = stats.merge(hists) if hists else None
                    latencies = [w["lg"].get("latency_ms", {}) for w in opened]
                    s["open"][rate_name] = {"target_rate": opened[0].get("target_rate"), "p50": _summary(latencies, "p50"),
                                             "p99": _summary(latencies, "p99"), "histogram": histogram,
                                             "errors": sum(w["lg"].get("errors") or 0 for w in opened),
                                             "merged": stats.percentiles_ms(histogram) if histogram else None}
                memories = [rep.get("memory", {}) for rep in matching]
                s["memory"] = {f"{phase}_{key}": _summary([m.get(phase, {}) for m in memories], key)
                               for phase in ("idle", "warm") for key in ("anon", "current")}
                s["memory"]["peak"] = _summary(memories, "peak")
                s["memory"]["image_bytes"] = res.get("meta", {}).get("images", {}).get(fw_id, {}).get("size_bytes")
                starts = core.get("starts") or {}
                s["start_ms"] = starts.get("summary") or _summary([rep.get("container", {}) for rep in matching], "start_ms")
                s["time_to_steady_s"] = _summary([rep.get("warmup", {}) for rep in matching], "time_to_steady_s")
                by_place = {place: [w["facts"]["rps"] for rep in matching if rep.get("placement") == place
                                   for w in rep.get("windows", []) if w in sat and w.get("facts", {}).get("rps") is not None]
                            for place in ("A", "B")}
                s["placement"] = stats.placement_spread(by_place)
                # A book label belongs to the workload of its window (F9). The kept window that got
                # the label also holds it, so row_labels sees it there too.
                book_labels = [label for entry in res.get("retry_book", {}).get("entries", [])
                               if entry.get("key", [])[:2] == [fw_id, int(core_id)]
                               and entry_workload(entry.get("key", [])) == workload for label in entry.get("labels", [])]
                precheck = fw.get("precheck", {})
                writes = bool(precheck.get("writes_each_request") or precheck.get("flags", {}).get("writes_each_request"))
                session_labels = []
                applied = core.get("applied")
                if res.get("kind") == "session" and res.get("meta", {}).get("knobs") == "winner" \
                        and applied and applied["point"] is None \
                        and not any(label.startswith("no sweep") for label in desc.get("labels", [])):
                    session_labels.append("no sweep winner")
                check = res.get("winner_check", {}).get(fw_id, {}).get(core_id, {})
                if check.get("passed") is False:
                    session_labels.append("winner check failed")
                s["labels"] = rules.row_labels(windows, len(matching), desc.get("labels", []) + session_labels, book_labels,
                    [rep.get("warmup", {}).get("status") for rep in matching], any(w.get("capped") for w in windows), writes)
                s["cv_flag"] = bool(s["saturation"] and s["saturation"]["cv_flag"])
                core["summary"][workload] = s
        fw["scaling"] = {}
        for workload in ("W1", "W2"):
            sats = [_median(fw.get("cores", {}).get(c, {}).get("summary", {}).get(workload, {}).get("saturation")) for c in ("1", "2")]
            fw["scaling"][workload] = rules.scaling(*sats)
    return res


def validate(res):
    """Return structural errors with their JSON locations."""
    errors = []

    def error(path, reason):
        errors.append(f"result check failed at {path}: {reason}\nTry: use a complete fwbench-result/1 result")

    def fields(value, path, required):
        if not isinstance(value, dict):
            error(path, "expected an object")
            return False
        for key, kind in required.items():
            if key not in value:
                error(f"{path}.{key}", "required key is missing")
            elif not isinstance(value[key], kind) or (isinstance(value[key], bool) and kind is not bool and (kind is int or isinstance(kind, tuple) and int in kind)):
                names = " or ".join(t.__name__ for t in kind) if isinstance(kind, tuple) else kind.__name__
                error(f"{path}.{key}", f"expected {names}")
        return True

    if not fields(res, "$", {"schema": str, "kind": str, "meta": dict, "plan": dict, "frameworks": dict,
                             "w3": dict, "sweeps": dict, "events": list, "retry_book": dict}):
        return errors
    if res.get("schema") != SCHEMA:
        error("$.schema", "unsupported schema")
    if res.get("kind") not in ("session", "sweep"):
        error("$.kind", "expected session or sweep")
    meta = res.get("meta")
    if isinstance(meta, dict):
        fields(meta, "$.meta", {"status": str, "repo": dict, "machine": dict})
        if meta.get("status") not in ("running", "complete", "stopped", "interrupted", "paused"):
            error("$.meta.status", "unsupported session status")
        if "knobs" in meta and meta["knobs"] not in ("winner", "default"):
            error("$.meta.knobs", "expected winner or default")
        rates = meta.get("step_rates")  # null or absent: the default sustainable plan (old results have no key)
        if rates is not None and (not isinstance(rates, list) or not rates or len(rates) > 12
                                  or any(isinstance(x, bool) or not isinstance(x, int) or x <= 0 for x in rates)
                                  or any(b <= a for a, b in zip(rates, rates[1:]))):
            error("$.meta.step_rates", "expected null or 1 to 12 positive integers in ascending order")
    plan = res.get("plan")
    if isinstance(plan, dict):
        fields(plan, "$.plan", {"seed": str, "phases": list})
        if isinstance(plan.get("phases"), list):
            for i, phase in enumerate(plan["phases"]):
                fields(phase, f"$.plan.phases[{i}]", {"name": str, "rounds": list})
    frameworks = res.get("frameworks")
    if "winner_check" in res and fields(res["winner_check"], "$.winner_check", {}):
        for fid, cores in res["winner_check"].items():
            path = "$.winner_check." + fid
            if not fields(cores, path, {}):
                continue
            for c, check in cores.items():
                cp = path + "." + str(c)
                if c not in ("1", "2"):
                    error(cp, "expected a string core count of 1 or 2")
                fields(check, cp, {"point": (str, type(None)), "ref_ratio": (int, float, type(None)),
                                   "main_ratio": (int, float, type(None)), "diff": (int, float, type(None)),
                                   "passed": (bool, type(None)), "reason": (str, type(None))})
    if not isinstance(frameworks, dict):
        return errors
    for fw_id, fw in frameworks.items():
        path = f"$.frameworks.{fw_id}"
        if not fields(fw, path, {"status": str, "discarded_windows": int, "seed": dict, "precheck": dict}):
            continue
        if fw.get("status") not in ("ok", "setup_failed", "conformance_failed", "app_crashed", "not_built"):
            error(path + ".status", "unsupported framework status")
        if fw.get("status") != "ok":
            if any(key in fw for key in ("cores", "scaling", "frozen")):
                error(path, "a failed framework still has measurements")
            continue
        fields(fw, path, {"descriptor": dict, "cores": dict, "scaling": dict})
        if isinstance(fw.get("descriptor"), dict):
            fields(fw["descriptor"], path + ".descriptor", {"sha256": str, "body": dict})
        if not isinstance(fw.get("cores"), dict):
            continue
        for core_id, core in fw["cores"].items():
            cp = path + ".cores." + str(core_id)
            if core_id not in ("1", "2"):
                error(cp, "expected a string core count of 1 or 2")
            if not fields(core, cp, {"frozen": dict, "rate_repeats": list, "repeats": list, "dropped": list, "summary": dict, "sustainable": (dict, type(None)), "starts": (dict, type(None))}):
                continue
            if "applied" in core and fields(core["applied"], cp + ".applied", {
                    "point": (str, type(None)), "knobs": dict, "connections": (int, type(None)), "source": str}):
                if core["applied"].get("source") not in ("winner", "default"):
                    error(cp + ".applied.source", "expected winner or default")
            for phase in ("rate_repeats", "repeats", "anchors"):
                if phase == "anchors" and phase not in core:  # an older result has no anchors
                    continue
                if not isinstance(core.get(phase), list):
                    continue
                for i, rep in enumerate(core[phase]):
                    rp = f"{cp}.{phase}[{i}]"
                    if not fields(rep, rp, {"phase": str, "index": int, "attempt": int, "windows": list}):
                        continue
                    if not isinstance(rep.get("windows"), list):
                        continue
                    for j, w in enumerate(rep["windows"]):
                        wp = f"{rp}.windows[{j}]"
                        fields(w, wp, {"name": str, "workload": str, "mode": str, "attempt": int,
                                       "status": str, "facts": dict, "checks": dict, "labels": list,
                                       "rate_name": (str, type(None)), "target_rate": (int, float, type(None)),
                                       "capped": bool, "length_s": (int, float), "gate": dict, "noise": dict,
                                       "burn": (dict, type(None)), "calib_before": dict, "calib_after": dict,
                                       "lg": (dict, type(None)), "failure": (dict, type(None))})
                        if isinstance(w, dict):
                            for key, choices in (("mode", ("open", "closed")), ("workload", ("W1", "W2", "W3")), ("status", ("kept", "dropped"))):
                                if w.get(key) not in choices:
                                    error(wp + "." + key, "unsupported value")
                            if isinstance(w.get("failure"), dict):
                                fields(w["failure"], wp + ".failure", {"check": str, "class": str})
                        if isinstance(w, dict) and isinstance(w.get("checks"), dict):
                            fields(w["checks"], wp + ".checks", {key: bool for key in rules.CHECK_CLASSES})
    def finite(value, path):
        if isinstance(value, float) and not math.isfinite(value):
            error(path, "the value is not finite")
        elif isinstance(value, dict):
            for key, child in value.items():
                finite(child, path + "." + str(key))
        elif isinstance(value, list):
            for i, child in enumerate(value):
                finite(child, f"{path}[{i}]")
    finite(res, "$")
    return errors


def core_of(res, fw_id, cores):
    """The core record of a framework, or {} when it has none. It never creates a record."""
    return (res.get("frameworks", {}).get(fw_id) or {}).get("cores", {}).get(str(cores)) or {}


def has_repeat(res, fw_id, cores, key, index):
    """True when the core record has a repeat with this index in key (rate_repeats, repeats, anchors)."""
    return any(rep.get("index") == index for rep in core_of(res, fw_id, cores).get(key, []))


def sustain_done(res, fw_id, cores):
    """A stopped sweep is saved with its steps, but it is not a finished unit."""
    sweep = core_of(res, fw_id, cores).get("sustainable")
    return sweep is not None and sweep.get("status") != "stopped"


def w3_done(res, fw_id, cores):
    return str(cores) in ((res.get("w3") or {}).get("frameworks") or {}).get(fw_id, {})


def progress(res):
    """Returns (done, total): the units of the plan for the frameworks that are still ok.

    A unit is one repeat, one sustainable sweep, one start series, one W3 run, or one drift check.
    The anchors are outside the plan. Pending deferred anchors count as unfinished units.
    """
    meta = res.get("meta", {})
    skip = set(meta.get("skip") or [])
    drift_points = (meta.get("params") or {}).get("drift_points") or []
    phases = {phase["name"]: phase["rounds"] for phase in res.get("plan", {}).get("phases", [])}
    done = total = 0

    def count(is_done):
        nonlocal done, total
        total += 1
        done += bool(is_done)

    def live(fw_id):
        return (res.get("frameworks", {}).get(fw_id) or {}).get("status") == "ok"

    def workloads(fw_id):
        return res["frameworks"][fw_id].get("descriptor", {}).get("body", {}).get("workloads", ["W1", "W2", "W3"])

    for name, key in (("rate", "rate_repeats"), ("measured", "repeats")):
        for r, rnd in enumerate(phases.get(name, [])):
            for fw_id, cores in rnd:
                if live(fw_id):
                    count(has_repeat(res, fw_id, cores, key, r))
    for rnd in phases.get("sustainable", []):
        for fw_id, cores in rnd:
            if live(fw_id) and "sustainable" not in skip and "W2" in workloads(fw_id):
                count(sustain_done(res, fw_id, cores))
    for rnd in phases.get("starts", []):
        for fw_id, cores in rnd:
            if live(fw_id) and "starts" not in skip:
                count(core_of(res, fw_id, cores).get("starts") is not None)
            if live(fw_id) and "w3" not in skip and "W3" in workloads(fw_id) and meta.get("w3_supported"):
                count(w3_done(res, fw_id, cores))
    calibration = meta.get("calibration") or {}
    if "middle" in drift_points and len(phases.get("measured", [])) > 1:
        count(calibration.get("middle") is not None)
    if "end" in drift_points:
        count(calibration.get("end") is not None)
    for unit in res.get("deferred", []):
        if unit["phase"] == "anchor" and live(unit["fid"]):
            count(False)
    return done, total


def load(path):
    try:
        res = json.loads(Path(path).read_text())
    except (OSError, ValueError) as exc:
        raise lib.Failure(f"result read failed because {exc}", "use a readable result JSON file") from exc
    errors = validate(res)
    if errors:
        raise lib.Failure("result read failed because " + "\n".join(errors), "use a valid fwbench-result/1 result")
    return res


def write_atomic(path, res):
    path = Path(path)
    temporary = None
    try:
        path.parent.mkdir(parents=True, exist_ok=True)
        with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=path.parent, prefix=path.name + ".", delete=False) as stream:
            temporary = Path(stream.name)
            json.dump(res, stream, indent=2, sort_keys=True, allow_nan=False)
            stream.write("\n")
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(temporary, path)
    except (OSError, ValueError, TypeError) as exc:
        raise lib.Failure(f"result write failed because {exc}", "check the result directory and the JSON values") from exc
    finally:
        if temporary is not None:
            temporary.unlink(missing_ok=True)


def public(res, repo_path, home, hostname):
    clean = copy.deepcopy(res)
    def trim(value):
        if isinstance(value, dict):
            if isinstance(value.get("lg"), dict):
                value["lg"].pop("histogram", None)
                value["lg"].pop("service_histogram", None)
            for child in value.values():
                trim(child)
        elif isinstance(value, list):
            for child in value:
                trim(child)
    trim(clean)
    meta = clean.get("meta") or {}
    # The names of paused containers can name a private project. The public result keeps the count.
    for night in meta.get("nights") or []:
        if isinstance(night.get("paused_containers"), list):
            night["paused_containers"] = len(night["paused_containers"])
    work = (meta.get("work") or {}).get("path")
    out = perf._public_result(clean, str(repo_path or ""), str(home or ""), hostname or "")
    # F19: the work directory and the temporary directory are outside the repository and the home
    # directory, and the arguments can name any path. No absolute host path stays.
    # The work directory keeps its sub-path (the runner names its own files there). A path under
    # the temporary directory keeps only its file name, because its sub-path can name a user.
    swaps = []
    for path, name, keep in ((work, "<work>", True), (tempfile.gettempdir(), "<tmp>", False)):
        if path:
            for variant in {str(path), os.path.realpath(str(path))}:
                swaps.append((variant.rstrip("/"), name, keep))
    swaps.sort(key=lambda swap: -len(swap[0]))
    return _scrub(out, swaps)


PATH_REST = r"/[^\s'\"<>|,;)\]]*"


def _swap(rest, name, keep):
    if keep or not rest.strip("/"):
        return name + rest
    return name + "/" + rest.rstrip("/").rsplit("/", 1)[-1]


# The roots of host paths on macOS and Linux. Container paths (/fwdata, /fwbin, /api) do not match.
HOST_PATH = re.compile(r"(?<![\w.~<>-])/(?:Users|private|var/folders|tmp|home|Volumes)/[^\s'\"<>|,;)\]]*")


def _scrub(value, swaps):
    if isinstance(value, dict):
        return {key: _scrub(item, swaps) for key, item in value.items()}
    if isinstance(value, list):
        return [_scrub(item, swaps) for item in value]
    if isinstance(value, str):
        # Swap a directory only where it starts a path and ends at a path boundary. On Linux the
        # temporary directory is /tmp, and a plain replace would also cut /private/tmp/x in two.
        for old, new, keep in swaps:
            value = re.sub(r"(?<![\w.~/<>-])" + re.escape(old) + r"(?![\w.~-])(" + PATH_REST + r")?",
                           lambda m, new=new, keep=keep: _swap(m.group(1) or "", new, keep), value)
        return HOST_PATH.sub(lambda m: "<host path>/" + (m.group(0).rstrip("/").rsplit("/", 1)[-1]), value)
    return value


def baseline_paths(repo, cpu):
    base = Path(repo) / "perf" / "baseline" / "frameworks" / perf.cpu_slug(cpu)
    return base.with_suffix(".json"), base.with_suffix(".md")


def write_baseline(result_path, repo=None):
    res = load(result_path)
    refused = rules.refusals(res)
    if res.get("meta", {}).get("smoke"):
        raise lib.Failure("baseline write failed because the result is a smoke run, and a smoke run is not a headline run",
                          "run a full session with strict checks, without --smoke")
    if refused:
        raise lib.Failure("baseline write failed because " + ", ".join(refused), "run a full clean session with strict checks")
    from . import fwreport
    repo = Path(repo) if repo is not None else lib.REPO
    meta = res["meta"]
    clean = public(res, meta["repo"].get("path", str(repo.resolve())), Path.home(), meta["machine"].get("hostname"))
    paths = baseline_paths(repo, meta["machine"]["cpu"])
    markdown = fwreport.build(clean)
    write_atomic(paths[0], clean)
    try:
        paths[1].write_text(markdown + "\n", encoding="utf-8")
    except OSError as exc:
        raise lib.Failure(f"baseline report write failed because {exc}", "check the baseline directory permissions") from exc
    return paths
