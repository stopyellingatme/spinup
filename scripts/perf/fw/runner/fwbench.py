#!/usr/bin/env python3
"""fwbench: the session runner of the framework benchmark (ADR 0042, issue #86).

Run it from the repository root:
  python3 -I -B scripts/perf/fw/runner/fwbench.py run --quick --frameworks spinup --cores 1,2
  python3 -I -B scripts/perf/fw/runner/fwbench.py check perf/results/frameworks/<file>.json
  python3 -I -B scripts/perf/fw/runner/fwbench.py plan --frameworks spinup,spinup_cacheoff --seed 105622ff

Exit codes: 0 complete, 1 error or stop, 2 usage, 3 complete with a stopped framework,
128 + the signal number after a signal.
"""

import argparse
import json
import os
import shlex
import subprocess
import sys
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
    r.add_argument("--jobs", type=int, default=2)
    r.add_argument("--lg-max-rate", type=int, default=session.LG_MAX_RATE)
    r.add_argument("--vm-process", default=fwlib.DEFAULT_VM_PROCESS,
                   help="the name of the VM process for the host noise sampler (macOS only: Linux ignores it)")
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
    frameworks = a.frameworks or (["spinup"] if a.quick else ["spinup", "spinup_cacheoff"])
    out = Path(a.out) if a.out else REPO / "perf" / "results" / "frameworks" / f"{lib.stamp()}.json"
    args = session.Args(quick=a.quick, frameworks=frameworks, apps_dir=a.apps_dir, cores=a.cores, repeats=a.repeats,
                        rate_repeats=a.rate_repeats, rate_a=a.rate_a, ceilings=a.ceilings,
                        reference_expect=a.reference_expect, out=str(out.resolve()), work=a.work,
                        relaxed=a.relaxed or a.quick or a.smoke, allow=a.allow_container, skip=a.skip, jobs=a.jobs,
                        lg_max_rate=a.lg_max_rate, vm_process=a.vm_process, smoke=a.smoke, argv=argv)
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
    print(f"result: {out}")
    print(f"report: {out.with_suffix('.md')}")
    return rc


def cmd_sweep(a, argv):
    out = Path(a.out) if a.out else REPO / "perf" / "results" / "frameworks" / f"sweep-{lib.stamp()}.json"
    args = session.Args(quick=a.quick, frameworks=[a.framework], apps_dir=a.apps_dir, cores=a.cores,
                        out=str(out.resolve()), work=a.work, relaxed=a.quick, allow=a.allow_container, jobs=a.jobs,
                        argv=argv, reference_expect=a.reference_expect)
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
    print(f"ok: {res['kind']} result, status {meta['status']}, frameworks: {fws}, w3: {res['w3'].get('status')}")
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
