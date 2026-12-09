"""Library of the framework benchmark harness (issue 82, epic 79).

Python 3 standard library only. The command line is scripts/perf/fw/harness/topology.py.

The harness builds the container topology T1 (one core) and T2 (two cores) and proves that the
CPU limits hold. Docker Desktop runs every container in one Linux VM. The harness gives each role
its own vCPUs of that VM with --cpuset-cpus. No container publishes a port.

Every docker call goes through one object (class Docker). A test replaces its command with a
fake. Every other host command (sw_vers, pmset, top, go) goes through a Cmd object too.

The rules are plain functions, so a test can call them without Docker:
  assign_roles          the vCPU roles and the 5 percent rule of the calibration
  calibration_offenders the window check of the calibration (before and after a window)
  noise_violation       the host noise rule of a window
  load_gate             the wait for a quiet host before a window
  non_app_share         the share of busy time on the app vCPUs that is not the app
"""

import dataclasses
import json
import os
import re
import shlex
import statistics
import subprocess
import tempfile
import threading
import time
from pathlib import Path

HERE = Path(__file__).resolve().parent
REPO = HERE.parents[3]

PREFIX = "fwbench-"
NET = "fwbench-net"
PG = PREFIX + "pg"
APP = PREFIX + "app"
LG = PREFIX + "lg"
MONITOR = PREFIX + "monitor"
PROBE = PREFIX + "probe"
BURN = PREFIX + "burn"
CALIB = PREFIX + "calib"

BIN_MOUNT = "/fwbin"
DATA_MOUNT = "/fwdata"  # the data directory of the runner (cookie and expect files) in fwbench-lg
CGROUP_MOUNT = "/hcg"
OWNER_TEST_DB = "spinup-orch-pg"

CALIB_TOLERANCE = 0.05  # a vCPU or a window that differs by more than 5 percent fails
MAX_FAILED_VCPUS = 2  # more failed vCPUs stop the session
NOISE_LIMIT = 10.0  # percent of the host CPU outside the Docker VM
NOISE_RUN = 3  # consecutive 1 s samples above the limit fail a window
GATE_QUIET_S = 10.0
GATE_TIMEOUT_S = 15 * 60
NON_APP_LIMIT = 0.05  # share of busy time on the app vCPUs that is not the app
BURN_THREADS = 4
USER_HZ = 100
MIN_VCPUS = 8  # a headline run needs at least this many logical CPUs in the engine
SMOKE_TOLERANCE = 0.15  # the calibration tolerance of a smoke run (15 percent)
SMOKE_MIN_VCPUS = 4  # a smoke run with T1 needs at least this many logical CPUs
SMOKE_T2_MIN_VCPUS = 6  # a smoke run with T2 needs at least this many logical CPUs
SMOKE_BANNER = "SMOKE RUN: not a headline run. These numbers are not comparable with any other run."

# The settings of the PostgreSQL server of the benchmark (ADR 0042, section 8.3). All other
# settings stay at the defaults of the image.
PG_SETTINGS = [
    ("shared_preload_libraries", "pg_stat_statements"),
    ("pg_stat_statements.track", "all"),
    ("pg_stat_statements.track_utility", "on"),
]

# top reports the VM of Docker Desktop as one process. Its CPU is not host noise.
DEFAULT_VM_PROCESS = r"^(com\.apple\.Virtu|com\.docker\.virt|qemu|vfkit)"


class HarnessError(Exception):
    """An error with what failed, why, and a Try: line."""

    def __init__(self, what, why, hint):
        super().__init__(f"{what}: {why}\nTry: {hint}")
        self.what, self.why, self.hint = what, why, hint


# --- command runners -------------------------------------------------------------------------


@dataclasses.dataclass
class Result:
    returncode: int
    stdout: str = ""
    stderr: str = ""


class Cmd:
    """One place that starts processes. A test replaces the object with a fake.

    A fake needs the same call signature:
    fake(*args, check=True, timeout=120, input=None, env=None, cwd=None).
    """

    def __init__(self, argv=None):
        self.argv = list(argv or [])

    def __call__(self, *args, check=True, timeout=120, input=None, env=None, cwd=None):
        argv = self.argv + [str(a) for a in args]
        full_env = None if env is None else {**os.environ, **env}
        try:
            done = subprocess.run(
                argv, capture_output=True, text=True, timeout=timeout, input=input, env=full_env, cwd=cwd
            )
        except FileNotFoundError:
            raise HarnessError(
                f"cannot start {argv[0]}",
                "the program is not on PATH",
                f"install {argv[0]} or set the environment variable that names it",
            ) from None
        except subprocess.TimeoutExpired:
            raise HarnessError(
                f"{shlex.join(argv[:3])} timed out",
                f"it ran for more than {timeout} s",
                "check that Docker Desktop runs and answers 'docker info'",
            ) from None
        result = Result(done.returncode, done.stdout, done.stderr)
        if check and result.returncode != 0:
            tail = (result.stderr or result.stdout).strip().splitlines()[-1:] or ["no output"]
            raise HarnessError(
                f"{shlex.join(argv[:4])} failed with exit {result.returncode}",
                tail[0],
                "read the message, fix the cause, and run the command again",
            )
        return result


class Docker(Cmd):
    """The only way to call docker. The command comes from FWBENCH_DOCKER (default: docker)."""

    def __init__(self, command=None):
        super().__init__(shlex.split(command or os.environ.get("FWBENCH_DOCKER", "docker")))


# --- stack versions --------------------------------------------------------------------------


def stack_image(key, path=None, label=None):
    """Returns image:tag@digest of the image `key` from internal/stackversions/stackversions.yaml."""
    path = Path(path or REPO / "internal/stackversions/stackversions.yaml")
    pattern = re.compile(
        r'^\s+' + re.escape(key)
        + r':\s*\{\s*image:\s*(\S+),\s*tag:\s*"([^"]+)",\s*digest:\s*"(sha256:[0-9a-f]{64})"'
    )
    for line in path.read_text().splitlines():
        match = pattern.match(line)
        if match:
            return f"{match.group(1)}:{match.group(2)}@{match.group(3)}"
    raise HarnessError(
        f"no {label or key} image in {path}",
        f"the images section has no '{key}:' line with image, tag, and digest",
        "check internal/stackversions/stackversions.yaml",
    )


def postgres_image(path=None):
    """Returns image:tag@digest of PostgreSQL from internal/stackversions/stackversions.yaml."""
    return stack_image("postgres", path, label="PostgreSQL")


# --- cpusets ---------------------------------------------------------------------------------


def cpuset_str(cpus):
    """Writes [2, 3, 4, 7] as '2-4,7'."""
    cpus = sorted(cpus)
    parts, i = [], 0
    while i < len(cpus):
        j = i
        while j + 1 < len(cpus) and cpus[j + 1] == cpus[j] + 1:
            j += 1
        parts.append(str(cpus[i]) if i == j else f"{cpus[i]}-{cpus[j]}")
        i = j + 1
    return ",".join(parts)


def parse_cpuset(text):
    """Reads '2-4,7' as [2, 3, 4, 7]."""
    cpus = []
    for part in text.strip().split(","):
        if not part:
            continue
        low, _, high = part.partition("-")
        cpus.extend(range(int(low), int(high or low) + 1))
    return sorted(cpus)


# --- vCPU roles and calibration rules --------------------------------------------------------


@dataclasses.dataclass
class Layout:
    system: list
    app: list
    pg: list
    lg: list
    excluded: list
    median_ms: float
    ms: dict
    # New keys. An older layout file has none of them, so each has a default.
    smoke: bool = False
    siblings: list = dataclasses.field(default_factory=list)  # thread sibling groups, [[0, 2], [1, 3]]
    shared: list = dataclasses.field(default_factory=list)  # role pairs on one physical core, [["app", "pg"]]
    tolerance: float = CALIB_TOLERANCE

    def to_json(self):
        return {**dataclasses.asdict(self), "ms": {str(k): v for k, v in self.ms.items()}}

    @classmethod
    def from_json(cls, data):
        data = dict(data)
        data["ms"] = {int(k): v for k, v in data["ms"].items()}
        return cls(**data)


def _more_cpus_hint(os_name):
    """The hint for a layout that has too few CPUs. Docker Desktop is a macOS term."""
    if os_name == "linux":
        return "use a host with at least 8 logical CPUs, or pass --smoke for a test run"
    return "set Docker Desktop to 10 vCPUs (or 8 for the fallback) and run 'topology.py calib' again"


def _fallback_hint(os_name):
    if os_name == "linux":
        return "use a host with more logical CPUs that run at the same speed, and run 'topology.py calib' again"
    return "fall back to Docker Desktop with 8 vCPUs (the performance cores) and run 'topology.py calib' again"


