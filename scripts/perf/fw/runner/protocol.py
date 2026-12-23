"""The repeat procedure R and the window procedure W of a session (design sections 4.3 and 4.4).

A Protocol holds the dependencies of one session: docker, the host, the topology, PostgreSQL, the
tools container, the clock, and the result. Every dependency is injected, so the tests run the
whole procedure against fakes.py.
"""

import copy
import json
import os
import subprocess
import time
from pathlib import Path

import lib
from fw.harness import fwlib
from fw.harness.fwlib import APP, DATA_MOUNT, LG, NET, PG, PROBE, HarnessError
from fw.runner import descriptor as dsc
from fw.runner import pgops, result, rules, stats, window
from fw.runner.guard import SessionStopped

RUN_DB = pgops.RUN_DB
WARMUP_CONNECTIONS = 64
SAT_CONNECTIONS = 64
W3_CONNECTIONS = 8
W3_MEMORY = "4g"
IDLE_WAIT_S = 60
MEMORY_LIMIT = "2g"
# About 50 s after the PostgreSQL start, autovacuum analyzes template1 (about 362 KB of WAL and CPU
# work, measured with pg_walinspect). No measured window starts earlier than this after the start.
PG_SETTLE_S = 90
# PostgreSQL 15 and later: an idle backend publishes its pending counters (transactions, WAL) up to
# PGSTAT_IDLE_INTERVAL (10 s) after its last query. W9 waits longer, so the reads after a window see
# the last second of the load (F14).
STATS_SETTLE_S = 11
# The failure of an R1 idle wait that timed out (design section 4.3: a noise failure).
IDLE_FAILURE = {"check": "gate", "class": "noise"}
# The classes that rerun a step of a sustainable sweep in strict mode (main loop ruling).
STEP_RERUN_CLASSES = ("noise", "harness", "window")
# The classes whose rerun is a rerun of the whole repeat. Their budget is the repeat key (F18).
REPEAT_CLASSES = ("memory", "app")


class UnitDeferred(Exception):
    """A unit exhausted its noise or harness budget. The session schedules it later."""

    def __init__(self, key, reason):
        super().__init__(reason)
        self.key, self.reason = key, reason


def spawn(docker, args):
    """Starts a docker command beside the main thread (the probe). Returns a Popen-like object."""
    if hasattr(docker, "spawn"):
        return docker.spawn(args)
    p = subprocess.Popen(list(docker.argv) + [str(a) for a in args], stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                         stdin=subprocess.DEVNULL, text=True, start_new_session=True)
    lib.track(p.pid)
    return p


def finish(proc, timeout):
    """Waits for a spawned process. Returns (rc, stdout, stderr)."""
    try:
        out, err = proc.communicate(timeout=timeout)
    except subprocess.TimeoutExpired:
        proc.kill()
        out, err = proc.communicate()
    finally:
        if getattr(proc, "pid", None):
            lib.untrack(proc.pid)
    return proc.returncode, out or "", err or ""


