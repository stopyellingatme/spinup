"""The phases S1 to S17 of one session (design section 4.1). guard.py does S0 and S18.

Session gets every dependency injected: docker, the host, the clock, the output function, the
spinup image builder, and the noise sampler class. test_session.py runs it against fakes.py.
"""

import contextlib
import copy
import dataclasses
import datetime
import fnmatch
import hashlib
import json
import math
import os
import shutil
import statistics
import tempfile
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

# Multi-night sessions (ADR 0042 Amendment B). All times are in seconds.
NIGHT_MIN_S = 1800  # a night needs at least this time before its deadline
PAUSE_RESERVE_S = 300  # the time that stays free at the end of a night
REPEAT_FIXED_S = 180  # the fixed cost of a repeat: start, conformance, restore, stop
WINDOW_FIXED_S = 150  # the fixed cost of a window: gate, calibration before and after, settle
START_S = 60  # one start sample
DRIFT_EST_S = 300  # one drift calibration
UNIT_MARGIN = 1.25  # the estimate of a unit is this factor times the longest time seen
CAL_RETRY_S = 60  # the wait between two night calibrations (ADR 6.8)
# A resume with --runner-change accepts a commit that differs from night 1 only in these files, runner tests, and docs/.
# window.py, protocol.py, tools.py, the harness, the descriptors, and the product code are not in the list.
# rules.py and session.py also hold measurement values, so a review of the diff must confirm that no such value changed.
RUNNER = "scripts/perf/fw/runner/"
RUNNER_CHANGE_FILES = tuple(RUNNER + n for n in ("rules.py", "session.py", "spinupimg.py", "fwbench.py", "fwreport.py"))
RESUMABLE = ("paused", "interrupted", "running")  # a stopped or complete session cannot resume


def write_fast(path, res):
    """Writes the same data as result.write_atomic, but with one line for each top-level key.

    A session of a full run has more than 800 MB, and the runner waits for each write. An indent makes
    json use its slow Python encoder. The layout is the only difference: a reader gets the same values.
    It is here and not in result.py, because a resume accepts a change of this file (RUNNER_CHANGE_FILES).
    """
    path = Path(path)
    temporary = None
    try:
        path.parent.mkdir(parents=True, exist_ok=True)
        with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=path.parent, prefix=path.name + ".", delete=False) as stream:
            temporary = Path(stream.name)
            before = "{\n  "
            for key in sorted(res):
                stream.write(f"{before}{json.dumps(key)}: ")
                stream.write(json.dumps(res[key], sort_keys=True, allow_nan=False))
                before = ",\n  "
            stream.write("\n}\n" if res else "{}\n")
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(temporary, path)
    except (OSError, ValueError, TypeError) as exc:
        raise lib.Failure(f"result write failed because {exc}", "check the result directory and the JSON values") from exc
    finally:
        if temporary is not None:
            temporary.unlink(missing_ok=True)


class EarlyOverloadProtocol(protocol.Protocol):
    """The protocol with rules.early_overload on every window (ADR 0042 Amendment I).

    It is here and not in protocol.py, because a resume accepts a change of this file (RUNNER_CHANGE_FILES).
    """

    def window(self, d, cores, cpus, *args, **kwargs):
        return rules.early_overload(super().window(d, cores, cpus, *args, **kwargs), fwlib.cpuset_str(cpus))


