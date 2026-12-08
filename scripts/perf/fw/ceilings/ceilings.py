#!/usr/bin/env python3
"""Ceilings of the load generator and of PostgreSQL (ADR 0042 section 12, issue 83, epic 79).

A result of a framework that comes near a ceiling tells more about a support role than about the
framework. This program measures the ceilings and writes them to one JSON file. The runner reads
the file and labels each window at 70 percent or more of a ceiling.

Run it with the isolated flag:

    nice -n 19 python3 -I -B scripts/perf/fw/ceilings/ceilings.py --out ceilings.json

What it does, for T1 (one app vCPU) and T2 (two app vCPUs):
  1. It builds the plain Go peer (static/main.go) as a static Linux binary (the engine architecture) in a FROM scratch
     image. It builds the Nginx peer from a pinned image with nginx.conf and two body files.
  2. For each peer and each workload it starts the topology with the peer in the app slot. W1 is
     GET /w1 (a body of at most 64 bytes). W2 is GET /w2 (a body of 16,400 bytes).
  3. It measures the saturation (closed loop, 64 connections, 3 repeats, the median counts).
  4. It steps the open-loop rate in steps of 10 percent of the saturation. The highest rate with a
     dispatch lag p99 under 1 ms is the open-loop maximum. The search stops at the first step that
     fails. The detail also holds the maximum for a loose limit of 5 ms. A loaded machine cannot meet
     1 ms, and then the loose value shows where the jitter grows.
  5. It runs pgbench inside the PostgreSQL container with the two W2 queries (pgbench.sql) at 40
     clients, on the seeded data of fw/dataset. It records the transaction rate and the CPU use.

The ceiling of a workload is the lower result of the two peers. The W2 ceiling is the lower of
that value and the pgbench rate. One pgbench transaction is one W2 request.

The file has this form (the key of a core count is a string):

    {"schema": "fwbench-ceilings/1", "commit": "<sha>", "measured_at": "<RFC 3339>",
     "W1": {"1": <req/s>, "2": <req/s>}, "W2": {"1": <req/s>, "2": <req/s>},
     "loadgen_open_max": <req/s>, "preliminary": <bool>,
     "detail": {"loadgen": {...}, "pgbench": {...}, "body_bytes": {"W1": <n>, "W2": <n>}, ...}}

A run that uses --allow-container, --allow-prefix, --relaxed, or --quick is a development measurement. The file
then has "preliminary": true. The final run uses none of these flags on a quiet machine.

The program uses the Python standard library only. Every docker call goes through fwlib.Docker
and every host command goes through fwlib.Cmd, so the tests use fakes. The tests are in
test_ceilings.py.
"""

import argparse
import dataclasses
import datetime
import fcntl
import hashlib
import json
import os
import re
import signal
import statistics
import sys
import time
from pathlib import Path

sys.dont_write_bytecode = True

HERE = Path(__file__).resolve().parent
if __package__ in (None, ""):
    sys.path.insert(0, str(HERE.parents[1]))

from fw.harness import fwlib as fw  # noqa: E402

SCHEMA = "fwbench-ceilings/1"
WORKLOADS = {"W1": "/w1", "W2": "/w2"}
W1_MAX_BYTES = 64
W2_BYTES = 16400
APP_PORT = 8080
APP_URL = f"http://{fw.APP}:{APP_PORT}"
DB_NAME = "fwbench_ceil"
USERS = 100
NOTES_PER_USER = 100

# The pinned Nginx image of the peer. The tag and the digest must match. The program pulls the
# image once when it is not in the local store (an image of the engine platform only).
NGINX_REF = "nginx:1.30-alpine@sha256:8eb04fe3b385090e9aa02961f77398ad09b6bf33ab07f6669a5bb7acce22c0d3"

LAG_LIMIT_MS = 1.0  # the dispatch lag p99 of a step with low jitter stays under this value
# A looser limit. A loaded machine cannot meet 1 ms (the timer wake-up of the VM alone takes longer).
# The sweep goes on until this limit fails, so a development run still shows where the jitter grows.
LAG_LOOSE_MS = 5.0
MIN_ACHIEVED = 0.95  # a step must reach 95 percent of its target rate
STEP = 0.1  # the open-loop steps are 10 percent of the saturation
STEP_COUNT = 10


class CeilingError(fw.HarnessError):
    """An error with what failed, why, and a Try: line."""


# --- pure rules ------------------------------------------------------------------------------


def median(values):
    """The median of the values. It stops on an empty list, because no result is not a result."""
    if not values:
        raise CeilingError("no value for a median", "the list is empty", "check that the windows ran")
    return statistics.median(values)


def open_loop_rates(saturation, step=STEP, count=STEP_COUNT):
    """The rates of the open-loop sweep: step, 2 * step, ... of the saturation, as whole req/s."""
    rates = []
    for k in range(1, count + 1):
        rate = int(round(saturation * step * k))
        if rate >= 1 and (not rates or rate > rates[-1]):
            rates.append(rate)
    return rates


