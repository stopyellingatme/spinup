"""Build a deterministic Markdown report from a framework benchmark result."""
import json
import sys
from pathlib import Path
import lib
from report import fmt, md_cell
from fw.harness.fwlib import SMOKE_BANNER
from . import result as results
from . import rules

HEADLINE = "| Framework | Data path | 1 core req/s | 2 core req/s | Scaling | App CPU/request us (1c / 2c) | Sustainable rate, p99 < 100 ms (1c / 2c) | p99 at rate A ms (1c / 2c) | p99 at rate B ms (1c / 2c) | Idle / warm memory MiB (1c / 2c) | Start time ms (1c / 2c) | Statements/request | Writes/request (WAL bytes) | Repeats | Label |"
LIMITS = (
    "One laptop. A Linux VM on Apple silicon. One workload family.",
    "A network inside the VM. Network stack work uses vCPUs outside the app cpuset.",
    "macOS chooses the vCPU placement. Calibration and rotation reduce this effect. They do not remove it.",
    "The M1 Max clock speed depends on the number of active cores. Scaling mixes the core count and the clock speed. "
    "There is no sustained-frequency data without powermetrics.",
    "The load generator is the spinup tool. A cross-check with wrk2 can limit its bias. Check the session notes for its status.",
    "ASP.NET Core and Spring Boot may be missing. Claims about the field are limited.",
    "Some rows use hand-written parts or custom topologies. Their labels identify them.",
    "The result measures cost on this setup. It cannot rank frameworks in general.",
)


def _json(value):
    return json.dumps(value, sort_keys=True, ensure_ascii=False)


def _number(value):
    if isinstance(value, dict):
        value = value.get("median")
    return fmt(value) if value is not None else "no data"


def _count(value):
    return f"{value:,}" if isinstance(value, int) and not isinstance(value, bool) else _number(value)


def _range(value):
    if not value:
        return "no data"
    text = f"{fmt(value['median'])} ({fmt(value['min'])}-{fmt(value['max'])})"
    return text + (" CV!" if value.get("cv_flag") else "")


def _table(out, headers, rows):
    out.append("| " + " | ".join(headers) + " |")
    out.append("|" + "|".join("---" for _ in headers) + "|")
    out.extend("| " + " | ".join(md_cell(cell) for cell in row) + " |" for row in rows)
    out.append("")


def _signin(out, result):
    """The W3 section (ADR 0042 section 9.3): run (a) at one connection, run (b) at saturation."""
    w3 = result.get("w3") or {}
    out.extend(["## Sign-in tables", ""])
    if w3.get("status") != "run":
        out.extend([f"not run: {w3.get('reason') or 'no reason recorded'}", ""])
        return
    rows = []
    for fw_id, fw in _frameworks(result):
        for core, rec in sorted((w3.get("frameworks") or {}).get(fw_id, {}).items(), key=lambda x: int(x[0])):
            if rec.get("status") != "run":
                rows.append([fw_id, core] + [rec.get("status", "no data") + ": " + (rec.get("reason") or "")] * 6)
                continue
            run_a, run_b = rec.get("run_a") or {}, rec.get("run_b") or {}
            first = (run_a.get("first") or {}).get("latency_ms") or {}
            samples = (run_a.get("samples") or {}).get("latency_ms") or {}
            per = run_b.get("app_cpu_s_per_signin")
            signins = run_b.get("signins_per_s_summary")
            shed = run_b.get("shed_503_per_s_summary")
            rows.append([fw_id, core, _number(first.get("max")), _number(samples.get("p50")), _number(samples.get("max")),
                         _range(signins) if signins else _number(run_b.get("signins_per_s")),
                         _range(shed) if shed else _number(run_b.get("shed_503_per_s")),
                         _number(per * 1000 if per is not None else None),
                         _number(run_b.get("errors")) + (f" ({run_b['first_error']})" if run_b.get("errors") and run_b.get("first_error") else ""),
                         str(run_b.get("kept", 1)) if run_b else "no data"])
    _table(out, ["Framework", "Cores", "First sign-in ms", "Sign-in p50 ms (20)", "Sign-in max ms (20)",
                 "Sign-ins/s (c8)", "Shed 503 answers/s (c8)", "App CPU ms/sign-in", "Errors (c8)", "Repeats (c8)"], rows)
    out.extend(["Run (a) uses one connection: one first sign-in, five warmups, then 20 samples. "
                "Run (b) is a closed window at 8 connections with 4 GiB of memory, with 5 repeats in a full session (ADR 14.13). "
                "Each repeat is a new container start and a new database. Sign-ins/s counts only the good answers. "
                "An app can shed sign-ins over its hash slots with 503 and Retry-After. The shed column counts these answers. "
                "The errors column counts every answer that is not good, so it includes the shed answers. "
                "The password hash settings differ between frameworks, so read the hash record of each result.", ""])


