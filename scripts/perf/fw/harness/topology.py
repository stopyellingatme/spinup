#!/usr/bin/env python3
"""Command line of the framework benchmark harness (issue 82, epic 79).

Run it with the isolated flag: python3 -I scripts/perf/fw/harness/topology.py --help

Commands:
  preflight    check Docker, the images, and the host state
  calib        calibrate all vCPUs and write the vCPU roles
  up t1|t2     start the topology (one core or two cores)
  verify       check the CPU limits of the running topology
  down         remove the fwbench- containers and the fwbench-net network
  noise        print the host CPU outside the Docker VM each second
  gate         wait until the host is quiet
  lg -- ARGS   run the load generator in its container

The library is fwlib.py. The tests are test_harness.py.
"""

import argparse
import importlib.util
import json
import platform
import sys
from pathlib import Path

HERE = Path(__file__).resolve().parent
# The harness runs from the source tree. Do not leave __pycache__ directories in it.
sys.dont_write_bytecode = True


def _load(name):
    spec = importlib.util.spec_from_file_location(name, HERE / (name + ".py"))
    if spec is None or spec.loader is None:
        sys.exit(f"cannot load {name}.py from {HERE}. Try: run the harness from a full checkout of the repository")
    module = importlib.util.module_from_spec(spec)
    sys.modules[name] = module
    spec.loader.exec_module(module)
    return module


fw = _load("fwlib")


