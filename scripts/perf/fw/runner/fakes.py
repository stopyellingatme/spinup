"""Fakes of docker, the host, and the clock for the runner tests (design section 9).

The file has no test_ prefix, so unittest discovery does not run it. It works in two ways:
- in-process: FakeDocker(state, clock) and FakeHost(state, clock) are called like fwlib.Cmd.
- as a script: python3 -I fakes.py docker --state FILE <args> (or host). The state is a JSON file
  with a lock, and the clock is the real clock. The signal tests of test_guard.py use this form.

The fake keeps the containers, the network, and the images in its state. It answers each docker
call from that state, so the runner sees a consistent topology. The monitor samples and the load
generator JSON come from templates with times from the clock, so a window always has inner samples.
"""

import contextlib
import fcntl
import hashlib
import json
import os
import re
import shlex
import signal
import sys
import threading
import time
from pathlib import Path

if __package__ in (None, ""):
    sys.path.insert(0, str(Path(__file__).resolve().parents[2]))

from fw.dataset import db as dbm  # noqa: E402
from fw.harness import fwlib  # noqa: E402
from fw.harness.fwlib import HarnessError, Result  # noqa: E402

NCPU = 10
GIB = 2**30
MIB = 2**20
ELF_AARCH64 = b"\x7fELF\x02\x01\x01" + bytes(11) + (183).to_bytes(2, "little") + bytes(44)
ELF_AMD64 = b"\x7fELF\x02\x01\x01" + bytes(11) + (62).to_bytes(2, "little") + bytes(44)
VM_LINE = "  2 com.apple.Virtualization.VirtualMachine 400.0"
IDLE_CORES = 0.005  # the CPU of a container outside a load interval
LOAD_CORES = {"app": 0.97, "pg": 0.4, "lg": 0.5}  # cores of each role in a load interval (app: of each app vCPU)


def new_state(**kw):
    state = {"n": 0, "calls": [], "containers": {}, "networks": [], "images": {}, "loads": [], "foreign": [],
             "hide_once": [], "fail_at": None, "stop_at": None, "stmt_calls": 0, "xacts": 1000, "wal": 10**6,
             "stats_delay_s": 10, "stats_pending": [],
             "rps_per_core": 5000.0, "conformance_fail": [], "oom": [], "app_crash": [], "pg_restart_at": None,
             "host_busy": 1.0, "noise": [], "script_sleep": 0.0, "id_seq": 0, "pg_ticks": {}, "lg_fail": []}
    state["images"]["postgres"] = {"id": "sha256:" + "1" * 64, "labels": {}, "size": 400 * MIB}
    state.update(kw)
    return state


def state_arch(state):
    """The engine architecture of a fake state: 'aarch64' (default) or 'x86_64'."""
    return state.get("arch", "aarch64")


def state_elf(state, goarch=None):
    """The ELF stub for the GOARCH of a build, or for the engine architecture of the state."""
    arch = goarch or ("amd64" if state_arch(state) in ("x86_64", "amd64") else "arm64")
    return ELF_AMD64 if arch == "amd64" else ELF_AARCH64


def state_platform(state):
    return "linux/amd64" if state_arch(state) in ("x86_64", "amd64") else "linux/arm64"


def docker_time(ns):
    secs, frac = divmod(int(ns), 10**9)
    return time.strftime("%Y-%m-%dT%H:%M:%S", time.gmtime(secs)) + f".{frac:09d}Z"


class FakeClock:
    """A clock that moves only through sleep() and advance(). time() is seconds since the epoch."""

    def __init__(self, start_s=1_800_000_000.0):
        self.ns = int(start_s * 1e9)
        self._lock = threading.Lock()

    def time(self):
        return self.ns / 1e9

    monotonic = time

    def __call__(self):
        return self.time()

    def time_ns(self):
        return self.ns

    def sleep(self, seconds):
        with self._lock:
            self.ns += int(max(0.0, seconds) * 1e9)

    advance = sleep


class RealClock:
    def time(self):
        return time.time()

    def monotonic(self):
        return time.monotonic()

    __call__ = monotonic

    def time_ns(self):
        return time.time_ns()

    def sleep(self, seconds):
        time.sleep(seconds)


class StubNoise:
    """Replaces fwlib.NoiseSampler. The values come from state["noise"] (a list), or quiet values."""

    def __init__(self, values=None, error=None):
        self.values = list(values) if values is not None else [1.0] * 30
        self.error = error
        self._stop = threading.Event()

    def start(self):
        return self

    def stop(self, min_samples=1):
        self._stop.set()
        if self.error:
            raise HarnessError("the host noise sampler failed", self.error, "run 'topology.py noise'")
        return fwlib.noise_violation(self.values)


def _flag_value(argv, name, default=None):
    for i, a in enumerate(argv):
        if a == name and i + 1 < len(argv):
            return argv[i + 1]
        if a.startswith(name + "="):
            return a.split("=", 1)[1]
    return default


