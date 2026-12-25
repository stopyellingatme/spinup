#!/usr/bin/env python3
"""fwbench: the session runner of the framework benchmark (ADR 0042, issue #86).

Run it from the repository root:
  python3 -I -B scripts/perf/fw/runner/fwbench.py run --quick --frameworks spinup --cores 1,2
  python3 -I -B scripts/perf/fw/runner/fwbench.py check perf/results/frameworks/<file>.json
  python3 -I -B scripts/perf/fw/runner/fwbench.py plan --frameworks spinup,spinup_cacheoff --seed 105622ff

Exit codes: 0 complete, 1 error or stop, 2 usage, 3 complete with a stopped framework,
4 paused at the deadline (a multi-night session, ADR 0042 Amendment B), 128 + the signal number after a signal.
"""

import argparse
import datetime
import json
import os
import re
import shlex
import subprocess
import sys
import time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[2]))

import lib  # noqa: E402
from fw.harness import fwlib  # noqa: E402
from fw.harness.fwlib import HarnessError  # noqa: E402
from fw.runner import guard as guardmod  # noqa: E402
from fw.runner import order, result, rules, session, spinupimg, tools  # noqa: E402
from fw.runner.fakes import RealClock  # noqa: E402

REPO = fwlib.REPO
SKIPS = ("sustainable", "starts", "winner", "w3")
# The options that a resume can set again. Every other option is the option of night 1.
RESUME_FLAGS = ("--resume", "--deadline", "--work", "--apps-dir", "--jobs", "--vm-process", "--allow-container",
                "--pause-container", "--default-knobs", "--runner-change")


def ids(text):
    out = [x.strip() for x in text.split(",") if x.strip()]
    if not out:
        raise argparse.ArgumentTypeError("the list is empty. Try: --frameworks spinup")
    return out


def cores(text):
    try:
        out = sorted({int(x) for x in text.split(",") if x.strip()})
    except ValueError:
        raise argparse.ArgumentTypeError(f"{text!r} is not a list of core counts. Try: --cores 1,2") from None
    if not out or any(c not in (1, 2) for c in out):
        raise argparse.ArgumentTypeError(f"{text!r} has a core count other than 1 or 2. Try: --cores 1,2")
    return out


def step_rates(text):
    """The rates of sweep --step-rates: 1 to 12 positive integers in strictly ascending order."""
    hint = "Try: --step-rates 600,912,1200"
    try:
        out = [int(x) for x in text.split(",") if x.strip()]
    except ValueError:
        raise argparse.ArgumentTypeError(f"{text!r} is not a list of whole numbers. {hint}") from None
    if not out:
        raise argparse.ArgumentTypeError(f"the list of step rates is empty. {hint}")
    if any(x <= 0 for x in out):
        raise argparse.ArgumentTypeError(f"{text!r} has a rate that is not positive. A rate is in requests for each second. {hint}")
    if any(b <= a for a, b in zip(out, out[1:])):
        raise argparse.ArgumentTypeError(f"{text!r} is not in strictly ascending order. The sweep stops at the first failed step. {hint}")
    if len(out) > rules.MAX_STEP_RATES:
        raise argparse.ArgumentTypeError(f"{text!r} has {len(out)} rates and the limit is {rules.MAX_STEP_RATES}. "
                                         "Each step takes one window. Try: pass at most 12 rates, for example --step-rates 600,912,1200")
    return tuple(out)


def skips(text):
    out = ids(text)
    bad = [x for x in out if x not in SKIPS]
    if bad:
        raise argparse.ArgumentTypeError(f"unknown --skip value {', '.join(bad)}. Try: --skip {','.join(SKIPS)}")
    return out