def step_passes(res, lag_limit_ms=LAG_LIMIT_MS, min_achieved=MIN_ACHIEVED):
    """Decides if one open-loop step has low jitter. Returns (ok, reason).

    The step passes when it has no error, no overload, no failed connection check, an achieved
    rate of at least 95 percent of the target, and a dispatch lag p99 under the limit.
    """
    if res.get("errors", 0) > 0:
        return False, f"{res['errors']} errors"
    if res.get("overload"):
        return False, "overload: " + str(res.get("overload_reason") or "unknown reason")
    if res.get("window_failed"):
        return False, "connection check failed: " + str(res.get("window_failure") or "unknown reason")
    target = res.get("target_rate") or 0
    if target > 0 and (res.get("achieved_rate") or 0) < min_achieved * target:
        return False, f"achieved {res.get('achieved_rate', 0):.0f} of {target:.0f} req/s"
    lag = (res.get("dispatch_lag_ms") or {}).get("p99")
    if lag is None:
        return False, "no dispatch lag in the result"
    if lag >= lag_limit_ms:
        return False, f"dispatch lag p99 {lag:.3f} ms (limit {lag_limit_ms} ms)"
    return True, ""


def highest_open_rate(steps, key="ok"):
    """The highest rate of the steps in ascending order that passes with all lower steps.

    A step is {"rate": r, "ok": bool}. The search stops at the first failed step. It returns None
    when the first step fails. `key` names the flag of the step (ok for the limit of the contract).
    """
    best = None
    for item in steps:
        if not item[key]:
            break
        best = item["rate"]
    return best


def lower_peer(values):
    """The ceiling of a workload: the lower result of the peers. None values do not count."""
    values = [v for v in values if v is not None]
    return min(values) if values else None


def w2_ceiling(loadgen_w2, pgbench_tps):
    """The W2 ceiling: the lower of the load generator ceiling and the pgbench rate."""
    return lower_peer([loadgen_w2, pgbench_tps])


def ceiling_for(ceilings, workload, cores):
    """The ceiling of a workload for a core count. None when the file, the workload, or the core
    count is absent. The key of a core count is a string."""
    try:
        value = ceilings[workload][str(cores)]
    except (KeyError, TypeError):
        return None
    return value


def make_body(size, w1=False):
    """The body of a peer: a JSON object of exactly `size` bytes. The Go peer builds the same bytes."""
    head, tail = '{"pad":"', '"}'
    size = max(size, len(head) + len(tail))
    pad = "x" * (size - len(head) - len(tail))
    if w1:
        pad = "ok" + pad[2:]
    return (head + pad + tail).encode()


def parse_pgbench(text):
    """Reads the output of 'date +%s%N; pgbench ...; date +%s%N'.

    Returns {"tps", "latency_ms", "transactions", "failed", "start_ns", "end_ns"}.
    The time stamps are the Unix time in ns of the VM clock before and after pgbench.
    """
    lines = [line.strip() for line in text.splitlines() if line.strip()]
    stamps = [int(line) for line in lines if re.fullmatch(r"\d{16,}", line)]
    tps = re.search(r"^tps = ([0-9.]+) \(without initial connection time\)", text, re.M)
    if not tps or len(stamps) < 2:
        raise CeilingError("cannot read the pgbench output",
                           "it has no tps line or no time stamps. Last line: " + (lines[-1] if lines else "none"),
                           f"run pgbench by hand in {fw.PG} and read the message")
    latency = re.search(r"^latency average = ([0-9.]+) ms", text, re.M)
    done = re.search(r"^number of transactions actually processed: (\d+)", text, re.M)
    failed = re.search(r"^number of failed transactions: (\d+)", text, re.M)
    return {"tps": float(tps.group(1)), "latency_ms": float(latency.group(1)) if latency else None,
            "transactions": int(done.group(1)) if done else None,
            "failed": int(failed.group(1)) if failed else 0,
            "start_ns": stamps[0], "end_ns": stamps[-1]}


def window_cores(samples, ids, start_ns, end_ns):
    """The CPU use in cores of each container inside the window. `ids` maps a role to a container id.

    It returns {} when the window has fewer than 2 monitor samples.
    """
    inner = sorted(fw.inner_samples(samples, start_ns, end_ns), key=lambda s: s["t_ns"])
    if len(inner) < 2:
        return {}
    out = {}
    for role, cid in ids.items():
        if all(cid in s["cg"] for s in (inner[0], inner[-1])):
            out[role] = round(fw.cgroup_cores(inner[0], inner[-1], cid), 3)
    return out


def summarize_window(res):
    """The fields of a load generator result that the ceiling file keeps."""
    keep = ("rps", "requests", "errors", "duration_s", "warmup_s", "gomaxprocs", "mode", "target_rate",
            "achieved_rate", "samples", "max_in_flight", "overload", "overload_reason", "window_failed",
            "window_failure", "bytes_received", "start_ns", "end_ns", "status", "framing", "first_error")
    out = {k: res[k] for k in keep if k in res}
    for key in ("latency_ms", "service_ms", "dispatch_lag_ms"):
        if isinstance(res.get(key), dict):
            out[key] = {p: res[key].get(p) for p in ("p50", "p99", "max") if p in res[key]}
    conns = res.get("connections") or {}
    out["connections"] = {k: conns.get(k) for k in ("dials", "redials", "server_closed", "peak_open")}
    if res.get("requests"):
        out["bytes_per_request"] = round(res.get("bytes_received", 0) / res["requests"], 1)
    return out