def _frameworks(data):
    def key(item):
        desc = item[1].get("descriptor", {}).get("body", {})
        return not desc.get("reference", False), desc.get("tier", 99), item[0]
    return sorted(data.get("frameworks", {}).items(), key=key)


def _failed(fw):
    status = fw.get("status", "unknown")
    detail = "conformance failed: no number" if status == "conformance_failed" else fw.get("failure", {}).get("detail", status)
    return "failed: " + status, detail


def _summary(fw, core, workload):
    return fw.get("cores", {}).get(core, {}).get("summary", {}).get(workload, {})


def _rate_cell(fw, core, workload, rate):
    c = fw.get("cores", {}).get(core)
    if c is None:
        return "not run (core count)"
    if workload == "W1" and rate == "A":
        return "n/a (W1 has no rate A)"
    frozen = c.get("frozen", {}).get(workload, {})
    if rate == "A":
        if frozen.get("A") is None:
            return "pending (pilot #99)"
        if frozen.get("below_A"):
            return "n/a (below rate A)"
    return _number(_summary(fw, core, workload).get("open", {}).get(rate, {}).get("p99"))


def _sustainable(core, workload):
    if workload == "W1":
        return "n/a (W2 only)"
    sweep = core.get("sustainable")
    if sweep is None:
        return "not run (sustainable sweep)"
    status = sweep.get("status") or "no status"
    if status in ("skipped", "not run"):
        return "not run (" + sweep.get("reason", "flag") + ")"
    if status not in ("run", "complete"):  # F20: a sweep that did not run makes no claim about the latency
        return status if status.startswith(("not run", "failed")) else f"failed: {status}"
    rate = (sweep.get("result") or {}).get("rate")
    return (_number(rate) if rate is not None else "n/a (no passing step)") + " one run"


def _steps(steps):
    """A short text of the sustainable steps: the percentage, the rate, the p99, and the result."""
    if not steps:
        return "none"
    def head(s):
        if s.get("fixed"):
            return f"fixed {_number(s.get('rate'))} req/s ({s.get('pct')}% of saturation)"
        return f"{s.get('pct')}%: {_number(s.get('rate'))} req/s"
    return ", ".join(f"{head(s)}, p99 {_number(s.get('p99_ms'))} ms, "
                     + ("pass" if s.get("passed") else "fail") + (" (marked)" if s.get("failure") else "")
                     for s in steps)


def _memory(summary):
    memory = summary.get("memory", {})
    cells = []
    for key in ("idle_anon", "warm_anon"):
        value = memory.get(key)
        value = value.get("median") if isinstance(value, dict) else value
        cells.append(fmt(value / 2**20) if value is not None else "no data")
    return " / ".join(cells)


def _start(core, summary):
    if summary.get("start_ms") is not None:
        return _number(summary["start_ms"])
    starts = core.get("starts") or {}
    if starts.get("status") in ("skipped", "not run"):
        return "not run (" + starts.get("reason", "flag") + ")"
    return "not run (start series)" if not starts else "no data"


