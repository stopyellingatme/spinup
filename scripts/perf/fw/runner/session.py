"""The phases S1 to S17 of one session (design section 4.1). guard.py does S0 and S18.

Session gets every dependency injected: docker, the host, the clock, the output function, the
spinup image builder, and the noise sampler class. test_session.py runs it against fakes.py.
"""

import dataclasses
import fnmatch
import hashlib
import json
import math
import os
import shutil
from pathlib import Path

import lib
from fw.harness import fwlib
from fw.harness.fwlib import APP, DATA_MOUNT, NET, PG, PREFIX, PROBE, HarnessError
from fw.runner import descriptor as dsc
from fw.runner import order, pgops, protocol, result, rules, spinupimg, tools, window
from fw.runner.guard import SessionStopped

REPO = fwlib.REPO
LG_MAX_RATE = 60000  # ADR 0042 section 12.8


# The message of docker cp when the host cannot set an extended attribute of the copied file.
XATTR_FAILURE = "platform and architecture is not supported"
APP_CHECKS = {"image app", "binary app"}  # the preflight checks of one app (issue #111)


@dataclasses.dataclass
class Args:
    quick: bool = False
    frameworks: list = dataclasses.field(default_factory=lambda: ["spinup"])
    apps_dir: str = None
    cores: list = dataclasses.field(default_factory=lambda: [1, 2])
    repeats: int = None
    rate_repeats: int = None
    rate_a: str = None
    ceilings: str = None
    reference_expect: str = None
    out: str = None
    work: str = None
    relaxed: bool = False
    allow: list = dataclasses.field(default_factory=list)
    skip: list = dataclasses.field(default_factory=list)
    jobs: int = 2
    lg_max_rate: int = LG_MAX_RATE
    vm_process: str = fwlib.DEFAULT_VM_PROCESS
    smoke: bool = False
    argv: list = dataclasses.field(default_factory=list)