def parser():
    ap = argparse.ArgumentParser(prog="fwbench.py", description=__doc__.split("\n")[0])
    sub = ap.add_subparsers(dest="cmd", required=True)
    r = sub.add_parser("run", help="run one session")
    r.add_argument("--quick", action="store_true")
    r.add_argument("--frameworks", type=ids)
    r.add_argument("--apps-dir")
    r.add_argument("--cores", type=cores, default=[1, 2])
    r.add_argument("--repeats", type=int)
    r.add_argument("--rate-repeats", type=int)
    r.add_argument("--rate-a")
    r.add_argument("--rates-from", metavar="FILE", help="reuse frozen rates from an unfinished full session")
    r.add_argument("--ceilings")
    r.add_argument("--reference-expect")
    r.add_argument("--out")
    r.add_argument("--work")
    r.add_argument("--relaxed", action="store_true")
    r.add_argument("--smoke", action="store_true",
                   help="a test run on a small host (at least 4 logical CPUs): the quick profile, relaxed host checks, "
                        "roles that may share a physical core. It is never a headline run, and baseline refuses it")
    r.add_argument("--allow-container", action="append", default=[], metavar="NAME",
                   help="a container name (or a glob such as 'fwdev-*') that may run beside the topology")
    r.add_argument("--skip", type=skips, default=[])
    r.add_argument("--default-knobs", action="store_true",
                   help="use the descriptor knobs instead of the sweep winners")
    r.add_argument("--jobs", type=int, default=2)
    r.add_argument("--lg-max-rate", type=int, default=session.LG_MAX_RATE)
    r.add_argument("--vm-process", default=fwlib.DEFAULT_VM_PROCESS,
                   help="the name of the VM process for the host noise sampler (macOS only: Linux ignores it)")
    r.add_argument("--deadline", metavar="TEXT",
                   help="end the night before this time: HH:MM (the next local time), an ISO time such as "
                        "2026-12-09T07:30, or +9h or +30m from now. The session pauses and exits with code 4")
    r.add_argument("--resume", metavar="FILE",
                   help="continue the session of a partial result file (status paused, interrupted, or running). "
                        "Only --deadline, --work, --apps-dir, --jobs, --vm-process, --allow-container, "
                        "and --pause-container can go with it. --default-knobs must match night 1")
    r.add_argument("--runner-change", action="store_true",
                   help="only with --resume: accept a later harness commit that changes only the retry and report "
                        "code of the runner (ADR 0042 Amendment F). The images stay those of night 1")
    r.add_argument("--anchors", type=ids, default=[],
                   help="frameworks that run one closed-window repeat on every night, to show the night effect "
                        "(for example spinup,django). Set it on night 1")
    r.add_argument("--pause-container", action="append", default=[], metavar="NAME",
                   help="stop this container for the session and start it again at the end. It can repeat")
    s = sub.add_parser("sweep", help="the tuning sweep of ADR 0042 section 16")
    s.add_argument("--framework", required=True)
    s.add_argument("--apps-dir")
    s.add_argument("--reference-expect", help="the expect file of a reference session, for a framework that is not the reference")
    s.add_argument("--cores", type=cores, default=[1, 2])
    s.add_argument("--out")
    s.add_argument("--quick", action="store_true")
    s.add_argument("--work")
    s.add_argument("--allow-container", action="append", default=[])
    s.add_argument("--jobs", type=int, default=2)
    s.add_argument("--step-rates", type=step_rates, metavar="R1,R2,...",
                   help="use these fixed rates (requests for each second, ascending) for the sustainable steps of "
                        "every point. This is a pilot tool: the sweep gives no headline winner")
    p = sub.add_parser("report", help="print the Markdown report of a result")
    p.add_argument("file")
    p.add_argument("--md")
    p.add_argument("--sweep")
    b = sub.add_parser("baseline", help="write perf/baseline/frameworks/<cpu>.{json,md}")
    b.add_argument("file")
    c = sub.add_parser("check", help="check a result file")
    c.add_argument("file")
    o = sub.add_parser("plan", help="print the order of a session (no Docker)")
    o.add_argument("--frameworks", type=ids, default=["spinup", "spinup_cacheoff"])
    o.add_argument("--cores", type=cores, default=[1, 2])
    o.add_argument("--seed", required=True)
    o.add_argument("--quick", action="store_true")
    t = sub.add_parser("tools-image", help="build fwbench-tools:local (needs the network one time)")
    t.add_argument("--force", action="store_true")
    g = sub.add_parser("build-spinup", help="build the spinup images only")
    g.add_argument("--variant", choices=["cacheoff"])
    g.add_argument("--work")
    g.add_argument("--jobs", type=int, default=2)
    dn = sub.add_parser("down", help="remove every fwbench- container and the network")
    dn.add_argument("--work")
    return ap