class SessionPaused(Exception):
    """A deadline or host noise pauses the night. It is not a BaseException on purpose.

    The signal path (guard.Stop) stays separate, and protocol.py catches only HarnessError.
    """

    def __init__(self, reason):
        super().__init__(reason)
        self.reason = reason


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
    default_knobs: bool = False
    jobs: int = 2
    lg_max_rate: int = LG_MAX_RATE
    vm_process: str = fwlib.DEFAULT_VM_PROCESS
    smoke: bool = False
    argv: list = dataclasses.field(default_factory=list)
    deadline: float = None  # epoch seconds, or None for no deadline
    resume: str = None  # the partial result file of an earlier night
    runner_change: bool = False  # a resume accepts a later commit that changes only retry and report code
    rates_from: str = None  # frozen rates of an earlier, unfinished session
    anchors: list = dataclasses.field(default_factory=list)  # frameworks that run on every night
    pause_containers: list = dataclasses.field(default_factory=list)  # containers to stop for the session
    step_rates: tuple = None  # sweep only: fixed rates for the sustain steps, ascending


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
        self.held = False  # true while a resume has not passed the night calibration: no write
        self.night = 1
        self.night_units = 0
        self.resuming = bool(args.resume)
        self.image_commit = None  # set when a resume uses another runner commit than night 1
        self.prev = {}  # what a resume must remember before build() and preflight() change it
        self.paused_names = []  # containers that --pause-container stopped and nobody started again
        self.restart_failed = []
        self.deferred_streak = 0
        self.rate_source = None

    @property
    def is_macos(self):
        """True when the benchmark host is macOS (D2). The host Cmd answers, so FWBENCH_HOST counts."""
        return self.topo.os_name == "darwin"

    # writing

    def write(self):
        if self.res is not None and not self.held:  # a refused resume leaves the file as it was
            write_fast(self.out_path, self.res)

    def write_final(self, status, error=None):
        """The guard calls this when the session did not end normally."""
        if self.res is None or self.held:
            return
        meta = self.res["meta"]
        if meta.get("status") == "complete":
            return
        reason = (getattr(error, "reason", None) or str(error).splitlines()[0]) if error else status
        if self.resuming and self.night_units == 0 and isinstance(error, HarnessError) and self.prev.get("status"):
            # A refusal at the start of a night (setup, pre-check) does not end the session.
            # The file keeps its old status and its old data, and a later resume can go on.
            self.res["frameworks"] = copy.deepcopy(self.prev["frameworks"])
            meta["status"], meta["stop_reason"] = self.prev["status"], self.prev["stop_reason"]
            self.close_night("refused", reason)
            self.res["retry_book"] = self.book.to_json() if getattr(self, "book", None) else {}
            self.write()
            return
        if status == "error" and meta.get("layout") and meta.get("nights"):
            # A harness or unexpected error is not a protocol rule stop (ADR 15.4). The data of the
            # earlier units is intact, and the layout exists, so a later resume can go on.
            status = "interrupted"
        meta["status"] = {"interrupted": "interrupted", "stopped": "stopped", "paused": "paused"}.get(status, "stopped")
        meta["stop_reason"] = reason
        meta["finished"] = lib.now_iso()
        self.close_night(meta["status"], reason)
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

    def _load_inputs(self, sha):
        """The descriptors of the session. init and resume_init both use it."""
        a = self.a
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

    def init(self):
        a = self.a
        if a.rates_from and (a.resume or self.p.quick or self.p.smoke):
            raise HarnessError("--rates-from requires a new full session", "it cannot accompany --resume, --quick, or --smoke",
                               "start a new full session with --rates-from FILE")
        repo = lib.repo_info(self.repo)
        sha = repo.get("sha") or ""
        self._load_inputs(sha)
        missing = [x for x in a.anchors if x not in self.descs]
        if missing:
            raise HarnessError(f"the anchor {', '.join(missing)} is not in --frameworks",
                               "an anchor framework runs on every night, so the session must list it",
                               "add the id to --frameworks")
        self.rate_a = load_rate_a(a.rate_a)
        self.ceilings = load_ceilings(a.ceilings)
        self.cap = int(self.ceilings.get("loadgen_open_max")) if self.ceilings and self.ceilings.get("loadgen_open_max") else a.lg_max_rate
        if a.rates_from:
            self.load_rate_source(repo)
        seed = self.rate_source["meta"]["order"]["seed"] if self.rate_source else order.seed_hex(sha)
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
                "rates": {"A": self.rate_a, "A_source": a.rate_a and Path(a.rate_a).name, "A_suggestion": {}, "cap": self.cap},
                "ceilings": self.ceilings, "label_notes": notes, "allowed_containers": list(a.allow),
                "skip": sorted(a.skip), "knobs": "default" if a.default_knobs else "winner", "w3_supported": None,
                "anchors": {"ids": list(a.anchors), "windows": ["w1_sat", "w2_sat"]},
                "step_rates": list(a.step_rates) if a.step_rates else None}
        meta["nights"] = [self.new_night(1, repo)]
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

    def rates_refused(self, reason):
        raise HarnessError("the rate source is refused", reason,
                           "use a compatible unfinished full session, or omit --rates-from and measure new rates")

    def load_rate_source(self, repo):
        """Validate the immutable inputs before any build or measurement."""
        if self.a.resume or self.p.quick or self.p.smoke:
            self.rates_refused("--rates-from requires a new full session without --resume, --quick, or --smoke")
        path = Path(self.a.rates_from)
        # Hash and parse the same bytes, so the provenance describes exactly what we import.
        try:
            raw = path.read_bytes()
            source = json.loads(raw)
        except (OSError, ValueError) as err:
            self.rates_refused(f"cannot read the source JSON: {err}")
        if not isinstance(source, dict) or not isinstance(source.get("meta"), dict):
            self.rates_refused("the source has no session metadata")
        meta = source["meta"]
        rates = meta.get("rates") or {}
        if source.get("schema") != result.SCHEMA or source.get("kind") != "session":
            self.rates_refused("the source must be a fwbench-result/1 session")
        if meta.get("status") not in ("stopped", "paused", "interrupted"):
            self.rates_refused(f"the source status is {meta.get('status')}. It must be stopped, paused, or interrupted")
        if not rates.get("frozen"):
            self.rates_refused("the source has no frozen rates")
        if meta.get("quick") or meta.get("smoke"):
            self.rates_refused("the source must use the full profile")
        machine = lib.machine_info()
        if any(machine.get(k) != (meta.get("machine") or {}).get(k) for k in ("cpu", "os")):
            self.rates_refused("the CPU name or OS name differs from the source")
        if self.topo.vm_cpus() != len((meta.get("layout") or {}).get("ms", {})):
            self.rates_refused("the vCPU count differs from the source")
        frameworks = source.get("frameworks") or {}
        if set(frameworks) != set(self.descs):
            self.rates_refused("the framework set differs from the source")
        for fid, d in self.descs.items():
            old = frameworks[fid].get("descriptor") or {}
            if old.get("sha256") != d["_sha256"]:
                self.rates_refused(f"the descriptor sha256 of {fid} differs from the source")
            if (old.get("body") or {}).get("winner") != d.get("winner"):
                self.rates_refused(f"the sweep winners of {fid} differ from the source")
        if rates.get("A") != self.rate_a:
            self.rates_refused("rate A differs from the source")
        if meta.get("knobs") != ("default" if self.a.default_knobs else "winner"):
            self.rates_refused("the knobs mode differs from the source")
        # These parameters determine the rate windows and their preparation.
        fields = ("rate_repeats", "sat_window_s", "lg_warmup_s", "warmup_chunk_s", "warmup_min_s",
                  "warmup_compare_s", "warmup_step_s", "warmup_max_s", "pause_s", "calib_window_runs", "burn_s",
                  "gate_quiet_s", "gate_timeout_s", "cool_min_s", "cool_max_s", "cool_tol", "calib_session_runs",
                  "strict", "max_reruns", "relaxed", "roles_tolerance", "roles_retry_tolerance")
        if any((meta.get("params") or {}).get(k) != getattr(self.p, k) for k in fields):
            self.rates_refused("the rate profile parameters differ from the source")
        old_cap = rates.get("cap") or (meta.get("ceilings") or {}).get("loadgen_open_max")
        if not old_cap:
            old_args = meta.get("args") or []
            old_cap = LG_MAX_RATE
            for i, arg in enumerate(old_args):
                if arg == "--lg-max-rate" and i + 1 < len(old_args):
                    old_cap = old_args[i + 1]
                elif arg.startswith("--lg-max-rate="):
                    old_cap = arg.split("=", 1)[1]
        if int(old_cap) != self.cap:
            self.rates_refused("the rate cap differs from the source")
        seed = (meta.get("order") or {}).get("seed")
        try:
            plan = order.build_plan(list(self.descs), self.a.cores, self.p, seed or "")
        except ValueError:
            self.rates_refused("the source has no valid order seed")
        rate_rounds = lambda p: next((x["rounds"] for x in p.get("phases", []) if x["name"] == "rate"), None)
        if rate_rounds(plan) != rate_rounds(source.get("plan") or {}):
            self.rates_refused("the rate rounds differ from the source plan")
        for r, rnd in enumerate(rate_rounds(plan)):
            for fid, cores in rnd:
                if not result.has_repeat(source, fid, cores, "rate_repeats", r) or not result.core_of(source, fid, cores).get("frozen"):
                    self.rates_refused(f"the source lacks complete rate units or frozen rates for {fid} c{cores}")
        sha = (meta.get("repo") or {}).get("sha") or ""
        if repo.get("dirty"):
            self.rates_refused("the current tree is dirty")
        git = fwlib.Cmd(["git", "-C", str(self.repo)])
        if len(sha) not in (40, 64) or any(c not in "0123456789abcdef" for c in sha) \
                or git("merge-base", "--is-ancestor", sha, "HEAD", check=False).returncode:
            self.rates_refused("the source harness commit is not an ancestor of HEAD")
        diff = git("diff", "--name-only", sha, "HEAD", check=False)
        if diff.returncode or any(not p.startswith(("scripts/perf/fw/runner/", "docs/")) for p in diff.stdout.splitlines()):
            self.rates_refused("the harness diff contains paths outside scripts/perf/fw/runner/ and docs/")
        self.rate_source = source
        self.rate_source_sha256 = hashlib.sha256(raw).hexdigest()

    def check_rate_dataset(self):
        if not self.rate_source:
            return
        for fid in self.descs:
            old = self.rate_source["frameworks"][fid]
            values = {n.get("seed_digests", {}).get(fid) for n in self.rate_source["meta"].get("nights", [])}
            values.discard(None)
            if not values:
                values = {old.get("seed", {}).get("digest")}
            now = self.res["frameworks"][fid].get("seed", {}).get("digest")
            if not now or values != {now}:
                self.rates_refused(f"the dataset digest of {fid} differs from the source")

    def import_rates(self):
        if not self.rate_source:
            return
        source = self.rate_source
        old_meta = source["meta"]
        for fid in self.descs:
            for cores in self.a.cores:
                old = result.core_of(source, fid, cores)
                for rep in old["rate_repeats"]:
                    result.add_repeat(self.res, fid, cores, "rate", rep)
                result.set_frozen(self.res, fid, cores, old["frozen"])
                for rec in old.get("dropped", []):
                    if rec.get("phase") == "rate":
                        result.add_dropped(self.res, fid, cores, rec)
        rates = self.res["meta"]["rates"]
        for field in ("frozen", "A_suggestion"):
            rates[field] = copy.deepcopy(old_meta["rates"].get(field))
        nights = sorted({rep["night"] for fw in source["frameworks"].values() for core in fw.get("cores", {}).values()
                         for rep in core.get("rate_repeats", []) if isinstance(rep.get("night"), int)})
        rates["source"] = {"file": Path(self.a.rates_from).name, "sha256": self.rate_source_sha256,
                           "harness_sha": old_meta["repo"]["sha"], "started": old_meta.get("started"), "nights": nights}
        rates["source_stop_reason"] = old_meta.get("stop_reason") or old_meta.get("status")
        self.write()

    # nights (ADR 0042 Amendment B)

    def iso(self, epoch):
        return datetime.datetime.fromtimestamp(epoch).astimezone().isoformat(timespec="seconds")

    def new_night(self, n, repo, calibration=None):
        deadline = self.a.deadline
        return {"n": n, "started": lib.now_iso(), "ended": None, "status": "running", "reason": None,
                "deadline": self.iso(deadline) if deadline is not None else None, "argv": list(self.a.argv),
                "harness_sha": repo.get("sha"), "dirty": bool(repo.get("dirty")), "calibration": calibration,
                "units": 0, "unit_max_s": {}, "seed_digests": {}, "expect_sha256": {}, "setup_s": None,
                "paused_containers": list(self.paused_names)}

    def nrec(self):
        """The record of the running night."""
        return self.res["meta"]["nights"][-1]

    def close_night(self, status, reason=None):
        nights = self.res["meta"].get("nights") or []
        if nights and nights[-1].get("status") == "running":
            nights[-1].update(status=status, reason=reason, ended=lib.now_iso())

    def runner_change_problems(self, base, prior, sha, dirty):
        """Why the commit `sha` cannot continue a session of `base`. `prior` is the commit of the last night."""
        git = fwlib.Cmd(["git", "-C", str(self.repo)])
        out = []
        if dirty:
            out.append("the tree is dirty")
        for old in dict.fromkeys((base, prior)):
            if len(old) not in (40, 64) or any(c not in "0123456789abcdef" for c in old) \
                    or git("merge-base", "--is-ancestor", old, sha, check=False).returncode:
                out.append(f"the session commit {old[:12]} is not an ancestor of {sha[:12]}")
        diff = git("diff", "--name-only", "--no-renames", base, sha, check=False)
        bad = [p for p in diff.stdout.splitlines()
               if p not in RUNNER_CHANGE_FILES and not p.startswith((RUNNER + "test_", "docs/"))]
        if diff.returncode:
            out.append("git cannot compare the commits")
        elif bad:
            out.append("the commits also differ in " + ", ".join(bad[:5]))
        return out

    def resume_init(self):
        """Replaces init on a resume. It changes nothing on disk until night_calibrate passes (held)."""
        a = self.a
        res = result.load(a.resume)
        meta = res["meta"]
        self.res, self.held = res, True
        problems, hints = [], []

        def bad(text, hint):
            problems.append(text)
            if hint not in hints:
                hints.append(hint)

        def refuse():
            raise HarnessError("the resume is refused", "; ".join(problems), ". ".join(hints))

        status = meta.get("status")
        if res.get("kind") != "session":
            bad(f"the file is a {res.get('kind')} result, not a session", "pass the result file of a session")
        if status not in RESUMABLE:
            bad(f"the session ended with {status} ({meta.get('stop_reason')})",
                "a stopped or complete session cannot continue. Start a new session")
        if not meta.get("nights"):
            bad("the file has no night records, so an older runner wrote it",
                "only a file from this runner version can resume. Start a new session")
        if not meta.get("layout"):
            bad("night 1 did not finish its calibration", "start a new session")
        choice = "default" if a.default_knobs else "winner"
        if choice != meta.get("knobs", "default"):
            bad("the knobs choice differs from night 1", "use the --default-knobs choice of night 1")
        if problems:
            refuse()
        repo = lib.repo_info(self.repo)
        sha, old = repo.get("sha") or "", meta.get("repo") or {}
        base = old.get("sha") or ""
        prior = (meta.get("runner_commits") or [{"sha": base}])[-1]["sha"]
        changed = sha != prior
        if changed and not a.runner_change:
            bad(f"the harness commit is {sha[:12]} and the session {'continued' if prior != base else 'started'} on {prior[:12]}",
                f"run 'git checkout {prior}' and keep the tree clean")
        elif changed or sha != base:
            for text in self.runner_change_problems(base, prior, sha, bool(repo.get("dirty"))):
                bad(f"--runner-change: {text}", f"run 'git checkout {prior}' and keep the tree clean")
            self.image_commit = base
        if bool(repo.get("dirty")) != bool(old.get("dirty")):
            bad(f"the tree is {'dirty' if repo.get('dirty') else 'clean'} and it was {'dirty' if old.get('dirty') else 'clean'} on night 1",
                "commit or discard the changes so that the tree matches night 1")
        self._load_inputs(base or sha)
        if set(self.descs) != set(res["frameworks"]):
            bad("the frameworks differ from the session", "use the frameworks of night 1")
        for fid, d in self.descs.items():
            fw = res["frameworks"].get(fid) or {}
            if fw.get("status") == "ok" and fw.get("descriptor", {}).get("sha256") != d["_sha256"]:
                bad(f"the descriptor or the app version of {fid} changed", "check out the apps of night 1")
        p_now = json.loads(json.dumps(dataclasses.asdict(self.p)))
        if p_now != meta.get("params") or meta.get("skip") != sorted(self.a.skip) or \
                (meta.get("quick"), meta.get("smoke"), meta.get("relaxed")) != (self.p.quick, self.p.smoke, bool(self.p.relaxed)):
            bad("the profile differs from night 1", "do not change the profile flags of night 1")
        seed = (meta.get("order") or {}).get("seed")
        try:
            plan = order.build_plan(list(self.descs), self.a.cores, self.p, seed)
        except ValueError:
            plan = None
        if plan is None or order.plan_digest(plan) != (meta.get("order") or {}).get("digest") or plan != res.get("plan"):
            bad("the plan differs from night 1", "use the frameworks and the cores of night 1")
        if self.topo.os_name != meta.get("host_os") or self.topo.platform.to_json() != meta.get("platform"):
            bad("the host system differs from night 1", "run the session on the machine of night 1")
        machine = lib.machine_info()
        old_machine = meta.get("machine") or {}
        if machine.get("cpu") != old_machine.get("cpu") or machine.get("os") != old_machine.get("os"):
            bad(f"the machine differs from night 1 ({machine.get('cpu')}, {machine.get('os')})",
                "run the session on the same machine and the same operating system")
        if self.topo.vm_cpus() != len(meta["layout"]["ms"]):
            bad("the Docker VM has another number of vCPUs than on night 1",
                "set Docker Desktop to the vCPU count of night 1 and run --resume again")
        if problems:
            refuse()
        # Build and preflight overwrite these values. check_same_build compares with them.
        self.prev = {"images": copy.deepcopy(meta.get("images") or {}), "binaries": copy.deepcopy(meta.get("binaries") or {}),
                     "docker": copy.deepcopy((meta.get("preflight") or {}).get("docker") or {}),
                     "ok": sorted(fid for fid, fw in res["frameworks"].items() if fw.get("status") == "ok"),
                     "status": status, "stop_reason": meta.get("stop_reason")}
        self.rate_a = (meta.get("rates") or {}).get("A")
        meta.setdefault("knobs", "default")  # older sessions measured the descriptor defaults
        self.ceilings = meta.get("ceilings")
        self.cap = (int(self.ceilings["loadgen_open_max"]) if self.ceilings and self.ceilings.get("loadgen_open_max")
                    else a.lg_max_rate)
        self.book = rules.RetryBook.from_json(res.get("retry_book"), self.p.max_reruns)
        for unit in res.get("deferred", []):
            self.book.reset_unit(self.unit_key(unit))
        self.night = len(meta["nights"]) + 1
        if changed:
            meta.setdefault("runner_commits", [{"night": 1, "sha": base}]).append({"night": self.night, "sha": sha})
            self.event("runner", f"night {self.night}: the runner commit changed from {prior[:12]} to {sha[:12]}")
        for fid, fw in res["frameworks"].items():
            if fw.get("status") != "ok":
                self.proto_stop(fid)
        done, total = result.progress(res)
        self.event("resume", f"night {self.night}: {done} of {total} units are done")

    def check_same_build(self):
        """After build() and preflight(): the images and the binaries must be those of night 1."""
        meta, prev, problems = self.res["meta"], self.prev, []
        for fid in prev["ok"]:
            if self.res["frameworks"][fid].get("status") != "ok":
                problems.append(f"{fid} does not build or does not pass the preflight now")
                continue
            old, new = prev["images"].get(fid, {}), meta["images"].get(fid, {})
            if old.get("id") and old.get("id") != new.get("id"):
                problems.append(f"the image of {fid} changed")
        for key, what in (("tools", "the tools image"), ("postgres", "the PostgreSQL image")):
            old, new = prev["images"].get(key, {}), meta["images"].get(key, {})
            if old != new:
                problems.append(f"{what} changed")
        if prev["binaries"] != meta.get("binaries"):
            problems.append("a tool binary (loadgen, monitor, or calib) changed")
        new_docker = (meta.get("preflight") or {}).get("docker") or {}
        for key in ("server_version", "kernel"):
            if prev["docker"].get(key) != new_docker.get(key):
                problems.append(f"the Docker {key.replace('_', ' ')} changed")
        if problems:
            raise HarnessError("the resume is refused", "; ".join(problems),
                               "build the same commit with the same Docker engine, or start a new session")
        meta["images"], meta["binaries"] = prev["images"], prev["binaries"]

    def night_calibrate(self):
        """Night 2 and later. The pool vCPUs must match night 1 within the tolerance. The roles stay."""
        meta = self.res["meta"]
        self.topo.refuse_if_busy(self.allowed_now())
        if self.guard is not None:
            self.guard.armed = True
        layout = fwlib.Layout.from_json(meta["layout"])
        ncpu = self.topo.vm_cpus()
        self.work.mkdir(parents=True, exist_ok=True)
        self.topo.layout_file.write_text(json.dumps({"vcpus": ncpu, "runs": self.p.calib_session_runs,
                                                     "smoke": layout.smoke, "layout": layout.to_json()}, indent=1))
        pool = layout.app + layout.pg + layout.lg
        t0, attempts = self.clock.time(), 0
        while True:
            attempts += 1
            now = self.topo.calibrate(0, self.p.calib_session_runs, cpus=pool)
            offenders = fwlib.calibration_offenders(layout.ms, now, pool, layout.tolerance)
            if not offenders:
                break
            if self.clock.time() - t0 >= self.p.cool_max_s:
                text = ", ".join(f"vCPU {v}: " + (f"{d:+.1f} percent" if d is not None else "no time") for v, d in offenders)
                raise HarnessError(f"the calibration of night {self.night} does not match night 1",
                                   f"{text} after {attempts} attempts",
                                   "close other applications and let the machine cool down. Restart Docker Desktop, "
                                   "because the vCPU speeds can change. Run --resume again. "
                                   "If it keeps failing, start a new session")
            self.say(f"calibration: {len(offenders)} vCPUs differ from night 1. Wait {CAL_RETRY_S} s and try again")
            self.clock.sleep(CAL_RETRY_S)
        if attempts > 1:
            self.event("calibration", f"night {self.night}: the calibration passed on attempt {attempts}")
        diffs = [abs(now[v] - layout.ms[v]) / layout.ms[v] * 100 for v in pool]
        cal = {"ms": {str(v): now[v] for v in pool}, "max_diff_pct": round(max(diffs, default=0.0), 3),
               "offenders": [], "attempts": attempts}
        # The commit point. The file changes here for the first time.
        self.layout = layout
        self.prev["frameworks"] = copy.deepcopy(self.res["frameworks"])
        nights = meta["nights"]
        for old in nights:
            if old.get("status") == "running":  # the runner ended with no record (a kill or a power loss)
                old.update(status="interrupted", reason="the runner ended with no record", ended=old.get("ended") or lib.now_iso())
        bak = self.out_path.with_name(f"{self.out_path.name}.night{self.night - 1}.bak")
        shutil.copyfile(self.out_path, bak)
        nights.append(self.new_night(self.night, lib.repo_info(self.repo), cal))
        meta["status"], meta["stop_reason"], meta["finished"] = "running", None, None
        self.held = False
        self.write()

    # the containers of --pause-container

    def pause_others(self):
        """Stops the named containers before the preflight. The cleanup of the guard starts them again."""
        names = list(dict.fromkeys(self.a.pause_containers))
        if not names:
            return
        if self.guard is not None:
            self.guard.hooks.append(self.restart_paused)
        state = {}
        for name in names:
            res = self.docker("container", "inspect", "--format", "{{.State.Running}}", name, check=False)
            if res.returncode != 0:
                raise HarnessError(f"the container {name} does not exist", "--pause-container can stop only a container that exists",
                                   "run 'docker ps -a' to see the names, then pass an existing name to --pause-container")
            state[name] = res.stdout.strip() == "true"
        for name in names:
            if not state[name]:
                self.say(f"pause-container: {name} is not running, so it stays as it is")
                continue
            # Record the name first. If docker stop fails halfway, the cleanup still starts it again.
            self.paused_names.append(name)
            self.docker("stop", name)
            self.say(f"pause-container: stopped {name}. It starts again at the end of the session")
        if self.paused_names:
            if not self.held:  # a resume records the names at its commit point
                self.nrec()["paused_containers"] = list(self.paused_names)
                self.write()

    def restart_paused(self):
        """Starts the containers that this session stopped. It never raises. It is safe to call twice."""
        for name in list(self.paused_names):
            try:
                self.docker("start", name)
            except HarnessError as err:
                self.restart_failed.append(name)
                self.out(f"cleanup: cannot start {name}: {err.what}: {err.why}\nTry: run 'docker start {name}'")
            self.paused_names.remove(name)

    # the deadline

    def room(self, est_s, what):
        """Raises SessionPaused when a unit of est_s seconds does not end before the deadline."""
        if self.a.deadline is None:
            return
        left = self.a.deadline - self.clock.time()
        if left < est_s + PAUSE_RESERVE_S:
            raise SessionPaused(f"deadline {self.iso(self.a.deadline)}; next unit {what}")

    def estimate(self, key, static_s):
        """1.25 times the longest time seen for this kind of unit on any night, else the static bound."""
        seen = [n.get("unit_max_s", {}).get(key) for n in self.res["meta"].get("nights", [])]
        seen = [x for x in seen if x]
        return UNIT_MARGIN * max(seen) if seen else static_s

    @contextlib.contextmanager
    def slot(self, kind, static_s, what):
        """One unit: check the room, run the body, and record the time. A unit is never killed."""
        est = self.estimate(kind, static_s)
        self.room(est, what)
        t0 = self.clock.time()
        yield
        took = self.clock.time() - t0
        rec = self.nrec()
        rec["units"] += 1
        self.night_units += 1
        rec["unit_max_s"][kind] = max(rec["unit_max_s"].get(kind, 0), round(took, 1))
        if self.a.deadline is not None and took > est:
            self.event("deadline", f"{what} took {took - est:.0f} s more than its estimate")
        self.write()

    def repeat_static(self, windows):
        p = self.p
        return (p.cool_max_s + p.warmup_max_s + REPEAT_FIXED_S + sum(w["length_s"] for w in windows)
                + len(windows) * (p.pause_s + WINDOW_FIXED_S))

    def done(self, fid, cores, key, index):
        """True when the result has this unit. A resume skips it."""
        return result.has_repeat(self.res, fid, cores, key, index)

    @staticmethod
    def unit_key(unit):
        return (unit["fid"], unit["cores"], unit["phase"], unit["index"])

    def execute_unit(self, phase, fid, cores, index):
        """Run one complete unit. Keep dropped attempts, but publish no partial unit on deferral."""
        d = self.descs[fid]
        key = (fid, cores, phase, index)
        label = f"r{index}" if phase in ("rate", "measured") else str(index)
        what = f"{fid} c{cores} {phase} {label}"
        windows = None
        if phase in ("rate", "measured", "anchor"):
            windows = rules.windows_for("measured" if phase == "measured" else "rate",
                                        getattr(self, "frozen", {}).get((fid, cores)), self.workloads(d), self.p)
            kind, static = f"{phase}:{len(windows)}", self.repeat_static(windows)
        elif phase == "sustainable":
            kind = phase
            static = self.repeat_static([{"length_s": self.p.sweep_window_s}] * len(self.p.sweep_pcts))
        elif phase == "starts":
            kind, static = phase, REPEAT_FIXED_S + (self.p.start_warmups + self.p.start_samples) * START_S
        else:
            kind, static = phase, (1 + self.p.repeats) * self.repeat_static([{"length_s": self.p.sat_window_s}])
        pending_exit = None
        with self.slot(kind, static, what):
            self.say(what)
            try:
                if windows is not None:
                    status = self.run_repeat(d, cores, phase, index, windows)
                    if status != "ok":
                        if not self.live(fid):
                            self.res["deferred"] = [u for u in self.res.get("deferred", []) if u["fid"] != fid]
                        return
                elif phase == "sustainable":
                    own = (self.frozen.get((fid, cores)) or {}).get("W2", {}).get("own")
                    result.set_sustainable(self.res, fid, cores, self.proto.sustain(d, cores, own))
                elif phase == "starts":
                    rec = self.proto.starts(d, cores)
                    result.set_starts(self.res, fid, cores, rec.pop("samples_ms"), rec.pop("warmup_ms"), extra=rec)
                else:
                    rec = self.proto.w3(d, cores)
                    self.proto.restore(d)
                    self.res["w3"].update(status="run", reason=None)
                    self.res["w3"].setdefault("frameworks", {}).setdefault(fid, {})[str(cores)] = rec
            except protocol.UnitDeferred as deferred:
                count = self.book.defer_unit(key)
                units = self.res.setdefault("deferred", [])
                existing = next((u for u in units if self.unit_key(u) == key), None)
                rec = dict(phase=phase, fid=fid, cores=cores, index=index, night=self.night,
                           reason=deferred.reason, count=count)
                if existing is None:
                    units.append(rec)
                else:
                    existing.update(rec)
                self.res["retry_book"] = self.book.to_json()
                self.write()
                self.deferred_streak += 1
                if count >= rules.MAX_DEFERRALS and phase in ("rate", "anchor"):
                    pending_exit = SessionPaused(f"{what}: deferred {count} times (limit {rules.MAX_DEFERRALS})")
                elif self.deferred_streak >= 4:
                    pending_exit = SessionPaused("noisy night: 4 units in a row were deferred")
            else:
                self.deferred_streak = 0
                self.res["deferred"] = [u for u in self.res.get("deferred", []) if self.unit_key(u) != key]
                self.res["retry_book"] = self.book.to_json()
        if pending_exit is not None:
            raise pending_exit

    def waits(self, phase, fid, cores, index):
        """Amendment G: a unit at the deferral limit runs only at the end of its phase, after all other units."""
        return any(self.unit_key(u) == (fid, cores, phase, index) and u["count"] >= rules.MAX_DEFERRALS
                   for u in self.res.get("deferred", []))

    def retry_deferred(self, phase):
        """Try each pending unit once after the phase. Fewest deferrals first, so that a pause starves no unit."""
        for unit in sorted(self.res.get("deferred", []), key=lambda u: u["count"]):
            if unit["phase"] != phase:
                continue
            if not self.live(unit["fid"]):
                self.res["deferred"] = [u for u in self.res.get("deferred", []) if self.unit_key(u) != self.unit_key(unit)]
                continue
            self.book.reset_unit(self.unit_key(unit))
            self.execute_unit(phase, unit["fid"], unit["cores"], unit["index"])

    def pause(self, reason):
        """The night ends at the deadline. The file is valid, the report shows what is done."""
        meta = self.res["meta"]
        if self.night_units == 0:
            self.event("deadline", "no unit fitted before the deadline")
        meta["status"], meta["stop_reason"], meta["finished"] = "paused", reason, None
        self.close_night("paused", reason)
        self.res["retry_book"] = self.book.to_json()
        try:
            result.aggregate(self.res)
        except Exception as err:  # noqa: BLE001 - a partial result must still reach the disk
            self.res["events"].append({"t": lib.now_iso(), "kind": "aggregate", "detail": str(err)})
        self.write()
        from fw.runner import fwreport

        try:
            fwreport.main(self.out_path, self.out_path.with_suffix(".md"), echo=False)
        except Exception as err:  # noqa: BLE001 - the partial report is a help, not a duty
            self.say(f"the partial report failed: {err}")
        done, total = result.progress(self.res)
        self.say(f"paused: {self.night_units} units ran tonight, and {done} of {total} units of the plan are done ({reason}).")
        return 4

    def anchors(self):
        """One closed-window repeat of each anchor framework and core count, at placement A (Amendment B.2)."""
        ids = (self.res["meta"].get("anchors") or {}).get("ids") or []
        if not ids:
            return
        done, total = result.progress(self.res)
        if done >= total and not any(u["phase"] == "anchor" for u in self.res.get("deferred", [])):
            return
        index = 2 * (self.night - 1)  # an even index gives placement A on every night. night = index // 2 + 1
        pairs = [[fid, cores] for fid in ids for cores in self.a.cores]
        for fid, cores in order.shuffle(pairs, self.res["meta"]["order"]["seed"], f"anchor{self.night}", 0):
            d = self.descs[fid]
            if not self.live(fid) or self.done(fid, cores, "anchors", index):
                continue
            self.execute_unit("anchor", fid, cores, index)
        self.retry_deferred("anchor")

    def night_reference(self):
        """The anchors of this night give the reference of its later windows (Amendment H).

        The tolerances stay. The layout of night 1 stays in the result, and the drift checks still use it.
        """
        pool = self.layout.app + self.layout.pg + self.layout.lg
        reps = [rep for fw in self.res["frameworks"].values() for core in (fw.get("cores") or {}).values()
                for rep in core.get("anchors", []) if rep.get("night") == self.night]
        ref = rules.night_reference(reps, self.layout.ms, pool)
        self.nrec()["reference"] = ref
        if ref is None:
            self.event("calibration", f"night {self.night}: no anchor reference. The windows use the calibration of night 1")
        else:
            ms = {**self.layout.ms, **{int(v): t for v, t in ref["ms"].items()}}
            self.proto.layout = dataclasses.replace(self.layout, ms=ms)
            self.event("calibration", f"night {self.night}: the anchors give the reference. "
                       f"The largest difference to night 1 is {ref['max_diff_pct']:.1f} percent")
        self.write()

    # S2

    def build(self):
        meta = self.res["meta"]
        builds = {d["image"].get("build") for d in self.descs.values()}
        if builds & set(dsc.BUILDS):
            b = self.builder or spinupimg.Builder(self.repo, self.work, self.docker, jobs=self.a.jobs, out=self.out,
                                                  platform=self.topo.platform, commit=self.image_commit)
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
        if self.image_commit:  # Go stamps the commit into a binary, so a new build has another digest
            self.say(f"tools: using the calib, monitor, and loadgen binaries of {self.image_commit[:12]}")
        else:
            self.say(f"tools: building calib, monitor, and loadgen (GOFLAGS -p={self.a.jobs})")
        self.topo.build_tools(force=not self.image_commit, jobs=self.a.jobs)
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
            if not d.get("_image") or self.res["frameworks"][d["id"]]["status"] != "ok":
                continue  # a framework that failed on an earlier night stays failed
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

    def calibrate_rate_source(self):
        """Keep the source roles and measure all vCPUs for this session's baseline."""
        layout = fwlib.Layout.from_json(self.rate_source["meta"]["layout"])
        pool = layout.app + layout.pg + layout.lg
        ncpu, runs = self.topo.vm_cpus(), self.p.calib_session_runs
        self.say(f"calibration: {ncpu} vCPUs, {runs} runs each, one vCPU at a time")
        t0, attempts = self.clock.time(), 0
        while True:
            attempts += 1
            try:
                now = self.topo.calibrate(ncpu, runs)
            except BaseException:
                self.topo.down()
                raise
            offenders = fwlib.calibration_offenders(layout.ms, now, pool, layout.tolerance)
            if not offenders:
                break
            if self.clock.time() - t0 >= self.p.cool_max_s:
                text = ", ".join(f"vCPU {v}: " + (f"{d:+.1f} percent" if d is not None else "no time") for v, d in offenders)
                self.rates_refused(f"the pool calibration differs from the rate source: {text} after {attempts} attempts")
            self.say(f"calibration: {len(offenders)} vCPUs differ from the rate source. Wait {CAL_RETRY_S} s and try again")
            self.clock.sleep(CAL_RETRY_S)
        max_diff = max((abs(now[v] - layout.ms[v]) / layout.ms[v] * 100 for v in pool), default=0.0)
        layout = dataclasses.replace(layout, ms=now, median_ms=statistics.median(now.values()))
        self.work.mkdir(parents=True, exist_ok=True)
        self.topo.layout_file.write_text(json.dumps({"vcpus": ncpu, "runs": runs, "smoke": layout.smoke,
                                                     "layout": layout.to_json()}, indent=1))
        self.topo.print_layout(layout)
        for first, second in layout.shared:
            self.say(f"warning: the roles {first} and {second} share a physical core (thread siblings). "
                     "A headline run needs roles on whole physical cores")
        self.event("calibration", f"the roles come from the rate source. Calibration passed after {attempts} "
                   f"attempt{'s' if attempts != 1 else ''}. "
                   f"The largest pool difference is {max_diff:.3f} percent")
        return layout

    def calibrate(self):
        meta = self.res["meta"]
        # The guard stays disarmed until this check passed: before it, a fwbench- container can
        # belong to another session, and a refusal or an early error must leave it alone.
        self.topo.refuse_if_busy(self.allowed_now())
        if self.guard is not None:
            self.guard.armed = True
        try:
            if self.rate_source:
                layout = self.calibrate_rate_source()
            else:
                layout = self.topo.session_calibration(self.p.calib_session_runs, busy_check=False,
                                                       tolerance=self.p.roles_tolerance, smoke=self.p.smoke,
                                                       cores=max(self.a.cores))
        except HarnessError as err:
            if self.rate_source or self.p.roles_retry_tolerance is None:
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
        self.proto = EarlyOverloadProtocol(self.docker, self.host, self.topo, self.pg, self.tools, self.clock, self.p,
                                           self.layout, self.res, self.book, out=self.out, allow=self.a.allow,
                                           noise_factory=self.noise_factory, ceilings=self.ceilings, write=self.write,
                                           vm_re=self.a.vm_process, guard=self.guard, os_name=self.topo.os_name,
                                           step_rates=self.a.step_rates)
        self.proto.stopped |= self.stopped()
        if self.res["kind"] == "session":
            for fid, d in self.descs.items():
                if fid in self.proto.stopped:
                    continue
                for cores in self.a.cores:
                    point = dsc.winner_point(d, cores) if meta["knobs"] == "winner" else None
                    self.proto.points[(fid, cores)] = point
                    result.set_applied(self.res, fid, cores, {
                        "point": point["id"] if point else None,
                        "knobs": point["knobs"] if point else d["knobs"],
                        "connections": point["connections"] if point else d["connections"],
                        "source": "winner" if point else "default"})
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
            if self.setup(d) is not False:  # a reseed in the middle of a night is not a new dataset
                self.check_night_dataset("seed_digests", fid, self.res["frameworks"][fid].get("seed", {}).get("digest"), "dataset")

    def check_night_dataset(self, key, fid, value, what):
        """Records the value in the night record. On night 2 and later it must equal the value of night 1."""
        self.nrec()[key][fid] = value
        first = self.res["meta"]["nights"][0].get(key, {}).get(fid)
        if self.night > 1 and value and first and value != first:
            raise HarnessError(f"the {what} of {fid} differs from night 1", f"{value[:16]} now and {first[:16]} on night 1",
                               "use the same seed tool and the same reference expect file, or start a new session")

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
                try:
                    status = self.proto.repeat(d, cores, "precheck", 0, [], attempt=attempt, record=False)
                except protocol.UnitDeferred as deferred:
                    raise SessionPaused(deferred.reason) from None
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
            self.check_night_dataset("expect_sha256", fid, pre["expect_sha256"], "expect file")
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
                if not self.live(fid) or self.done(fid, cores, "rate_repeats", r):
                    continue
                self.execute_unit("rate", fid, cores, r)
        self.retry_deferred("rate")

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
        if (meta["rates"] or {}).get("frozen"):  # frozen on an earlier night: never compute them again
            for cores in self.a.cores:
                for fid in self.descs:
                    frozen = result.core_of(self.res, fid, cores).get("frozen")
                    if self.live(fid) and frozen:
                        self.frozen[(fid, cores)] = frozen
            return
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
        nights = {rep["night"] for fw in self.res["frameworks"].values() for core in fw.get("cores", {}).values()
                  for rep in core.get("rate_repeats", []) if isinstance(rep.get("night"), int)}
        meta["rates"]["frozen"] = {"night": self.night, "rate_nights": sorted(nights)}
        self.check_winners()
        self.write()

    def check_winners(self):
        """Checks the W2 saturation ratios once, with the rate windows that freeze() used."""
        checks, reasons, outcomes = {}, set(), []
        spinup = self.descs.get("spinup") or {}
        for fid, d in self.descs.items():
            checks[fid] = {}
            for cores in self.a.cores:
                c = str(cores)
                winner = (d.get("winner") or {}).get(c) or {}
                reference = (spinup.get("winner") or {}).get(c) or {}
                rec = {"point": winner.get("point"), "ref_ratio": None, "main_ratio": None,
                       "diff": None, "passed": None, "reason": None}
                reason = None
                if self.res["meta"]["knobs"] == "default":
                    reason = "--default-knobs"
                elif "winner" in self.a.skip:
                    reason = "--skip winner"
                elif fid == "spinup":
                    reason = "reference"
                elif not winner:
                    reason = "no sweep winner"
                elif not winner.get("saturation"):
                    reason = "winner has no saturation"
                elif not spinup:
                    reason = "spinup is not in the session"
                elif not reference.get("saturation"):
                    reason = "spinup has no winner saturation"
                else:
                    own = self.sat_values(fid, cores).get("W2", [])
                    base = self.sat_values("spinup", cores).get("W2", [])
                    if not own:
                        reason = f"no kept W2 saturation for {fid}"
                    elif not base:
                        reason = "no kept W2 saturation for spinup"
                    else:
                        ref = winner["saturation"] / reference["saturation"]
                        now = statistics.median(own) / statistics.median(base)
                        rec.update(ref_ratio=ref, main_ratio=now, diff=abs(now - ref) / ref,
                                   passed=rules.ratio_holds(ref, now))
                        outcomes.append(rec["passed"])
                rec["reason"] = reason
                if reason:
                    reasons.add(reason)
                checks[fid][c] = rec
        self.res["winner_check"] = checks
        if outcomes:
            note = (f"winner check: {sum(outcomes)} of {len(outcomes)} rows pass "
                    "(W2 saturation ratio to spinup, 5 percent)")
            if reasons:
                note += ". No check: " + ", ".join(sorted(reasons))
        else:
            note = "winner check: not run (" + ", ".join(sorted(reasons)) + ")"
        self.res["meta"]["label_notes"].append(note)

    def measured(self):
        rounds = self.rounds("measured")
        middle = math.ceil(len(rounds) / 2)
        for r, rnd in enumerate(rounds):
            for fid, cores in rnd:
                d = self.descs[fid]
                if not self.live(fid) or self.done(fid, cores, "repeats", r):
                    continue
                if not self.waits("measured", fid, cores, r):
                    self.execute_unit("measured", fid, cores, r)
            if r + 1 == middle and "middle" in self.p.drift_points and len(rounds) > 1 \
                    and not self.res["meta"]["calibration"].get("middle"):
                self.drift_unit("middle")
        self.retry_deferred("measured")

    def drift_unit(self, point):
        with self.slot("drift", DRIFT_EST_S, f"drift {point}"):
            self.drift(point)
            self.deferred_streak = 0

    def sustainable(self):
        if "sustainable" in self.a.skip:
            return
        for rnd in self.rounds("sustainable"):
            for fid, cores in rnd:
                d = self.descs[fid]
                if not self.live(fid) or "W2" not in d["workloads"] or result.sustain_done(self.res, fid, cores):
                    continue
                if not self.waits("sustainable", fid, cores, "sweep"):
                    self.execute_unit("sustainable", fid, cores, "sweep")
        self.retry_deferred("sustainable")

    def starts(self):
        if "starts" in self.a.skip:
            return
        for rnd in self.rounds("starts"):
            for fid, cores in rnd:
                if not self.live(fid) or result.core_of(self.res, fid, cores).get("starts") is not None:
                    continue
                if not self.waits("starts", fid, cores, "series"):
                    self.execute_unit("starts", fid, cores, "series")
        self.retry_deferred("starts")

    def w3(self):
        if "w3" in self.a.skip:
            self.res["w3"] = {"status": "not run", "reason": "--skip w3"}
            return
        if not self.res["meta"].get("w3_supported"):
            self.res["w3"] = {"status": "not run",
                              "reason": "the load generator has no -method and -body-file options (design risk R1)"}
            return
        for rnd in self.rounds("starts"):
            for fid, cores in rnd:
                d = self.descs[fid]
                if not self.live(fid) or "W3" not in d["workloads"] or result.w3_done(self.res, fid, cores):
                    continue
                if not self.waits("w3", fid, cores, "run"):
                    self.execute_unit("w3", fid, cores, "run")
        self.retry_deferred("w3")
        if not (self.res["w3"].get("frameworks") or {}) and not any(u["phase"] == "w3" for u in self.res.get("deferred", [])):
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
        self.close_night("complete")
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
        # The tuning command has no night plan or resume path. Keep its existing rule stop.
        try:
            return self._sweep(time_box_s)
        except protocol.UnitDeferred as deferred:
            raise SessionStopped(deferred.reason) from None
        except SessionPaused as paused:  # the pre-check pauses a night, and a sweep has no night
            raise SessionStopped(paused.reason) from None

    def _sweep(self, time_box_s):
        """The tuning sweep of ADR 0042 section 16.

        Each point gets one W2 saturation window, then the sustainable steps of that saturation
        with the knobs of the point. The score of a point is its sustainable rate (ADR 16.4).
        """
        self.init()
        self.res["kind"] = "sweep"
        self.res["meta"]["knobs"] = "default"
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
                if self.a.step_rates:
                    self.res["sweeps"][fid][str(cores)]["fixed_steps"] = list(self.a.step_rates)
                self.write()
        self.res["retry_book"] = self.book.to_json()
        self.res["meta"]["status"], self.res["meta"]["finished"] = "complete", lib.now_iso()
        self.write()
        return 0

    def run(self):
        """One night of a session. Returns 0, 3 (a framework stopped), or 4 (paused at the deadline)."""
        try:
            return self._night()
        except SessionPaused as paused:
            return self.pause(paused.reason)
        finally:
            if self.guard is None:  # with a guard, its cleanup starts the paused containers
                self.restart_paused()

    def check_deadline_start(self):
        if self.a.deadline is None:
            return
        left = self.a.deadline - self.clock.time()
        if left < NIGHT_MIN_S:
            raise HarnessError("the deadline is too near", f"only {max(0, int(left))} s are left, and a night needs setup time "
                               f"(at least {NIGHT_MIN_S} s)", "pass a later --deadline")

    def check_night_frameworks(self):
        """A framework that was ok when the night began must still be ok. If not, the night is refused."""
        for fid in self.prev.get("ok", []):
            fw = self.res["frameworks"][fid]
            if fw.get("status") != "ok":
                detail = (fw.get("failure") or {}).get("detail") or fw.get("status")
                raise HarnessError(f"{fid} failed at the start of night {self.night}", str(detail)[:300],
                                   "run --resume again. If it fails again, read the events of the result file")

    def _night(self):
        if self.a.rates_from and (self.a.resume or self.p.quick or self.p.smoke):
            self.rates_refused("--rates-from requires a new full session without --resume, --quick, or --smoke")
        self.check_deadline_start()
        resume = bool(self.a.resume)
        if resume:
            self.resume_init()
        else:
            self.init()
        self.build()
        self.pause_others()
        self.preflight()
        if resume:
            self.check_same_build()
            self.night_calibrate()
        else:
            self.calibrate()
        self.base()
        self.proto.night = self.night
        t0 = self.clock.time()
        self.setup_all()
        self.check_rate_dataset()
        self.precheck()
        if resume:
            self.check_night_frameworks()
        self.nrec()["setup_s"] = round(self.clock.time() - t0, 1)
        self.write()
        self.import_rates()
        self.anchors()
        self.night_reference()
        self.rate_round()
        if any(u["phase"] == "rate" for u in self.res.get("deferred", [])):
            raise SessionPaused("deferred units wait for the next night")
        self.freeze()
        self.measured()
        self.sustainable()
        self.starts()
        self.w3()
        if self.res.get("deferred"):
            raise SessionPaused("deferred units wait for the next night")
        if "end" in self.p.drift_points and not self.res["meta"]["calibration"].get("end"):
            self.drift_unit("end")
        self.finish()
        return 0 if all(fw["status"] == "ok" for fw in self.res["frameworks"].values()) else 3


__all__ = ["Args", "Session", "os", "window"]