def _headline(out, data, workload):
    out.append("## W2: authenticated list" if workload == "W2" else "## W1: a floor measure")
    out.append("")
    if workload == "W1":
        out.extend(["W1 measures the HTTP server and the default middleware. Go net/http has the thinnest floor (ADR 9.1.5).", ""])
    out.extend([HEADLINE, "|" + "|".join("---" for _ in range(15)) + "|"])
    for fw_id, fw in _frameworks(data):
        desc = fw.get("descriptor", {}).get("body", {})
        name = desc.get("name", fw_id)
        if fw.get("status") != "ok":
            status, detail = _failed(fw)
            cells = [name, status] + ["failed: " + fw["status"]] * 12 + [detail]
        elif workload not in desc.get("workloads", ["W1", "W2"]):
            cells = [name, desc.get("data_path", "no data")] + ["not run (workload)"] * 13
        else:
            ss = [_summary(fw, c, workload) for c in ("1", "2")]
            cc = [fw.get("cores", {}).get(c, {}) for c in ("1", "2")]
            scale = fw.get("scaling", {}).get(workload, {})
            if scale.get("efficiency") is None:
                scaling = "not run (both core counts required)"
            else:
                scaling = _number(scale["efficiency"]) + "x, per core " + " / ".join(_number(v) for v in scale["per_core"])
                if scale.get("flag"):
                    scaling += " (below 1.5)"
            labels = [", ".join(s.get("labels", [])) or "none" for s in ss]
            label = labels[0] if labels[0] == labels[1] else f"1c: {labels[0]}, 2c: {labels[1]}"
            if not desc.get("verified", False):
                label += ", not verified, not for publication"
            pair = lambda fn: " / ".join(fn(c, s) if c else "not run (core count)" for c, s in zip(cc, ss))
            cells = [name, "raw SQL" if desc.get("data_path") == "raw_sql" else desc.get("data_path", "no data"),
                     *[_range(s.get("saturation")) if c else "not run (core count)" for c, s in zip(cc, ss)], scaling,
                     pair(lambda c, s: _number(s.get("app_us_per_req"))), pair(lambda c, s: _sustainable(c, workload)),
                     " / ".join(_rate_cell(fw, c, workload, "A") for c in ("1", "2")),
                     " / ".join(_rate_cell(fw, c, workload, "B") for c in ("1", "2")), pair(lambda c, s: _memory(s)),
                     pair(_start), pair(lambda c, s: _number(s.get("statements_per_req"))),
                     pair(lambda c, s: _number(s.get("wal_bytes_per_req"))),
                     " / ".join(str(s["repeats"]) if "repeats" in s else "not run (core count)" for s in ss), label]
        out.append("| " + " | ".join(md_cell(cell) for cell in cells) + " |")
    out.append("")
    for fw_id, fw in _frameworks(data):
        scale = fw.get("scaling", {}).get(workload, {})
        if not scale.get("flag"):
            continue
        shares = [_summary(fw, c, workload) for c in ("1", "2")]
        pools = []
        for c in ("1", "2"):
            reps = fw.get("cores", {}).get(c, {}).get("repeats", [])
            env = reps[0].get("env", {}) if reps else fw.get("descriptor", {}).get("body", {}).get("env", {})
            pools.append(str(env.get("DATABASE_MAX_CONNS", "no data")))
        out.extend([f"- {md_cell(fw_id)} scaling below 1.5. PostgreSQL share: " + " / ".join(_number(s.get("pg_share")) for s in shares)
                    + ". DATABASE_MAX_CONNS: " + " / ".join(pools) + ". Non-app share: "
                    + " / ".join(_number(s.get("non_app_share")) for s in shares) + ".", ""])


def _paused(value):
    """The Paused containers cell. A public result holds a count, and a local result holds the names."""
    if isinstance(value, list):
        value = len(value)
    return "none" if not value else f"{value} container" + ("" if value == 1 else "s")


def _nights(out, result):
    """The Nights table (Amendment B). It prints for a session over several nights or a paused one."""
    nights = result.get("meta", {}).get("nights") or []
    if len(nights) < 2 and not any(n.get("status") == "paused" for n in nights):
        return
    rows = []
    for n in nights:
        cal = n.get("calibration")
        cal_text = ("start of session" if cal is None else
                    f"largest difference {_number(cal.get('max_diff_pct'))} percent, attempts {cal.get('attempts', 'no data')}")
        ref = n.get("reference")
        ref_text = "night 1" if ref is None else f"anchors, largest difference {_number(ref.get('max_diff_pct'))} percent"
        rows.append([str(n.get("n", "no data")), n.get("started") or "no data", n.get("ended") or "not ended",
                     n.get("status", "no data"), str(n.get("units", 0)), n.get("deadline") or "none", cal_text, ref_text,
                     _number(round(n["setup_s"] / 60, 1)) if n.get("setup_s") is not None else "no data",
                     _paused(n.get("paused_containers")), n.get("reason") or "none"])
    out.extend(["## Nights", ""])
    _table(out, ["Night", "Started", "Ended", "Status", "Units", "Deadline", "Calibration against night 1", "Window reference",
                 "Setup minutes", "Paused containers", "Reason"], rows)