def deadline_epoch(text, now_s):
    """The epoch seconds of a --deadline text. Forms: HH:MM, an ISO time, +9h, +30m.

    HH:MM is the next local time that is strictly after now. An ISO time without an offset is local.
    """
    hint = "Try: --deadline 07:30"
    text = (text or "").strip()
    rel = re.fullmatch(r"\+(\d+(?:\.\d+)?)([hm])", text)
    if rel:
        return now_s + float(rel.group(1)) * (3600 if rel.group(2) == "h" else 60)
    clock = re.fullmatch(r"(\d{1,2}):(\d{2})", text)
    try:
        if clock:
            hh, mm = int(clock.group(1)), int(clock.group(2))
            now = datetime.datetime.fromtimestamp(now_s)
            when = now.replace(hour=hh, minute=mm, second=0, microsecond=0)
            if when.timestamp() <= now_s:
                when = (when + datetime.timedelta(days=1)).replace(hour=hh, minute=mm)
            return when.timestamp()
        if text:
            return datetime.datetime.fromisoformat(text).timestamp()
    except ValueError:
        pass
    raise HarnessError(f"the deadline {text!r} is not a time", "the forms are HH:MM, an ISO time such as 2026-12-09T07:30, +9h, and +30m",
                       hint[len("Try: "):])


def run_flags(argv):
    """The long options of a run command line, with an abbreviation resolved to the full name."""
    known = sorted({o for act in parser()._subparsers._group_actions[0].choices["run"]._actions
                    for o in act.option_strings if o.startswith("--")})
    out = []
    for tok in argv:
        if not tok.startswith("--"):
            continue
        name = tok.split("=", 1)[0]
        hits = [o for o in known if o == name] or [o for o in known if o.startswith(name)]
        out.append(hits[0] if len(hits) == 1 else name)
    return out


def merge_resume(a, argv):
    """Night 2 and later: the flags of night 1 (meta.args) plus the few flags that a resume can set.

    Returns (namespace, partial result). The namespace has out set to the partial file.
    """
    for flag in run_flags(argv):
        if flag not in RESUME_FLAGS:
            raise HarnessError(f"the flag {flag} cannot change on resume", "the session uses the flags of night 1",
                               f"remove {flag}")
    res = result.load(a.resume)  # a bad file gives a lib.Failure with a Try line
    meta = res.get("meta", {})
    try:
        first = parser().parse_args(meta.get("args") or [])
    except SystemExit:  # argparse printed its own usage error
        first = None
    if res.get("kind") != "session" or first is None or first.cmd != "run":
        raise HarnessError("the file has no record of the flags of night 1", f"its kind is {res.get('kind')}",
                           "pass the partial result file of a session from this runner version")
    given = set(run_flags(argv))
    stored_default = meta.get("knobs", "default") == "default"
    if "--default-knobs" in given and a.default_knobs != stored_default:
        raise HarnessError("the knobs choice cannot change on resume", "the session uses the choice of night 1",
                           "remove --default-knobs")
    first.default_knobs = stored_default
    for dest, flag in (("work", "--work"), ("apps_dir", "--apps-dir"), ("jobs", "--jobs"), ("vm_process", "--vm-process"),
                       ("allow_container", "--allow-container")):
        if flag in given:
            setattr(first, dest, getattr(a, dest))
    first.work = first.work or (meta.get("work") or {}).get("path")
    first.pause_container = a.pause_container
    first.out = a.resume
    first.resume, first.deadline, first.runner_change = a.resume, a.deadline, a.runner_change
    first.rates_from = None  # the imported rates already belong to this session
    return first


def host_cmd():
    return fwlib.Cmd(shlex.split(os.environ.get("FWBENCH_HOST", "")))