def assign_roles(ms, tolerance=CALIB_TOLERANCE, max_failed=MAX_FAILED_VCPUS, os_name="darwin"):
    """Assigns the vCPU roles from the calibration times (milliseconds for each vCPU).

    vCPU 0 and the slowest other vCPU form the system role. The remaining vCPUs are candidates
    for the pools. A candidate that is more than `tolerance` slower than the median of the
    median of all vCPUs is excluded (ADR 0042, section 6). More than `max_failed` excluded vCPUs stop the
    session. The pools take the remaining vCPUs in id order: the app 2 vCPUs, then PostgreSQL, then the
    load generator. The nominal split of the rest is the larger half for PostgreSQL (3 and 3 on 10
    vCPUs, 2 and 2 on 8 vCPUs). A failed vCPU reduces the load generator first. PostgreSQL keeps at
    least 2 vCPUs, and the load generator keeps at least 1.
    """
    if 0 not in ms or len(ms) < 6:
        raise HarnessError(
            "cannot assign the vCPU roles",
            f"the calibration has {len(ms)} vCPUs and vCPU 0 is "
            f"{'present' if 0 in ms else 'missing'}",
            _more_cpus_hint(os_name),
        )
    others = [v for v in sorted(ms) if v != 0]
    slowest = max(others, key=lambda v: (ms[v], -v))
    system = sorted([0, slowest])
    candidates = [v for v in sorted(ms) if v not in system]
    median = statistics.median(ms.values())  # all vCPUs, as ADR 0042 section 6 item 4 says
    excluded = [v for v in candidates if ms[v] - median > median * tolerance]
    if len(excluded) > max_failed:
        raise HarnessError(
            f"{len(excluded)} vCPUs differ by more than {tolerance * 100:.0f} percent from the median",
            f"vCPUs {cpuset_str(excluded)} (median {median:.1f} ms). The limit is {max_failed}",
            _fallback_hint(os_name),
        )
    pool = [v for v in candidates if v not in excluded]
    if len(pool) < 4:
        raise HarnessError(
            "too few vCPUs for the pools",
            f"{len(pool)} vCPUs are left and the layout needs at least 4",
            "use a host with more logical CPUs and run 'topology.py calib' again" if os_name == "linux"
            else "give Docker Desktop more vCPUs and run 'topology.py calib' again",
        )
    app, rest = pool[:2], pool[2:]
    nominal_rest = len(candidates) - 2
    nominal_lg = nominal_rest // 2
    lg_count = max(1, nominal_lg - len(excluded))
    pg_count = len(rest) - lg_count
    if pg_count < 2:
        raise HarnessError(
            "too few vCPUs for PostgreSQL",
            f"{len(rest)} vCPUs are left after the app pool, and PostgreSQL needs 2 and the load generator 1",
            _fallback_hint(os_name),
        )
    return Layout(system, app, rest[:pg_count], rest[pg_count:], excluded, median, dict(ms))


def role_of(layout, vcpu):
    """The role name of a vCPU in a layout: system, app, postgres, loadgen, excluded, or None."""
    for name, cpus in (("system", layout.system), ("app", layout.app), ("postgres", layout.pg),
                       ("loadgen", layout.lg), ("excluded", layout.excluded)):
        if vcpu in cpus:
            return name
    return None


def shared_core_roles(layout, siblings):
    """Lists each pair of roles that share a physical core, as sorted [role, role] pairs.

    `siblings` is a list of thread sibling groups (see read_siblings). An excluded vCPU has no role.
    A group with only one role gives no pair.
    """
    pairs = set()
    for group in siblings:
        roles = sorted({r for r in (role_of(layout, v) for v in group) if r and r != "excluded"})
        for i, first in enumerate(roles):
            for second in roles[i + 1:]:
                pairs.add((first, second))
    return [list(pair) for pair in sorted(pairs)]


def annotate_layout(layout, siblings):
    """Records the sibling groups and the role pairs on one physical core in the layout. Returns it."""
    layout.siblings = [sorted(g) for g in siblings]
    layout.shared = shared_core_roles(layout, layout.siblings)
    return layout