def _flag(value):
    return "n/a" if value is None else "yes" if value else "no"


def _anchors(out, result):
    """The anchors between nights. They show a night effect and correct no row."""
    table = rules.anchor_table(result)
    if not table:
        return
    nights = [n["n"] for n in result.get("meta", {}).get("nights") or [] if n.get("status") != "refused"]
    rows = []
    for fw_id, core, workload, found in table:
        by_night = {r["night"]: r for r in found}
        for night in sorted(set(nights) | set(by_night)):
            r = by_night.get(night)
            if r is None:
                rows.append([f"{fw_id} c{core} {workload}", str(night)] + ["no data"] * 5)
                continue
            rows.append([f"{fw_id} c{core} {workload}", str(night), _number(r["rps"]), _number(r["app_us"]),
                         _number(round(r["diff_pct"], 2)) if r["diff_pct"] is not None else "no data",
                         _flag(r["flag_spread"]), _flag(r["flag_tolerance"])])
    out.extend(["## Anchors between nights", ""])
    _table(out, ["Row", "Night", "req/s", "App CPU/request us", "Difference to night 1 percent",
                 "Above the repeat spread", "Above 5 percent"], rows)
    out.extend(["The anchors show a night effect for the anchor frameworks only. They correct no other row.",
                "The spread flag is n/a when the headline row has fewer than 2 repeats.", ""])


def _repeats_by_night(core):
    """'repeats by night: 1:3 2:2' when the repeats of a core came from more than one night."""
    counts = {}
    for key in ("rate_repeats", "repeats"):
        for rep in core.get(key, []):
            night = rep.get("night", "-")
            counts[night] = counts.get(night, 0) + 1
    if len(counts) < 2:
        return None
    return "repeats by night: " + " ".join(f"{n}:{c}" for n, c in sorted(counts.items(), key=lambda x: str(x[0])))