def build_ceilings(commit, measured_at, peers, pgbench, preliminary, extra=None):
    """Builds the ceiling file.

    `peers` is {cores: {workload: {peer: case}}}. A case has "median_rps", "open_max", and
    "open_max_loose" (the last is optional).
    `pgbench` is {cores: {"tps": the median tps, ...}}. The key of a core count is an int here.
    """
    data = {"schema": SCHEMA, "commit": commit, "measured_at": measured_at, "W1": {}, "W2": {},
            "loadgen_open_max": 0.0, "preliminary": bool(preliminary)}
    loadgen, opens, loose = {}, [], []
    for cores in sorted(peers):
        loadgen[str(cores)] = {}
        for workload in sorted(peers[cores]):
            cases = peers[cores][workload]
            ceiling = lower_peer([c.get("median_rps") for c in cases.values()])
            loadgen[str(cores)][workload] = {"ceiling": ceiling, "peers": cases}
            opens += [c["open_max"] for c in cases.values() if c.get("open_max") is not None]
            loose += [c["open_max_loose"] for c in cases.values() if c.get("open_max_loose") is not None]
            if workload == "W1" and ceiling is not None:
                data["W1"][str(cores)] = round(ceiling, 1)
            if workload == "W2":
                tps = (pgbench.get(cores) or {}).get("tps")
                final = w2_ceiling(ceiling, tps)
                loadgen[str(cores)][workload]["limit"] = (
                    None if final is None else "pgbench" if tps is not None and final == tps else "loadgen")
                if final is not None:
                    data["W2"][str(cores)] = round(final, 1)
    # The value is the highest rate with a dispatch lag p99 under 1 ms. A loaded machine can give
    # none. A preliminary file then holds the highest rate under the loose limit (5 ms), and the
    # detail names the basis. A final file never uses the loose value.
    basis = "strict" if opens else "loose" if loose and preliminary else "none"
    data["loadgen_open_max"] = float(max(opens)) if opens else float(max(loose)) if basis == "loose" else 0.0
    data["detail"] = {
        "loadgen": loadgen,
        "pgbench": {str(c): v for c, v in sorted(pgbench.items())},
        "body_bytes": {"W1": len(make_body(16, w1=True)), "W2": W2_BYTES},
        "open_max_basis": basis,
        "open_max_loose": float(max(loose)) if loose else None,
        **(extra or {}),
    }
    return data


def validate_file(data):
    """Checks the form of a ceiling file. Returns a list of problems (empty when the file is good)."""
    problems = []
    if not isinstance(data, dict):
        return ["the file is not a JSON object"]
    if data.get("schema") != SCHEMA:
        problems.append(f"schema is {data.get('schema')!r}, want {SCHEMA!r}")
    for key in ("commit", "measured_at"):
        if not isinstance(data.get(key), str) or not data.get(key):
            problems.append(f"{key} is missing")
    for workload in WORKLOADS:
        table = data.get(workload)
        if not isinstance(table, dict) or not table:
            problems.append(f"{workload} has no core count")
            continue
        for cores, value in table.items():
            if cores not in ("1", "2"):
                problems.append(f"{workload} has the key {cores!r}, want '1' or '2'")
            if not isinstance(value, (int, float)) or isinstance(value, bool) or value <= 0:
                problems.append(f"{workload}[{cores}] is {value!r}, want a number above 0")
    if not isinstance(data.get("loadgen_open_max"), (int, float)) or data["loadgen_open_max"] < 0:
        problems.append("loadgen_open_max is missing")
    detail = data.get("detail")
    if not isinstance(detail, dict):
        problems.append("detail is missing")
    else:
        for key in ("loadgen", "pgbench", "body_bytes"):
            if key not in detail:
                problems.append(f"detail.{key} is missing")
    return problems


# --- parameters ------------------------------------------------------------------------------


@dataclasses.dataclass
class Params:
    repeats: int = 3
    duration: int = 20  # seconds of a saturation window
    warmup: int = 3
    open_duration: int = 8
    open_warmup: int = 2
    lag_limit_ms: float = LAG_LIMIT_MS
    lag_loose_ms: float = LAG_LOOSE_MS
    connections: int = 64
    pg_clients: int = 40
    pg_seconds: int = 20
    pg_repeats: int = 3
    pg_warmup: int = 5
    pause: float = 2.0  # seconds between two windows

    @classmethod
    def quick(cls):
        """One repeat of 5 s. For tests of the program, not for a result."""
        return cls(repeats=1, duration=5, warmup=1, open_duration=3, open_warmup=1, pg_seconds=5,
                   pg_repeats=1, pg_warmup=2, pause=0.5)


# --- the measure -----------------------------------------------------------------------------