class Protocol:
    def __init__(self, docker, host, topo, pg, tools, clock, p, layout, res, book, out=print, allow=(),
                 noise_factory=None, ceilings=None, write=None, ncpu=None, vm_re=fwlib.DEFAULT_VM_PROCESS, guard=None,
                 os_name=None, step_rates=None):
        self.docker, self.host, self.topo, self.pg, self.tools = docker, host, topo, pg, tools
        self.clock, self.p, self.layout, self.res, self.book = clock, p, layout, res, book
        self.out = out
        self.allow = list(allow)
        self.noise_factory = noise_factory or fwlib.NoiseSampler
        self.ceilings = ceilings
        self.write = write or (lambda: None)
        self.ncpu = ncpu
        self.os_name = os_name or topo.os_name
        self._sampler = None
        self.vm_re = vm_re
        self.guard = guard
        self.pg_started = None
        self.descs = {}
        self.points = {}  # run only: the selected point of each (framework, cores) pair
        self.stopped = set()  # frameworks that stopped (no more rounds)
        self.expect_ref = None  # the reference expect file in /fwdata, or None
        self.last_load_s = None  # the end of the last warm-up, for stats_settle (F14)
        self.step_rates = tuple(step_rates) if step_rates else None  # sweep --step-rates: fixed rates for the sustain steps
        self.night = 1  # the night of a multi-night session. Each repeat record names it (Amendment B)

    # small helpers

    def event(self, kind, detail):
        self.res["events"].append({"t": lib.now_iso(), "kind": kind, "detail": detail})

    def sample(self):
        if self._sampler is None:
            self._sampler = fwlib.host_cpu_sampler(self.host, self.os_name, docker=self.docker, ncpu=self.ncpu,
                                                   vm_pattern=self.vm_re, sleep=self.clock.sleep)
        return self._sampler()

    def sleep(self, seconds):
        if seconds > 0:
            self.clock.sleep(seconds)

    def inspect(self, name):
        out = self.docker("inspect", name, check=False)
        if out.returncode != 0:
            return None
        try:
            return json.loads(out.stdout)[0]
        except (ValueError, IndexError, KeyError):
            return None

    def cid(self, name):
        info = self.inspect(name)
        return info["Id"] if info else None

    def data(self, fid):
        d = self.topo.datadir / fid
        d.mkdir(parents=True, exist_ok=True)
        return d

    def seed_id(self, d):
        return d["seed_from"] or d["id"]

    def mapping_arg(self, d):
        """The --mapping value inside the tools container."""
        if "/" in d["mapping"] or d["mapping"].endswith(".json"):
            target = self.data(d["id"]) / "mapping.json"
            target.write_text(json.dumps(d["_mapping"], indent=1, sort_keys=True))
            return f"{DATA_MOUNT}/{d['id']}/mapping.json"
        return d["mapping"]

    def url(self, d, path):
        return f"http://{APP}:{d['port']}{path}"

    def app_env(self, d, cores, db=RUN_DB, point=None, extra=None):
        if point is None:
            point = self.points.get((d["id"], cores))
        return dsc.env(d, cores, pgops.url(db), point=point, extra=extra)

    # infrastructure (W2)

    def infrastructure(self):
        try:
            self.docker("info", "--format", "{{.NCPU}}", timeout=30)
            started = self.pg.started_at()
            nets = self.docker("network", "ls", "--format", "{{.Name}}").stdout.split()
        except HarnessError as err:
            raise SessionStopped(f"infrastructure: docker does not answer ({err.what})",
                                 "check Docker Desktop, run 'fwbench.py down', and start the session again") from None
        if started != self.pg_started:
            raise SessionStopped(f"infrastructure: {PG} restarted ({self.pg_started} -> {started})",
                                 f"read 'docker logs {PG}', then start the session again")
        if NET not in nets:
            raise SessionStopped(f"infrastructure: the network {NET} is gone",
                                 "run 'fwbench.py down' and start the session again")

    # the steps of one container start

    def restore(self, d):
        """R1: restores run_db, prewarms, checkpoints, and waits until PostgreSQL is idle."""
        self.tools.must("seed", ["restore", "--admin-url", pgops.ADMIN, "--template", f"bench_seed_{self.seed_id(d)}",
                                 "--target", RUN_DB], f"restore of {RUN_DB} for {d['id']}")
        prewarmed = self.pg.prewarm(RUN_DB, d["prewarm"])
        self.pg.checkpoint()
        pg_id = self.cid(PG)
        t0 = self.clock.time()
        while True:
            samples = self.topo.monitor_samples(tail=10)
            if window.pg_idle(samples, pg_id) and self.pg.active_clients() == 0:
                return {"prewarmed": prewarmed, "idle_wait_s": round(self.clock.time() - t0, 1), "timed_out": False}
            if self.clock.time() - t0 >= IDLE_WAIT_S:
                return {"prewarmed": prewarmed, "idle_wait_s": round(self.clock.time() - t0, 1), "timed_out": True}
            self.sleep(2)

    def checked_restore(self, d, cores, phase):
        """R1 for a container start outside the repeats (the sweep, the start series, W3).

        A timeout is a noise failure. In strict mode it reruns R1 through the RetryBook, and the
        unit defers after the limit. In quick mode the record keeps its mark. The record holds the
        dropped attempts, so the refusals see every timeout.
        """
        key = (d["id"], cores, phase, "restore")
        dropped = []
        while True:
            rec = self.restore(d)
            if not rec["timed_out"]:
                break
            rec["gate"] = {"timed_out": True}
            self.event("idle", f"{d['id']} c{cores} {phase}: PostgreSQL was not idle after {IDLE_WAIT_S} s")
            action = self.book.on_failure(key, IDLE_FAILURE, self.p.strict)
            if action == "rerun_window":
                action = "rerun_repeat"  # R1 precedes the series, not an individual window.
                self.book.entries[key]["action"] = action
            rec["action"] = action
            if action == "defer":
                result.add_dropped(self.res, d["id"], cores, {"phase": phase, "index": "restore",
                    "failure": dict(IDLE_FAILURE), "action": action, "restore": dict(rec, dropped=dropped)})
                raise UnitDeferred(key, f"PostgreSQL was not idle after {self.book.limit} reruns")
            if not action.startswith("rerun"):
                break
            dropped.append(rec)
        rec["dropped"] = dropped
        return rec

    def start(self, d, cpus, env, memory=MEMORY_LIMIT):
        """R3: drops the caches, starts the probe and the app. Returns the container record."""
        self.topo.drop_caches()
        url = self.url(d, d["_mapping"]["healthz_path"])
        probe = spawn(self.docker, ["exec", PROBE, f"{fwlib.BIN_MOUNT}/monitor", "probe", "-url", url,
                                    "-interval", "2ms", "-timeout", "60s"])
        try:
            app_id = self.topo.start_app(cpus, self.image(d), env, d["cmd"], memory=memory)
        except BaseException:
            finish(probe, 5)
            raise
        rc, out, err = finish(probe, 90)
        info = self.inspect(APP) or {}
        state = info.get("State", {})
        started = window.parse_docker_time(state["StartedAt"]) if state.get("StartedAt") else None
        first = None
        if rc == 0:
            try:
                first = int(json.loads(out.strip().splitlines()[-1])["first_200_ns"])
            except (ValueError, KeyError, IndexError):
                first = None
        seen = dict(item.split("=", 1) for item in info.get("Config", {}).get("Env", []) if "=" in item)
        want = {k: v for k, v in env.items() if k in d["workers"][str(len(cpus))]}
        workers_ok = all(seen.get(k) == v for k, v in want.items())
        rec = {"id": app_id, "started_at_ns": started, "first_200_ns": first,
               "start_ms": round((first - started) / 1e6, 3) if first and started else None,
               "probe_error": None if rc == 0 else (err.strip().splitlines() or ["no output"])[-1],
               "workers_ok": workers_ok, "mem_limit_bytes": info.get("HostConfig", {}).get("Memory")}
        if not workers_ok:
            self.event("workers", f"{d['id']}: the env of {APP} does not hold {want}")
        return rec

    def idle_memory(self, app_id, first_200_ns):
        if first_200_ns is None:
            return None
        target = first_200_ns + 3 * 10**9
        now = self.clock.time_ns() if hasattr(self.clock, "time_ns") else time.time_ns()
        if now < target:
            self.sleep((target - now) / 1e9)
        return window.memory_at(self.topo.monitor_samples(tail=10), app_id, first_200_ns + 2 * 10**9)

    def conformance(self, d, cores, phase, index, attempt):
        """R4. Returns (passed, record, the expect path in the data directory, the container path)."""
        tag = f"{phase}-c{cores}-r{index}-a{attempt}"
        dd = self.data(d["id"])
        args = ["--base-url", self.url(d, ""), "--db-url", pgops.MONDB, "--monitor-role", pgops.MONITOR_ROLE,
                "--cookie-file", f"{DATA_MOUNT}/{self.seed_id(d)}/cookies.txt", "--mapping", self.mapping_arg(d),
                "--result", f"{DATA_MOUNT}/{d['id']}/conf-{tag}.json",
                "--expect-file", f"{DATA_MOUNT}/{d['id']}/expect-{tag}.txt"]
        if self.expect_ref and not d["reference"]:
            args += ["--reference-expect", self.expect_ref]
        out = self.tools.run("conformance", args, timeout=900)
        conf = {}
        path = dd / f"conf-{tag}.json"
        if path.exists():
            try:
                conf = json.loads(path.read_text())
            except ValueError:
                conf = {}
        passed = out.returncode == 0 and conf.get("passed") is True
        expect = dd / f"expect-{tag}.txt"
        self.last_conf, self.last_expect = conf, expect
        conf_rec = {"passed": passed, "statements_per_request": conf.get("statements_per_request"),
                    "expect_sha256": lib_sha(expect), "flags": {"writes_each_request": bool(conf.get("writes_each_request"))},
                    "error": conf.get("error") or (None if passed else (out.stderr or out.stdout).strip()[-400:])}
        return passed, conf_rec, conf, f"{DATA_MOUNT}/{d['id']}/expect-{tag}.txt"

    def cooldown(self):
        """R5: latch each recovered vCPU for this cool-down."""
        t0 = self.clock.time()
        self.sleep(self.p.cool_min_s)
        pending = list(self.layout.app + self.layout.pg + self.layout.lg)
        passes = []
        while True:
            now = self.topo.calibrate(0, self.p.calib_window_runs, cpus=pending)
            offenders = fwlib.calibration_offenders(self.layout.ms, now, pending, tolerance=self.p.cool_tol)
            passes.append([[vcpu, percent] for vcpu, percent in offenders])
            pending = [vcpu for vcpu, _ in offenders]
            elapsed = self.clock.time() - t0
            if not pending or elapsed >= self.p.cool_max_s:
                return {"seconds": round(elapsed, 1), "ok": not pending,
                        "passes": len(passes), "offenders": passes}
            self.sleep(5)

    def check_cooldown(self, d, cores, key, rec):
        """Drop a strict timeout immediately. Keep the partial record for diagnosis."""
        if rec["cooldown"]["ok"] or not self.p.strict:
            return
        rec["log_tail"] = self.topo.stop_app()
        failure = {"check": "cooldown", "class": "noise"}
        self.book.on_failure(key, failure, self.p.strict, immediate_defer=True)
        rec.update(failure=failure, action="defer")
        result.add_dropped(self.res, d["id"], cores, rec)
        self.res["retry_book"] = self.book.to_json()
        self.write()
        raise UnitDeferred(key, f"the cool-down did not end in {self.p.cool_max_s} s")

    def warmup(self, d, cookie, expect):
        """R6. Returns {chunks_rps, seconds, status}."""
        chunks = []
        url = self.url(d, d["_mapping"]["list_path"])
        while True:
            state, more = rules.warmup_next(chunks, self.p)
            if state != "more":
                break
            for _ in range(max(1, more)):
                try:
                    _, lg = self.topo.run_loadgen(["-url", url, "-c", str(WARMUP_CONNECTIONS), "-d", f"{self.p.warmup_chunk_s}s",
                                                   "-warmup", "0s", "-cookie-file", cookie, "-expect-file", expect],
                                                  timeout=self.p.warmup_chunk_s + 120)
                    chunks.append(float(lg.get("rps") or 0))
                except HarnessError as err:
                    self.event("warmup", f"{d['id']}: {err.what}")
                    self.topo.restart_lg(self.layout)
                    chunks.append(0.0)
        self.last_load_s = self.clock.time()
        return {"chunks_rps": chunks, "seconds": len(chunks) * self.p.warmup_chunk_s, "status": state}

    def image(self, d):
        return d["_image"]

    def container_state(self):
        info = self.inspect(APP) or {}
        st = info.get("State", {})
        return {"running": st.get("Running") is True, "oom_killed": bool(st.get("OOMKilled")),
                "exit_code": st.get("ExitCode"), "mem_limit_bytes": info.get("HostConfig", {}).get("Memory")}

    # W

    def loadgen_args(self, d, w, cookie, expect):
        wl = w["workload"]
        if wl == "W1":
            args = ["-url", self.url(d, d["_mapping"]["healthz_path"])]
        elif wl == "W2":
            args = ["-url", self.url(d, d["_mapping"]["list_path"]), "-cookie-file", cookie, "-expect-file", expect]
        else:
            m = d["_mapping"]["signin"]
            args = ["-url", self.url(d, m["path"]), "-method", m.get("method", "POST"), "-body-file", w["body_file"]]
        length = w["length_s"]
        if w["mode"] == "open":
            args += ["-rate", str(w["target_rate"]), "-d", f"{fmt_s(length)}s", "-warmup", "0s"]
        else:
            args += ["-c", str(w.get("connections", SAT_CONNECTIONS)), "-d", f"{fmt_s(length)}s", "-warmup", "0s"]
        return args

    def pg_settle(self):
        """Waits until PG_SETTLE_S have passed since the PostgreSQL start. Returns the wait in seconds."""
        try:
            started = window.parse_docker_time(self.pg_started) / 1e9 if self.pg_started else None
        except ValueError:
            started = None
        if started is None:
            return 0.0
        wait = PG_SETTLE_S - (self.clock.time() - started)
        if wait <= 0:
            return 0.0
        self.sleep(wait)
        return round(wait, 1)

    def stats_settle(self):
        """Waits until STATS_SETTLE_S have passed since the last warm-up load. Returns the wait.

        The counters of the warm-up tail must be in the reads before the window (W4), else the
        window gets them (F14). In strict mode the load gate and the burn check take longer, so
        the wait is 0.
        """
        last = self.last_load_s
        if last is None:
            return 0.0
        wait = STATS_SETTLE_S - (self.clock.time() - last)
        self.last_load_s = None
        if wait <= 0:
            return 0.0
        self.sleep(wait)
        return round(wait, 1)

    def window(self, d, cores, cpus, w, app_id, cookie, expect, attempt, conformance_writes):
        """W1 to W13 of one window. Returns the window record of window.build."""
        p = self.p
        gate = {"waited_s": 0.0, "timed_out": False, "foreign": [], "pg_settle_s": self.pg_settle()}
        try:  # W1
            gate["waited_s"] = round(fwlib.load_gate(self.sample, self.clock.monotonic, self.clock.sleep,
                                                     quiet=p.gate_quiet_s, timeout=p.gate_timeout_s,
                                                     os_name=self.os_name), 1)
        except HarnessError:
            gate["timed_out"] = True
        gate["foreign"] = foreign(self.topo.running(), self.allow)
        self.infrastructure()  # W2
        burn = self.topo.burn_check(cpus, p.burn_s)  # W3
        off_b, ms_b = self.topo.window_calibration(self.layout, p.calib_window_runs)
        ids = {"app": app_id, "pg": self.cid(PG), "lg": self.cid(LG)}
        gate["stats_settle_s"] = self.stats_settle()
        before = self.pg.before(RUN_DB, window.parse_pid_stat)  # W4
        noise = self.noise_factory(self.sample).start()  # W5
        if self.guard is not None:
            self.guard.noise = noise
        lg, rc = None, None
        length = w["length_s"]
        try:  # W6
            rc, lg = self.topo.run_loadgen(self.loadgen_args(d, w, cookie, expect), timeout=int(length) + 120)
        except HarnessError as err:
            self.event("harness", f"{d['id']} {w['name']}: {err.what}")
        ticks = self.pg.backend_ticks(window.parse_pid_stat)  # W7
        noise_rec = {"values": [], "error": None}
        try:  # W8
            noise.stop(min_samples=max(1, int(length) // 2))
        except HarnessError as err:
            noise_rec["error"] = str(err)
        noise_rec["values"] = [round(v, 2) for v in noise.values]
        if self.guard is not None:
            self.guard.noise = None
        if lg is None:
            self.topo.restart_lg(self.layout)
        self.sleep(STATS_SETTLE_S)  # W9
        after, runner_xacts = self.pg.after(RUN_DB, pgops.MONITOR_ROLE, d["_mapping"].get("app_role"), ticks)
        samples = self.topo.monitor_samples(tail=int(length) + 40)  # W10
        off_a, ms_a = self.topo.window_calibration(self.layout, p.calib_window_runs)  # W11
        container = self.container_state()  # W12
        if container["mem_limit_bytes"] is None:
            container["mem_limit_bytes"] = fwlib_mem(MEMORY_LIMIT)
        raw = {k: w.get(k) for k in ("name", "workload", "mode", "rate_name", "target_rate", "capped", "length_s")}
        raw.update(cores=cores, attempt=attempt, lg=lg, lg_rc=rc if rc is not None else -1, samples=samples, ids=ids,
                   cpus={"app": list(cpus), "pg": list(self.layout.pg), "lg": list(self.layout.lg)},
                   burn={k: burn.get(k) for k in ("nproc", "cpuset", "cores_used", "non_app_share", "inner")},
                   calib_before={"offenders": off_b, "ms": str_keys(ms_b)},
                   calib_after={"offenders": off_a, "ms": str_keys(ms_a)}, noise=noise_rec, gate=gate,
                   pg_before=before, pg_after=after, pg_runner_xacts=runner_xacts, container=container,
                   conformance_writes=conformance_writes)
        rec = window.build(raw, p, rules.ceiling_for(self.ceilings, w["workload"], cores))  # W13
        return rec

    # R

    def repeat(self, d, cores, phase, index, windows, attempt=0, point=None, record=True):
        """One container start with its windows. Returns "ok", "rerun_repeat", "stop_framework", or "stopped"."""
        fid, p = d["id"], self.p
        key = (fid, cores, phase, index)
        rep = {"phase": phase, "index": index, "attempt": attempt, "night": self.night, "app_cpus": [], "placement": None, "env": {},
               "image": self.image(d), "container": {}, "memory": {}, "conformance": {}, "cooldown": {}, "warmup": {},
               "windows": [], "log_tail": [], "labels": [], "restore": {}}
        if point is not None:
            rep["point"] = point.get("id")
        rep["restore"] = self.restore(d)  # R1
        if rep["restore"]["timed_out"]:  # a noise failure (design section 4.3, F24)
            rep["restore"]["gate"] = {"timed_out": True}
            self.event("idle", f"{fid} c{cores} {phase} r{index}: PostgreSQL was not idle after {IDLE_WAIT_S} s")
            action = self.book.on_failure(key, IDLE_FAILURE, p.strict)
            if action == "rerun_window":
                action = "rerun_repeat"  # R1 precedes every window.
                self.book.entries[key]["action"] = action
            rep["restore"]["action"] = action
            if action == "defer":
                result.add_dropped(self.res, fid, cores, {"phase": phase, "index": index, "attempt": attempt,
                                                          "failure": dict(IDLE_FAILURE), "action": action,
                                                          "restore": rep["restore"]})
                self.res["retry_book"] = self.book.to_json()
                self.write()
                reason = f"{fid} c{cores} {phase} r{index}: PostgreSQL was not idle after {self.book.limit} reruns"
                raise UnitDeferred(key, reason)
            if action == "rerun_repeat":
                result.add_dropped(self.res, fid, cores, {"phase": phase, "index": index, "attempt": attempt,
                                                          "failure": dict(IDLE_FAILURE), "action": action,
                                                          "restore": rep["restore"]})
                self.res["retry_book"] = self.book.to_json()
                self.write()
                self.last_repeat = rep
                return "rerun_repeat"
        cpus = rules.app_cpus(self.layout.app, cores, index)  # R2
        rep["app_cpus"], rep["placement"] = list(cpus), rules.placement_name(self.layout.app, cpus)
        env = self.app_env(d, cores, point=point)
        rep["env"] = env
        try:  # R3
            c = self.start(d, cpus, env)
        except HarnessError as err:
            rep["log_tail"] = self.topo.stop_app()
            return self._app_failure(d, cores, key, rep, f"the app did not start: {err.what}: {err.why}")
        rep["container"] = {k: c[k] for k in ("started_at_ns", "first_200_ns", "start_ms")}
        rep["container"]["workers_ok"] = c["workers_ok"]
        if c["first_200_ns"] is None:
            rep["log_tail"] = self.topo.stop_app()
            return self._app_failure(d, cores, key, rep, f"the app gave no 200 on its health path ({c['probe_error']})")
        idle = self.idle_memory(c["id"], c["first_200_ns"])
        passed, conf_rec, conf, expect = self.conformance(d, cores, phase, index, attempt)  # R4
        rep["conformance"] = conf_rec
        if not passed:
            tail = self.topo.stop_app()
            self.book.on_failure(key, {"check": "conformance", "class": "conformance"}, p.strict)
            result.fail_framework(self.res, fid, "conformance", conf_rec["error"] or "conformance failed", conf, tail)
            self.stopped.add(fid)
            self.event("conformance", f"{fid} c{cores} {phase} r{index}: {conf_rec['error']}")
            self.write()
            return "stop_framework"
        pre = self.res["frameworks"][fid].get("precheck", {})
        if pre.get("expect_sha256") and pre["expect_sha256"] != conf_rec["expect_sha256"]:
            conf_rec["flags"]["expect_changed"] = True
        writes = conf_rec["flags"]["writes_each_request"]
        rep["cooldown"] = (self.cooldown() if windows else
                           {"skipped": True, "ok": True, "seconds": 0, "passes": 0, "offenders": []})
        if not rep["cooldown"]["ok"]:
            rep["labels"].append("cool-down timeout")
        self.check_cooldown(d, cores, key, rep)
        cookie = f"{DATA_MOUNT}/{self.seed_id(d)}/cookies.txt"
        status = "ok"
        if windows:
            rep["warmup"] = self.warmup(d, cookie, expect)  # R6
            warm = window.memory_at(self.topo.monitor_samples(tail=10), c["id"], self.now_ns() - 2 * 10**9)
            status = self._windows(d, cores, cpus, rep, windows, c, cookie, expect, writes, key)  # R7
            sat = next((w["facts"].get("rps") for w in rep["windows"] if w["name"] == "w2_sat" and w["status"] == "kept"), None)
            rep["warmup"]["time_to_steady_s"] = (rules.time_to_steady(rep["warmup"]["chunks_rps"], p.warmup_chunk_s, sat)
                                                 if sat else None)
        else:
            warm = None
        st = self.container_state()  # R8
        rep["container"].update(oom_killed=st["oom_killed"], exit_code=st["exit_code"])
        peaks = [m for m in (idle, warm) if m]
        # The peak covers the idle and warm samples and every kept window of the repeat (F21).
        values = [m["peak"] for m in peaks if m.get("peak") is not None]
        values += [w["facts"]["mem_peak"] for w in rep["windows"]
                   if w.get("status") == "kept" and w.get("facts", {}).get("mem_peak") is not None]
        rep["memory"] = {"idle": pick(idle), "warm": pick(warm), "peak": max(values, default=None),
                         "peak_source": next((m["peak_source"] for m in peaks if m.get("peak_source")), None)}
        rep["log_tail"] = self.topo.stop_app()
        if status == "ok" and record:
            result.add_repeat(self.res, fid, cores, phase, rep)
        elif status == "rerun_repeat":
            result.add_dropped(self.res, fid, cores, {"phase": phase, "index": index, "attempt": attempt,
                                                      "failure": rep.get("failure"), "action": "rerun_repeat",
                                                      "window_record": rep["windows"][-1] if rep["windows"] else None})
        self.res["retry_book"] = self.book.to_json()
        self.write()
        self.last_repeat = rep
        if status == "defer":
            raise UnitDeferred(key, f"{rep['defer_window']}: {rep['failure']['check']} failed "
                               f"after {self.book.limit} reruns ({rep['failure']['class']})")
        return status

    def now_ns(self):
        return self.clock.time_ns() if hasattr(self.clock, "time_ns") else time.time_ns()

    def _app_failure(self, d, cores, key, rep, detail):
        action = self.book.on_failure(key, {"check": "app_alive", "class": "app"}, self.p.strict)
        self.event("app", f"{d['id']} c{cores}: {detail}")
        if action == "rerun_repeat":
            result.add_dropped(self.res, d["id"], cores, {"phase": rep["phase"], "index": rep["index"],
                                                          "attempt": rep["attempt"], "failure": {"check": "app_alive", "class": "app"},
                                                          "action": action})
            self.write()
            return "rerun_repeat"
        result.fail_framework(self.res, d["id"], "app_crashed", detail, None, rep["log_tail"])
        self.stopped.add(d["id"])
        self.write()
        return "stop_framework"

    def _windows(self, d, cores, cpus, rep, windows, c, cookie, expect, writes, key):
        p = self.p
        for i, w in enumerate(windows):
            attempt = 0
            while True:
                rec = self.window(d, cores, cpus, w, c["id"], cookie, expect, attempt, writes)
                # A rerun of the repeat counts on the repeat key, a rerun of the window on the window key.
                cls = (rec["failure"] or {}).get("class")
                book_key = key if cls in REPEAT_CLASSES else key + (w["name"],)
                action = self.book.on_failure(book_key, rec["failure"], p.strict)
                rec["action"] = action
                if action in ("keep",) or action.startswith("keep_with_label:"):
                    if action.startswith("keep_with_label:"):
                        label = action.split(":", 1)[1]
                        rec["labels"] = [x for x in rules.LABELS if x in rec["labels"] or x == label]
                        if label not in rep["labels"]:
                            rep["labels"].append(label)
                    rep["windows"].append(rec)
                    break
                rec["status"] = "dropped"
                self.res["frameworks"][d["id"]]["discarded_windows"] += 1
                attempt_rec = {"phase": rep["phase"], "index": rep["index"], "window": w["name"], "attempt": attempt,
                               "failure": rec["failure"], "action": action, "window_record": rec}
                if action == "rerun_window":
                    result.add_dropped(self.res, d["id"], cores, attempt_rec)
                    if rec["failure"]["class"] == "harness":
                        self.topo.restart_lg(self.layout)
                    attempt += 1
                    self.write()
                    self.sleep(p.pause_s)
                    continue
                if action == "rerun_repeat":
                    rep["windows"].append(rec)
                    rep["failure"] = rec["failure"]
                    return "rerun_repeat"
                if action == "stop_framework":
                    tail = self.topo.stop_app()
                    result.add_dropped(self.res, d["id"], cores, attempt_rec)
                    result.fail_framework(self.res, d["id"], "app_crashed", f"{w['name']}: {rec['failure']}", None, tail)
                    self.stopped.add(d["id"])
                    return "stop_framework"
                result.add_dropped(self.res, d["id"], cores, attempt_rec)
                self.write()
                if action == "defer":
                    rep["failure"] = rec["failure"]
                    rep["defer_window"] = w["name"]
                    return "defer"
                if rec["failure"]["class"] in ("noise", "harness"):
                    rep["failure"] = rec["failure"]
                    rep["defer_window"] = w["name"]
                    return "defer"
                raise SessionStopped(f"{d['id']} c{cores} {w['name']}: {rec['failure']['check']} failed "
                                     f"after {self.book.limit} reruns ({rec['failure']['class']})")
            self.write()
            if not rec["checks"].get("app_alive", True):
                self.event("app", f"{d['id']} c{cores} {w['name']}: the app does not run, so the repeat ends")
                return "ok"
            if i < len(windows) - 1:
                self.sleep(p.pause_s)  # W14
        return "ok"


    # one container start for a series of steps (the sustainable sweep, W3 run b)

    def prepared(self, d, cores, index, memory=MEMORY_LIMIT, point=None, phase="sustain"):
        """R1 to R6 without windows. Returns a dict, or None on a failure (then self.last_prepared)."""
        ready = {"restore": self.checked_restore(d, cores, phase)}
        self.last_prepared = ready
        cpus = rules.app_cpus(self.layout.app, cores, index)
        try:
            c = self.start(d, cpus, self.app_env(d, cores, point=point), memory=memory)
        except HarnessError as err:
            self.topo.stop_app()
            self.event("app", f"{d['id']} c{cores}: the app did not start: {err.what}")
            ready["error"] = f"the app did not start: {err.what}"
            return None
        if c["first_200_ns"] is None:
            self.topo.stop_app()
            self.event("app", f"{d['id']} c{cores}: no 200 on the health path")
            ready["error"] = "no 200 on the health path"
            return None
        passed, conf_rec, _conf, expect = self.conformance(d, cores, "extra", index, 0)
        if not passed:
            self.topo.stop_app()
            self.event("conformance", f"{d['id']} c{cores}: {conf_rec['error']}")
            ready["error"] = f"conformance: {conf_rec['error']}"
            return None
        ready.update(cpus=cpus, container=c, conformance=conf_rec)
        ready["cooldown"] = self.cooldown()
        self.check_cooldown(d, cores, (d["id"], cores, phase, index),
                            dict(ready, phase=phase, index=index))
        cookie = f"{DATA_MOUNT}/{self.seed_id(d)}/cookies.txt"
        ready["warmup"] = self.warmup(d, cookie, expect)
        ready.update(cpus=cpus, container=c, cookie=cookie, expect=expect,
                     writes=conf_rec["flags"]["writes_each_request"])
        return ready

    def sustain(self, d, cores, own_w2, point=None):
        """S13: the steps of rules.sweep_steps in one container start (ADR 0042 14.11).

        The latency rule alone judges a step: p99 under 100 ms, zero errors, and no overload. A
        noise, harness, or window failure goes through the RetryBook with the key of the step. In
        strict mode the step runs again in the same container, and the unit defers after the
        limit. In quick mode the step keeps its mark, and the sweep goes on. Each step holds its
        full window record and its dropped attempts, so the refusals see every gate and noise mark.
        """
        if not own_w2:
            return {"status": "not run (no W2 saturation)", "steps": [], "result": None}
        phase = "sustain" if point is None else f"sweep:{point['id']}"
        rec_out = {"status": "run", "steps": [], "result": None, "point": point and point["id"]}
        self.last_sustain = rec_out
        ready = self.prepared(d, cores, 0, point=point, phase=phase)
        if ready is None:
            rec_out.update(status="failed (container start)", restore=self.last_prepared.get("restore"),
                           reason=self.last_prepared.get("error"))
            return rec_out
        rec_out.update(restore=ready["restore"], cooldown=ready["cooldown"], warmup=ready["warmup"])
        cpus, c = ready["cpus"], ready["container"]
        steps = rec_out["steps"]
        plan = rules.fixed_steps(self.step_rates, own_w2) if self.step_rates else rules.sweep_steps(own_w2, self.p)
        try:
            for i, step in enumerate(plan):
                w = {"name": f"sustain_{rules.step_label(step)}", "workload": "W2", "mode": "open", "rate_name": None,
                     "target_rate": step["rate"], "capped": False, "length_s": self.p.sweep_window_s}
                key = (d["id"], cores, phase, rules.step_label(step))
                dropped, attempt = [], 0
                while True:
                    rec = self.window(d, cores, cpus, w, c["id"], ready["cookie"], ready["expect"], attempt, ready["writes"])
                    failure = rec["failure"]
                    action = "keep"
                    if failure is not None and failure["class"] in STEP_RERUN_CLASSES:
                        action = self.book.on_failure(key, failure, self.p.strict)
                    rec["action"] = action
                    if action.startswith("rerun") or action == "defer":
                        rec["status"] = "dropped"
                        dropped.append(rec)
                        self.res["retry_book"] = self.book.to_json()
                        if action == "defer":
                            steps.append(step_record(step, rec, False, dropped))
                            result.add_dropped(self.res, d["id"], cores, {"phase": phase, "index": "sweep",
                                "failure": failure, "action": action, "steps": steps})
                            raise UnitDeferred(key, f"{w['name']}: {failure['check']} failed after {self.book.limit} reruns")
                        if failure["class"] == "harness":
                            self.topo.restart_lg(self.layout)
                        attempt += 1
                        self.write()
                        self.sleep(self.p.pause_s)
                        continue
                    if action.startswith("keep_with_label:"):
                        label = action.split(":", 1)[1]
                        rec["labels"] = [x for x in rules.LABELS if x in rec["labels"] or x == label]
                    break
                passed = rules.step_passes(rec.get("lg"))
                steps.append(step_record(step, rec, passed, dropped))
                self.write()
                if not passed:
                    break
                if i < len(plan) - 1:
                    self.sleep(self.p.pause_s)
        finally:
            rec_out["result"] = rules.sustainable(steps)
            self.topo.stop_app()
        self.res["retry_book"] = self.book.to_json()
        return rec_out

    def starts(self, d, cores):
        """S14: a load gate, 1 warm-up start, and the samples of the start time. Returns the record."""
        rec = {"restore": self.checked_restore(d, cores, "starts")}
        key = (d["id"], cores, "starts", "gate")
        while True:
            gate = {"waited_s": 0.0, "timed_out": False, "foreign": []}
            try:  # design S14: the series starts after a load gate (F17)
                gate["waited_s"] = round(fwlib.load_gate(self.sample, self.clock.monotonic, self.clock.sleep,
                                                       quiet=self.p.gate_quiet_s, timeout=self.p.gate_timeout_s,
                                                       os_name=self.os_name), 1)
                break
            except HarnessError:
                gate["timed_out"] = True
                self.event("gate", f"{d['id']} c{cores}: the load gate before the start series timed out")
            action = self.book.on_failure(key, IDLE_FAILURE, self.p.strict)
            if action == "keep":
                break
            result.add_dropped(self.res, d["id"], cores, {"phase": "starts", "index": "series",
                "failure": dict(IDLE_FAILURE), "action": action, "gate": gate})
            if action == "defer":
                raise UnitDeferred(key, "the load gate before the start series timed out")
            self.sleep(self.p.pause_s)
        gate["foreign"] = foreign(self.topo.running(), self.allow)
        rec["gate"] = gate
        cpus = rules.app_cpus(self.layout.app, cores, 0)
        times = []
        for _ in range(self.p.start_warmups + self.p.start_samples):
            try:
                c = self.start(d, cpus, self.app_env(d, cores))
            except HarnessError as err:
                self.event("starts", f"{d['id']} c{cores}: {err.what}")
                c = {"start_ms": None}
            self.topo.stop_app()
            times.append(c["start_ms"])
        warm = times[:self.p.start_warmups]
        rec["samples_ms"] = [t for t in times[self.p.start_warmups:] if t is not None]
        rec["warmup_ms"] = warm[0] if warm else None
        return rec

    def w3(self, d, cores):
        """S15: W3 run (a) and run (b) of ADR 0042 section 9.3, with 4 GiB of memory.

        Run (a) runs one time, in the first container start. Run (b) has p.repeats repeats (ADR
        14.13: 5 in strict mode). Each repeat is a new container start after a restore of run_db
        (ADR 15.2), because each sign-in adds a session row (ADR 9.3.11). The caller restores run_db
        afterward.
        """
        from fw.dataset import mapping as mp

        m = d["_mapping"]
        body = mp.render_body(m["signin"]["body"], {"email": mp.email(m, 1), "password": m["password"]})
        path = self.data(d["id"]) / "w3-body.json"
        path.write_text(json.dumps(body, separators=(",", ":")))
        body_file = f"{DATA_MOUNT}/{d['id']}/w3-body.json"
        cpus = rules.app_cpus(self.layout.app, cores, 0)
        # W3 measures the sign-in, so the sign-in rate limit must be off as in the seed: the W3
        # container also gets the seed_env of the mapping. Else the load gets 429 answers.
        seed_env = {k: str(v) for k, v in (m.get("seed_env") or {}).items()}
        url = self.url(d, m["signin"]["path"])
        ok_status = [str(x) for x in m["signin"].get("ok_status", [200])]
        out = {"status": "run", "app_cpus": cpus, "memory": W3_MEMORY, "seed_env": seed_env, "run_a": {},
               "hash": d.get("hash") or {}, "restores": [], "log_tail": []}
        repeats = []
        for index in range(max(1, self.p.repeats)):
            out["restores"].append(self.checked_restore(d, cores, f"w3-r{index}"))
            try:
                c = self.start(d, cpus, self.app_env(d, cores, extra=seed_env), memory=W3_MEMORY)
            except HarnessError as err:
                tail = self.topo.stop_app()
                if not repeats:
                    return {"status": "failed", "reason": f"the app did not start: {err.what}", "restores": out["restores"],
                            "log_tail": tail[-10:]}
                repeats.append({"index": index, "status": "failed", "reason": f"the app did not start: {err.what}"})
                continue
            if index == 0:
                out["run_a"] = self.w3_run_a(url, m, body_file)
            cooldown = self.cooldown()
            out.setdefault("cooldowns", []).append(cooldown)
            self.check_cooldown(d, cores, (d["id"], cores, "w3", index),
                                dict(out, phase="w3", index=index, cooldown=cooldown,
                                     cooldowns=out["cooldowns"][:-1], repeats=list(repeats)))
            w = {"name": "w3_sat", "workload": "W3", "mode": "closed", "rate_name": None, "target_rate": None,
                 "capped": False, "length_s": self.p.sat_window_s, "connections": W3_CONNECTIONS, "body_file": body_file}
            key, attempt = (d["id"], cores, "w3", index, w["name"]), 0
            try:
                while True:
                    rec = self.window(d, cores, cpus, w, c["id"], None, None, attempt, True)
                    failure = rec["failure"]
                    action = (self.book.on_failure(key, failure, self.p.strict)
                              if failure and failure["class"] in ("noise", "harness") else "keep")
                    rec["action"] = action
                    if action == "keep":
                        break
                    rec["status"] = "dropped"
                    lost = {"phase": "w3", "index": index, "failure": failure, "action": action, "window_record": rec}
                    if action == "defer":  # the whole W3 run is lost, so keep its cool-down records here
                        lost["cooldowns"] = out["cooldowns"]
                    result.add_dropped(self.res, d["id"], cores, lost)
                    if action == "defer":
                        raise UnitDeferred(key, f"W3: {failure['check']} failed after {self.book.limit} reruns")
                    if failure["class"] == "harness":
                        self.topo.restart_lg(self.layout)
                    attempt += 1
                    self.sleep(self.p.pause_s)
            finally:
                out["log_tail"] = self.topo.stop_app()[-10:]
            repeats.append(w3_repeat(index, rec, ok_status, w["length_s"]))
            self.write()
        out["run_b"] = w3_summary(repeats)
        return out

    def w3_run_a(self, url, m, body_file):
        base = ["-url", url, "-method", m["signin"].get("method", "POST"), "-body-file", body_file, "-warmup", "0s"]
        run_a = {}
        try:
            for name, n in (("first", 1), ("warmup", 5), ("samples", 20)):
                rc, lg = self.topo.run_loadgen(base + ["-c", "1", "-n", str(n)], timeout=600)
                run_a[name] = {"rc": rc, "requests": lg.get("requests"), "errors": lg.get("errors"),
                               "latency_ms": lg.get("latency_ms"), "histogram": lg.get("histogram")}
        except HarnessError as err:
            self.topo.restart_lg(self.layout)
            run_a["error"] = err.what
        return run_a


def step_record(step, rec, passed, dropped):
    lg = rec.get("lg") or {}
    out = {"pct": step["pct"], "rate": step["rate"], "p99_ms": lg.get("latency_ms", {}).get("p99"),
           "errors": lg.get("errors"), "overload": lg.get("overload"), "passed": passed,
           "failure": rec["failure"], "action": rec.get("action"), "window": rec, "dropped": dropped}
    if step.get("fixed"):
        out["fixed"] = True
    return out


def w3_repeat(index, rec, ok_status, length_s):
    """One repeat of W3 run (b). Counts the good sign-ins and the shed answers (503) apart.

    An app that sheds load (503 with Retry-After) answers fast, so rps alone would show the shed
    answers as sign-ins. spinup sheds on purpose over its hash slots.
    """
    lg = rec.get("lg") or {}
    counts = lg.get("status") or {}
    ok = sum(int(counts.get(code, 0)) for code in ok_status) if counts else lg.get("requests", 0) - (lg.get("errors") or 0)
    shed = int(counts.get("503", 0))
    span = lg.get("duration_s") or length_s
    app_cores = rec["facts"].get("app_cores")
    return {"index": index, "status": "run", "connections": W3_CONNECTIONS, "length_s": length_s,
            "signins_per_s": round(ok / span, 2) if ok and span else 0.0, "ok": ok,
            "shed_503": shed, "shed_503_per_s": round(shed / span, 2) if span else None,
            "answers_per_s": lg.get("rps"), "status_counts": counts,
            "app_cpu_s_per_signin": app_cores * span / ok if app_cores is not None and ok else None,
            "errors": lg.get("errors"), "first_error": lg.get("first_error"), "window": rec}


def w3_summary(repeats):
    """Run (b) over its repeats: the medians for the report, the summaries, and each repeat."""
    run = [r for r in repeats if r.get("status") == "run"]

    def med(key):
        values = [r[key] for r in run if r.get(key) is not None]
        return stats.summary(values)

    out = {"connections": W3_CONNECTIONS, "repeats": repeats, "kept": len(run)}
    for key in ("signins_per_s", "shed_503_per_s", "answers_per_s", "app_cpu_s_per_signin"):
        summ = med(key)
        out[key + "_summary"] = summ
        out[key] = summ["median"] if summ else None
    out["ok"] = sum(r["ok"] for r in run)
    out["shed_503"] = sum(r["shed_503"] for r in run)
    out["errors"] = sum(r.get("errors") or 0 for r in run)
    out["first_error"] = next((r["first_error"] for r in run if r.get("first_error")), None)
    out["length_s"] = run[0]["length_s"] if run else None
    return out


def foreign(names, allow):
    import fnmatch
    return [n for n in names if not n.startswith(fwlib.PREFIX) and not any(fnmatch.fnmatchcase(n, a) for a in allow)]


def pick(m):
    return {"anon": m.get("anon"), "current": m.get("current")} if m else {"anon": None, "current": None}


def str_keys(d):
    return {str(k): v for k, v in (d or {}).items()}


def fmt_s(x):
    return f"{x:g}"


def fwlib_mem(text):
    units = {"m": 2**20, "g": 2**30}
    return int(text[:-1]) * units[text[-1]]


def lib_sha(path):
    import hashlib
    p = Path(path)
    return hashlib.sha256(p.read_bytes()).hexdigest() if p.exists() else None


__all__ = ["Protocol", "spawn", "finish", "foreign", "copy"]