def build(result: dict):
    meta = result.get("meta", {})
    machine, repo = meta.get("machine", {}), meta.get("repo", {})
    docker = meta.get("preflight", {}).get("docker", {})
    night_count = len(meta.get("nights") or [])
    partial = ([f"PARTIAL RESULT: {'%d of %d' % results.progress(result)} units, not for publication", ""]
               if meta.get("status") == "paused" else [])
    out = partial + ([SMOKE_BANNER, ""] if meta.get("smoke") else []) + ["# Framework benchmark result", "", f"- Commit: {md_cell(repo.get('sha', 'no data'))}",
           f"- Machine: {md_cell(machine.get('cpu', 'no data'))}, {md_cell(machine.get('os', 'no data'))}.",
           f"- Started: {md_cell(meta.get('started', 'no data'))}. Finished: {md_cell(meta.get('finished') or 'not finished')}.",
           f"- Docker: {md_cell(_json(docker))}.", f"- Layout: {md_cell(_json(meta.get('layout', {})))}.",
           f"- Calibration: {md_cell(_json(meta.get('calibration', {})))}.",
           f"- Order seed: {md_cell(meta.get('order', {}).get('seed', result.get('plan', {}).get('seed', 'no data')))}.",
           f"- Frozen rates: {md_cell(_json({k: v for k, v in meta.get('rates', {}).items() if k != 'frozen'}))}.",
           "- Mode: " + ("quick" if meta.get("quick") else "full") + ". Host checks: "
           + ("relaxed" if meta.get("relaxed") or meta.get("preflight", {}).get("relaxed") or meta.get("layout_relaxed") else "strict") + "."]
    commits = meta.get("runner_commits") or []
    if len(commits) > 1:
        out.append("- Runner commits: " + ", ".join(f"night {c['night']}: {md_cell(c['sha'][:12])}" for c in commits)
                   + ". The images and the measurement tools are those of night 1. The commits differ only in "
                   "runner files that ADR 0042 Amendment F lists.")
    out.extend("- " + md_cell(note) for note in meta.get("label_notes", []))
    if night_count > 1:
        out.append(f"- this result spans {night_count} nights")
        frozen = (meta.get("rates") or {}).get("frozen") or {}
        if frozen.get("rate_nights"):
            out.append("- rates frozen from rate repeats of nights " + ", ".join(str(n) for n in frozen["rate_nights"]))
    scope = ("one Linux host, no VM" if meta.get("host_os") == "linux" else "one laptop, one VM")
    out.extend(["", f"This result covers {scope}, and one workload family. Placement and clock speed can affect scaling.",
                "This result measures cost on this setup. It cannot rank frameworks in general.", ""])
    _nights(out, result)
    rate_rows = [[fw_id, core, workload, _json(frozen)] for fw_id, fw in _frameworks(result)
                 for core, c in sorted(fw.get("cores", {}).items(), key=lambda x: int(x[0]))
                 for workload, frozen in sorted(c.get("frozen", {}).items())]
    _table(out, ["Framework", "Cores", "Workload", "Frozen rates"], rate_rows)
    source = (meta.get("rates") or {}).get("source")
    if source:
        nights = ", ".join(str(n) for n in source.get("nights", []))
        reason = (meta.get("rates") or {}).get("source_stop_reason", "unknown reason")
        out.extend([f"The rates come from the session that started on {md_cell(source.get('started'))} "
                    f"(commit {md_cell(source.get('harness_sha', '')[:12])}), nights {md_cell(nights)}. "
                    f"That session stopped at {md_cell(reason)}.", ""])
    deferred = result.get("deferred", [])
    entries = result.get("retry_book", {}).get("entries", [])
    if deferred:
        out.extend(["## Deferred units", ""])
        _table(out, ["Phase", "Framework", "Cores", "Index", "Count", "Last reason"],
               [[u["phase"], u["fid"], str(u["cores"]), str(u["index"]), str(u["count"]), u["reason"]] for u in deferred])
        out.extend(["Deferred units run after their planned round.", ""])
    pending = {(u["fid"], u["cores"], u["phase"], u["index"]) for u in deferred}
    delayed = sum(bool(e.get("deferrals")) and tuple(e["key"]) not in pending for e in entries)
    if delayed:
        out.extend([f"{delayed} units ran after their round because of a deferral.", ""])
    if entries:
        counts = {}
        for entry in entries:
            fid, cores = entry["key"][:2]
            row = counts.setdefault((fid, cores), [0, 0])
            row[0] += entry.get("past_reruns", 0) + entry.get("reruns", 0)
            row[1] += entry.get("deferrals", 0)
        _table(out, ["Framework", "Cores", "Re-runs", "Deferrals"],
               [[fid, str(cores), str(reruns), str(deferrals)]
                for (fid, cores), (reruns, deferrals) in sorted(counts.items())])
    cooldowns = {}
    def collect_cooldowns(value, fid, cores):
        if isinstance(value, dict):
            cool = value.get("cooldown")
            records = ([cool] if isinstance(cool, dict) else []) + value.get("cooldowns", [])
            for rec in records:
                if rec.get("skipped") or not rec:
                    continue
                row = cooldowns.setdefault((fid, cores), [0, 0, 0])
                row[0] += rec.get("seconds", 0)
                row[1] += rec.get("passes", 0)
                row[2] += int(rec.get("ok") is False)
            for key, child in value.items():
                if key not in ("cooldown", "cooldowns"):
                    collect_cooldowns(child, fid, cores)
        elif isinstance(value, list):
            for child in value:
                collect_cooldowns(child, fid, cores)
    for fid, fw in _frameworks(result):
        for cores, core in fw.get("cores", {}).items():
            collect_cooldowns(core, fid, cores)
    for fid, cores in result.get("w3", {}).get("frameworks", {}).items():
        for core, rec in cores.items():
            collect_cooldowns(rec, fid, core)
    if cooldowns:
        _table(out, ["Framework", "Cores", "Cool-down seconds", "Passes", "Timeouts"],
               [[fid, str(cores), _number(seconds), str(passes), str(timeouts)]
                for (fid, cores), (seconds, passes, timeouts) in sorted(cooldowns.items())])
    _headline(out, result, "W2")
    _headline(out, result, "W1")
    _signin(out, result)
    out.extend(["## Open-loop latency", ""])
    rows = []
    for fw_id, fw in _frameworks(result):
        for core, c in sorted(fw.get("cores", {}).items(), key=lambda x: int(x[0])):
            for workload, s in sorted(c.get("summary", {}).items()):
                for rate in (("B",) if workload == "W1" else ("A", "B", "C")):
                    opened = s.get("open", {}).get(rate)
                    frozen = c.get("frozen", {}).get(workload, {})
                    if rate == "A" and (frozen.get("A") is None or frozen.get("below_A")):
                        absent = "pending (pilot #99)" if frozen.get("A") is None else "n/a (below rate A)"
                        rows.append([fw_id, core, workload, rate] + [absent] * 8)
                    elif opened:
                        merged = opened.get("merged") or {}
                        rows.append([fw_id, core, workload, rate, _number(opened.get("target_rate")),
                                     _number(opened.get("p50")), _number(opened.get("p99")), _number(merged.get("p50")),
                                     _number(merged.get("p99")), _number(merged.get("p999")) if merged.get("p999") is not None else "n/a (under 10,000 samples)",
                                     _number(merged.get("samples")), _count(opened.get("errors"))])
                    else:
                        rows.append([fw_id, core, workload, rate] + ["no data"] * 8)
    _table(out, ["Framework", "Cores", "Workload", "Rate", "Target req/s", "Repeat p50 ms", "Repeat p99 ms",
                 "Merged p50 ms", "Merged p99 ms", "Merged p99.9 ms", "Samples", "Errors"], rows)
    out.extend(["Latency starts at the scheduled send time. This reduces coordinated omission.",
                "Closed-loop latency can hide queues. Merged percentiles can differ from the median of repeat percentiles.", "",
                "## Tuning sweeps", ""])
    if not result.get("sweeps"):
        out.extend(["No tuning sweep in this session (the pilot, issue #99)", ""])
    for fw_id, cores in sorted(result.get("sweeps", {}).items()):
        for core, sweep in sorted(cores.items(), key=lambda x: int(x[0])):
            out.extend([f"### {md_cell(fw_id)}, {md_cell(core)} cores", ""])
            _table(out, ["Point", "Connections", "Knobs", "Saturation", "Steps", "Score", "Status"],
                   [[point.get("id", str(i)), _number(point.get("connections")), _json(point.get("knobs", {})),
                     _number(point.get("saturation")), _steps(point.get("steps", [])), _number(point.get("score")),
                     point.get("status", "no data")] for i, point in enumerate(sweep.get("points", []))])
            winner = md_cell(sweep.get("winner") if sweep.get("winner") is not None else "pending (pilot #99)")
            fixed = sweep.get("fixed_steps") or (result.get("meta") or {}).get("step_rates")
            note = (f" The steps were fixed at {', '.join(str(r) for r in fixed)} req/s (--step-rates). "
                    "This is a pilot result and not a score under the ADR 0042 section 16 rule. It gives no headline winner.") if fixed else ""
            out.extend([f"Winner: {winner}.{note}",
                        f"Time box used: {_number(sweep.get('time_box_s_used'))} s.", ""])
    if result.get("winner_check"):
        out.extend(["## Winner check", "", "W2 saturation ratio to spinup. The tolerance is 5 percent.", ""])
        _table(out, ["Framework", "Cores", "Point", "Reference ratio", "Main ratio", "Difference (percent)", "Passed"],
               [[fw_id, core, check.get("point") or "none", _number(check.get("ref_ratio")),
                 _number(check.get("main_ratio")),
                 _number(100 * check["diff"]) if check.get("diff") is not None else "n/a",
                 ("yes" if check["passed"] else "no") if check.get("passed") is not None
                 else f"not run ({check.get('reason')})"]
                for fw_id, cores in sorted(result["winner_check"].items())
                for core, check in sorted(cores.items(), key=lambda x: int(x[0]))])
    out.extend(["## Spinup cache rows", "", "The seed has 100 users, so the cache hit rate is 100 percent by design.",
                "The decode cache is a kit feature. Each request still reads the database session.",
                "Other frameworks may have no equivalent cache.", ""])
    for fw_id in ("spinup", "spinup_cacheoff"):
        fw = result.get("frameworks", {}).get(fw_id)
        cache = "cache off" if fw_id.endswith("cacheoff") else "cache on"
        proof = meta.get("images", {}).get(fw_id, {}).get("proof", {})
        if fw is None:
            text = "not run (framework absent)"
        elif cache == "cache off" and proof.get("passed") is not True:
            text = "not built (" + str(proof.get("check", "proof missing")) + ")"
        elif fw.get("status") != "ok":
            text = "failed: " + fw["status"]
        else:
            text = " / ".join(_range(_summary(fw, c, "W2").get("saturation")) for c in ("1", "2")) + " req/s"
        out.append(f"- {cache}: {md_cell(text)}")
    out.extend(["", "## Ceilings", ""])
    ceilings = meta.get("ceilings")
    if ceilings is None:
        out.extend(["Not measured: issue #83 has no ceilings file yet.",
                    "The label `limited by load generator or PostgreSQL` uses only the 70 percent CPU rule of ADR section 7.", ""])
    else:
        _table(out, ["Workload", "1 core req/s", "2 core req/s", "Body bytes"],
               [[w, _number(ceilings.get(w, {}).get("1")), _number(ceilings.get(w, {}).get("2")),
                 _number(ceilings.get("detail", {}).get("body_bytes", {}).get(w))] for w in ("W1", "W2")])
        out.extend([f"- Ceiling commit: {md_cell(ceilings.get('commit', 'no data'))}.",
                    f"- Measured at: {md_cell(ceilings.get('measured_at', 'no data'))}.",
                    f"- Open-loop maximum: {_number(ceilings.get('loadgen_open_max'))} req/s.",
                    f"- Details: {md_cell(_json(ceilings.get('detail', {})))}.", ""])
    out.extend(["## Configuration appendix", "", f"PostgreSQL settings: {md_cell(_json(meta.get('pg_settings', {})))}.", ""])
    for fw_id, fw in _frameworks(result):
        out.extend([f"### {md_cell(fw_id)}", ""])
        if fw.get("status") != "ok":
            out.extend([md_cell(_failed(fw)[1]), ""])
            continue
        desc = fw.get("descriptor", {}).get("body", {})
        image = meta.get("images", {}).get(fw_id, {})
        for title, value in (("Version and source", desc.get("version", {})), ("Image", image),
                             ("Image build", desc.get("image", {})), ("Command", desc.get("cmd", [])),
                             ("Environment", desc.get("env", {})), ("Workers", desc.get("workers", {})),
                             ("Pool and knobs", {c: core["applied"] for c, core in sorted(fw.get("cores", {}).items())
                                                 if "applied" in core}
                              or {"connections": desc.get("connections"), "knobs": desc.get("knobs", {})}),
                             ("Middleware", desc.get("middleware", "no data")), ("Configuration sheet", desc.get("config_sheet", "no data")),
                             ("Conformance statements and EXPLAIN", fw.get("precheck", {}))):
            out.append(f"- {title}: {md_cell(_json(value))}.")
        out.extend(["- Verified: " + ("yes" if desc.get("verified") else "not verified, not for publication") + ".",
                    "- Review links: " + md_cell(_json(desc["review_links"])) if desc.get("review_links") else "- Review links: pending (issue #100)", ""])
        cores = sorted(fw.get("cores", {}).items(), key=lambda x: int(x[0]))
        if night_count > 1:  # the Night column and the count by night show up only for several nights
            _table(out, ["Cores", "Phase", "Index", "Night", "Image", "Environment"],
                   [[core, phase, str(rep.get("index", "no data")), str(rep.get("night", "-")), rep.get("image", "no data"),
                     _json(rep.get("env", {}))] for core, c in cores
                    for phase in ("rate_repeats", "repeats", "anchors") for rep in c.get(phase, [])])
            out.extend(f"- cores {core}: {line}" for core, c in cores if (line := _repeats_by_night(c)))
            out.append("")
        else:
            _table(out, ["Cores", "Phase", "Index", "Image", "Environment"],
                   [[core, phase, str(rep.get("index", "no data")), rep.get("image", "no data"), _json(rep.get("env", {}))]
                    for core, c in cores for phase in ("rate_repeats", "repeats", "anchors") for rep in c.get(phase, [])])
    out.extend(["## Limits", ""])
    out.extend(f"{i}. {text}" for i, text in enumerate(LIMITS, 1))
    _anchors(out, result)
    sessions = ("one session over %d nights (see Nights and Anchors between nights)." % night_count if night_count > 1
                else "one session in this result (issue #102)")
    out.extend(["", "## Run status", "", "Status: " + md_cell(meta.get("status", "no data")) + ".",
                "Difference between sessions: " + sessions,
                "Placement spread is the absolute difference between the medians for A and B.",
                "The placement flag compares this difference with the largest range inside either group.", ""])
    metrics, placements, marked, errors = [], [], [], []
    def metrics_in(value, prefix):
        if not isinstance(value, dict):
            return
        if all(key in value for key in ("min", "median", "max")):
            metrics.append([prefix, _number(value["min"]), _number(value["median"]), _number(value["max"]),
                            "CV!" if value.get("cv_flag") else "none"])
        else:
            for key, child in sorted(value.items()):
                metrics_in(child, prefix + "/" + key)
    for fw_id, fw in _frameworks(result):
        for core, c in sorted(fw.get("cores", {}).items(), key=lambda x: int(x[0])):
            for workload, s in sorted(c.get("summary", {}).items()):
                prefix = f"{fw_id}/{core}/{workload}"
                metrics_in(s, prefix)
                if "errors" in s:
                    errors.append([prefix, str(s["errors"])])
                placement = s.get("placement", {})
                placements.append([prefix, _number(placement.get("spread")) if placement.get("spread") is not None else "not run (both placements required)",
                                   _number(placement.get("repeat_spread")) if placement.get("repeat_spread") is not None else "not run (both placements required)",
                                   str(placement.get("flag")) if placement.get("flag") is not None else "n/a (both placements required)"])
            for phase in ("rate_repeats", "repeats", "anchors"):
                for rep in c.get(phase, []):
                    for w in rep.get("windows", []):
                        failed_checks = [key for key, passed in sorted(w.get("checks", {}).items()) if passed is False]
                        if failed_checks or w.get("failure") or w.get("status") == "dropped":
                            marked.append([fw_id, core, phase, str(rep.get("index", "no data")), w.get("name", "no data"),
                                           ", ".join(failed_checks) or _json(w.get("failure")), w.get("status", "kept")])
                    if rep.get("labels"):
                        marked.append([fw_id, core, phase, str(rep.get("index", "no data")), "repeat", ", ".join(rep["labels"]), "kept"])
            sweep = c.get("sustainable") or {}
            for step in sweep.get("steps", []):
                for w in step.get("dropped", []) + ([step["window"]] if step.get("window") else []):
                    if w.get("failure") or w.get("status") == "dropped":
                        marked.append([fw_id, core, "sustainable", str(w.get("attempt", 0)), w.get("name", "no data"),
                                       _json(w.get("failure")), w.get("status", "kept")])
            for attempt in c.get("dropped", []):
                marked.append([fw_id, core, attempt.get("phase", "no data"), str(attempt.get("index", "no data")),
                               attempt.get("window", "repeat"), _json(attempt.get("failure")), attempt.get("action", "dropped")])
    _table(out, ["Metric", "Minimum", "Median", "Maximum", "Flag"], metrics)
    _table(out, ["Placement", "Spread", "Repeat spread", "Flag"], placements)
    if errors:
        out.extend(["The errors count every answer that is not good in the kept windows: transport errors, "
                    "status codes other than 2xx, and body mismatches with the expect file. Saturation req/s counts only the good answers.", ""])
        _table(out, ["Row", "Errors"], errors)
    out.extend(["Drift flag: " + md_cell(str(meta.get("calibration", {}).get("drift_flag", False))) + ".", ""])
    if marked:
        _table(out, ["Framework", "Cores", "Phase", "Index", "Window", "Check", "Status"], marked)
    else:
        out.extend(["No dropped or marked windows.", ""])
    return "\n".join(out).rstrip()


def main(json_path, md_path=None, echo=True):
    try:
        text = build(results.load(json_path))
        if md_path:
            Path(md_path).write_text(text + "\n", encoding="utf-8")
    except (lib.Failure, OSError) as exc:
        print(f"fwbench: report failed because {exc}\nTry: {getattr(exc, 'hint', 'check the report directory')}", file=sys.stderr)
        return 1
    if echo:
        print(text)
    return 0