def start_caffeinate():
    """S0: keeps the Mac awake for the session. caffeinate -w ends with this process.

    It runs only when the benchmark host is this Mac. A Linux host has no caffeinate (D2).
    """
    if sys.platform != "darwin" or os.environ.get("FWBENCH_HOST"):
        return None
    try:
        p = subprocess.Popen(["caffeinate", "-dimsu", "-w", str(os.getpid())], stdin=subprocess.DEVNULL,
                             stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True)
    except OSError:
        return None
    lib.track(p.pid)
    return p


def cmd_run(a, argv):
    if a.rates_from and (a.resume or a.quick or a.smoke):
        raise HarnessError("--rates-from requires a new full session", "it cannot accompany --resume, --quick, or --smoke",
                           "start a new full session with --rates-from FILE")
    deadline = deadline_epoch(a.deadline, time.time()) if a.deadline else None
    if a.runner_change and not a.resume:
        raise HarnessError("--runner-change requires --resume", "a new session has no earlier harness commit",
                           "remove --runner-change")
    if a.resume:
        a = merge_resume(a, argv)
    frameworks = a.frameworks or (["spinup"] if a.quick else ["spinup", "spinup_cacheoff"])
    out = Path(a.out) if a.out else REPO / "perf" / "results" / "frameworks" / f"{lib.stamp()}.json"
    args = session.Args(quick=a.quick, frameworks=frameworks, apps_dir=a.apps_dir, cores=a.cores, repeats=a.repeats,
                        rate_repeats=a.rate_repeats, rate_a=a.rate_a, ceilings=a.ceilings,
                        reference_expect=a.reference_expect, out=str(out.resolve()), work=a.work,
                        relaxed=a.relaxed or a.quick or a.smoke, allow=a.allow_container, skip=a.skip, jobs=a.jobs,
                        lg_max_rate=a.lg_max_rate, vm_process=a.vm_process, smoke=a.smoke, argv=argv,
                        deadline=deadline, resume=a.resume, rates_from=a.rates_from, anchors=a.anchors, pause_containers=a.pause_container,
                        default_knobs=a.default_knobs, runner_change=a.runner_change)
    docker, host = fwlib.Docker(), host_cmd()
    s = session.Session(args, docker, host, RealClock())
    rc = 1
    with guardmod.Guard(s.topo, s.work / "runner.lock", write_result=s.write_final) as g:
        s.guard = g
        start_caffeinate()
        rc = s.run()
    left = s.topo.bench_containers() if g.armed else []
    if left or g.exit_code:
        print(f"error: fwbench containers stayed after the session: {', '.join(left) or 'see above'}\n"
              "Try: run 'fwbench.py down'", file=sys.stderr)
        return 1
    if s.restart_failed:
        print(f"error: these containers did not start again: {', '.join(s.restart_failed)}\n"
              f"Try: run 'docker start {' '.join(s.restart_failed)}'", file=sys.stderr)
        return 1
    print(f"result: {out}")
    print(f"report: {out.with_suffix('.md')}")
    if rc == 4:
        print(f"paused: {s.res['meta'].get('stop_reason')}")
        later = "use a later --deadline. " if s.night_units == 0 else ""
        print(f"Try: {later}python3 -I -B scripts/perf/fw/runner/fwbench.py run --resume {out} --deadline HH:MM")
    return rc


def cmd_sweep(a, argv):
    out = Path(a.out) if a.out else REPO / "perf" / "results" / "frameworks" / f"sweep-{lib.stamp()}.json"
    args = session.Args(quick=a.quick, frameworks=[a.framework], apps_dir=a.apps_dir, cores=a.cores,
                        out=str(out.resolve()), work=a.work, relaxed=a.quick, allow=a.allow_container, jobs=a.jobs,
                        argv=argv, reference_expect=a.reference_expect, step_rates=a.step_rates)
    docker, host = fwlib.Docker(), host_cmd()
    s = session.Session(args, docker, host, RealClock())
    with guardmod.Guard(s.topo, s.work / "runner.lock", write_result=s.write_final) as g:
        s.guard = g
        start_caffeinate()
        rc = s.sweep()
    print(f"result: {out}")
    return rc