def sha256_file(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest() if Path(path).exists() else None


def read_json(path, what):
    try:
        return json.loads(Path(path).read_text())
    except (OSError, ValueError) as err:
        raise HarnessError(f"cannot read the {what} file {path}", str(err), f"pass a readable JSON file to the {what} flag") from None


def load_rate_a(path):
    """--rate-a: {"A": {"1": n, "2": n}} or {"1": n, "2": n}. Returns {"1": n or None, "2": ...}."""
    if not path:
        return None
    data = read_json(path, "--rate-a")
    data = data.get("A", data) if isinstance(data, dict) else {}
    return {c: (int(data[c]) if data.get(c) is not None else None) for c in ("1", "2")}


def load_ceilings(path):
    if not path:
        return None
    data = read_json(path, "--ceilings")
    if data.get("schema") != "fwbench-ceilings/1":
        raise HarnessError(f"the ceilings file {path} has the schema {data.get('schema')!r}",
                           "the runner reads fwbench-ceilings/1", "measure the ceilings again with the tool of issue #83")
    return data


class Session:
    def __init__(self, args, docker, host, clock, out=print, builder=None, noise_factory=None, repo=REPO,
                 is_macos=None, guard=None):
        self.a = args
        self.docker, self.host, self.clock, self.out = docker, host, clock, out
        self.repo = Path(repo)
        self.work = Path(args.work or fwlib.default_work())
        self.topo = fwlib.Topology(docker, host, self.work, self.repo, sleep=clock.sleep, out=out,
                                   os_name=None if is_macos is None else ("darwin" if is_macos else "linux"))
        self.pg = pgops.PgOps(docker)
        self.builder = builder
        self.noise_factory = noise_factory
        self.guard = guard
        p = rules.params(args.quick, args.smoke)
        over = {}
        if args.repeats:
            over["repeats"] = args.repeats
        if args.rate_repeats:
            over["rate_repeats"] = args.rate_repeats
        if args.relaxed and not p.relaxed:
            over["relaxed"] = True
        self.p = dataclasses.replace(p, **over) if over else p
        self.res = None
        self.descs = {}
        self.proto = None
        self.out_path = Path(args.out)

    @property
    def is_macos(self):
        """True when the benchmark host is macOS (D2). The host Cmd answers, so FWBENCH_HOST counts."""
        return self.topo.os_name == "darwin"

    # writing

    def write(self):
        if self.res is not None:
            result.write_atomic(self.out_path, self.res)

    def write_final(self, status, error=None):
        """The guard calls this when the session did not end normally."""
        if self.res is None:
            return
        meta = self.res["meta"]
        if meta.get("status") == "complete":
            return
        meta["status"] = {"interrupted": "interrupted", "stopped": "stopped"}.get(status, "stopped")
        meta["stop_reason"] = (getattr(error, "reason", None) or str(error).splitlines()[0]) if error else status
        meta["finished"] = lib.now_iso()
        self.res["retry_book"] = self.book.to_json() if getattr(self, "book", None) else {}
        try:
            result.aggregate(self.res)
        except Exception as err:  # noqa: BLE001 - a partial result must still reach the disk
            self.res["events"].append({"t": lib.now_iso(), "kind": "aggregate", "detail": str(err)})
        self.write()

    def event(self, kind, detail):
        self.res["events"].append({"t": lib.now_iso(), "kind": kind, "detail": detail})
        self.out(f"{kind}: {detail}")

    def say(self, text):
        self.out(text)

    # S1

    def init(self):
        a = self.a
        repo = lib.repo_info(self.repo)
        sha = repo.get("sha") or ""
        descs = [dsc.load(fid, a.apps_dir, harness_sha=sha) for fid in a.frameworks]
        if a.reference_expect:  # F23: check the path now, not after the build and the seed
            ref = Path(a.reference_expect)
            try:
                with ref.open("rb"):
                    pass
            except OSError as err:
                raise HarnessError(f"cannot read the --reference-expect file {ref}", str(err),
                                   "pass the expect file of a reference session, for example the reference-expect.txt "
                                   "of its work directory") from None
        self.check_smoke_cores()
        errors = dsc.check_set(descs, a.reference_expect)
        if errors:
            raise HarnessError("the descriptors of the session do not fit together", "; ".join(errors),
                               "list exactly one reference framework, or pass --reference-expect")
        self.descs = {d["id"]: d for d in descs}
        self.rate_a = load_rate_a(a.rate_a)
        self.ceilings = load_ceilings(a.ceilings)
        self.cap = int(self.ceilings.get("loadgen_open_max")) if self.ceilings and self.ceilings.get("loadgen_open_max") else a.lg_max_rate
        seed = order.seed_hex(sha)
        plan = order.build_plan(list(self.descs), a.cores, self.p, seed)
        notes = ["cross-check: not run (ADR 12.9, follow-up F2)"]
        if self.ceilings is None:
            notes.append("no ceilings file (issue #83): the ceiling part of `limited by load generator or PostgreSQL` is not applied")
        meta = {"started": lib.now_iso(), "finished": None, "status": "running", "stop_reason": None,
                "quick": self.p.quick, "relaxed": bool(self.p.relaxed), "layout_relaxed": False,
                "smoke": self.p.smoke, "host_os": self.topo.os_name, "platform": self.topo.platform.to_json(),
                "args": a.argv, "repo": repo, "machine": lib.machine_info(), "preflight": {},
                "work": {"path": str(self.work)}, "toolchain": {}, "binaries": {}, "images": {}, "pg_settings": {},
                "layout": None, "calibration": {}, "params": json.loads(json.dumps(dataclasses.asdict(self.p))),
                "rates": {"A": self.rate_a, "A_source": a.rate_a and Path(a.rate_a).name, "A_suggestion": {}},
                "ceilings": self.ceilings, "label_notes": notes, "allowed_containers": list(a.allow),
                "skip": sorted(a.skip), "w3_supported": None}
        self.res = result.new_result(meta, plan)
        self.res["meta"]["order"] = {"seed": seed, "digest": order.plan_digest(plan)}
        for fid, d in self.descs.items():
            self.res["frameworks"][fid] = result.new_framework(dsc.public(d), d["_sha256"])
        self.book = rules.RetryBook(self.p.max_reruns)
        self.write()

    def check_smoke_cores(self):
        """A smoke run with --cores 2 needs at least 6 vCPUs. The check runs before any build."""
        if not (self.p.smoke and 2 in self.a.cores):
            return
        ncpu = fwlib.host_ncpu(self.host, self.topo.os_name)
        if ncpu < fwlib.SMOKE_T2_MIN_VCPUS:
            raise HarnessError("a smoke run cannot use T2 (--cores 2) on this host",
                               f"the host has {ncpu} logical CPUs, and a smoke run with T2 needs at least "
                               f"{fwlib.SMOKE_T2_MIN_VCPUS}",
                               "run the smoke session with --cores 1")

    # S2

    def build(self):
        meta = self.res["meta"]
        builds = {d["image"].get("build") for d in self.descs.values()}
        if builds & set(dsc.BUILDS):
            b = self.builder or spinupimg.Builder(self.repo, self.work, self.docker, jobs=self.a.jobs, out=self.out,
                                                  platform=self.topo.platform)
            recs = b.build(cacheoff="spinup-cacheoff" in builds)
            for d in self.descs.values():
                build = d["image"].get("build")
                if not build:
                    continue
                rec = recs["spinup" if build == "spinup" else "spinup_cacheoff"]
                meta["images"][d["id"]] = rec
                if rec.get("tag"):
                    d["_image"], d["_binary"] = rec["tag"], rec.get("binary")
                else:
                    d["_image"] = None
                    result.fail_framework(self.res, d["id"], "not_built", f"not built ({rec.get('check')})")
                    self.proto_stop(d["id"])
        for d in self.descs.values():
            if d["image"].get("ref"):
                d["_image"], d["_binary"] = d["image"]["ref"], None
                meta["images"][d["id"]] = {"tag": d["image"]["ref"]}
        self.say(f"tools: building calib, monitor, and loadgen (GOFLAGS -p={self.a.jobs})")
        self.topo.build_tools(force=True, jobs=self.a.jobs)
        meta["binaries"] = {n: sha256_file(self.topo.bindir / n) for n in ("loadgen", "monitor", "calib")}
        self.write()

    def proto_stop(self, fid):
        self._stopped = getattr(self, "_stopped", set())
        self._stopped.add(fid)

    def stopped(self):
        s = set(getattr(self, "_stopped", set()))
        if self.proto:
            s |= self.proto.stopped
        return s

    # S3

    def preflight(self):
        meta = self.res["meta"]
        pin = tools.pin(self.repo / "internal/stackversions/stackversions.yaml")
        tchecks, trec = tools.check_image(self.docker, pin, self.topo.platform)
        meta["images"]["tools"] = {"id": trec["id"], "base": trec["base"]}
        meta["toolchain"]["psql_tools"] = trec["psql_tools"]
        # Issue #111: a failed check of one app refuses only that framework. A failed host check
        # stops the session, because no framework can run on that host.
        checks, record, refused, tried = [], {}, {}, 0
        for d in self.descs.values():
            if not d.get("_image"):
                continue
            tried += 1
            binary = d.get("_binary")
            if binary is None:
                try:
                    binary = self.copy_binary(d)
                except HarnessError as err:
                    refused[d["id"]] = [fwlib.Check("binary app", "fail", f"{err.what}: {err.why}", err.hint)]
                    continue
            c, record = fwlib.preflight(self.docker, self.host, self.topo.pg_image, d["_image"], binary,
                                        self.p.relaxed, is_macos=self.is_macos, smoke=self.p.smoke)
            own = [x for x in c if x.name in APP_CHECKS]
            for x in own:
                self.out(f"{d['id']}: {x.line()}")
            if any(x.status == "fail" for x in own):
                refused[d["id"]] = [x for x in own if x.status == "fail"]
            checks += [x for x in c if x.name not in APP_CHECKS and x.name not in {y.name for y in checks}]
            iid = self.docker("image", "inspect", d["_image"], "--format", "{{.Id}}", check=False).stdout.strip()
            meta["images"].setdefault(d["id"], {})["id"] = iid or meta["images"].get(d["id"], {}).get("id")
        checks += tchecks
        for check in checks:
            self.out(check.line())
        for fid, bad in refused.items():
            detail = "the preflight refused it: " + "; ".join(f"{c.name}: {c.detail}" for c in bad)
            hint = bad[0].hint or "fix the failed check of this app"
            result.fail_framework(self.res, fid, "preflight", f"{detail}. Try: {hint}")
            self.descs[fid]["_image"] = None
            self.proto_stop(fid)
            meta["label_notes"].append(f"partial session: {fid} was refused by the preflight (issue #111)")
            self.out(f"refused {fid}: {detail}\nTry: {hint}")
        record["allowed_containers"] = list(self.a.allow)
        record["refused"] = sorted(refused)
        meta["preflight"] = record
        meta["images"]["postgres"] = {"ref": self.topo.pg_image}
        failed = [c for c in checks if c.status == "fail"]
        self.write()
        if failed:
            raise HarnessError("the preflight failed", "; ".join(f"{c.name}: {c.detail}" for c in failed),
                               failed[0].hint or "fix the failed checks")
        if tried and len(refused) == tried:
            raise HarnessError("the preflight failed", "it refused every framework: " + ", ".join(sorted(refused)),
                               "fix the failed app checks above")

    def copy_binary(self, d):
        """Copies the main binary of an external image out with docker create and docker cp."""
        name = f"{PREFIX}elf-{d['id']}"
        dest = self.work / "elf" / d["id"]
        dest.parent.mkdir(parents=True, exist_ok=True)
        self.docker("rm", "-f", name, check=False)
        if self.guard is not None:  # a signal in the finally block must not leave this container
            self.guard.own(name)
        try:
            self.docker("create", "--pull=never", "--name", name, d["_image"])
            res = self.docker("cp", f"{name}:{d['image']['binary']}", str(dest), check=False)
            if res.returncode != 0:
                msg = (res.stderr or res.stdout or "").strip()
                # docker cp writes the file data first. Then it sets the extended attributes. macOS cannot set
                # a Linux file capability (the FrankenPHP binary has one), so docker cp fails after a full copy.
                if XATTR_FAILURE in msg and dest.is_file() and dest.stat().st_size > 0:
                    self.out(f"note: docker cp could not set the extended attributes of {d['image']['binary']}"
                             f" of {d['id']} ({msg.splitlines()[-1]}). The file data is complete. The ELF check goes on.")
                else:
                    tail = msg.splitlines()[-1:] or ["no output"]
                    raise HarnessError(f"docker cp {name}:{d['image']['binary']} failed with exit {res.returncode}",
                                       tail[0], "check the binary path of image.binary in the descriptor")
        finally:
            self.docker("rm", "-f", name, check=False)
            if self.guard is not None:
                self.guard.disown(name)
        return dest

    # S4 and S5

    def allowed_now(self):
        """The running names that match an --allow-container pattern."""
        names = self.topo.running()
        return [n for n in names if any(fnmatch.fnmatchcase(n, pat) for pat in self.a.allow)]

    def calibrate(self):
        meta = self.res["meta"]
        # The guard stays disarmed until this check passed: before it, a fwbench- container can
        # belong to another session, and a refusal or an early error must leave it alone.
        self.topo.refuse_if_busy(self.allowed_now())
        if self.guard is not None:
            self.guard.armed = True
        try:
            layout = self.topo.session_calibration(self.p.calib_session_runs, busy_check=False,
                                                   tolerance=self.p.roles_tolerance, smoke=self.p.smoke,
                                                   cores=max(self.a.cores))
        except HarnessError as err:
            if self.p.roles_retry_tolerance is None:
                raise
            self.event("calibration", f"the roles failed at {self.p.roles_tolerance} ({err.what}). Retry at {self.p.roles_retry_tolerance}")
            layout = self.topo.session_calibration(self.p.calib_session_runs, busy_check=False,
                                                   tolerance=self.p.roles_retry_tolerance)
            meta["layout_relaxed"] = True
        self.layout = layout
        meta["layout"] = layout.to_json()
        meta["tolerance"] = layout.tolerance
        meta["calibration"] = {"runs": self.p.calib_session_runs, "start": {str(k): v for k, v in layout.ms.items()},
                               "middle": None, "end": None, "end_offenders": None, "drift_flag": None}
        self.write()

    # S6

    def base(self):
        meta = self.res["meta"]
        self.topo.start_base(self.layout)
        self.pg.setup()
        meta["pg_settings"] = self.pg.settings()
        self.tools = tools.Tools(self.docker, self.repo, self.work, self.layout.system)
        self.proto = protocol.Protocol(self.docker, self.host, self.topo, self.pg, self.tools, self.clock, self.p,
                                       self.layout, self.res, self.book, out=self.out, allow=self.a.allow,
                                       noise_factory=self.noise_factory, ceilings=self.ceilings, write=self.write,
                                       vm_re=self.a.vm_process, guard=self.guard, os_name=self.topo.os_name)
        self.proto.stopped |= self.stopped()
        self.proto.pg_started = self.pg.started_at()
        meta["pg_started_at"] = self.proto.pg_started
        lg_help = self.docker("exec", fwlib.LG, f"{fwlib.BIN_MOUNT}/loadgen", "-h", check=False)
        text = lg_help.stdout + lg_help.stderr
        meta["w3_supported"] = "-method" in text and "-body-file" in text
        self.write()

    # S7

    def setup_all(self):
        order_ids = sorted(self.descs, key=lambda i: (not self.descs[i]["reference"], i))
        for fid in order_ids:
            d = self.descs[fid]
            if fid in self.stopped() or d["seed_from"]:
                continue
            self.setup(d)

    def setup(self, d):
        fid = d["id"]
        system = fwlib.cpuset_str(self.layout.system)
        seed_db = f"seed_{fid}"
        url = pgops.url(seed_db)
        t0 = self.clock.time()
        env = dsc.env(d, 2, url, extra={k: str(v) for k, v in (d["_mapping"].get("seed_env") or {}).items()})
        try:
            self.proto.data(fid)  # the seed writes the cookie file to /fwdata/<id>/
            self.pg.create_db(seed_db)
            if d["migrate"]:
                self.docker("rm", "-f", PREFIX + "migrate", check=False)
                argv = ["run", "--rm", "--pull=never", "--name", PREFIX + "migrate", "--network", NET,
                        f"--cpuset-cpus={system}", "--memory=2g"]
                for k, v in env.items():
                    argv += ["-e", f"{k}={v}"]
                self.docker(*argv, d["_image"], *d["migrate"], timeout=600)
            self.topo.start_app(self.layout.system, d["_image"], env, d["cmd"])
            probe = self.docker("exec", PROBE, f"{fwlib.BIN_MOUNT}/monitor", "probe", "-url",
                                self.proto.url(d, d["_mapping"]["healthz_path"]), "-interval", "50ms", "-timeout", "120s",
                                timeout=180, check=False)
            if probe.returncode != 0:
                raise HarnessError(f"the setup app of {fid} gave no 200", (probe.stderr or "no output").strip()[-200:],
                                   f"read 'docker logs {APP}'")
            seed_out = self.tools.must("seed", ["seed", "--no-template", "--base-url", self.proto.url(d, ""),
                                                "--mapping", self.proto.mapping_arg(d), "--db-url", url,
                                                "--admin-url", pgops.ADMIN, "--cookie-file",
                                                f"{DATA_MOUNT}/{fid}/cookies.txt"], f"the seed of {fid}", timeout=3600)
            self.topo.stop_app()
            tmpl = self.tools.must("seed", ["template", "--admin-url", pgops.ADMIN, "--source", seed_db,
                                            "--template", f"bench_seed_{fid}", "--mapping", self.proto.mapping_arg(d)],
                                   f"the template of {fid}", timeout=1800)
            self.pg.drop_db(seed_db)
        except HarnessError as err:
            tail = self.topo.stop_app()
            result.fail_framework(self.res, fid, "setup", f"{err.what}: {err.why}", None, tail)
            self.proto.stopped.add(fid)
            self.event("setup", f"{fid}: {err.what}: {err.why}"[:600])
            # F25: a framework that seeds from this one has no template, so it stops too.
            for other in self.descs.values():
                if other["seed_from"] == fid and other["id"] not in self.proto.stopped:
                    result.fail_framework(self.res, other["id"], "setup", f"the seed source {fid} failed: {err.what}")
                    self.proto.stopped.add(other["id"])
                    self.event("setup", f"{other['id']}: stopped, because its seed source {fid} failed")
            self.write()
            return False
        digest = tmpl.stdout.strip().rsplit(" ", 1)[-1]
        fw = self.res["frameworks"][fid]
        seeded = fw.get("seed") or {}
        seeded.update({"digest": digest, "users": 100, "notes": 10000, "template": f"bench_seed_{fid}",
                       "seconds": round(self.clock.time() - t0, 1), "seed_output": seed_out.stdout.strip()[-200:]})
        if "seeded_at" in seeded:
            seeded.setdefault("reseeded_at", []).append(lib.now_iso())
        else:
            seeded.update(seeded_at=lib.now_iso(), reseeded_at=[])
        seeded["seeded_at_s"] = self.clock.time()
        fw["seed"] = seeded
        for other in self.descs.values():
            if other["seed_from"] == fid:
                self.res["frameworks"][other["id"]]["seed"] = dict(seeded)
                self.res["frameworks"][other["id"]]["seed"]["from"] = fid
        self.write()
        return True

    def reseed_if_old(self, d):
        src = d["seed_from"] or d["id"]
        seed = self.res["frameworks"].get(src, {}).get("seed", {})
        if "seeded_at_s" in seed and rules.needs_reseed(seed["seeded_at_s"], self.clock.time(), d["session_lifetime_s"]):
            self.event("reseed", f"{src}: the seed is older than half of the session lifetime")
            self.setup(self.descs[src])

    # S8

    def precheck(self):
        ref_given = self.a.reference_expect
        ref_path = self.topo.datadir / "reference-expect.txt"
        if ref_given:
            self.topo.datadir.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(ref_given, ref_path)
            self.proto.expect_ref = f"{DATA_MOUNT}/reference-expect.txt"
        order_ids = sorted(self.descs, key=lambda i: (not self.descs[i]["reference"], i))
        cores = min(self.a.cores)
        for fid in order_ids:
            d = self.descs[fid]
            if fid in self.proto.stopped:
                if d["reference"] and not ref_given:
                    raise SessionStopped(f"the reference {fid} stopped before the pre-check",
                                         "fix the reference, or pass --reference-expect")
                continue
            attempt = 0
            while True:  # F26: a transient start failure reruns the pre-check (design risk R8)
                self.proto.last_repeat = None
                status = self.proto.repeat(d, cores, "precheck", 0, [], attempt=attempt, record=False)
                if status != "rerun_repeat":
                    break
                attempt += 1
            rep = getattr(self.proto, "last_repeat", None)
            if status != "ok" or rep is None:
                if d["reference"] and not ref_given:
                    failure = self.res["frameworks"][fid].get("failure") or {}
                    cause = f"{failure.get('step', status)}: {failure.get('detail', 'no detail')}"
                    raise SessionStopped(f"the reference {fid} failed the pre-check ({cause})"[:600],
                                         "read the failure and the log tail of the result file, fix the app, and run again")
                continue
            conf = self.proto.last_conf
            pre = {k: conf.get(k) for k in ("passed", "statements_per_request", "statements", "explain", "protocol", "label",
                                            "rows_per_request", "xacts_per_request", "wal_bytes_per_request",
                                            "writes_each_request")}
            pre["expect_sha256"] = rep["conformance"].get("expect_sha256")
            self.res["frameworks"][fid]["precheck"] = pre
            if d["reference"] and not ref_given:
                src = self.topo.datadir / fid / Path(self.proto.last_expect).name
                shutil.copyfile(src, ref_path)
                self.proto.expect_ref = f"{DATA_MOUNT}/reference-expect.txt"
            self.write()

    # the rounds

    def rounds(self, name):
        for phase in self.res["plan"]["phases"]:
            if phase["name"] == name:
                return phase["rounds"]
        return []

    def live(self, fid):
        return fid not in self.proto.stopped and self.res["frameworks"][fid]["status"] == "ok"

    def workloads(self, d):
        return [w for w in d["workloads"] if w in ("W1", "W2")]

    def run_repeat(self, d, cores, phase, index, windows, point=None, record=True):
        attempt = 0
        while True:
            self.reseed_if_old(d)
            if not self.live(d["id"]):
                return "stop_framework"
            status = self.proto.repeat(d, cores, phase, index, windows, attempt=attempt, point=point, record=record)
            if status != "rerun_repeat":
                return status
            attempt += 1

    def rate_round(self):
        for r, rnd in enumerate(self.rounds("rate")):
            for fid, cores in rnd:
                d = self.descs[fid]
                if not self.live(fid):
                    continue
                self.say(f"rate round {r + 1}: {fid} at {cores} cores")
                self.run_repeat(d, cores, "rate", r, rules.windows_for("rate", None, self.workloads(d), self.p))

    def sat_values(self, fid, cores, phase_key="rate_repeats"):
        core = self.res["frameworks"][fid].get("cores", {}).get(str(cores), {})
        out = {}
        for rep in core.get(phase_key, []):
            for w in rep["windows"]:
                if w["mode"] == "closed" and w["status"] == "kept" and w["facts"].get("rps"):
                    out.setdefault(w["workload"], []).append(w["facts"]["rps"])
        return out

    def freeze(self):
        meta = self.res["meta"]
        self.frozen = {}
        for cores in self.a.cores:
            w2 = []
            for fid in self.descs:
                if not self.live(fid):
                    continue
                sat = self.sat_values(fid, cores)
                ra = (self.rate_a or {}).get(str(cores))
                frozen = rules.freeze_rates(sat, ra, self.cap)
                self.frozen[(fid, cores)] = frozen
                result.set_frozen(self.res, fid, cores, frozen)
                w2 += sat.get("W2", [])
            meta["rates"]["A_suggestion"][str(cores)] = rules.rate_a_suggestion(w2)
        self.write()

    def measured(self):
        rounds = self.rounds("measured")
        middle = math.ceil(len(rounds) / 2)
        for r, rnd in enumerate(rounds):
            for fid, cores in rnd:
                d = self.descs[fid]
                if not self.live(fid):
                    continue
                self.say(f"measured round {r + 1}: {fid} at {cores} cores")
                windows = rules.windows_for("measured", self.frozen.get((fid, cores)), self.workloads(d), self.p)
                self.run_repeat(d, cores, "measured", r, windows)
            if r + 1 == middle and "middle" in self.p.drift_points and len(rounds) > 1:
                self.drift("middle")

    def sustainable(self):
        if "sustainable" in self.a.skip:
            return
        for rnd in self.rounds("sustainable"):
            for fid, cores in rnd:
                d = self.descs[fid]
                if not self.live(fid) or "W2" not in d["workloads"]:
                    continue
                self.say(f"sustainable sweep: {fid} at {cores} cores")
                own = (self.frozen.get((fid, cores)) or {}).get("W2", {}).get("own")
                self.proto.last_sustain = None
                try:
                    sweep = self.proto.sustain(d, cores, own)
                except SessionStopped:  # keep the steps that ran, with their window records
                    if self.proto.last_sustain is not None:
                        result.set_sustainable(self.res, fid, cores, dict(self.proto.last_sustain, status="stopped"))
                    raise
                result.set_sustainable(self.res, fid, cores, sweep)
                self.write()

    def starts(self):
        if "starts" in self.a.skip:
            return
        for rnd in self.rounds("starts"):
            for fid, cores in rnd:
                if not self.live(fid):
                    continue
                self.say(f"start series: {fid} at {cores} cores")
                rec = self.proto.starts(self.descs[fid], cores)
                result.set_starts(self.res, fid, cores, rec.pop("samples_ms"), rec.pop("warmup_ms"), extra=rec)
                self.write()

    def w3(self):
        if "w3" in self.a.skip:
            self.res["w3"] = {"status": "not run", "reason": "--skip w3"}
            return
        if not self.res["meta"].get("w3_supported"):
            self.res["w3"] = {"status": "not run",
                              "reason": "the load generator has no -method and -body-file options (design risk R1)"}
            return
        rows = {}
        for rnd in self.rounds("starts"):
            for fid, cores in rnd:
                d = self.descs[fid]
                if not self.live(fid) or "W3" not in d["workloads"]:
                    continue
                self.say(f"W3 sign-in: {fid} at {cores} cores")
                rows.setdefault(fid, {})[str(cores)] = self.proto.w3(d, cores)
                self.proto.restore(d)  # each sign-in adds a session row (ADR 9.3.11)
                self.res["w3"] = {"status": "run", "reason": None, "frameworks": rows}
                self.write()
        if not rows:
            self.res["w3"] = {"status": "not run", "reason": "no listed framework has W3"}

    def drift(self, point):
        pool = self.layout.app + self.layout.pg + self.layout.lg
        now = self.topo.calibrate(0, self.p.calib_session_runs, cpus=pool)
        offenders = fwlib.calibration_offenders(self.layout.ms, now, pool)
        cal = self.res["meta"]["calibration"]
        cal[point] = {str(k): v for k, v in now.items()}
        if point == "end":
            cal["end_offenders"] = offenders
        cal["drift_flag"] = bool(cal.get("drift_flag")) or bool(offenders)
        self.write()

    # S17

    def finish(self):
        meta = self.res["meta"]
        self.res["retry_book"] = self.book.to_json()
        result.aggregate(self.res)
        meta["status"], meta["finished"] = "complete", lib.now_iso()
        self.write()
        errors = result.validate(self.res)
        if errors:
            raise HarnessError("the result file is not valid", errors[0], "report the bug with the result file")
        from fw.runner import fwreport

        fwreport.main(self.out_path, self.out_path.with_suffix(".md"), echo=False)

    def sweep(self, time_box_s=7200):
        """The tuning sweep of ADR 0042 section 16.

        Each point gets one W2 saturation window, then the sustainable steps of that saturation
        with the knobs of the point. The score of a point is its sustainable rate (ADR 16.4).
        """
        self.init()
        self.res["kind"] = "sweep"
        self.build()
        self.preflight()
        self.calibrate()
        self.base()
        self.setup_all()
        self.precheck()
        for fid, d in self.descs.items():
            for cores in self.a.cores:
                t0, points = self.clock.time(), []
                for i, point in enumerate(d["sweep"].get(str(cores), [])):
                    rec = {"id": point["id"], "knobs": point["knobs"], "connections": point["connections"],
                           "saturation": None, "score": None, "status": "run"}
                    if self.clock.time() - t0 > time_box_s:
                        rec["status"] = "not run (time box)"
                        points.append(rec)
                        continue
                    w = rules.windows_for("rate", None, ["W2"], self.p)
                    self.proto.last_repeat = None
                    status = self.run_repeat(d, cores, "sweep", i, w, point=point, record=False)
                    rep = getattr(self.proto, "last_repeat", None) or {}
                    sat = next((x["facts"].get("rps") for x in rep.get("windows", []) if x["status"] == "kept"), None)
                    rec.update(saturation=sat, status="run" if status == "ok" else status, steps=[])
                    if status == "ok" and sat:
                        sus = self.proto.sustain(d, cores, sat, point=point)
                        rec.update(steps=sus["steps"], sustainable=sus["result"], sustain_status=sus["status"],
                                   score=(sus["result"] or {}).get("rate"))
                    points.append(rec)
                    self.res["frameworks"][fid]["status"] = "ok"
                    self.proto.stopped.discard(fid)
                    self.write()
                best = rules.sweep_winner(points)
                self.res["sweeps"].setdefault(fid, {})[str(cores)] = {
                    "points": points, "winner": points[best]["id"] if best is not None else None,
                    "time_box_s_used": round(self.clock.time() - t0, 1)}
                self.write()
        self.res["retry_book"] = self.book.to_json()
        self.res["meta"]["status"], self.res["meta"]["finished"] = "complete", lib.now_iso()
        self.write()
        return 0

    def run(self):
        self.init()
        self.build()
        self.preflight()
        self.calibrate()
        self.base()
        self.setup_all()
        self.precheck()
        if all(d.get("winner") for d in self.descs.values()) and "winner" not in self.a.skip:
            self.res["meta"]["label_notes"].append("winner check: not run in this runner version (pilot #99)")
        else:
            self.res["meta"]["label_notes"].append("winner check: no sweep score yet (pilot #99)")
        self.rate_round()
        self.freeze()
        self.measured()
        self.sustainable()
        self.starts()
        self.w3()
        if "end" in self.p.drift_points:
            self.drift("end")
        self.finish()
        return 0 if all(fw["status"] == "ok" for fw in self.res["frameworks"].values()) else 3


__all__ = ["Args", "Session", "os", "window"]