def _duration_s(text):
    m = re.fullmatch(r"([0-9.]+)(ms|s|m)", text or "0s")
    if not m:
        return 0.0
    return float(m.group(1)) * {"ms": 0.001, "s": 1.0, "m": 60.0}[m.group(2)]


# docker run flags with a separate value
_RUN_VALUE_FLAGS = {"--name", "--network", "-e", "-v", "--entrypoint", "--log-opt", "--label", "--cpuset-cpus",
                    "--memory", "--memory-swap"}


def parse_run(args):
    """Splits 'docker run' args into (options, image, command)."""
    opts = {"env": [], "volumes": [], "flags": [], "labels": []}
    i = 0
    while i < len(args):
        a = args[i]
        if not a.startswith("-"):
            break
        key, eq, value = a.partition("=")
        if not eq and key in _RUN_VALUE_FLAGS:
            value = args[i + 1]
            i += 1
        if key == "-e":
            opts["env"].append(value)
        elif key == "-v":
            opts["volumes"].append(value)
        elif key == "--label":
            opts["labels"].append(value)
        elif key in ("--name", "--network", "--entrypoint", "--cpuset-cpus", "--memory", "--memory-swap"):
            opts[key.lstrip("-")] = value
        else:
            opts["flags"].append(a)
        i += 1
    return opts, (args[i] if i < len(args) else None), list(args[i + 1:])


def _mem_bytes(text):
    m = re.fullmatch(r"(\d+)([kmg]?)", (text or "").lower())
    if not m:
        return 0
    return int(m.group(1)) * {"": 1, "k": 1024, "m": MIB, "g": GIB}[m.group(2)]


def _host_path(volumes, path):
    """Maps a container path to the host path through the -v mounts."""
    for v in volumes:
        parts = v.split(":")
        if len(parts) >= 2 and (path == parts[1] or path.startswith(parts[1] + "/")):
            return parts[0] + path[len(parts[1]):]
    return None