def assign_smoke_roles(ms, siblings, cores=1, tolerance=SMOKE_TOLERANCE):
    """Assigns the vCPU roles of a smoke run on a small host (D5). Smoke is never a headline run.

    The system role is vCPU 0. The app role is the next vCPU for T1 (`cores` 1), or the next 2
    vCPUs for T2 (`cores` 2). The rest are split between PostgreSQL (the larger half) and the load
    generator, at least 1 each. A vCPU that is slower than the median by more than `tolerance` is
    excluded. T1 needs at least 4 vCPUs and T2 needs at least 6. `siblings` (thread sibling groups,
    may be empty) gives the layout the role pairs that share a physical core.
    """
    need = SMOKE_T2_MIN_VCPUS if cores == 2 else SMOKE_MIN_VCPUS
    if 0 not in ms or len(ms) < need:
        raise HarnessError(
            "cannot assign the smoke roles" if cores != 2 else "a smoke run cannot use T2 (--cores 2)",
            f"the calibration has {len(ms)} vCPUs and vCPU 0 is {'present' if 0 in ms else 'missing'}. "
            f"A smoke run with {'T2' if cores == 2 else 'T1'} needs at least {need} vCPUs",
            "run the smoke session with --cores 1, or use a host with at least "
            f"{SMOKE_T2_MIN_VCPUS} logical CPUs for T2",
        )
    median = statistics.median(ms.values())
    candidates = [v for v in sorted(ms) if v != 0]
    excluded = [v for v in candidates if ms[v] - median > median * tolerance]
    pool = [v for v in candidates if v not in excluded]
    app_count = 2 if cores == 2 else 1
    if len(pool) < app_count + 2:
        raise HarnessError(
            "too few vCPUs for the smoke pools",
            f"{len(pool)} vCPUs are left after the system role and {len(excluded)} excluded vCPUs, "
            f"and the layout needs {app_count + 2}",
            "use a host with more logical CPUs, or stop other work and run the calibration again",
        )
    app, rest = pool[:app_count], pool[app_count:]
    lg_count = max(1, len(rest) // 2)
    pg_count = len(rest) - lg_count
    layout = Layout([0], app, rest[:pg_count], rest[pg_count:], excluded, median, dict(ms),
                    smoke=True, tolerance=tolerance)
    return annotate_layout(layout, siblings or [])


def calibration_offenders(base, now, vcpus, tolerance=CALIB_TOLERANCE):
    """Returns [(vcpu, percent difference)] for each vCPU that moved more than the tolerance.

    `base` and `now` map each vCPU to a time in milliseconds (the median of its runs).
    A vCPU with no new time is an offender too, with the difference None.
    """
    bad = []
    for vcpu in vcpus:
        if vcpu not in now or vcpu not in base:
            bad.append((vcpu, None))
            continue
        diff = (now[vcpu] - base[vcpu]) / base[vcpu]
        if abs(diff) > tolerance:
            bad.append((vcpu, diff * 100))
    return bad


def spread_percent(ms):
    """The spread of calibration times: (max - min) / median, in percent."""
    values = list(ms.values())
    return (max(values) - min(values)) / statistics.median(values) * 100


# --- host noise and load gate ----------------------------------------------------------------


def parse_top(text, vm_pattern=DEFAULT_VM_PROCESS, skip_pids=()):
    """Reads the last sample of 'top -l 2 -s 1 -stats pid,command,cpu'.

    Returns (host, vm). host is the sum of the CPU of all processes except the VM process and
    except top itself. vm is the CPU of the VM process. Both are in percent of one core.
    """
    vm_re = re.compile(vm_pattern)
    lines = text.splitlines()
    start = 0
    for i, line in enumerate(lines):
        if re.match(r"^\s*PID\s+COMMAND\s+%CPU", line):
            start = i + 1
    host = vm = 0.0
    for line in lines[start:]:
        tokens = line.split()
        if len(tokens) < 3:
            continue
        try:
            pid, cpu = int(tokens[0]), float(tokens[-1])
        except ValueError:
            continue
        command = " ".join(tokens[1:-1])
        if command == "top" or pid in skip_pids:
            continue
        if vm_re.search(command):
            vm += cpu
        else:
            host += cpu
    return host, vm


def sample_host_cpu(host, ncpu, vm_pattern=DEFAULT_VM_PROCESS, skip_pids=None):
    """The CPU use of the host outside the Docker VM, in percent of all host cores.

    Method: one 'top -l 2 -s 1' call. The second sample covers one second for each process.
    The sum of all processes without the VM process, without top, and without the harness is
    divided by the number of host cores. The first sample of top is a value since the start
    of each process, so the function ignores it.
    """
    skip = {os.getpid(), os.getppid()} if skip_pids is None else set(skip_pids)
    out = host("top", "-l", "2", "-s", "1", "-n", "300", "-o", "cpu", "-stats", "pid,command,cpu", timeout=30)
    busy, _ = parse_top(out.stdout, vm_pattern, skip)
    return busy / ncpu


# --- the host OS, host files, and the Linux noise sampler --------------------------------------


def host_os(host):
    """Returns 'darwin' or 'linux' for the benchmark host. It runs 'uname -s' through the host Cmd."""
    out = host("uname", "-s", check=False).stdout.strip().lower()
    if out in ("darwin", "linux"):
        return out
    raise HarnessError(
        "the host OS is not supported",
        f"'uname -s' answered {out or 'nothing'}, and the harness supports Darwin and Linux",
        "run the harness on macOS or on a Linux host (set FWBENCH_HOST to reach a Linux host)",
    )


def host_ncpu(host, os_name):
    """The number of logical CPUs of the host: sysctl on darwin, nproc on linux (through the host Cmd)."""
    if os_name == "linux":
        out = host("nproc", check=False)
        if out.returncode != 0 or not out.stdout.strip().isdigit():
            out = host("getconf", "_NPROCESSORS_ONLN")
        return int(out.stdout.strip())
    return int(host("sysctl", "-n", "hw.ncpu").stdout.strip())


def read_host_file(host, path):
    """The text of a host file, or None when it does not exist. It runs 'cat' through the host Cmd."""
    out = host("cat", path, check=False)
    return out.stdout if out.returncode == 0 else None


def list_host_dir(host, path):
    """The entry names of a host directory (empty when it does not exist). It runs 'ls' through the host Cmd."""
    out = host("ls", path, check=False)
    return out.stdout.split() if out.returncode == 0 else []


def parse_proc_stat(text):
    """Reads the aggregate 'cpu' line of /proc/stat as a dict of ticks. Returns None without that line."""
    names = ("user", "nice", "system", "idle", "iowait", "irq", "softirq", "steal")
    for line in text.splitlines():
        tokens = line.split()
        if tokens and tokens[0] == "cpu":
            values = [int(t) for t in tokens[1:9]]
            return dict(zip(names, values + [0] * (len(names) - len(values))))
    return None


def proc_stat_busy_total(stat):
    """(busy, total) ticks of a parse_proc_stat dict. Busy is user, nice, system, irq, softirq, and steal.

    guest time is already in user, so the total does not add it.
    """
    busy = sum(stat[k] for k in ("user", "nice", "system", "irq", "softirq", "steal"))
    return busy, busy + stat["idle"] + stat["iowait"]


def parse_cpu_stat_usec(text):
    """Reads usage_usec from the text of a cgroup v2 cpu.stat. Returns None when the key is missing."""
    for line in text.splitlines():
        key, _, value = line.partition(" ")
        if key == "usage_usec" and value.strip().isdigit():
            return int(value)
    return None


def cgroup_cpu_stat_paths(cid):
    """The cpu.stat paths of a container: the systemd driver first, then the cgroupfs driver."""
    return (f"/sys/fs/cgroup/system.slice/docker-{cid}.scope/cpu.stat",
            f"/sys/fs/cgroup/docker/{cid}/cpu.stat")


def container_cpu_usec(host, cid):
    """usage_usec of a container from its cgroup v2 cpu.stat on the host. None when no path answers."""
    for path in cgroup_cpu_stat_paths(cid):
        text = read_host_file(host, path)
        if text is not None:
            usec = parse_cpu_stat_usec(text)
            if usec is not None:
                return usec
    return None


def bench_container_ids(docker):
    """The full ids of the running fwbench- containers."""
    out = docker("ps", "--no-trunc", "--filter", f"name={PREFIX}", "--format", "{{.ID}}", check=False)
    return [i for i in out.stdout.split() if i]


def _linux_snapshot(host, docker):
    text = read_host_file(host, "/proc/stat")
    stat = parse_proc_stat(text or "")
    if stat is None:
        raise HarnessError("cannot read /proc/stat", "the host gave no 'cpu' line",
                           "check that the host is a Linux host and that FWBENCH_HOST reaches it")
    usec = {}
    for cid in bench_container_ids(docker):
        value = container_cpu_usec(host, cid)
        if value is not None:
            usec[cid] = value
    return stat, usec


def sample_host_cpu_linux(host, docker, sleep=time.sleep, hz=USER_HZ):
    """The CPU use of the host outside the fwbench containers, in percent of all host CPUs.

    Method: read the aggregate line of /proc/stat twice, 1 s apart. The busy share is the delta of
    busy ticks (user, nice, system, irq, softirq, steal) over the delta of all ticks. Then the
    function subtracts the CPU time of the running fwbench containers in the same interval (the
    delta of usage_usec in the cpu.stat of each container, as ticks of 1/hz s). Without this
    subtraction the benchmark load would count as noise on a native Docker host.
    """
    stat0, usec0 = _linux_snapshot(host, docker)
    sleep(1.0)
    stat1, usec1 = _linux_snapshot(host, docker)
    busy0, total0 = proc_stat_busy_total(stat0)
    busy1, total1 = proc_stat_busy_total(stat1)
    total = total1 - total0
    if total <= 0:
        raise HarnessError("the host CPU sample has no time", "/proc/stat did not advance in 1 s",
                           "run 'topology.py noise' to test the sampler, then run the window again")
    own = sum(usec1[c] - usec0[c] for c in usec1 if c in usec0) / 1e6 * hz
    return max(busy1 - busy0 - own, 0.0) / total * 100.0


def host_cpu_sampler(host, os_name, docker=None, ncpu=None, vm_pattern=DEFAULT_VM_PROCESS,
                     skip_pids=None, sleep=time.sleep):
    """Returns the one-second host noise sampler for the host OS: a function without arguments.

    darwin: sample_host_cpu (top, `ncpu` from host_ncpu). linux: sample_host_cpu_linux, which needs
    `docker`. The `vm_pattern` and `skip_pids` apply to darwin only.
    """
    if os_name == "linux":
        if docker is None:
            raise HarnessError("the Linux noise sampler needs docker", "no docker object was given",
                               "pass the Docker object to host_cpu_sampler")
        return lambda: sample_host_cpu_linux(host, docker, sleep=sleep)
    count = ncpu or host_ncpu(host, "darwin")
    return lambda: sample_host_cpu(host, count, vm_pattern, skip_pids)


def noise_violation(samples, limit=NOISE_LIMIT, run=NOISE_RUN):
    """True when `run` samples in a row are above `limit`. Each sample covers one second."""
    streak = 0
    for value in samples:
        streak = streak + 1 if value > limit else 0
        if streak >= run:
            return True
    return False


class NoiseSampler:
    """Samples the host CPU each second in a thread while a window runs."""

    def __init__(self, sample, limit=NOISE_LIMIT, run=NOISE_RUN):
        self.sample, self.limit, self.run = sample, limit, run
        self.values = []
        self.error = None
        self._stop = threading.Event()
        self._thread = threading.Thread(target=self._loop, daemon=True)

    def _loop(self):
        try:
            while not self._stop.is_set():
                self.values.append(self.sample())
        except Exception as err:  # the window has no noise data, so stop() must not report it as quiet
            self.error = err

    def start(self):
        self._thread.start()
        return self

    def stop(self, min_samples=1):
        """Stops the sampler. Returns True when the window has too much host noise.

        The call raises HarnessError when the sampler failed or took fewer than `min_samples`
        samples. A window with no noise data is not a quiet window.
        """
        self._stop.set()
        self._thread.join(timeout=30)
        if self.error is not None:
            raise HarnessError(
                "the host noise sampler failed",
                f"{type(self.error).__name__}: {self.error}. The window has no valid noise check",
                "run 'topology.py noise' to test the sampler, then run the window again",
            )
        if len(self.values) < min_samples:
            raise HarnessError(
                "the host noise sampler took too few samples",
                f"{len(self.values)} samples, and the window needs at least {min_samples}",
                "run 'topology.py noise' to test the sampler, then run the window again",
            )
        return noise_violation(self.values, self.limit, self.run)


def load_gate(sample, clock=time.monotonic, sleep=time.sleep, limit=NOISE_LIMIT,
              quiet=GATE_QUIET_S, timeout=GATE_TIMEOUT_S, log=None, os_name="darwin"):
    """Waits until the host stays at or below `limit` percent for `quiet` seconds.

    `sample` returns the host CPU in percent and takes about one second. The wait stops
    with an error after `timeout` seconds.
    """
    start = clock()
    quiet_since = None
    while True:
        value = sample()
        now = clock()
        if value <= limit:
            if quiet_since is None:
                quiet_since = now
            if now - quiet_since >= quiet:
                return now - start
        else:
            quiet_since = None
            if log:
                log(f"load gate: host CPU {value:.1f} percent (limit {limit:.0f})")
        if now - start >= timeout:
            raise HarnessError(
                "the load gate did not open",
                f"the host CPU outside the {'benchmark containers' if os_name == 'linux' else 'Docker VM'} "
                f"stayed above {limit:.0f} percent for part of "
                f"the last {timeout / 60:.0f} minutes (last sample {value:.1f} percent)",
                "close other applications, check 'top', and run the command again" if os_name == "linux"
                else "close other applications, check 'top -o cpu', and run the command again",
            )
        sleep(0)


# --- monitor samples -------------------------------------------------------------------------


def parse_samples(text):
    """Reads the JSON lines of the monitor. It skips lines that are not JSON."""
    samples = []
    for line in text.splitlines():
        line = line.strip()
        if not line.startswith("{"):
            continue
        try:
            samples.append(json.loads(line))
        except json.JSONDecodeError:
            continue
    return samples


def inner_samples(samples, t0_ns, t1_ns):
    """The samples of the monitor that lie inside the window [t0, t1] (the VM clock)."""
    return [s for s in samples if t0_ns <= s["t_ns"] <= t1_ns]


def busy_ticks(s0, s1, cpus):
    """Busy ticks (user, nice, system, irq, softirq) on the given vCPUs between two samples."""
    total = 0
    for cpu in cpus:
        a, b = s0["stat"][str(cpu)], s1["stat"][str(cpu)]
        for key in ("user", "nice", "system", "irq", "softirq"):
            total += b.get(key, 0) - a.get(key, 0)
    return total


def irq_ticks(s0, s1, cpus):
    return sum(
        s1["stat"][str(c)].get(k, 0) - s0["stat"][str(c)].get(k, 0)
        for c in cpus for k in ("irq", "softirq")
    )


def non_app_share(s0, s1, app_cpus, app_id, hz=USER_HZ):
    """The share of busy time on the app vCPUs that is not the app. Returns a number in [0, 1].

    busy is the sum of user, nice, system, irq, and softirq ticks of /proc/stat on the app
    vCPUs. The app part is the usage_usec delta of the cgroup of the app container.
    """
    busy = busy_ticks(s0, s1, app_cpus)
    if busy <= 0:
        return 0.0
    used = s1["cg"][app_id]["cpu"]["usage_usec"] - s0["cg"][app_id]["cpu"]["usage_usec"]
    app_ticks = used / 1e6 * hz
    return max(busy - app_ticks, 0.0) / busy


def cgroup_cores(s0, s1, cid):
    """The CPU time of a container between two samples, in cores (1.0 is one full core)."""
    used = s1["cg"][cid]["cpu"]["usage_usec"] - s0["cg"][cid]["cpu"]["usage_usec"]
    wall_us = (s1["t_ns"] - s0["t_ns"]) / 1000
    return used / wall_us if wall_us > 0 else 0.0


# --- ELF and image checks --------------------------------------------------------------------

EM_AARCH64 = 183
EM_X86_64 = 62


@dataclasses.dataclass(frozen=True)
class Platform:
    """The architecture of the Docker engine. Images and binaries must match it."""

    goarch: str  # the GOARCH of every Go cross-build: amd64 or arm64
    oci: str  # the image platform: linux/amd64 or linux/arm64
    elf_machine: int  # the ELF machine number of a binary: 62 or 183

    def to_json(self):
        return dataclasses.asdict(self)


AMD64 = Platform("amd64", "linux/amd64", EM_X86_64)
ARM64 = Platform("arm64", "linux/arm64", EM_AARCH64)


def platform_for_arch(arch):
    """Maps the Architecture of 'docker info' to a Platform. Any other value is a HarnessError."""
    value = str(arch or "").strip().lower()
    if value in ("x86_64", "amd64"):
        return AMD64
    if value in ("aarch64", "arm64"):
        return ARM64
    raise HarnessError(
        "the engine architecture is not supported",
        f"'docker info' reports the architecture '{arch or 'none'}', and the harness supports amd64 and arm64",
        "use a Docker engine on an amd64 or arm64 host, without emulation",
    )


def engine_platform(docker):
    """Reads 'docker info' once and returns the Platform of the engine."""
    info = docker("info", "--format", "{{json .}}", check=False)
    try:
        data = json.loads(info.stdout)
    except json.JSONDecodeError:
        raise HarnessError(
            "cannot read the engine architecture",
            "'docker info' did not answer with JSON: " + (info.stderr.strip().splitlines() or ["no output"])[-1],
            "start Docker and run 'docker info'",
        ) from None
    return platform_for_arch(data.get("Architecture"))


def elf_machine(path):
    """Returns the machine number of an ELF file (183 is AArch64), or None when it is no ELF file."""
    with open(path, "rb") as handle:
        head = handle.read(20)
    if len(head) < 20 or head[:4] != b"\x7fELF":
        return None
    return int.from_bytes(head[18:20], "little" if head[5] == 1 else "big")


@dataclasses.dataclass
class Check:
    name: str
    status: str  # ok, warn, or fail
    detail: str
    hint: str = ""

    def line(self):
        text = f"[{self.status:<4}] {self.name}: {self.detail}"
        if self.status == "fail" and self.hint:
            text += f"\n       Try: {self.hint}"
        return text


def image_check(docker, image, label, platform=None):
    """The image must match the engine platform (linux/arm64 when none is given).

    An emulated image runs 2 to 5 times slower.
    """
    platform = platform or ARM64
    out = docker("image", "inspect", image, "--format", "{{.Os}}/{{.Architecture}} {{.Id}}", check=False)
    if out.returncode != 0:
        return Check(f"image {label}", "fail", f"{image} is not in the local image store",
                     f"load the image once with 'docker pull --platform {platform.oci} {image}' before the session "
                     "(a run never pulls)")
    platform_name, _, image_id = out.stdout.strip().partition(" ")
    if platform_name != platform.oci:
        return Check(f"image {label}", "fail",
                     f"{image} is {platform_name}, not {platform.oci}. Docker would emulate it",
                     f"build or pull the {platform.oci} image and run the check again")
    return Check(f"image {label}", "ok", f"{platform_name} {image_id[:19]}")


def binary_check(path, label, platform=None):
    """The main binary of an app must have the ELF machine of the engine platform (AArch64 when none is given)."""
    platform = platform or ARM64
    machine = elf_machine(path) if Path(path).is_file() else None
    if machine == platform.elf_machine:
        return Check(f"binary {label}", "ok", f"ELF {'AArch64' if machine == EM_AARCH64 else 'x86-64'} ({path})")
    what = "is not an ELF file" if machine is None else f"has ELF machine {machine}"
    want = "AArch64" if platform.elf_machine == EM_AARCH64 else "x86-64"
    return Check(f"binary {label}", "fail", f"{path} {what}, not {want} ({platform.elf_machine})",
                 f"build the binary with GOARCH={platform.goarch} for linux")


VM_MANAGERS = (
    (r"com\.apple\.Virtualization\.VirtualMachine", "Apple Virtualization"),
    (r"com\.docker\.krun|com\.docker\.vmm|docker-vmm", "Docker VMM"),
    (r"qemu-system", "QEMU"),
)


def vm_manager(host):
    """Names the VM manager from the running process names ('ps -axo comm'). Returns 'unknown' on no match."""
    try:
        out = host("ps", "-axo", "comm", check=False).stdout
    except Exception:  # a missing ps is not a failure of the preflight
        return "unknown"
    for pattern, name in VM_MANAGERS:
        if re.search(pattern, out):
            return name
    return "unknown"


def read_siblings(host, ncpu):
    """The thread sibling groups of the host as sorted lists, for example [[0, 2], [1, 3]].

    It reads cpuN/topology/thread_siblings_list through the host Cmd. A CPU with no file is a group of one.
    """
    groups = []
    for cpu in range(ncpu):
        text = read_host_file(host, f"/sys/devices/system/cpu/cpu{cpu}/topology/thread_siblings_list")
        group = parse_cpuset(text) if text and text.strip() else [cpu]
        if group not in groups:
            groups.append(group)
    return sorted(groups)


def smt_active(host):
    """True or False from /sys/devices/system/cpu/smt/active. None when the file is missing."""
    text = read_host_file(host, "/sys/devices/system/cpu/smt/active")
    return None if text is None or not text.strip() else text.strip() == "1"


def cpu_model(host):
    """The first 'model name' of /proc/cpuinfo ('unknown' when there is none, as on some arm64 hosts)."""
    for line in (read_host_file(host, "/proc/cpuinfo") or "").splitlines():
        key, _, value = line.partition(":")
        if key.strip() == "model name" and value.strip():
            return value.strip()
    return "unknown"


def linux_host_checks(host, ncpu, host_fail):
    """The host state checks of a Linux host (D4). Returns (checks, record).

    `host_fail` is 'fail' for a headline run and 'warn' for a relaxed run. The function never
    changes the host. The Try: lines name the commands that the owner can run.
    """
    checks: list[Check] = []
    kernel = host("uname", "-r", check=False).stdout.strip() or "unknown"
    model = cpu_model(host)
    smt = smt_active(host)
    siblings = read_siblings(host, ncpu)
    record: dict[str, object] = {"kernel": kernel, "cpu_model": model, "smt_active": smt, "siblings": siblings}
    checks.append(Check("cpu", "ok", f"{model}, kernel {kernel}, {ncpu} logical CPUs"))
    if smt:
        checks.append(Check("smt", "warn", "SMT is on: " + ", ".join(cpuset_str(g) for g in siblings if len(g) > 1)
                            + " share a physical core. A headline run needs roles on whole physical cores"))
    else:
        checks.append(Check("smt", "ok", "SMT is off or not present" if smt is False else "no SMT information"))

    governors = {}
    for cpu in range(ncpu):
        text = read_host_file(host, f"/sys/devices/system/cpu/cpu{cpu}/cpufreq/scaling_governor")
        if text is not None and text.strip():
            governors[cpu] = text.strip()
    record["governors"] = {g: cpuset_str([c for c, v in governors.items() if v == g]) for g in sorted(set(governors.values()))}
    if not governors:
        checks.append(Check("cpu governor", "ok", "no cpufreq"))
    else:
        bad = {g: cpuset_str([c for c, v in governors.items() if v == g])
               for g in sorted(set(governors.values())) if g != "performance"}
        if bad:
            checks.append(Check("cpu governor", host_fail,
                                "not performance on CPUs " + ", ".join(f"{c} ({g})" for g, c in bad.items()),
                                "sudo cpupower frequency-set -g performance"))
        else:
            checks.append(Check("cpu governor", "ok", "performance on all CPUs"))

    supplies = list_host_dir(host, "/sys/class/power_supply")
    kinds = {n: (read_host_file(host, f"/sys/class/power_supply/{n}/type") or "").strip() for n in supplies}
    if "Battery" in kinds.values():
        online = any(
            (read_host_file(host, f"/sys/class/power_supply/{n}/online") or "").strip() == "1"
            for n, kind in kinds.items() if kind == "Mains"
        )
        record["power_source"] = "ac" if online else "battery"
        checks.append(Check("power", "ok" if online else host_fail,
                            "power adapter connected" if online else "the host runs on battery",
                            "connect the power adapter"))
    else:
        record["power_source"] = "no battery"
        checks.append(Check("power", "ok", "no battery"))

    temps = []
    for name in list_host_dir(host, "/sys/class/thermal"):
        if name.startswith("thermal_zone"):
            text = read_host_file(host, f"/sys/class/thermal/{name}/temp")
            if text and text.strip().lstrip("-").isdigit():
                temps.append(int(text.strip()) / 1000.0)
    record["thermal_max_c"] = max(temps) if temps else None
    return checks, record


def preflight(docker, host, pg_image, app_image=None, app_binary=None, relaxed=False,
              is_macos=True, smoke=False):
    """Runs the preflight checks. Returns (checks, record). `record` is a dict for the result file.

    A failed host state check (power, Low Power Mode, caffeinate, thermal, governor) is a warning when
    `relaxed` is true. A relaxed session is not allowed for a headline run. `smoke` implies
    `relaxed`, turns the vCPU count failure into a warning, and needs at least 4 vCPUs.
    `is_macos` False selects the Linux host checks.
    """
    relaxed = relaxed or smoke
    checks: list[Check] = []
    record: dict[str, object] = {"relaxed": relaxed}
    if smoke:
        record["smoke"] = True
    host_fail = "warn" if relaxed else "fail"
    record["host_os"] = "darwin" if is_macos else "linux"

    info = docker("info", "--format", "{{json .}}", check=False)
    try:
        data = json.loads(info.stdout)
    except json.JSONDecodeError:
        return [Check("docker", "fail", "'docker info' did not answer with JSON: "
                      + (info.stderr.strip().splitlines() or ["no output"])[-1],
                      "start Docker Desktop and run 'docker info'" if is_macos
                      else "start the Docker service and run 'docker info'")], record
    ncpu, mem = data.get("NCPU", 0), data.get("MemTotal", 0)
    record["docker"] = {
        "ncpu": ncpu, "mem_gib": round(mem / 2**30, 2), "server_version": data.get("ServerVersion"),
        "operating_system": data.get("OperatingSystem"), "kernel": data.get("KernelVersion"),
        "architecture": data.get("Architecture"),
    }
    where = "vCPUs" if is_macos else "logical CPUs"
    checks.append(Check("docker", "ok", f"server {data.get('ServerVersion')}, {data.get('OperatingSystem')}, "
                        f"kernel {data.get('KernelVersion')}, {ncpu} {where}, {mem / 2**30:.2f} GiB"))
    if is_macos:
        vmm = vm_manager(host)
        record["vm_manager"] = vmm
        checks.append(Check("vm manager", "ok" if vmm != "unknown" else "warn", vmm,
                            "" if vmm != "unknown" else "pass --vm-process with the name of the VM process"))
    else:
        record["vm_manager"] = "none"
    arch = str(data.get("Architecture", ""))
    try:
        platform = platform_for_arch(arch)
        record["platform"] = platform.to_json()
        if is_macos and platform is not ARM64:
            checks.append(Check("engine architecture", "fail", f"the Docker VM is {arch}, not arm64",
                                "use Docker Desktop on Apple silicon without emulation"))
        else:
            checks.append(Check("engine architecture", "ok", f"{arch} ({platform.oci})"))
    except HarnessError as err:
        platform = ARM64  # the image checks still run, against the old default
        checks.append(Check("engine architecture", "fail", f"the engine is {arch or 'unknown'}, not amd64 or arm64",
                            err.hint))
    if smoke:
        checks.append(Check("smoke", "warn", "smoke run: not a headline run, and the numbers are not comparable "
                            "with any other run"))
    need = SMOKE_MIN_VCPUS if smoke else MIN_VCPUS
    if ncpu < need:
        if is_macos:
            hint = "set the CPU limit of Docker Desktop to 10 (or 8 for the fallback)"
        elif smoke:
            hint = f"use a host with at least {SMOKE_MIN_VCPUS} logical CPUs"
        else:
            hint = "use a host with at least 8 logical CPUs, or pass --smoke for a test run"
        checks.append(Check("vcpus", "fail",
                            f"the {'VM' if is_macos else 'host'} has {ncpu} {where} and the "
                            f"{'smoke ' if smoke else ''}harness needs at least {need}", hint))
    elif ncpu < MIN_VCPUS and smoke:
        checks.append(Check("vcpus", "warn", f"the host has {ncpu} {where}. The smoke layout shares physical cores"))
    elif ncpu < 10:
        checks.append(Check("vcpus", "warn", f"the {'VM' if is_macos else 'host'} has {ncpu} {where}. "
                            "This is the 8 vCPU fallback" if is_macos else
                            f"the host has {ncpu} {where}. This is the 8 CPU fallback"))

    if is_macos:
        def run(*argv):
            return host(*argv, check=False).stdout

        record["macos"] = run("sw_vers", "-productVersion").strip()
        batt = run("pmset", "-g", "batt")
        record["power_source"] = "ac" if "AC Power" in batt else "battery"
        checks.append(Check("power", "ok" if "AC Power" in batt else host_fail,
                            "power adapter connected" if "AC Power" in batt else "the Mac runs on battery",
                            "connect the power adapter"))
        # Older macOS prints 'lowpowermode' (0 or 1). Current macOS prints 'powermode' (0 automatic, 1 low power, 2 high power).
        modes = {key: int(value) for key, value in re.findall(r"^\s*(lowpowermode|powermode)\s+(\d+)", run("pmset", "-g"), re.M)}
        low_on = 1 in modes.values()
        record["low_power_mode"] = low_on
        record["power_mode"] = modes or None  # the raw value of each key that pmset printed
        checks.append(Check("low power mode", host_fail if low_on else "ok",
                            "on" if low_on else "off", "turn Low Power Mode off in System Settings, Battery"))
        therm = run("pmset", "-g", "therm")
        limit = re.search(r"CPU_Speed_Limit\s*=\s*(\d+)", therm)
        throttled = bool(limit and int(limit.group(1)) < 100)
        record["thermal"] = "limited" if throttled else "nominal"
        checks.append(Check("thermal state", host_fail if throttled else "ok",
                            f"CPU speed limit {limit.group(1)} percent" if throttled and limit else "no thermal limit",
                            "let the Mac cool down and run the preflight again"))
        awake = host("pgrep", "-x", "caffeinate", check=False).returncode == 0
        record["caffeinate"] = awake
        checks.append(Check("caffeinate", "ok" if awake else host_fail,
                            "running" if awake else "not running",
                            "start 'caffeinate -dimsu' in another terminal for the whole session"))
    else:
        linux_checks, host_record = linux_host_checks(host, ncpu, host_fail)
        record["host"] = host_record
        checks.extend(linux_checks)

    checks.append(image_check(docker, pg_image, "postgres", platform))
    if app_image:
        checks.append(image_check(docker, app_image, "app", platform))
        if app_binary:
            checks.append(binary_check(app_binary, "app", platform))
        else:
            checks.append(Check("binary app", "warn", "no --app-binary given, so the ELF check is skipped"))

    checks.append(memory_peak_check(docker, pg_image, "the VM" if is_macos else "the host"))
    return checks, record


def memory_peak_check(docker, pg_image, kernel="the VM"):
    """Checks that the kernel of the Docker engine (the VM on macOS) has memory.peak. The fallback is a 100 ms sampler."""
    script = f'test -e {CGROUP_MOUNT}$(cut -d: -f3 /proc/self/cgroup)/memory.peak && echo yes || echo no'
    out = docker("run", "--rm", "--pull=never", "--cgroupns=host", "-v", "/sys/fs/cgroup:" + CGROUP_MOUNT + ":ro",
                 "--entrypoint", "sh", pg_image, "-c", script, check=False)
    if out.stdout.strip() == "yes":
        return Check("memory.peak", "ok", f"the kernel of {kernel} has memory.peak")
    return Check("memory.peak", "warn", f"the kernel of {kernel} has no memory.peak. "
                 "The monitor uses its 100 ms sampler for the peak (mem_max_sampled)")


# --- the topology ----------------------------------------------------------------------------


def default_work():
    return Path(os.path.realpath(tempfile.gettempdir())) / "fwbench"


class Topology:
    """Starts, checks, and stops the containers of T1 and T2."""

    def __init__(self, docker, host=None, work=None, repo=REPO, pg_image=None, sleep=time.sleep,
                 out=print, platform=None, os_name=None):
        self.docker = docker
        self.host = host or Cmd()
        self._platform = platform
        self._os_name = os_name
        self.work = Path(work or default_work())
        self.repo = Path(repo)
        self._pg_image = pg_image
        self.sleep = sleep
        self.out = out

    @property
    def pg_image(self):
        if self._pg_image is None:
            self._pg_image = postgres_image(self.repo / "internal/stackversions/stackversions.yaml")
        return self._pg_image

    @property
    def platform(self):
        """The Platform of the engine. It reads 'docker info' once."""
        if self._platform is None:
            self._platform = engine_platform(self.docker)
        return self._platform

    @property
    def os_name(self):
        """'darwin' or 'linux', from 'uname -s' on the host. It reads once."""
        if self._os_name is None:
            self._os_name = host_os(self.host)
        return self._os_name

    @property
    def bindir(self):
        return self.work / "bin"

    @property
    def datadir(self):
        """The data directory of the runner. fwbench-lg mounts it read-only at DATA_MOUNT."""
        return self.work / "data"

    @property
    def layout_file(self):
        return self.work / "layout.json"

    @property
    def session_file(self):
        return self.work / "session.json"

    # containers and the network

    def running(self):
        out = self.docker("ps", "--format", "{{.Names}}")
        return [n for n in out.stdout.split() if n]

    def bench_containers(self):
        """Names of all fwbench- containers, running or stopped."""
        out = self.docker("ps", "-a", "--format", "{{.Names}}")
        return [n for n in out.stdout.split() if n.startswith(PREFIX)]

    def refuse_if_busy(self, allow=()):
        """Stops with an error when a container that is not ours runs, or when ours exist."""
        mine = self.bench_containers()
        if mine:
            raise HarnessError(
                "the topology is already up",
                "these fwbench containers exist: " + ", ".join(mine),
                "run 'topology.py down' first",
            )
        others = [n for n in self.running() if n not in allow]
        if others:
            extra = ""
            if OWNER_TEST_DB in others:
                extra = (f" The test database of the owner ({OWNER_TEST_DB}) runs on this machine."
                         " Stop it for the session.")
            raise HarnessError(
                "the topology does not start",
                "other containers run: " + ", ".join(others) + ". They can take CPU or memory from the "
                "measured vCPUs and change the result." + extra,
                "stop them with 'docker stop " + " ".join(others) + "'. Use --allow-container NAME only "
                "for a container that does not share the measured vCPUs. A headline run never uses it",
            )

    def down(self):
        """Removes the fwbench- containers and the fwbench-net network. Nothing else."""
        names = self.bench_containers()
        if names:
            self.docker("rm", "-f", *names)
        networks = self.docker("network", "ls", "--format", "{{.Name}}").stdout.split()
        if NET in networks:
            self.docker("network", "rm", NET)
        self.out(f"down: removed {len(names)} containers" + (f" ({', '.join(names)})" if names else "")
                 + (f" and the network {NET}" if NET in networks else ""))
        return names

    # tools

    def build_tools(self, force=False, jobs=None):
        """Builds the static programs calib, monitor, and loadgen for the engine platform into work/bin.

        With `jobs`, the build runs at most that many compile jobs (GOFLAGS -p). A binary of
        another ELF machine (a work directory from another host) is built again, not reused.
        """
        platform = self.platform
        self.bindir.mkdir(parents=True, exist_ok=True)
        env = {"CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": platform.goarch, "GOTOOLCHAIN": "local",
               "GOFLAGS": "-mod=readonly" + (f" -p={int(jobs)}" if jobs else "")}
        for name, package in (("calib", "./scripts/perf/fw/calib"),
                              ("monitor", "./scripts/perf/fw/harness/monitor"),
                              ("loadgen", "./scripts/perf/loadgen")):
            target = self.bindir / name
            if target.exists() and not force and elf_machine(target) == platform.elf_machine:
                continue
            self.host("go", "build", "-trimpath", "-ldflags", "-s -w", "-o", str(target), package,
                      env=env, cwd=self.repo, timeout=600)
        for name in ("calib", "monitor", "loadgen"):
            check = binary_check(self.bindir / name, name, platform)
            if check.status != "ok":
                raise HarnessError(f"the {name} binary is wrong", check.detail, check.hint)

    def tool_argv(self, binary, args, cpuset, name, memory="256m", extra=()):
        """The docker run arguments of a static tool in the PostgreSQL image (no image download)."""
        return ["run", "--pull=never", "--name", name, f"--cpuset-cpus={cpuset}", f"--memory={memory}",
                "-v", f"{self.bindir}:{BIN_MOUNT}:ro", *extra, "--entrypoint", f"{BIN_MOUNT}/{binary}",
                self.pg_image, *args]

    # calibration

    def calibrate(self, vcpus, runs=5, cpus=None):
        """Runs the calibration loop on each vCPU in turn. Returns {vcpu: median ms}."""
        result = {}
        for vcpu in (cpus if cpus is not None else range(vcpus)):
            name = f"{CALIB}-{vcpu}"
            argv = self.tool_argv("calib", ["-mode", "loop", "-runs", str(runs)], str(vcpu), name)
            argv.insert(1, "--rm")
            out = self.docker(*argv, timeout=300)
            ms = json.loads(out.stdout.strip().splitlines()[-1])["ms"]
            result[vcpu] = statistics.median(ms)
        return result

    def session_calibration(self, runs=5, busy_check=True, tolerance=CALIB_TOLERANCE, smoke=False, cores=1):
        """Calibrates all vCPUs and writes the layout file. Returns the Layout.

        With `smoke` the roles come from assign_smoke_roles for T`cores` and the tolerance is
        SMOKE_TOLERANCE. On a Linux host the layout records the thread siblings and the role pairs
        that share a physical core, and the call prints a warning for each pair.

        A calibration on a busy machine gives wrong roles, so it refuses to start when another
        container runs (ADR 0042, section 5, rule 1). `up` checks this before and sets `busy_check` to False.
        """
        if busy_check:
            self.refuse_if_busy()
        ncpu = self.vm_cpus()
        if smoke:
            tolerance = SMOKE_TOLERANCE
            need = SMOKE_T2_MIN_VCPUS if cores == 2 else SMOKE_MIN_VCPUS
            if ncpu < need:  # refuse before the slow calibration
                assign_smoke_roles({v: 1.0 for v in range(ncpu)}, [], cores)
        self.out(f"calibration: {ncpu} vCPUs, {runs} runs each, one vCPU at a time")
        try:
            ms = self.calibrate(ncpu, runs)
        except BaseException:
            self.down()  # a stopped calibration leaves no fwbench- container
            raise
        linux = self.os_name == "linux"
        siblings = read_siblings(self.host, ncpu) if linux else []
        if smoke:
            layout = assign_smoke_roles(ms, siblings, cores, tolerance)
        else:
            layout = assign_roles(ms, tolerance=tolerance, os_name=self.os_name)
            if linux:
                annotate_layout(layout, siblings)
        self.work.mkdir(parents=True, exist_ok=True)
        self.layout_file.write_text(json.dumps({"vcpus": ncpu, "runs": runs, "smoke": smoke,
                                                "layout": layout.to_json()}, indent=1))
        self.print_layout(layout)
        for first, second in layout.shared:
            self.out(f"warning: the roles {first} and {second} share a physical core (thread siblings)"
                     + ("" if smoke else ". A headline run needs roles on whole physical cores"))
        return layout

    def vm_cpus(self):
        return int(self.docker("info", "--format", "{{.NCPU}}").stdout.strip())

    def load_layout(self):
        if not self.layout_file.exists():
            raise HarnessError("no calibration", f"{self.layout_file} does not exist",
                               "run 'topology.py calib' first")
        return Layout.from_json(json.loads(self.layout_file.read_text())["layout"])

    def load_session_layout(self, smoke=False):
        """Loads the layout of an earlier calibration. It must match the vCPUs of the Docker VM now
        and the smoke state."""
        stored = json.loads(self.layout_file.read_text()).get("vcpus") if self.layout_file.exists() else None
        now = self.vm_cpus()
        if stored is not None and stored != now:
            raise HarnessError(
                "the stored calibration does not match the Docker VM",
                f"{self.layout_file} was made for {stored} vCPUs and the VM has {now} vCPUs now",
                "run 'topology.py up' without --reuse-layout to calibrate again",
            )
        layout = self.load_layout()
        if layout.smoke != smoke:
            raise HarnessError(
                "the stored calibration does not match the smoke state",
                f"{self.layout_file} is {'a smoke' if layout.smoke else 'a normal'} calibration and this session is "
                f"{'a smoke' if smoke else 'a normal'} session",
                "run 'topology.py up' without --reuse-layout to calibrate again",
            )
        return layout

    def print_layout(self, layout):
        for vcpu in sorted(layout.ms):
            role = ("system" if vcpu in layout.system else "excluded" if vcpu in layout.excluded else
                    "app" if vcpu in layout.app else "postgres" if vcpu in layout.pg else "loadgen")
            self.out(f"  vCPU {vcpu}: {layout.ms[vcpu]:8.1f} ms  {role}")
        pool = {v: layout.ms[v] for v in layout.app + layout.pg + layout.lg}
        self.out(f"  median of the candidates {layout.median_ms:.1f} ms, spread of the pool vCPUs "
                 f"{spread_percent(pool):.1f} percent" + (" (smoke layout)" if layout.smoke else ""))

    def window_calibration(self, layout=None, runs=3, tolerance=None):
        """Calibrates the pool vCPUs. Use it before and after a window. Returns (offenders, times).

        The caller rejects the window when the offender list is not empty. The tolerance is
        the one of the layout (5 percent, or 15 percent for a smoke layout) unless the caller sets it.
        """
        layout = layout or self.load_layout()
        pool = layout.app + layout.pg + layout.lg
        now = self.calibrate(0, runs, cpus=pool)
        return calibration_offenders(layout.ms, now, pool, layout.tolerance if tolerance is None else tolerance), now

    # up

    def drop_caches(self):
        """Drops the page cache of the VM from a privileged helper on the system vCPUs."""
        layout = self.load_layout()
        self.docker("run", "--rm", "--pull=never", "--privileged", "--name", PREFIX + "drop",
                    f"--cpuset-cpus={cpuset_str(layout.system)}", "--entrypoint", "sh", self.pg_image,
                    "-c", "sync; echo 3 > /proc/sys/vm/drop_caches")

    def up(self, cores, allow=(), app_image=None, app_env=(), app_cmd=(), app_binary=None, repeat=0,
           relaxed=False, reuse_layout=False, smoke=False):
        """Starts T1 (cores 1) or T2 (cores 2). Returns the session dict.

        With `smoke` the session is a smoke session (implies relaxed, smoke roles, 15 percent tolerance).

        The call calibrates all vCPUs at the start (ADR 0042, section 6, item 1). With `reuse_layout`
        it loads the layout of the last calibration instead. It stops when the vCPU count differs.
        A failure or an interrupt at any step removes every fwbench- container and the network.
        """
        if cores not in (1, 2):
            raise HarnessError("unknown topology", f"cores is {cores}", "use t1 or t2")
        self.refuse_if_busy(allow)
        relaxed = relaxed or smoke
        checks, record = preflight(self.docker, self.host, self.pg_image, app_image, app_binary,
                                   relaxed, is_macos=self.os_name == "darwin", smoke=smoke)
        for check in checks:
            self.out(check.line())
        failed = [c for c in checks if c.status == "fail"]
        if failed:
            raise HarnessError("the preflight failed", "; ".join(f"{c.name}: {c.detail}" for c in failed),
                               failed[0].hint or "fix the failed checks")
        try:
            self.build_tools()
            if reuse_layout and self.layout_file.exists():
                layout = self.load_session_layout(smoke)
            else:
                layout = self.session_calibration(busy_check=False, smoke=smoke, cores=cores)
            if cores == 2 and len(layout.app) < 2:
                raise HarnessError("the stored layout has one app vCPU", "it was made for T1 (--cores 1)",
                                   "run 'topology.py up t2' without --reuse-layout to calibrate again")
            app_cpus = [layout.app[repeat % len(layout.app)]] if cores == 1 else list(layout.app[:2])
            self.drop_caches()
            self.start_base(layout)
            if app_image:
                self._start_app(app_cpus, cores, app_image, app_env, app_cmd)
            session = {"cores": cores, "app_cpus": app_cpus, "pg_cpus": layout.pg, "lg_cpus": layout.lg,
                       "system_cpus": layout.system, "allowed_containers": list(allow), "preflight": record,
                       "app_image": app_image, "postgres_image": self.pg_image,
                       "pg_settings": dict(PG_SETTINGS), "relaxed": relaxed, "smoke": smoke,
                       "platform": self.platform.to_json(), "host_os": self.os_name}
            self.session_file.write_text(json.dumps(session, indent=1))
        except BaseException:
            self.down()
            raise
        self.out(f"up: T{cores}, app vCPUs {cpuset_str(app_cpus)}, PostgreSQL {cpuset_str(layout.pg)}, "
                 f"load generator {cpuset_str(layout.lg)}, system {cpuset_str(layout.system)}")
        return session

    def start_base(self, layout):
        """Creates the network and starts PostgreSQL, the monitor, the probe, and the load generator.

        A failure or an interrupt at any step removes every fwbench- container and the network.
        """
        try:
            self.docker("network", "create", NET)
            self._start_pg(layout)
            self._start_helpers(layout)
        except BaseException:
            self.down()
            raise

    def _start_pg(self, layout):
        settings = []
        for key, value in PG_SETTINGS:
            settings += ["-c", f"{key}={value}"]
        self.docker("run", "-d", "--pull=never", "--name", PG, "--network", NET,
                    f"--cpuset-cpus={cpuset_str(layout.pg)}", "--memory=2g",
                    "-e", "POSTGRES_PASSWORD=postgres", self.pg_image, "postgres", *settings)
        for _ in range(120):
            if self.docker("exec", PG, "pg_isready", "-h", "127.0.0.1", "-U", "postgres", check=False).returncode == 0:
                break
            self.sleep(1)
        else:
            raise HarnessError("PostgreSQL did not start", "pg_isready failed for 120 s",
                               f"read 'docker logs {PG}'")
        # template1 gets the extension, so each new database (and each copy of a template) has it.
        for database in ("postgres", "template1"):
            self.docker("exec", PG, "psql", "-h", "127.0.0.1", "-U", "postgres", "-d", database, "-qc",
                        "CREATE EXTENSION IF NOT EXISTS pg_stat_statements")

    def _start_helpers(self, layout):
        system = cpuset_str(layout.system)
        mount = ["-v", f"/sys/fs/cgroup:{CGROUP_MOUNT}:ro"]
        argv = self.tool_argv("monitor", ["run", "-interval", "1s", "-peak", "100ms"], system, MONITOR,
                              extra=["-d", "--network", "none", "--cgroupns=host", "--log-opt", "max-size=20m",
                                     "--log-opt", "max-file=2", *mount])
        self.docker(*argv)
        # The probe and the load generator wait with 'sleep'. The runner calls their tools with
        # 'docker exec' outside a window. The tools run inside the cpuset of the container.
        self._start_waiter(PROBE, system, "128m")
        self._start_lg(layout)

    def _start_waiter(self, name, cpus, memory, extra=()):
        self.docker("run", "-d", "--pull=never", "--name", name, f"--cpuset-cpus={cpus}",
                    f"--memory={memory}", "--network", NET, "-v", f"{self.bindir}:{BIN_MOUNT}:ro", *extra,
                    "--entrypoint", "sleep", self.pg_image, "infinity")

    def _start_lg(self, layout):
        # Only the load generator mounts the data directory (the cookie and expect files).
        self.datadir.mkdir(parents=True, exist_ok=True)
        self._start_waiter(LG, cpuset_str(layout.lg), "1g", extra=["-v", f"{self.datadir}:{DATA_MOUNT}:ro"])

    def restart_lg(self, layout):
        """Removes and starts fwbench-lg again. A killed exec can leave the load generator running."""
        self.docker("rm", "-f", LG, check=False)
        self._start_lg(layout)

    def start_app(self, cpus, image, env, cmd, memory="2g", name=APP):
        """Starts the app container on `cpus`. Returns the container id.

        `env` is a dict or a list of KEY=VALUE items. `memory` sets --memory and --memory-swap.
        """
        argv = ["run", "-d", "--pull=never", "--name", name, "--network", NET, f"--cpuset-cpus={cpuset_str(cpus)}",
                f"--memory={memory}", f"--memory-swap={memory}"]
        items = [f"{k}={v}" for k, v in env.items()] if isinstance(env, dict) else list(env)
        for item in items:
            argv += ["-e", item]
        cid = self.docker(*argv, image, *cmd).stdout.strip()
        self.sleep(1)
        state = self.docker("inspect", "--format", "{{.State.Running}}", name, check=False).stdout.strip()
        if state != "true":
            logs = self.docker("logs", "--tail", "10", name, check=False)
            raise HarnessError(
                "the app container does not run",
                f"{name} is not in the running state after the start. Last log lines: "
                + (" | ".join((logs.stdout + logs.stderr).strip().splitlines()[-5:]) or "none"),
                f"read 'docker logs {name}' and check the image, the command, and the environment",
            )
        return cid

    def stop_app(self, name=APP, tail=50):
        """Removes the app container. Returns its last `tail` log lines."""
        logs = self.docker("logs", "--tail", str(tail), name, check=False)
        self.docker("rm", "-f", name, check=False)
        return (logs.stdout + logs.stderr).splitlines()[-tail:]

    def _start_app(self, cpus, cores, image, env, cmd):
        return self.start_app(cpus, image, env, cmd)

    def run_loadgen(self, args, timeout=3600):
        """Runs the load generator in fwbench-lg. Returns (exit code, the JSON result).

        The load generator writes its JSON also when the run failed (exit 1). A run without
        JSON raises HarnessError.
        """
        out = self.docker("exec", LG, f"{BIN_MOUNT}/loadgen", *args, timeout=timeout, check=False)
        tail = (out.stderr or "").strip().splitlines()[-1:] or ["no message"]
        try:
            data = json.loads(out.stdout) if out.stdout.strip() else None
        except json.JSONDecodeError:
            data = None
        if not isinstance(data, dict):
            raise HarnessError(f"the load generator gave no result (exit {out.returncode})", tail[0],
                               "check that 'topology.py up' ran, read the message, and run the command again")
        return out.returncode, data

    def load_session(self):
        if not self.session_file.exists():
            raise HarnessError("no session", f"{self.session_file} does not exist", "run 'topology.py up t1'")
        return json.loads(self.session_file.read_text())

    # verify

    def container_id(self, name):
        return self.docker("inspect", "--format", "{{.Id}}", name).stdout.strip()

    def monitor_samples(self, tail=60):
        out = self.docker("logs", "--tail", str(tail), MONITOR)
        return parse_samples(out.stdout)

    def verify(self, burn_seconds=6, calib_runs=3):
        """Checks the limits. Returns (ok, lines). Prints each line."""
        lines, ok = [], True

        def say(status, text):
            nonlocal ok
            ok = ok and status != "fail"
            lines.append(f"[{status:<4}] {text}")
            self.out(lines[-1])

        names = self.running()
        for need in (PG, MONITOR):
            if need not in names:
                raise HarnessError("the topology is not up", f"{need} does not run",
                                   "run 'topology.py up t1' (or t2)")
        session, layout = self.load_session(), self.load_layout()
        cpus = session["app_cpus"]
        expect = cpuset_str(cpus)

        # 0. a headline run has no allowed container and no relaxed checks
        allowed = session.get("allowed_containers") or []
        if allowed:
            say("warn" if session.get("relaxed") else "fail",
                "allowed containers run beside the topology: " + ", ".join(allowed)
                + ". They can take CPU or memory, so the run is not a headline run")

        # 1. the effective cpuset of the app container as the monitor sees it
        if session.get("app_image") and APP not in names:
            say("fail", f"the app container {APP} does not run (image {session['app_image']}). "
                f"Try: read 'docker logs {APP}', run 'topology.py down', and start again")
        elif APP not in names:
            say("warn", "no app container runs. The app vCPU limit is checked only with the burn container")
        if APP in names:
            app_id = self.container_id(APP)
            snap = parse_samples(self.docker("exec", MONITOR, f"{BIN_MOUNT}/monitor", "snapshot").stdout)[-1]
            seen = snap["cg"].get(app_id, {}).get("cpuset", "")
            say("ok" if seen == expect else "fail", f"app container cpuset.cpus.effective {seen or 'unknown'} (expected {expect})")

        # 2. the burn in a container with the same cpuset
        burn = self.burn_check(cpus, burn_seconds)
        n = len(cpus)
        say("ok" if burn["nproc"] == n else "fail", f"nproc {burn['nproc']} (expected {n})")
        say("ok" if burn["cpuset"] == expect else "fail",
            f"cpuset.cpus.effective {burn['cpuset']} (expected {expect})")
        used = burn["cores_used"]
        say("ok" if 0.95 * n <= used <= 1.05 * n else "fail",
            f"{BURN_THREADS} thread burn used {used:.2f} cores of {n} ({used / n * 100:.0f} percent)")

        # 3. the non-app share on the app vCPUs (the burn is the app)
        if burn["non_app_share"] is not None:
            share = burn["non_app_share"]
            say("ok" if share < NON_APP_LIMIT else "fail",
                f"non-app share of busy time on vCPUs {expect}: {share * 100:.1f} percent (limit {NON_APP_LIMIT * 100:.0f}), "
                f"irq and softirq ticks {burn['irq_ticks']} of {burn['busy_ticks']}")
        else:
            say("fail", f"the monitor has {burn['inner']} samples inside the burn (needs 2)")

        # 4. the calibration spread of the pool vCPUs now against the session start
        offenders, now = self.window_calibration(layout, calib_runs)
        pool = layout.app + layout.pg + layout.lg
        worst = max((abs(now[v] - layout.ms[v]) / layout.ms[v] * 100 for v in pool if v in now), default=0.0)
        say("fail" if offenders else "ok",
            f"calibration of the pool vCPUs: spread {spread_percent({v: now[v] for v in now}):.1f} percent, largest change "
            f"from the session start {worst:.1f} percent (limit {layout.tolerance * 100:.0f})")
        return ok, lines


    def burn_check(self, cpus, seconds=6):
        """Runs the 4-thread burn on `cpus` and reads the monitor. Returns the facts as a dict.

        The keys are nproc, cpuset, cores_used, non_app_share, irq_ticks, busy_ticks, and inner
        (the count of monitor samples inside the burn). non_app_share, irq_ticks, and busy_ticks
        are None when the monitor has fewer than 2 samples inside the burn.
        """
        expect = cpuset_str(cpus)
        burn_args = ["-mode", "burn", "-threads", str(BURN_THREADS), "-d", f"{seconds}s"]
        argv = self.tool_argv("calib", burn_args, expect, BURN, memory="2g",
                              extra=["-d", "--memory-swap=2g", "--network", "none"])
        self.docker("rm", "-f", BURN, check=False)
        try:
            burn_id = self.docker(*argv).stdout.strip()
            self.docker("wait", BURN, timeout=seconds + 60)
            result = json.loads(self.docker("logs", BURN).stdout.strip().splitlines()[-1])
            self.sleep(1.5)  # the monitor needs one more sample after the burn
            samples = self.monitor_samples()
        finally:
            self.docker("rm", "-f", BURN, check=False)  # no burner stays on the app vCPUs
        inner = [s for s in inner_samples(samples, result["start_ns"], result["end_ns"]) if burn_id in s["cg"]]
        facts = {"nproc": result["nproc"], "cpuset": result["cpuset"], "cores_used": result["cores_used"],
                 "non_app_share": None, "irq_ticks": None, "busy_ticks": None, "inner": len(inner)}
        if len(inner) >= 2:
            facts["non_app_share"] = non_app_share(inner[0], inner[-1], cpus, burn_id)
            facts["irq_ticks"] = irq_ticks(inner[0], inner[-1], cpus)
            facts["busy_ticks"] = busy_ticks(inner[0], inner[-1], cpus)
        return facts


def _is_macos():
    import platform

    return platform.system() == "Darwin"