def cmd_check(a):
    try:
        res = json.loads(Path(a.file).read_text())
    except (OSError, ValueError) as err:
        print(f"error: cannot read {a.file}: {err}\nTry: pass the path of a result JSON file", file=sys.stderr)
        return 1
    errors = result.validate(res)
    for e in errors:
        print(e)
    if errors:
        return 1
    meta = res["meta"]
    fws = ", ".join(f"{k} {v['status']}" for k, v in sorted(res["frameworks"].items()))
    nights = meta.get("nights") or []
    left = ""
    if meta["status"] == "paused" and nights:
        done, total = result.progress(res)
        left = f", night {len(nights)}, {total - done} units left"
    print(f"ok: {res['kind']} result, status {meta['status']}{left}, frameworks: {fws}, w3: {res['w3'].get('status')}")
    if nights:
        print(f"nights: {len(nights)}")
    smoke = bool(meta.get("smoke"))
    print("smoke: yes. " + fwlib.SMOKE_BANNER if smoke else "smoke: no")
    return 0


def cmd_plan(a):
    plan = order.build_plan(a.frameworks, a.cores, rules.params(a.quick), a.seed)
    print(f"seed {plan['seed']}, digest {order.plan_digest(plan)[:16]}")
    for phase in plan["phases"]:
        for i, rnd in enumerate(phase["rounds"]):
            print(f"{phase['name']} {i + 1}: " + ", ".join(f"{fid} c{c}" for fid, c in rnd))
    return 0


def cmd_report(a):
    from fw.runner import fwreport

    if a.sweep:
        res = result.load(a.file)
        res["sweeps"] = json.loads(Path(a.sweep).read_text()).get("sweeps", {})
        text = fwreport.build(res)
        if a.md:
            Path(a.md).write_text(text)
        print(text)
        return 0
    return fwreport.main(a.file, a.md, echo=True)


def cmd_baseline(a):
    try:
        smoke = bool(json.loads(Path(a.file).read_text()).get("meta", {}).get("smoke"))
    except (OSError, ValueError, AttributeError):
        smoke = False  # result.write_baseline reports an unreadable file
    if smoke:
        print(f"error: {a.file} is a smoke result. A smoke run is not a headline run, so it cannot become a baseline.\n"
              "Try: run a full session with strict checks, without --smoke, on a host with at least 8 logical CPUs",
              file=sys.stderr)
        return 1
    js, md = result.write_baseline(a.file, repo=REPO)
    print(f"baseline: {js}\nbaseline: {md}")
    return 0


def cmd_tools_image(a):
    ref = tools.pin(REPO / "internal/stackversions/stackversions.yaml")
    docker = fwlib.Docker()
    tools.build_image(docker, ref, force=a.force, platform=fwlib.engine_platform(docker))
    return 0


def cmd_build_spinup(a):
    work = Path(a.work or fwlib.default_work())
    b = spinupimg.Builder(REPO, work, fwlib.Docker(), jobs=a.jobs)
    recs = b.build(cacheoff=a.variant == "cacheoff")
    print(json.dumps(recs, indent=1, sort_keys=True))
    off = recs.get("spinup_cacheoff")
    return 1 if off is not None and not off.get("tag") else 0


def cmd_down(a):
    fwlib.Topology(fwlib.Docker(), work=a.work).down()
    return 0


def main(argv=None):
    argv = list(sys.argv[1:] if argv is None else argv)
    a = parser().parse_args(argv)
    try:
        os.nice(lib.NICE)
    except OSError:
        pass
    try:
        if a.cmd == "run":
            return cmd_run(a, argv)
        if a.cmd == "sweep":
            return cmd_sweep(a, argv)
        return {"check": cmd_check, "plan": cmd_plan, "report": cmd_report, "baseline": cmd_baseline,
                "tools-image": cmd_tools_image, "build-spinup": cmd_build_spinup, "down": cmd_down}[a.cmd](a)
    except OSError as err:  # F23: a file error ends with a Try line, not a traceback
        print(f"error: a file operation failed: {err}\nTry: check the path and its permissions, then run the command again",
              file=sys.stderr)
        return 1
    except (HarnessError, guardmod.SessionStopped, lib.Failure, ValueError) as err:
        text = str(err)
        if "Try:" not in text:
            text += "\nTry: read the message, fix the cause, and run the command again"
        print(f"error: {text}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