class FakeDocker:
    """A docker fake with state. Call it like fwlib.Cmd."""

    def __init__(self, state=None, clock=None, stop_exc=None):
        self.state = state if state is not None else new_state()
        self.clock = clock or FakeClock()
        self.stop_exc = stop_exc  # a function signum -> exception, for the injection tests
        self.argv = ["docker"]
        self._lock = threading.RLock()

    # the entry point

    def __call__(self, *args, check=True, timeout=120, input=None, env=None, cwd=None):
        with self._lock:
            args = [str(a) for a in args]
            st = self.state
            st["n"] += 1
            st["calls"].append(args)
            if st.get("fail_at") == st["n"]:
                raise HarnessError(f"docker {' '.join(args[:2])} failed (injected at call {st['n']})", "a test fault",
                                   "nothing to do: this is a test")
            if st.get("stop_at") == st["n"] and signal.getsignal(signal.SIGTERM) != signal.SIG_IGN:
                # a real signal: the guard ignores the signals in the cleanup, so the fake does too
                st["stopped"] = True
                if self.stop_exc:
                    raise self.stop_exc(signal.SIGTERM)
                raise KeyboardInterrupt
            rc, out, err = self.handle(args, input)
        res = Result(rc, out, err)
        if check and rc != 0:
            raise HarnessError(f"docker {' '.join(args[:3])} failed with exit {rc}", (err or out).strip()[:200] or "no output",
                               "read the message, fix the cause, and run the command again")
        return res

    def spawn(self, args):
        """The probe: a process-like object. Its output comes when the caller waits for it."""
        return _Deferred(self, [str(a) for a in args])

    # helpers

    def now(self):
        return self.clock.time_ns()

    def _new_id(self, name):
        self.state["id_seq"] += 1
        return hashlib.sha256(f"{name}-{self.state['id_seq']}".encode()).hexdigest()

    def _c(self, name):
        return self.state["containers"].get(name)

    # dispatch

    def handle(self, args, input):
        cmd, rest = args[0], args[1:]
        fn = getattr(self, "do_" + cmd.replace("-", "_"), None)
        if fn is None:
            return 1, "", f"fake docker: unknown command {cmd}"
        return fn(rest, input)

    def do_info(self, rest, _input):
        fmt = _flag_value(rest, "--format", "")
        if fmt == "{{.NCPU}}":
            return 0, f"{NCPU}\n", ""
        return 0, json.dumps({"NCPU": NCPU, "MemTotal": 16 * GIB, "ServerVersion": "29.0.0",
                              "OperatingSystem": "Docker Desktop", "KernelVersion": "6.12.0",
                              "Architecture": state_arch(self.state)}), ""

    def do_ps(self, rest, _input):
        all_ = "-a" in rest
        if "{{.ID}}" in _flag_value(rest, "--format", ""):  # full ids of the running fwbench- containers
            ids = [c["id"] for n, c in self.state["containers"].items() if c["running"] and n.startswith(fwlib.PREFIX)]
            return 0, "".join(i + "\n" for i in ids), ""
        names = [n for n, c in self.state["containers"].items() if all_ or c["running"]]
        if all_ and self.state["hide_once"]:
            hidden = set(self.state["hide_once"])
            self.state["hide_once"] = []
            names = [n for n in names if n not in hidden]
        names += list(self.state["foreign"])
        return 0, "".join(n + "\n" for n in names), ""

    def do_rm(self, rest, _input):
        for name in [a for a in rest if not a.startswith("-")]:
            self.state["containers"].pop(name, None)
        return 0, "", ""

    def do_container(self, rest, input):
        """docker container inspect|stop|start ...: the same as the short form."""
        return self.handle(rest, input)

    def do_stop(self, rest, _input):
        """docker stop NAME: a stopped container stays in the state. Only 'running' changes."""
        names = [a for a in rest if not a.startswith("-")]
        missing = [n for n in names if self._c(n) is None]
        if missing:
            return 1, "", f"Error response from daemon: No such container: {missing[0]}"
        for name in names:
            self.state["containers"][name]["running"] = False
        return 0, "".join(n + "\n" for n in names), ""

    def do_start(self, rest, _input):
        names = [a for a in rest if not a.startswith("-")]
        missing = [n for n in names if self._c(n) is None]
        if missing:
            return 1, "", f"Error response from daemon: No such container: {missing[0]}"
        for name in names:
            self.state["containers"][name]["running"] = True
        return 0, "".join(n + "\n" for n in names), ""

    def do_network(self, rest, _input):
        sub = rest[0]
        nets = self.state["networks"]
        if sub == "create":
            if rest[1] in nets:
                return 1, "", "network exists"
            nets.append(rest[1])
            return 0, "net-id\n", ""
        if sub == "ls":
            return 0, "".join(n + "\n" for n in ["bridge", "host", "none", *nets]), ""
        if sub == "rm":
            if rest[1] in nets:
                nets.remove(rest[1])
            return 0, "", ""
        return 1, "", "fake docker: unknown network command"

    def do_image(self, rest, _input):
        if rest[0] != "inspect":
            return 1, "", "fake docker: unknown image command"
        ref = rest[1]
        img = self._image(ref)
        if img is None:
            return 1, "", f"Error: No such image: {ref}"
        fmt = _flag_value(rest, "--format", "")
        if fmt.startswith("{{.Os}}"):
            return 0, f"{img.get('platform', state_platform(self.state))} {img['id']}\n", ""
        if fmt.startswith("{{index .Config.Labels"):
            key = re.search(r'"([^"]+)"', fmt).group(1)
            return 0, img["labels"].get(key, "") + "\n", ""
        if fmt == "{{.Id}} {{.Size}}":
            return 0, f"{img['id']} {img['size']}\n", ""
        if fmt == "{{.Id}}":
            return 0, img["id"] + "\n", ""
        return 0, json.dumps([{"Id": img["id"], "Size": img["size"]}]), ""

    def _image(self, ref):
        imgs = self.state["images"]
        if ref in imgs:
            return imgs[ref]
        if ref.startswith("postgres:") or ref.startswith("postgres@"):
            return imgs["postgres"]
        return None

    def do_build(self, rest, input):
        tag = _flag_value(rest, "-t")
        labels = {}
        for i, a in enumerate(rest):
            if a == "--label":
                k, _, v = rest[i + 1].partition("=")
                labels[k] = v
        iid = "sha256:" + hashlib.sha256((tag + json.dumps(labels, sort_keys=True)).encode()).hexdigest()
        self.state["images"][tag] = {"id": iid, "labels": labels, "size": 20 * MIB}
        return 0, iid + "\n", ""

    def do_create(self, rest, _input):
        opts, image, _cmd = parse_run(rest)
        if self._image(image) is None:
            return 1, "", f"Unable to find image '{image}' locally"
        name = opts.get("name")
        self.state["containers"][name] = {"id": self._new_id(name), "name": name, "image": image, "running": False,
                                          "env": [], "cpuset": "", "memory": 0, "started_at": 0, "role": "elf",
                                          "exit_code": 0, "oom": False}
        return 0, self.state["containers"][name]["id"] + "\n", ""

    def do_cp(self, rest, _input):
        src, dest = rest[-2], rest[-1]
        if ":" not in src or src.split(":", 1)[0] not in self.state["containers"]:
            return 1, "", "No such container"
        Path(dest).write_bytes(state_elf(self.state))
        if self.state.get("cp_xattr_error"):  # docker cp on macOS with a file capability on the binary
            return 1, "", "platform and architecture is not supported"
        if self.state.get("cp_error"):
            return 1, "", "Could not find the file /bin/app in container"
        return 0, "", ""

    def do_wait(self, rest, _input):
        c = self._c(rest[0])
        if c is None:
            return 1, "", "No such container"
        if c.get("ends_at") and self.now() < c["ends_at"]:
            self.clock.sleep((c["ends_at"] - self.now()) / 1e9)
        c["running"] = False
        return 0, "0\n", ""

    def do_logs(self, rest, _input):
        name = rest[-1]
        c = self._c(name)
        if c is None:
            return 1, "", f"Error: No such container: {name}"
        tail = int(_flag_value(rest, "--tail", "60") or 60)
        if name == fwlib.MONITOR:
            now = self.now()
            lines = [json.dumps(s) for s in self.samples(now - tail * 10**9, now)]
            return 0, "\n".join(lines) + "\n", ""
        if name == fwlib.BURN:
            n = len(fwlib.parse_cpuset(c["cpuset"]))
            return 0, json.dumps({"nproc": n, "cpuset": c["cpuset"], "cores_used": float(n), "start_ns": c["started_at"],
                                  "end_ns": c["ends_at"]}) + "\n", ""
        return 0, f"{name}: log line 1\n{name}: log line 2\n", ""

    def do_inspect(self, rest, _input):
        name = rest[-1]
        c = self._c(name)
        if c is None:
            return 1, "", f"Error: No such object: {name}"
        fmt = _flag_value(rest, "--format")
        if fmt == "{{.State.Running}}":
            return 0, ("true" if c["running"] else "false") + "\n", ""
        if fmt == "{{.State.StartedAt}}":
            return 0, docker_time(c["started_at"]) + "\n", ""
        if fmt == "{{.Id}}":
            return 0, c["id"] + "\n", ""
        body = {"Id": c["id"], "Name": "/" + name,
                "State": {"Running": c["running"], "OOMKilled": c["oom"], "ExitCode": c["exit_code"],
                          "StartedAt": docker_time(c["started_at"])},
                "Config": {"Env": c["env"], "Image": c["image"]},
                "HostConfig": {"Memory": c["memory"], "CpusetCpus": c["cpuset"]}}
        return 0, json.dumps([body]), ""

    # docker run

    def do_run(self, rest, _input):
        opts, image, cmd = parse_run(rest)
        st = self.state
        if "--pull=never" not in opts["flags"]:
            return 125, "", "fake docker: every run needs --pull=never"
        if self._image(image) is None:
            return 125, "", f"Unable to find image '{image}' locally"
        name = opts.get("name") or "anon"
        if name in st["containers"]:
            return 125, "", f'Conflict. The container name "/{name}" is already in use'
        net = opts.get("network")
        if net and net not in ("none", "host", "bridge") and net not in st["networks"]:
            return 125, "", f"network {net} not found"
        entry = opts.get("entrypoint") or ""
        if "-d" in opts["flags"]:
            return self._run_detached(name, image, cmd, opts, entry)
        return self._run_once(name, image, cmd, opts, entry)

    def _run_detached(self, name, image, cmd, opts, entry):
        st = self.state
        role = {fwlib.PG: "pg", fwlib.LG: "lg", fwlib.APP: "app", fwlib.MONITOR: "monitor", fwlib.PROBE: "probe",
                fwlib.BURN: "burn"}.get(name, "other")
        c = {"id": self._new_id(name), "name": name, "image": image, "running": True, "env": opts["env"],
             "cpuset": opts.get("cpuset-cpus", ""), "memory": _mem_bytes(opts.get("memory")), "started_at": self.now(),
             "role": role, "exit_code": 0, "oom": False, "volumes": opts["volumes"]}
        if role == "burn":
            c["ends_at"] = self.now() + int(_duration_s(_flag_value(cmd, "-d", "6s")) * 1e9)
        if role == "app":
            starts = st.setdefault("app_starts", 0) + 1
            st["app_starts"] = starts
            if starts in st["app_crash"]:
                c["running"] = False
                c["exit_code"] = 2
            if starts in st["oom"]:
                c["oom_pending"] = True
        st["containers"][name] = c
        return 0, c["id"] + "\n", ""

    def _run_once(self, name, image, cmd, opts, entry):
        st = self.state
        if entry.endswith("/calib") and "loop" in cmd:
            runs = int(_flag_value(cmd, "-runs", "5"))
            cpu = int(opts.get("cpuset-cpus", "0").split(",")[0].split("-")[0])
            ms = st.get("calib_ms", {}).get(str(cpu), 100.0 + cpu * 0.1)
            self.clock.sleep(0.2 * runs)
            return 0, json.dumps({"ms": [ms] * runs}) + "\n", ""
        if name == fwlib.PREFIX + "drop" or name == fwlib.PREFIX + "migrate":
            return 0, "", ""
        if entry == "sh" and cmd[-1].startswith("test -e"):
            return 0, "yes\n", ""
        if name == fwlib.PREFIX + "tools-v":
            return 0, "psql (PostgreSQL) 17.6 (Debian 17.6-0+deb13u1)\n", ""
        if name == fwlib.PREFIX + "tools":
            return self._tools(cmd, opts)
        return 0, "", ""

    def _tools(self, cmd, opts):
        st = self.state
        script = Path(cmd[3]).stem if len(cmd) > 3 else ""
        args = cmd[4:]
        vols = opts["volumes"]
        self.clock.sleep(1.0)
        if script == "seed":
            sub = args[0]
            if sub == "seed":
                path = _host_path(vols, _flag_value(args, "--cookie-file"))
                if path is None or not Path(path).parent.is_dir():  # seed.py makes no directory
                    return 1, "", f"FileNotFoundError: no directory for {_flag_value(args, '--cookie-file')}\n"
                Path(path).write_text("# cookies\n" + "".join(f"session=c{i:03d}\n" for i in range(3)))
                return 0, "seeded 100 users, 10000 notes, digest 0123abcd\n", ""
            if sub == "template":
                return 0, f"template {_flag_value(args, '--template')} from {_flag_value(args, '--source')}, digest 0123abcd\n", ""
            if sub == "restore":
                return 0, f"restored {_flag_value(args, '--target')} in 0.40 s\n", ""
        if script == "conformance":
            result = _host_path(vols, _flag_value(args, "--result"))
            expect = _host_path(vols, _flag_value(args, "--expect-file"))
            st["conformance_runs"] = st.get("conformance_runs", 0) + 1
            failed = st["conformance_runs"] in st["conformance_fail"]
            for target in (result, expect):  # conformance.py makes no directory
                if target is None or not Path(target).parent.is_dir():
                    return 1, "", "FileNotFoundError: no directory for the result or the expect file\n"
            Path(expect).write_text("# status length crc32\n200 4321 0a0b0c0d\n")
            body = {"framework": "fake", "protocol": "prepared", "passed": not failed, "checks": [],
                    "statements_per_request": 1.0, "rows_per_request": 50.0, "xacts_per_request": 1.0,
                    "wal_bytes_per_request": 0.0, "writes_each_request": False, "label": "read only",
                    "statements": [{"sql": "SELECT 1", "calls": 1000}], "explain": {"framework": "Limit\n  Index Scan"}}
            if failed:
                body["error"] = "W2 made 3.00 statements for each request"
            Path(result).write_text(json.dumps(body))
            return (1, "", "FAIL: W2 made 3.00 statements\n") if failed else (0, "conformance passed\n", "")
        return 1, "", f"fake docker: unknown tool {script}"

    # docker exec

    def do_exec(self, rest, _input):
        name, cmd = rest[0], rest[1:]
        c = self._c(name)
        if c is None or not c["running"]:
            return 1, "", f"Error: container {name} is not running"
        if name == fwlib.APP:
            return 126, "", "fake docker: the runner must never exec into the app"
        if name == fwlib.PG:
            return self._pg(cmd)
        if name == fwlib.LG:
            return self._loadgen(cmd)
        if name == fwlib.PROBE:
            return self._probe(cmd)
        if name == fwlib.MONITOR and cmd[-1] == "snapshot":
            now = self.now()
            return 0, json.dumps(self.samples(now - 10**9, now)[-1]) + "\n", ""
        return 0, "", ""

    def _pg(self, cmd):
        st = self.state
        if cmd[0] == "pg_isready":
            return 0, "accepting connections\n", ""
        if cmd[0] == "sh":
            ticks = st["pg_ticks"]
            for pid in ("101", "102", "103"):
                ticks[pid] = ticks.get(pid, 0) + 10
            lines = [f"{pid} (postgres: app run_db) S 1 1 1 0 -1 0 0 0 0 0 {t} {t // 2} 0 0 20 0 1 0" for pid, t in ticks.items()]
            return 0, "\n".join(lines) + "\n", ""
        if cmd[0] != "psql":
            return 1, "", "fake docker: unknown pg command"
        sql = cmd[cmd.index("-c") + 1] if "-c" in cmd else ""
        self._publish_stats()
        if sql == dbm.XACTS_SQL:
            st["xacts"] += 1
            return 0, f"{st['xacts']}\n", ""
        if sql == dbm.WAL_SQL:
            return 0, f"{st['wal']}\n", ""
        if sql == dbm.STATEMENTS_SQL:
            body = [{"query": "SELECT id, title FROM notes WHERE user_id = $1 ORDER BY id DESC LIMIT $2",
                     "calls": st["stmt_calls"], "rows": st["stmt_calls"] * 50, "role": "postgres"},
                    {"query": "SELECT pg_stat_statements_reset()", "calls": 1, "rows": 1, "role": "fwmonitor"}]
            return 0, json.dumps(body) + "\n", ""
        if "pg_stat_statements_reset" in sql:
            st["stmt_calls"] = 0
            return 0, "\n", ""
        if "FROM pg_settings" in sql:
            rows = dict(fwlib.PG_SETTINGS)
            rows.update({"server_version": "18.6", "data_checksums": "on"})
            return 0, "".join(f"{k}|{v}\n" for k, v in sorted(rows.items())), ""
        if "pg_prewarm(" in sql:
            return 0, "6\n", ""
        if "pg_stat_activity" in sql:
            return 0, "0\n", ""
        return 0, "", ""

    def _publish_stats(self):
        st, now = self.state, self.now()
        keep = []
        for at, xacts, wal in st["stats_pending"]:
            if at <= now:
                st["xacts"] += xacts
                st["wal"] += wal
            else:
                keep.append((at, xacts, wal))
        st["stats_pending"] = keep

    def _loadgen(self, cmd):
        st = self.state
        args = cmd[1:]
        if "-h" in args:
            return 0, "", "Usage of loadgen:\n  -method string\n  -body-file string\n  -rate float\n"
        st["lg_calls"] = st.get("lg_calls", 0) + 1
        if st["lg_calls"] in st["lg_fail"]:
            return 2, "", "loadgen: killed"
        if st.get("pg_restart_at") == st["lg_calls"] and self._c(fwlib.PG):
            self._c(fwlib.PG)["started_at"] = self.now()  # PostgreSQL restarted during the load
        if st.get("foreign_at") == st["lg_calls"]:
            st["foreign"].append("intruder")  # a container of another project starts
        d = _duration_s(_flag_value(args, "-d", "5s"))
        app = self._c(fwlib.APP)
        start = self.now()
        self.clock.sleep(d)
        end = self.now()
        st["loads"].append([start, end])
        st["loads"] = st["loads"][-50:]
        if app is None or not app["running"]:
            body = {"start_ns": start, "end_ns": end, "requests": 0, "rps": 0, "errors": 100, "overload": False,
                    "window_failed": True, "window_failure": "dial errors", "latency_ms": {}, "histogram": None}
            return 1, json.dumps(body), "loadgen: dial errors"
        if app.pop("oom_pending", False):
            app["running"], app["oom"], app["exit_code"] = False, True, 137
        cores = len(fwlib.parse_cpuset(app["cpuset"]))
        rate = _flag_value(args, "-rate")
        rps = float(rate) if rate else st["rps_per_core"] * cores
        requests = int(rps * d)
        st["stmt_calls"] += requests  # pg_stat_statements updates at once
        # F14: an idle backend publishes its last transaction and WAL counters only after
        # PGSTAT_IDLE_INTERVAL (10 s). The fake keeps them back for stats_delay_s of fake time.
        st["stats_pending"].append((end + int(st["stats_delay_s"] * 1e9), requests, 10 * requests))
        mean_ns = 1_000_000
        idx = (mean_ns | 2047).bit_length() - 11
        hist = {"unit": "ns", "sig_digits": 3, "total": requests, "sum_ns": requests * mean_ns, "max_ns": 2 * mean_ns,
                "counts": [[idx * 1024 + (mean_ns >> idx), requests]] if requests else []}
        body = {"start_ns": start, "end_ns": end, "requests": requests, "rps": rps, "duration_s": d, "errors": 0,
                "overload": False, "window_failed": False, "window_failure": "", "mode": "open" if rate else "closed",
                "method": _flag_value(args, "-method", "GET"), "body_bytes": 0,
                "latency_ms": {"p50": 1.0, "p90": 1.5, "p99": 2.0, "p999": 2.0, "max": 2.0, "mean": 1.0},
                "samples": requests, "max_in_flight": int(_flag_value(args, "-c", "64")),
                "connections": {"dials": 64, "redials": 0}, "framing": {"content_length": requests, "chunked": 0, "other": 0},
                "histogram": hist, "service_histogram": hist}
        body["status"] = {"200": requests} if requests else {}
        shed = int(requests * st.get("w3_shed_share", 0)) if "-body-file" in args and "-d" in args else 0
        if shed:  # an app that sheds sign-ins with 503 (spinup over its hash slots). 503 is an error.
            body["status"], body["errors"] = {"200": requests - shed, "503": shed}, shed
            body["first_error"] = "status 503"
        if app["oom"]:
            body["errors"], body["window_failed"], body["window_failure"] = requests, True, "app died"
            return 1, json.dumps(body), "loadgen: errors"
        return 0, json.dumps(body), ""

    def _probe(self, cmd):
        app = self._c(fwlib.APP)
        if app is None or not app["running"]:
            return 1, "", "monitor: no 200 from the app"
        first = app["started_at"] + 350_000_000
        if self.now() < first:
            self.clock.sleep((first - self.now()) / 1e9)
        return 0, json.dumps({"first_200_ns": first, "attempts": 12}) + "\n", ""

    # monitor samples

    def _usage_usec(self, c, t_ns, cores_load):
        start = c["started_at"]
        if t_ns <= start:
            return 0
        idle = IDLE_CORES * (t_ns - start) / 1000
        busy = 0.0
        for a, b in self.state["loads"]:
            lo, hi = max(a, start), min(b, t_ns)
            if hi > lo:
                busy += (cores_load - IDLE_CORES) * (hi - lo) / 1000
        return int(idle + busy)

    def samples(self, t0, t1):
        out = []
        first = (t0 // 10**9 + 1) * 10**9 + 500_000_000
        for t in range(first, t1 + 1, 10**9):
            cg, stat = {}, {str(v): {"user": 0, "nice": 0, "system": 0, "irq": 0, "softirq": 0} for v in range(NCPU)}
            for c in self.state["containers"].values():
                if not c["running"] or c["started_at"] > t:
                    continue
                cpus = fwlib.parse_cpuset(c["cpuset"]) if c["cpuset"] else []
                if c["role"] == "burn":
                    end = c.get("ends_at", t)
                    used = int(len(cpus) * (min(t, end) - c["started_at"]) / 1000)
                elif c["role"] == "app":
                    used = self._usage_usec(c, t, LOAD_CORES["app"] * max(1, len(cpus)))
                else:
                    used = self._usage_usec(c, t, LOAD_CORES.get(c["role"], IDLE_CORES))
                cg[c["id"]] = {"cpu": {"usage_usec": used}, "cpuset": c["cpuset"], "mem_current": 50 * MIB,
                               "mem_peak": 60 * MIB, "mem_max_sampled": 58 * MIB,
                               "mem_stat": {"anon": 40 * MIB, "shmem": 0}}
                for v in cpus:
                    stat[str(v)]["user"] += int(used / max(1, len(cpus)) / 1e4 * 1.01)
            out.append({"t_ns": t, "cg": cg, "stat": stat})
        return out


class _Deferred:
    """A Popen-like object of an exec. The fake answers when the caller waits."""

    def __init__(self, docker, args):
        self.docker, self.args, self.pid = docker, args, None
        self.returncode = None
        self._out = None

    def communicate(self, timeout=None):
        if self._out is None:
            res = self.docker(*self.args, check=False)
            self.returncode, self._out = res.returncode, (res.stdout, res.stderr)
        return self._out

    def wait(self, timeout=None):
        self.communicate()
        return self.returncode

    def poll(self):
        return self.returncode

    def kill(self):
        self.returncode = -9

    terminate = kill


class FakeHost:
    """The host fake: top, the preflight commands, and go build (writes an AArch64 ELF stub)."""

    def __init__(self, state=None, clock=None):
        self.state = state if state is not None else new_state()
        self.clock = clock or FakeClock()
        self.argv = ["host"]
        self.calls = []

    def __call__(self, *args, check=True, timeout=120, input=None, env=None, cwd=None):
        args = [str(a) for a in args]
        self.calls.append(args)
        rc, out, err = self.handle(args, cwd, env)
        if check and rc != 0:
            raise HarnessError(f"{' '.join(args[:2])} failed with exit {rc}", err or "no output", "fix the cause")
        return Result(rc, out, err)

    def _proc_stat(self):
        """A synthetic /proc/stat that follows the clock. The busy share comes from state noise or host_busy."""
        st = self.state
        ncpu = st.get("host_ncpu", 4)
        now = self.clock.time()
        last = st.get("_stat")  # [time, busy ticks, total ticks]
        if last is None:
            last = [now, 0.0, 0.0]
        dt = now - last[0]
        if dt >= 0.5:
            noise = st.get("noise") or []
            share = (noise.pop(0) if noise else st.get("host_busy", 1.0)) / 100.0
            last = [now, last[1] + share * dt * ncpu * 100, last[2] + dt * ncpu * 100]
        st["_stat"] = last
        busy, total = int(last[1]), int(last[2])
        return f"cpu  {busy} 0 0 {total - busy} 0 0 0 0 0 0\ncpu0 0 0 0 0 0 0 0 0 0 0\n"

    def _cat(self, path):
        files = self.state.get("files", {})
        if path in files:
            return 0, files[path], ""
        if path == "/proc/stat":
            return 0, self._proc_stat(), ""
        m = re.fullmatch(r"/sys/fs/cgroup/(?:system\.slice/docker-|docker/)([0-9a-f]+)(?:\.scope)?/cpu\.stat", path)
        if m:
            for c in self.state["containers"].values():
                if c["id"] == m.group(1) and c["running"]:
                    usec = int(self.clock.time_ns() / 1000 * IDLE_CORES)
                    return 0, f"usage_usec {usec}\nuser_usec {usec}\nsystem_usec 0\n", ""
        return 1, "", f"cat: {path}: No such file or directory"

    def _ls(self, path):
        prefix = path.rstrip("/") + "/"
        names = sorted({k[len(prefix):].split("/", 1)[0] for k in self.state.get("files", {}) if k.startswith(prefix)})
        if not names:
            return 1, "", f"ls: cannot access '{path}': No such file or directory"
        return 0, "".join(n + "\n" for n in names), ""

    def handle(self, args, cwd, env=None):
        cmd = args[0]
        if cmd == "uname":
            if "-r" in args:
                return 0, self.state.get("host_kernel", "6.12.0") + "\n", ""
            return 0, self.state.get("host_os", "Darwin") + "\n", ""
        if cmd == "nproc":
            return 0, f"{self.state.get('host_ncpu', 4)}\n", ""
        if cmd == "getconf":
            return 0, f"{self.state.get('host_ncpu', 4)}\n", ""
        if cmd == "sysctl" and args[1:] == ["-n", "hw.ncpu"]:
            return 0, f"{self.state.get('host_ncpu', os.cpu_count())}\n", ""
        if cmd == "cat" and len(args) == 2:
            return self._cat(args[1])
        if cmd == "ls" and len(args) == 2:
            return self._ls(args[1])
        if cmd == "top":
            self.clock.sleep(1.0)
            noise = self.state.get("noise") or []
            busy = noise.pop(0) if noise else self.state.get("host_busy", 1.0)
            block = f"PID COMMAND %CPU\n  1 launchd {busy * os.cpu_count():.1f}\n{VM_LINE}\n"
            return 0, block + block, ""
        if cmd == "go" and "build" in args:
            target = args[args.index("-o") + 1]
            Path(target).parent.mkdir(parents=True, exist_ok=True)
            Path(target).write_bytes(state_elf(self.state, (env or {}).get("GOARCH")))
            return 0, "", ""
        if cmd == "pmset":
            if "batt" in args:
                return 0, "Now drawing from 'AC Power'\n", ""
            if "therm" in args:
                return 0, "CPU_Speed_Limit = 100\n", ""
            return 0, " powermode            0\n", ""
        if cmd == "sw_vers":
            return 0, "26.4\n", ""
        if cmd == "pgrep":
            return 0, "4242\n", ""
        if cmd == "ps":
            return 0, "COMM\ncom.apple.Virtualization.VirtualMachine\n", ""
        return 0, "", ""


# --- script mode --------------------------------------------------------------------------------


@contextlib.contextmanager
def _locked_state(path):
    lock = open(str(path) + ".lock", "a+")
    try:
        fcntl.flock(lock, fcntl.LOCK_EX)
        p = Path(path)
        state = json.loads(p.read_text()) if p.exists() and p.stat().st_size else new_state()
        yield state
        tmp = p.with_suffix(".tmp")
        tmp.write_text(json.dumps(state))
        os.replace(tmp, p)
    finally:
        fcntl.flock(lock, fcntl.LOCK_UN)
        lock.close()


def main(argv=None):
    argv = list(sys.argv[1:] if argv is None else argv)
    if len(argv) < 3 or argv[0] not in ("docker", "host") or argv[1] != "--state":
        print("usage: fakes.py docker|host --state FILE ARGS...\nTry: set FWBENCH_DOCKER to this command", file=sys.stderr)
        return 2
    kind, path, args = argv[0], argv[2], argv[3:]
    probe = kind == "docker" and len(args) > 1 and args[0] == "exec" and args[1] == fwlib.PROBE
    if probe:  # the probe runs beside the app start: wait for the app outside the lock
        deadline = time.time() + 20
        while time.time() < deadline:
            with _locked_state(path) as state:
                app = state["containers"].get(fwlib.APP)
                if app and app["running"]:
                    break
            time.sleep(0.05)
    sleep = 0.0
    with _locked_state(path) as state:
        if kind == "docker":
            fake = FakeDocker(state, RealClock())
            fake.clock = _ScriptClock()
            rc, out, err = fake.handle(args, None)
            state["n"] += 1
            state["calls"].append(args)
            sleep = state.get("script_sleep", 0.0) if args and args[0] == "exec" and len(args) > 1 and args[1] == fwlib.LG else 0.0
        else:
            host = FakeHost(state, _ScriptClock())
            rc, out, err = host.handle(args, None)
    if sleep:
        time.sleep(sleep)
    sys.stdout.write(out)
    sys.stderr.write(err)
    return rc


class _ScriptClock(RealClock):
    """The real clock, but a sleep in a script call does not wait (the call holds the state lock)."""

    def sleep(self, seconds):
        pass


if __name__ == "__main__":
    sys.exit(main())


def shell_command(kind, state_path):
    """The FWBENCH_DOCKER or FWBENCH_HOST value that runs this file in script mode."""
    return shlex.join([sys.executable, "-I", "-B", str(Path(__file__).resolve()), kind, "--state", str(state_path)])