def build_parser():
    parser = argparse.ArgumentParser(
        prog="topology.py", description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    parser.add_argument("--work", help="work directory (default: fwbench in the temporary directory)")
    parser.add_argument("--vm-process", default=fw.DEFAULT_VM_PROCESS,
                        help="regular expression of the top command name of the Docker VM (not host noise)")
    sub = parser.add_subparsers(dest="command", required=True)

    pre = sub.add_parser("preflight", help="check Docker, the images, and the host state")
    pre.add_argument("--relaxed", action="store_true", help="a failed host state check is a warning (no headline run)")
    pre.add_argument("--app-image")
    pre.add_argument("--app-binary", help="main binary of the app on the host (ELF machine check)")

    cal = sub.add_parser("calib", help="calibrate all vCPUs and write the vCPU roles")
    cal.add_argument("--runs", type=int, default=5)

    up = sub.add_parser("up", help="start T1 or T2")
    up.add_argument("topology", choices=["t1", "t2"])
    up.add_argument("--allow-container", action="append", default=[], metavar="NAME",
                    help="a running container that does not share the measured vCPUs (repeatable). "
                         "A headline run does not use it")
    up.add_argument("--relaxed", action="store_true", help="a failed host state check is a warning (no headline run)")
    up.add_argument("--reuse-layout", action="store_true",
                    help="load the layout of the last calibration (only for the same VM vCPU count). "
                         "A headline run calibrates in each session")
    up.add_argument("--repeat", type=int, default=0, help="repeat number: T1 alternates between the two app vCPUs")
    up.add_argument("--app-image", help="start the app container from this image")
    up.add_argument("--app-binary", help="main binary of the app on the host (ELF machine check)")
    up.add_argument("--app-env", action="append", default=[], metavar="KEY=VALUE")
    up.add_argument("app_cmd", nargs="*", help="command of the app container, after --")


    ver = sub.add_parser("verify", help="check the CPU limits of the running topology")
    ver.add_argument("--burn-seconds", type=int, default=6)
    ver.add_argument("--json", action="store_true", help="print the result lines as JSON")

    sub.add_parser("down", help="remove the fwbench- containers and the network")

    noise = sub.add_parser("noise", help="print the host CPU outside the Docker VM")
    noise.add_argument("--seconds", type=int, default=10)

    gate = sub.add_parser("gate", help="wait until the host CPU stays at or under 10 percent for 10 seconds")
    gate.add_argument("--timeout", type=int, default=fw.GATE_TIMEOUT_S)

    lg = sub.add_parser("lg", help="run the load generator in its container")
    lg.add_argument("args", nargs=argparse.REMAINDER)
    return parser


def parse_args(parser, argv=None):
    """Parses the command line. The tail after the first '--' of 'up' is the app command."""
    argv = list(sys.argv[1:] if argv is None else argv)
    tail = []
    if "up" in argv and "--" in argv and argv.index("up") < argv.index("--"):
        cut = argv.index("--")
        argv, tail = argv[:cut], argv[cut + 1:]
    args = parser.parse_args(argv)
    if tail:
        args.app_cmd = list(args.app_cmd) + tail
    return args


def host_cpu_sampler(args, host):
    ncpu = int(host("sysctl", "-n", "hw.ncpu").stdout.strip())
    return lambda: fw.sample_host_cpu(host, ncpu, args.vm_process)


def run(args, docker=None, host=None):
    docker = docker or fw.Docker()
    host = host or fw.Cmd()
    topo = fw.Topology(docker, host, work=args.work)
    if args.command == "preflight":
        checks, record = fw.preflight(docker, host, topo.pg_image, args.app_image, args.app_binary,
                                      args.relaxed, platform.system() == "Darwin")
        for check in checks:
            print(check.line())
        topo.work.mkdir(parents=True, exist_ok=True)
        (topo.work / "preflight.json").write_text(json.dumps(record, indent=1))
        return 1 if any(c.status == "fail" for c in checks) else 0
    if args.command == "calib":
        topo.build_tools()
        topo.session_calibration(args.runs)
        return 0
    if args.command == "up":
        cmd = [a for a in args.app_cmd if a != "--"]
        topo.up(1 if args.topology == "t1" else 2, allow=args.allow_container, app_image=args.app_image,
                app_env=args.app_env, app_cmd=cmd, app_binary=args.app_binary, repeat=args.repeat,
                relaxed=args.relaxed, reuse_layout=args.reuse_layout)
        return 0
    if args.command == "verify":
        ok, lines = topo.verify(args.burn_seconds)
        if args.json:
            print(json.dumps({"ok": ok, "lines": lines}, indent=1))
        if not ok:
            print("verify failed. Try: read the failed lines, run 'topology.py down', close other applications, "
                  "and start again", file=sys.stderr)
        return 0 if ok else 1
    if args.command == "down":
        topo.down()
        return 0
    if args.command == "noise":
        sample = host_cpu_sampler(args, host)
        values = []
        for _ in range(args.seconds):
            values.append(sample())
            print(f"host CPU outside the Docker VM: {values[-1]:.1f} percent", flush=True)
        bad = fw.noise_violation(values)
        print("noise rule:", "FAIL (above 10 percent for 3 samples in a row)" if bad else "ok")
        return 1 if bad else 0
    if args.command == "gate":
        waited = fw.load_gate(host_cpu_sampler(args, host), timeout=args.timeout, log=print)
        print(f"load gate open after {waited:.0f} s")
        return 0
    if args.command == "lg":
        rest = [a for a in args.args if a != "--"]
        # The load generator writes its JSON result also when the run failed (exit 1). Keep the JSON.
        out = docker("exec", fw.LG, f"{fw.BIN_MOUNT}/loadgen", *rest, timeout=3600, check=False)
        sys.stdout.write(out.stdout)
        if out.returncode != 0:
            tail = (out.stderr or "").strip().splitlines()[-1:] or ["no message"]
            if not out.stdout.strip():
                raise fw.HarnessError(f"the load generator gave no result (exit {out.returncode})", tail[0],
                                      "check that 'topology.py up' ran, read the message, and run the command again")
            print(f"topology.py: the load generator failed with exit {out.returncode}: {tail[0]}. "
                  "Try: read the errors and the overload flag in the JSON result", file=sys.stderr)
        return out.returncode
    return 2


def main(argv=None):
    args = parse_args(build_parser(), argv)
    try:
        return run(args)
    except fw.HarnessError as err:
        print(f"topology.py: {err}", file=sys.stderr)
        return 1
    except KeyboardInterrupt:
        print("topology.py: stopped by the user. Try: run 'topology.py down' to remove every fwbench container",
              file=sys.stderr)
        return 130


if __name__ == "__main__":
    sys.exit(main())