def sha256_of(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


class Measure:
    """Runs the measures on a topology. `topo` is an fwlib.Topology. A test passes a fake."""

    def __init__(self, topo, params, allow=(), relaxed=False, verify=True, log=print, sleep=time.sleep,
                 nginx_ref=NGINX_REF, gate=None, allow_prefix=(), smoke=False):
        self.topo, self.p, self.allow, self.relaxed = topo, params, list(allow), relaxed
        self.smoke = smoke
        self.allow_prefix = list(allow_prefix)  # development runs: other lanes start containers at any time
        self.verify, self.log, self.sleep, self.nginx_ref = verify, log, sleep, nginx_ref
        self.gate = gate  # a function that waits for a quiet host, or None
        self.docker = topo.docker
        self.host = topo.host
        self.work = Path(topo.work) / "ceilings"
        self.ids = {}
        self.layout_ready = False
        self.pg_cpus = []
        self.images = {}
        self.sessions = {}
        # Names of the containers that this run created. Only these are removed (never a general down).
        self.owned = []

    # images

    def build_static(self):
        """Builds the Go peer as a static Linux binary of the engine architecture and puts it in a FROM scratch image."""
        ctx = self.work / "ctx-static"
        ctx.mkdir(parents=True, exist_ok=True)
        binary = ctx / "static"
        env = {"CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": self.topo.platform.goarch, "GOTOOLCHAIN": "local",
               "GOFLAGS": "-mod=readonly"}
        self.host("go", "build", "-trimpath", "-ldflags", "-s -w", "-o", str(binary),
                  "./scripts/perf/fw/ceilings/static", env=env, cwd=self.topo.repo, timeout=600)
        check = fw.binary_check(binary, "static", self.topo.platform)
        if check.status != "ok":
            raise CeilingError("the static server binary is wrong", check.detail, check.hint)
        digest = sha256_of(binary)
        tag = f"fwbench-ceil-static:{digest[:12]}"
        if self.docker("image", "inspect", tag, check=False).returncode != 0:
            self.docker("build", "-q", "--label", "fwbench.ceilings=static", "-t", tag, "-f", "-", str(ctx),
                        input='FROM scratch\nCOPY static /static\nENTRYPOINT ["/static"]\n', timeout=600)
        self.images["go"] = {"image": tag, "binary": str(binary), "binary_sha256": digest,
                             "go_version": self.host("go", "version", check=False).stdout.strip()}
        return self.images["go"]

    def ensure_nginx_base(self):
        """Makes sure that the pinned Nginx image is in the local store. It pulls once if it is not."""
        name, _, digest = self.nginx_ref.partition("@")
        by_digest = name.split(":")[0] + "@" + digest
        pulled = False
        found = self.docker("image", "inspect", by_digest, "--format", "{{.Os}}/{{.Architecture}}", check=False)
        if found.returncode != 0:
            self.log(f"the image {self.nginx_ref} is not in the local store. Pull it once.")
            self.docker("pull", "--platform", self.topo.platform.oci, self.nginx_ref, timeout=900)
            pulled = True
            found = self.docker("image", "inspect", by_digest, "--format", "{{.Os}}/{{.Architecture}}")
        if found.stdout.strip() != self.topo.platform.oci:
            raise CeilingError(f"the Nginx image is not {self.topo.platform.oci}", found.stdout.strip(),
                               "remove it with 'docker rmi' and run the program again")
        return {"ref": self.nginx_ref, "digest": digest, "pulled_by_this_run": pulled}

    def build_nginx(self):
        """Builds the Nginx peer: the pinned image, nginx.conf, and the two body files."""
        base = self.ensure_nginx_base()
        ctx = self.work / "ctx-nginx"
        ctx.mkdir(parents=True, exist_ok=True)
        conf = (HERE / "nginx.conf").read_text()
        (ctx / "nginx.conf").write_text(conf)
        (ctx / "w1").write_bytes(make_body(16, w1=True))
        (ctx / "w2").write_bytes(make_body(W2_BYTES))
        key = hashlib.sha256(conf.encode() + base["digest"].encode()).hexdigest()[:12]
        tag = f"fwbench-ceil-nginx:{key}"
        if self.docker("image", "inspect", tag, check=False).returncode != 0:
            dockerfile = (f"FROM {self.nginx_ref}\nCOPY nginx.conf /etc/nginx/nginx.conf\n"
                          "COPY w1 w2 /srv/\nENTRYPOINT [\"nginx\"]\n")
            self.docker("build", "-q", "--label", "fwbench.ceilings=nginx", "-t", tag, "-f", "-", str(ctx),
                        input=dockerfile, timeout=600)
        version = self.docker("run", "--rm", "--pull=never", "--entrypoint", "nginx", tag, "-v", check=False)
        self.images["nginx"] = {"image": tag, "base": base,
                                "version": (version.stdout + version.stderr).strip()}
        return self.images["nginx"]

    # the topology

    def peer_spec(self, peer, cores):
        """The app image, command, environment, and binary of a peer."""
        if peer == "go":
            return {"image": self.images["go"]["image"], "cmd": [],
                    "env": [f"GOMAXPROCS={cores}"], "binary": self.images["go"]["binary"]}
        return {"image": self.images["nginx"]["image"],
                "cmd": ["-g", f"worker_processes {cores}; daemon off;"], "env": [], "binary": None}

    def start(self, cores, peer):
        """Starts the topology with the peer in the app slot. It calibrates once and reuses the layout.

        The busy check runs first. A refusal removes nothing. Later starts remove only the containers
        that this run created.
        """
        allow = list(self.allow)
        for name in self.topo.running() if self.allow_prefix else []:
            if name not in allow and any(name.startswith(p) for p in self.allow_prefix):
                allow.append(name)
        if self.owned:
            self.release()
        else:
            self.topo.refuse_if_busy(allow)
        spec = self.peer_spec(peer, cores)
        session = self.topo.up(cores, allow=allow, app_image=spec["image"], app_env=spec["env"],
                               app_cmd=spec["cmd"], app_binary=spec["binary"], relaxed=self.relaxed,
                               reuse_layout=self.layout_ready, smoke=self.smoke)
        # up() returned, so it created the containers. up() removes them itself when it fails.
        self.owned = sorted(self.topo.bench_containers())
        self.layout_ready = True
        self.pg_cpus = list(session.get("pg_cpus") or [])
        self.sessions[f"T{cores}-{peer}"] = {k: session.get(k) for k in (
            "cores", "app_cpus", "pg_cpus", "lg_cpus", "system_cpus", "allowed_containers", "relaxed",
            "postgres_image", "app_image", "pg_settings")}
        self.ids = {"app": self.topo.container_id(fw.APP), "lg": self.topo.container_id(fw.LG),
                    "pg": self.topo.container_id(fw.PG)}
        self.wait_ready(f"{APP_URL}/w1")
        proof = self.check_workers(peer, cores)
        self.sessions[f"T{cores}-{peer}"]["worker_check"] = proof
        if self.verify:
            ok, lines = self.topo.verify()
            self.sessions[f"T{cores}-{peer}"]["verify"] = lines
            self.sessions[f"T{cores}-{peer}"]["verify_ok"] = ok
            failed = "; ".join(x for x in lines if x.startswith("[fail"))
            if not ok and self.relaxed:
                # A relaxed run is a development measurement. The file keeps the failure and says preliminary.
                self.log(f"warning: the CPU limit check failed in a relaxed run: {failed}")
            elif not ok:
                raise CeilingError("the CPU limit check failed", failed,
                                   "read the failed lines, run 'topology.py down', and start again")

    def check_workers(self, peer, cores):
        """Proves that the peer runs the right number of threads or workers."""
        if peer == "go":
            logs = self.docker("logs", fw.APP, check=False)
            match = re.search(r"gomaxprocs=(\d+)", logs.stdout + logs.stderr)
            seen = int(match.group(1)) if match else None
            what = f"GOMAXPROCS {seen}"
        else:
            ps = self.docker("exec", fw.APP, "sh", "-c", "ps | grep -c '[n]ginx: worker'", check=False)
            seen = int(ps.stdout.strip() or 0) if ps.stdout.strip().isdigit() else None
            what = f"nginx workers {seen}"
        if seen != cores:
            raise CeilingError(f"the peer {peer} has the wrong thread count at T{cores}",
                               f"{what}, want {cores}", f"read 'docker logs {fw.APP}' and run the program again")
        return what

    def wait_ready(self, url, tries=30):
        for _ in range(tries):
            try:
                res = self.lg(["-url", url, "-c", "1", "-n", "20"])
            except fw.HarnessError:
                res = None
            if res and res.get("errors") == 0 and res.get("requests", 0) > 0:
                return
            self.sleep(1)
        raise CeilingError("the peer does not answer", f"{url} gave no good answer in {tries} tries",
                           f"read 'docker logs {fw.APP}'")

    # the load generator

    def lg(self, args, timeout=600):
        """Runs the load generator in its container. Returns the JSON result, also for exit code 1."""
        out = self.docker("exec", fw.LG, f"{fw.BIN_MOUNT}/loadgen", *args, check=False, timeout=timeout)
        try:
            return json.loads(out.stdout)
        except json.JSONDecodeError:
            tail = (out.stderr or "").strip().splitlines()[-1:] or ["no message"]
            raise CeilingError("the load generator gave no result", f"exit {out.returncode}: {tail[0]}",
                               "check that the topology is up and read the message") from None

    def window(self, path, extra, span):
        """Runs one window and adds the CPU use of the app, the load generator, and PostgreSQL."""
        res = self.lg(["-url", APP_URL + path, *extra], timeout=int(span) + 120)
        out = summarize_window(res)
        samples = self.topo.monitor_samples(tail=int(span) + 40)
        out["cpu_cores"] = window_cores(samples, self.ids, res.get("start_ns", 0), res.get("end_ns", 0))
        self.sleep(self.p.pause)
        return out

    def saturation(self, workload):
        """Closed loop windows. The median of the repeats is the saturation of this peer."""
        windows = []
        for index in range(self.p.repeats):
            if self.gate:
                self.gate()
            span = self.p.duration + self.p.warmup
            w = self.window(WORKLOADS[workload], ["-c", str(self.p.connections), "-d", f"{self.p.duration}s",
                                                  "-warmup", f"{self.p.warmup}s"], span)
            w["repeat"] = index + 1
            windows.append(w)
            self.log(f"  {workload} saturation repeat {index + 1}: {w['rps']:.0f} req/s, errors {w['errors']}, "
                     f"app {w['cpu_cores'].get('app', 0):.2f} cores, load generator {w['cpu_cores'].get('lg', 0):.2f}")
        good = [w for w in windows if w["errors"] == 0 and not w.get("window_failed")]
        if not good:
            raise CeilingError(f"every {workload} saturation window failed",
                               "; ".join(str(w.get("window_failure") or w.get("first_error")) for w in windows),
                               "read the messages, check the peer, and run the program again")
        return {"repeats": windows, "median_rps": median([w["rps"] for w in good]),
                "bad_repeats": len(windows) - len(good)}

    def open_loop(self, workload, saturation):
        """The sweep of open-loop steps.

        `open_max` is the highest rate with a dispatch lag p99 under the limit of the contract
        (1 ms), with every lower step under it too. The sweep goes on until a step also fails the
        loose limit (5 ms) or fails for a hard reason. `open_max_loose` is the same value for the
        loose limit. It shows the rate where the jitter grows on a machine that is not quiet.
        """
        steps = []
        for rate in open_loop_rates(saturation):
            if self.gate:
                self.gate()
            span = self.p.open_duration + self.p.open_warmup
            w = self.window(WORKLOADS[workload], ["-rate", str(rate), "-d", f"{self.p.open_duration}s",
                                                  "-warmup", f"{self.p.open_warmup}s",
                                                  "-pool-start", "64", "-pool-max", "512"], span)
            ok, reason = step_passes(w, self.p.lag_limit_ms)
            ok_loose, _ = step_passes(w, self.p.lag_loose_ms)
            steps.append({"rate": rate, "ok": ok, "ok_loose": ok_loose, "reason": reason, **w})
            lag = (w.get("dispatch_lag_ms") or {}).get("p99")
            self.log(f"  {workload} open loop {rate} req/s: {'ok' if ok else 'high jitter' if ok_loose else 'stop'}"
                     + (f", lag p99 {lag:.3f} ms" if lag is not None else "") + (f" ({reason})" if reason else ""))
            if not ok_loose:
                break
        best = highest_open_rate(steps)
        return {"steps": steps, "open_max": best, "open_max_loose": highest_open_rate(steps, "ok_loose"),
                "server_limited": bool(steps) and all(s["ok"] for s in steps) and len(steps) == STEP_COUNT}

    def measure_peer(self, cores, peer):
        """Measures W1 and W2 of one peer at one core count. Returns {workload: case}."""
        self.log(f"T{cores}, peer {peer}")
        self.start(cores, peer)
        cases = {}
        for workload in WORKLOADS:
            sat = self.saturation(workload)
            case = {"median_rps": sat["median_rps"], "saturation": sat["repeats"], "bad_repeats": sat["bad_repeats"]}
            body = [w["bytes_per_request"] for w in sat["repeats"] if "bytes_per_request" in w]
            case["bytes_per_request"] = median(body) if body else None
            case.update({k: v for k, v in self.open_loop(workload, sat["median_rps"]).items()})
            cases[workload] = case
        return cases

    # pgbench

    def prepare_database(self):
        """Makes the database with the notes of fw/dataset and one session for each user."""
        psql = ["exec", "-i", fw.PG, "psql", "-h", "127.0.0.1", "-U", "postgres", "-X", "-q",
                "-v", "ON_ERROR_STOP=1"]
        self.docker(*psql, "-d", "postgres", "-c", f'DROP DATABASE IF EXISTS "{DB_NAME}"')
        self.docker(*psql, "-d", "postgres", "-c", f'CREATE DATABASE "{DB_NAME}"')
        dataset = HERE.parent / "dataset"
        self.docker(*psql, "-d", DB_NAME, "-f", "-", input=(dataset / "schema.sql").read_text())
        ids = ",".join(str(i) for i in range(1, USERS + 1))
        variables = {"tbl": "notes", "c_user": "user_id", "c_title": "title", "c_body": "body",
                     "c_created": "created_at", "c_updated": "updated_at", "ids": ids,
                     "per_user": str(NOTES_PER_USER)}
        flags = [x for k, v in variables.items() for x in ("-v", f"{k}={v}")]
        self.docker(*psql, *flags, "-d", DB_NAME, "-f", "-", input=(dataset / "seed.sql").read_text())
        sessions = ("CREATE TABLE ceil_sessions (token text PRIMARY KEY, user_id bigint NOT NULL, "
                    "expires_at timestamptz NOT NULL);"
                    f"INSERT INTO ceil_sessions SELECT md5(g::text), g, timestamptz '2099-01-01 00:00:00+00' "
                    f"FROM generate_series(1, {USERS}) AS g; ANALYZE;")
        self.docker(*psql, "-d", DB_NAME, "-c", sessions)
        count = self.docker(*psql, "-d", DB_NAME, "-At", "-c", "SELECT count(*) FROM notes").stdout.strip()
        if count != str(USERS * NOTES_PER_USER):
            raise CeilingError("the notes table has the wrong row count", f"{count} rows, want {USERS * NOTES_PER_USER}",
                               "run the program again")
        self.docker("exec", "-i", fw.PG, "tee", "/tmp/ceil_w2.sql", input=(HERE / "pgbench.sql").read_text())

    def pgbench_run(self, seconds):
        script = (f"date +%s%N; pgbench -n -M prepared -c {self.p.pg_clients} -j 2 -T {seconds} "
                  f"-f /tmp/ceil_w2.sql -h 127.0.0.1 -U postgres {DB_NAME}; date +%s%N")
        out = self.docker("exec", fw.PG, "sh", "-c", script, timeout=seconds + 120)
        return parse_pgbench(out.stdout)

    def measure_pgbench(self, cores):
        """Runs pgbench with the two W2 queries inside the PostgreSQL container."""
        self.log(f"T{cores}, pgbench with {self.p.pg_clients} clients")
        self.prepare_database()
        self.pgbench_run(self.p.pg_warmup)  # warm-up: the cache and the plans
        self.sleep(self.p.pause)
        runs = []
        for index in range(self.p.pg_repeats):
            if self.gate:
                self.gate()
            r = self.pgbench_run(self.p.pg_seconds)
            if r["failed"]:
                raise CeilingError("pgbench has failed transactions", f"{r['failed']} failed transactions",
                                   "read the PostgreSQL log and run the program again")
            samples = self.topo.monitor_samples(tail=self.p.pg_seconds + 40)
            r["cpu_cores"] = window_cores(samples, self.ids, r["start_ns"], r["end_ns"])
            r["repeat"] = index + 1
            runs.append(r)
            self.log(f"  pgbench repeat {index + 1}: {r['tps']:.0f} tps, PostgreSQL "
                     f"{r['cpu_cores'].get('pg', 0):.2f} cores")
            self.sleep(self.p.pause)
        return {"tps": median([r["tps"] for r in runs]), "runs": runs, "clients": self.p.pg_clients,
                "protocol": "prepared", "pg_vcpus": len(self.pg_cpus),
                "pg_cpu_cores": median([r["cpu_cores"]["pg"] for r in runs if "pg" in r["cpu_cores"]] or [0.0]),
                "script": "pgbench.sql", "database": DB_NAME,
                "note": "pgbench runs inside the PostgreSQL container, so the client uses the same vCPUs"}

    def release(self):
        """Removes the containers that this run created, and the network when no other container uses it.

        It never removes a container of another session. It does nothing when this run created none.
        """
        if not self.owned:
            return
        names, self.owned = self.owned, []
        present = set(self.topo.bench_containers())
        mine = [n for n in names if n in present]
        if mine:
            self.docker("rm", "-f", *mine, check=False)
        left = [n for n in self.topo.bench_containers()]
        if not left and fw.NET in self.docker("network", "ls", "--format", "{{.Name}}", check=False).stdout.split():
            self.docker("network", "rm", fw.NET, check=False)
        self.log(f"removed {len(mine)} containers of this run" + (f" ({', '.join(mine)})" if mine else ""))

    # the whole run

    def run(self, cores_list=(1, 2), peers=("go", "nginx")):
        """Measures all cases. Returns (peer cases, pgbench results). The topology is removed at the end."""
        if "go" in peers:
            self.build_static()
        if "nginx" in peers:
            self.build_nginx()
        results, pgbench = {}, {}
        try:
            for cores in cores_list:
                results[cores] = {w: {} for w in WORKLOADS}
                for position, peer in enumerate(peers):
                    cases = self.measure_peer(cores, peer)
                    for workload, case in cases.items():
                        results[cores][workload][peer] = case
                    if position == 0:
                        pgbench[cores] = self.measure_pgbench(cores)
        finally:
            self.release()
        return results, pgbench


# --- the command line ------------------------------------------------------------------------


def git_commit(host, repo):
    sha = host("git", "rev-parse", "HEAD", cwd=repo, check=False).stdout.strip()
    if not sha:
        return "unknown"
    dirty = host("git", "status", "--porcelain", cwd=repo, check=False).stdout.strip()
    return sha + ("-dirty" if dirty else "")


def build_parser():
    parser = argparse.ArgumentParser(prog="ceilings.py", description=__doc__,
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--out", required=True, help="the ceiling file to write (JSON)")
    parser.add_argument("--work", help="work directory of the harness (default: fwbench in the temporary directory)")
    parser.add_argument("--allow-container", action="append", default=[], metavar="NAME",
                        help="a running container that does not share the measured vCPUs (repeatable). "
                             "The result is preliminary")
    parser.add_argument("--allow-prefix", action="append", default=[], metavar="PREFIX",
                        help="allow every running container whose name starts with PREFIX, checked at each start "
                             "(for a development run on a shared machine). The result is preliminary")
    parser.add_argument("--relaxed", action="store_true",
                        help="a failed host state check is a warning. The result is preliminary")
    parser.add_argument("--smoke", action="store_true",
                        help="a test run on a host with 4 or more vCPUs (Linux). Implies --relaxed. "
                             "The result is preliminary and is not a headline run")
    parser.add_argument("--quick", action="store_true",
                        help="1 repeat of 5 s, for a test of the program. The result is preliminary")
    parser.add_argument("--cores", default="1,2", help="the core counts to measure (default 1,2)")
    parser.add_argument("--peers", default="go,nginx", help="the peers to measure (default go,nginx)")
    parser.add_argument("--repeats", type=int, help="saturation repeats (default 3)")
    parser.add_argument("--duration", type=int, help="seconds of a saturation window (default 20)")
    parser.add_argument("--lag-limit-ms", type=float, help="dispatch lag p99 limit of a step (default 1.0)")
    parser.add_argument("--no-verify", action="store_true", help="skip the CPU limit check of the topology")
    parser.add_argument("--gate", action="store_true", help="wait for a quiet host before each window")
    parser.add_argument("--vm-process", default=fw.DEFAULT_VM_PROCESS,
                        help="regular expression of the top command name of the Docker VM (macOS only: Linux ignores it)")
    return parser


def parse_list(text, allowed, what):
    items = [x.strip() for x in text.split(",") if x.strip()]
    bad = [x for x in items if x not in allowed]
    if bad or not items:
        raise CeilingError(f"the value of --{what} is wrong", f"{text!r} has {bad or 'no item'}",
                           f"use a comma list of {', '.join(allowed)}")
    return items


class Stopped(KeyboardInterrupt):
    """A SIGTERM or SIGHUP. It takes the path of the interrupt, so the cleanup is the same."""

    def __init__(self, name):
        super().__init__(name)
        self.name = name


class WorkLock:
    """The lock of the work directory. It is the file that fwbench.py locks, so the two programs never overlap.

    It also turns SIGTERM and SIGHUP into an exception, so the cleanup runs.
    """

    SIGNALS = tuple(getattr(signal, n) for n in ("SIGTERM", "SIGHUP") if hasattr(signal, n))

    def __init__(self, work):
        self.path = Path(work) / "runner.lock"
        self.fd = None
        self.old = {}

    def __enter__(self):
        self.path.parent.mkdir(parents=True, exist_ok=True)
        fd = os.open(self.path, os.O_RDWR | os.O_CREAT, 0o644)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError:
            os.close(fd)
            raise fw.HarnessError("another fwbench program holds the lock",
                                  f"{self.path} is locked by a running fwbench.py or ceilings.py process",
                                  "wait for the other program to end, or use another --work directory") from None
        os.ftruncate(fd, 0)
        os.write(fd, f"{os.getpid()}\n".encode())
        self.fd = fd
        for sig in self.SIGNALS:
            self.old[sig] = signal.signal(sig, self.on_signal)
        return self

    @staticmethod
    def on_signal(signum, _frame):
        raise Stopped(signal.Signals(signum).name)

    def __exit__(self, *exc):
        for sig, handler in self.old.items():
            signal.signal(sig, handler)
        self.old = {}
        if self.fd is not None:
            fcntl.flock(self.fd, fcntl.LOCK_UN)
            os.close(self.fd)
            self.fd = None
        return False


def measure_all(args, topo, host):
    """Runs the measures under the work lock. Returns (the ceiling data, preliminary)."""
    cores_list = [int(c) for c in parse_list(args.cores, ["1", "2"], "cores")]
    peers = parse_list(args.peers, ["go", "nginx"], "peers")
    if args.smoke:
        # The first start calibrates the roles for the largest core count. A smaller count reuses them.
        cores_list = sorted(cores_list, reverse=True)
    params = Params.quick() if args.quick else Params()
    if args.repeats:
        params.repeats = args.repeats
    if args.duration:
        params.duration = args.duration
    if args.lag_limit_ms:
        params.lag_limit_ms = args.lag_limit_ms
    gate = None
    if args.gate:
        sample = fw.host_cpu_sampler(host, topo.os_name, docker=topo.docker, vm_pattern=args.vm_process)
        gate = lambda: fw.load_gate(sample, log=print)  # noqa: E731
    measure = Measure(topo, params, allow=args.allow_container, relaxed=args.relaxed or args.smoke,
                      verify=not args.no_verify, smoke=args.smoke,
                      gate=gate, allow_prefix=args.allow_prefix)
    try:
        results, pgbench = measure.run(cores_list, peers)
    finally:
        measure.release()
    preliminary = bool(args.allow_container or args.allow_prefix or args.relaxed or args.smoke or args.quick or args.no_verify)
    data = build_ceilings(
        git_commit(host, topo.repo),
        datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        results, pgbench, preliminary,
        extra={"images": measure.images, "sessions": measure.sessions,
               "parameters": dataclasses.asdict(params),
               "rules": {"open_loop_step": STEP, "lag_p99_limit_ms": params.lag_limit_ms,
                         "lag_p99_loose_limit_ms": params.lag_loose_ms,
                         "min_achieved": MIN_ACHIEVED, "connections": params.connections},
               "allowed_containers": args.allow_container, "allowed_prefixes": args.allow_prefix,
               "quick": args.quick})
    return data, preliminary


def main(argv=None, docker=None, host=None):
    args = build_parser().parse_args(argv)
    docker = docker or fw.Docker()
    host = host or fw.Cmd()
    topo = fw.Topology(docker, host, work=args.work)
    try:
        with WorkLock(topo.work):
            data, preliminary = measure_all(args, topo, host)
    except fw.HarnessError as err:
        print(f"ceilings.py: {err}", file=sys.stderr)
        return 1
    except KeyboardInterrupt as err:
        what = f"stopped by {err.name}" if isinstance(err, Stopped) else "stopped by the user"
        print(f"ceilings.py: {what}. The program removed only the containers that it created. "
              "Try: run 'docker ps -a' and check that no fwbench container is left", file=sys.stderr)
        return 130
    problems = validate_file(data)
    if problems:
        print("ceilings.py: the result file is not complete: " + "; ".join(problems)
              + "\nTry: run the program again with both peers and both core counts", file=sys.stderr)
    out = Path(args.out)
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(json.dumps(data, indent=1) + "\n")
    print(f"wrote {out}: W1 {data['W1']}, W2 {data['W2']}, open-loop maximum {data['loadgen_open_max']:.0f} req/s"
          + (" (preliminary)" if preliminary else ""))
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main())
