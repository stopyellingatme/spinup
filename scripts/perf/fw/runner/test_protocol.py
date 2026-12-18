"""Tests of the protocol steps with fakes.py (design sections 4 and 9)."""

import json
import shutil
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from fw.harness import fwlib
from fw.harness.fwlib import HarnessError
from fw.runner import guard, protocol, result, rules
from fw.runner import window as window_mod
from fw.runner.test_session import APPS, make, run_guarded

FAST = ["sustainable", "starts", "w3"]
STRICT = {"rate_repeats": 1, "repeats": 1, "calib_session_runs": 1, "calib_window_runs": 1}


def session(test, **kw):
    tmp = tempfile.TemporaryDirectory()
    test.addCleanup(tmp.cleanup)
    kw.setdefault("cores", (1,))
    kw.setdefault("skip", FAST)
    s, st = make(tmp.name, **kw)
    rc, _ = run_guarded(s)
    return s, st, rc


def find(calls, *needles, start=0):
    for i in range(start, len(calls)):
        if all(n in " ".join(calls[i]) for n in needles):
            return i
    return -1


def has_key(value, keys):
    if isinstance(value, dict):
        return any(k in keys and v is not None for k, v in value.items()) or any(has_key(v, keys) for v in value.values())
    if isinstance(value, list):
        return any(has_key(v, keys) for v in value)
    return False


def loadgen_calls(st):
    return [c for c in st["calls"] if c[:3] == ["exec", fwlib.LG, f"{fwlib.BIN_MOUNT}/loadgen"] and "-h" not in c]


class StepOrderTest(unittest.TestCase):
    def test_window_steps(self):
        s, st, rc = session(self)
        self.assertEqual(rc, 0)
        calls = st["calls"]
        burn = find(calls, "run", "--name", fwlib.BURN)  # W3: the burn check of the first window
        calib = find(calls, "fwbench-calib-", start=burn)  # W3: the calibration before
        before = find(calls, "pg_stat_statements_reset()", start=calib)  # W4
        lg = find(calls, "loadgen", "-warmup 0s", start=before)  # W6
        ticks = find(calls, "cat /proc/[0-9]*/stat", start=lg)  # W7
        after = find(calls, "pg_stat_statements", start=ticks)  # W9
        monitor = find(calls, "logs", "--tail", fwlib.MONITOR, start=after)  # W10
        calib_after = find(calls, "fwbench-calib-", start=monitor)  # W11
        inspect = find(calls, "inspect", fwlib.APP, start=calib_after)  # W12
        steps = [burn, calib, before, lg, ticks, after, monitor, calib_after, inspect]
        self.assertGreater(burn, 0)
        self.assertNotIn(-1, steps)
        self.assertEqual(steps, sorted(steps))
        between = [" ".join(c) for c in calls[before + 1:lg]]
        self.assertFalse([c for c in between if "psql" in c and "-U postgres" in c], "no admin psql between W4 and W6")

    def test_no_window_starts_before_the_postgres_settle_time(self):
        s, st, _ = session(self)
        windows = [w for r in s.res["frameworks"]["fakeapp"]["cores"]["1"]["rate_repeats"] for w in r["windows"]]
        self.assertGreater(windows[0]["gate"]["pg_settle_s"], 0)  # the fake reaches the first window early
        pg_start = window_mod.parse_docker_time(s.res["meta"]["pg_started_at"])
        self.assertGreaterEqual(windows[0]["lg"]["start_ns"] - pg_start, protocol.PG_SETTLE_S * 10**9)

    def test_setup_and_migration_use_the_system_cpuset(self):
        s, st, _ = session(self)
        system = f"--cpuset-cpus={fwlib.cpuset_str(s.layout.system)}"
        migrate = next(c for c in st["calls"] if c[:1] == ["run"] and "fwbench-migrate" in c)
        self.assertIn(system, migrate)
        apps = [c for c in st["calls"] if c[:1] == ["run"] and fwlib.APP in c]
        self.assertIn(system, apps[0])  # the setup app
        self.assertNotIn(system, apps[-1])  # a measured start

    def test_loadgen_args(self):
        s, st, _ = session(self)
        windows = [c for c in loadgen_calls(st) if "-warmup" in c and "0s" in c]
        self.assertTrue(windows)
        for c in windows:
            cookie = c[c.index("-cookie-file") + 1] if "-cookie-file" in c else None
            if cookie:
                self.assertTrue(cookie.startswith("/fwdata/"), cookie)
        w2 = [c for c in windows if "-expect-file" in c]
        self.assertTrue(w2)
        opened = [c for c in windows if "-rate" in c]
        self.assertTrue(opened)
        for c in opened:
            rate = float(c[c.index("-rate") + 1])
            length = float(c[c.index("-d") + 1].rstrip("s"))
            self.assertEqual(length, s.p.quick_window_s if s.p.quick else rules.open_window_s(rate, s.p))
        closed = [c for c in windows if "-rate" not in c]
        self.assertTrue(all(c[c.index("-d") + 1] == f"{s.p.quick_window_s:g}s" for c in closed))


class FaultTest(unittest.TestCase):
    def test_loadgen_without_json_recreates_fwbench_lg(self):
        s, st, rc = session(self, state={"lg_fail": [6]})
        self.assertEqual(rc, 0)
        lg_runs = [c for c in st["calls"] if c[:1] == ["run"] and fwlib.LG in c]
        self.assertEqual(len(lg_runs), 2)
        self.assertTrue(any("gave no result" in e["detail"] for e in s.res["events"]))

    def test_exit_1_with_json_is_parsed(self):
        s, st, rc = session(self, quick=False, params=STRICT, state={"oom": list(range(3, 60))})
        self.assertEqual(rc, 0)
        dropped = s.res["frameworks"]["fakeapp"]["cores"]["1"]["dropped"]
        windows = [d["window_record"] for d in dropped if d.get("window_record")]
        self.assertTrue(windows)
        self.assertTrue(all(w["lg"] is not None and w["lg"]["window_failed"] for w in windows))

    def test_oom_reruns_the_repeat_then_labels_memory_limit(self):
        s, st, rc = session(self, quick=False, params=STRICT, state={"oom": list(range(3, 60))})
        self.assertEqual(rc, 0)
        dropped = s.res["frameworks"]["fakeapp"]["cores"]["1"]["dropped"]
        self.assertTrue(dropped)
        self.assertTrue(all(d["failure"]["class"] == "memory" for d in dropped), dropped)
        self.assertIn("memory limit", json.dumps(s.res["retry_book"]))
        self.assertTrue(any(e["action"].startswith("keep_with_label:memory limit")
                            for e in s.res["retry_book"]["entries"]))

    def test_conformance_failure_stops_the_framework_without_numbers(self):
        s, st, rc = session(self, state={"conformance_fail": [1]})
        self.assertIsInstance(rc, guard.SessionStopped)  # fakeapp is the reference
        fw = s.res["frameworks"]["fakeapp"]
        self.assertEqual(fw["status"], "conformance_failed")
        self.assertEqual(fw["failure"]["step"], "conformance")
        self.assertFalse(has_key(fw, {"rps", "saturation", "p99"}))
        self.assertFalse(loadgen_calls(st))

    def test_foreign_container_fails_the_gate(self):
        s, st, rc = session(self, state={"foreign_at": 2})
        windows = [w for r in s.res["frameworks"]["fakeapp"]["cores"]["1"]["repeats"] for w in r["windows"]]
        self.assertTrue(windows)
        self.assertTrue(all(w["gate"]["foreign"] == ["intruder"] for w in windows))
        self.assertTrue(all(w["checks"]["gate"] is False for w in windows))
        self.assertNotIn("intruder", [c[-1] for c in st["calls"] if c[:1] == ["rm"]])

    def test_postgres_restart_stops_the_session(self):
        s, st, rc = session(self, state={"pg_restart_at": 6})
        self.assertIsInstance(rc, guard.SessionStopped)
        self.assertIn("restarted", str(rc))
        self.assertEqual(s.res["meta"]["status"], "stopped")
        self.assertEqual(st["containers"], {})

    def test_an_old_seed_triggers_a_reseed(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        s, st = make(tmp.name, cores=(1,), skip=FAST)
        orig = s.setup

        def setup(d):
            d["session_lifetime_s"] = 2  # the seed is old after 1 s of the fake clock
            return orig(d)

        s.setup = setup
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 0)
        self.assertTrue(any(e["kind"] == "reseed" for e in s.res["events"]))
        self.assertTrue(s.res["frameworks"]["fakeapp"]["seed"]["reseeded_at"])


def after_base(s, change):
    """Calls change(proto) after S6 creates the protocol."""
    orig = s.base

    def base():
        orig()
        change(s.proto)

    s.base = base


def mark_noise(n, prefix="sustain_"):
    """Gives the first n windows whose name starts with prefix a noise failure."""
    def change(proto):
        orig, count = proto.window, {"n": 0}

        def window(d, cores, cpus, w, *args):
            rec = orig(d, cores, cpus, w, *args)
            if w["name"].startswith(prefix) and count["n"] < n:
                count["n"] += 1
                rec["checks"]["noise"] = False
                rec["failure"] = rules.first_failure(rec["checks"])
            return rec

        proto.window = window
    return change


def apps_dir(test, change):
    """A copy of testdata/b with the descriptor of fakeapp changed. Returns the apps directory."""
    tmp = tempfile.TemporaryDirectory()
    test.addCleanup(tmp.cleanup)
    root = Path(tmp.name) / "b"
    shutil.copytree(APPS, root)
    change(root / "apps")
    return root


def edit(path, **kw):
    d = json.loads(path.read_text())
    d.update(kw)
    path.write_text(json.dumps(d))


class ReviewFixTest(unittest.TestCase):
    """The review findings of the runner (unit FX)."""

    def test_f14_the_reads_after_a_window_wait_for_the_late_counters(self):
        s, st, rc = session(self)
        self.assertEqual(rc, 0)
        windows = [w for r in s.res["frameworks"]["fakeapp"]["cores"]["1"]["repeats"] for w in r["windows"]]
        for w in windows:
            self.assertAlmostEqual(w["facts"]["xacts_per_req"], 1.0, places=2, msg=w["name"])
            self.assertEqual(w["facts"]["wal_bytes_per_req"], 10.0, w["name"])
        self.assertGreater(protocol.STATS_SETTLE_S, 10)  # PGSTAT_IDLE_INTERVAL is 10 s
        with mock.patch.object(protocol, "STATS_SETTLE_S", 1.5):  # the old wait misses the counters
            s, st, rc = session(self)
        windows = [w for r in s.res["frameworks"]["fakeapp"]["cores"]["1"]["repeats"] for w in r["windows"]]
        self.assertTrue(any(abs(w["facts"]["xacts_per_req"] - 1.0) > .5 for w in windows))

    def test_f4_a_noise_mark_in_quick_mode_keeps_the_step_and_the_sweep_goes_on(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        s, st = make(tmp.name, cores=(1,), skip=["starts", "w3"])
        after_base(s, mark_noise(1))
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 0)
        sus = s.res["frameworks"]["fakeapp"]["cores"]["1"]["sustainable"]
        steps = sus["steps"]
        self.assertGreater(len(steps), 1)
        self.assertEqual(steps[0]["failure"]["class"], "noise")
        self.assertEqual(steps[0]["action"], "keep")
        self.assertTrue(steps[0]["passed"])  # the latency rule alone judges the step
        self.assertEqual(steps[0]["dropped"], [])
        self.assertFalse(steps[0]["window"]["checks"]["noise"])  # the full window record
        self.assertIn("a window failed a noise check", rules.refusals(s.res))
        self.assertEqual(sus["result"]["rate"], steps[-1]["rate"])

    def test_f17_f21_the_start_series_has_a_gate_and_the_peak_covers_the_windows(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        s, st = make(tmp.name, cores=(1,), skip=["sustainable", "w3"])

        def change(proto):
            orig = proto.window

            def window(*args):
                rec = orig(*args)
                if rec["name"] == "w2_sat":
                    rec["facts"]["mem_peak"] = 1500 * 2**20  # above the idle and warm samples
                return rec

            proto.window = window

        after_base(s, change)
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 0)
        core = s.res["frameworks"]["fakeapp"]["cores"]["1"]
        self.assertEqual(core["repeats"][0]["memory"]["peak"], 1500 * 2**20)
        starts = core["starts"]
        self.assertIn("gate", starts)
        self.assertFalse(starts["gate"]["timed_out"])
        self.assertIn("restore", starts)

    def test_f4_a_noise_failure_in_strict_mode_reruns_the_step(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        s, st = make(tmp.name, quick=False, cores=(1,), skip=["starts", "w3"], params=STRICT)
        after_base(s, mark_noise(2))
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 0)
        steps = s.res["frameworks"]["fakeapp"]["cores"]["1"]["sustainable"]["steps"]
        self.assertEqual(len(steps[0]["dropped"]), 2)
        self.assertTrue(all(d["action"] == "rerun_window" and d["status"] == "dropped" for d in steps[0]["dropped"]))
        self.assertIsNone(steps[0]["failure"])
        self.assertEqual(steps[0]["window"]["attempt"], 2)
        keys = [e["key"] for e in s.res["retry_book"]["entries"]]
        self.assertIn(["fakeapp", 1, "sustain", steps[0]["pct"]], keys)

    def test_f4_the_session_defers_the_sweep_and_keeps_dropped_steps(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        s, st = make(tmp.name, quick=False, cores=(1,), skip=["starts", "w3"], params=STRICT)
        after_base(s, mark_noise(100))
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 4)
        res = json.loads(Path(s.out_path).read_text())
        self.assertFalse(result.sustain_done(res, "fakeapp", 1))
        self.assertEqual(res["deferred"][0]["count"], 2)
        dropped = res["frameworks"]["fakeapp"]["cores"]["1"]["dropped"]
        sus = [d for d in dropped if d.get("phase") == "sustain"][-1]
        self.assertEqual(len(sus["steps"]), 1)
        self.assertEqual(len(sus["steps"][0]["dropped"]), 1 + 3)
        self.assertEqual(sus["steps"][0]["action"], "defer")
        self.assertEqual(st["containers"], {})

    def test_f6_a_gate_failure_in_a_sustain_step_is_a_refusal(self):
        step = {"pct": 50, "passed": True, "failure": {"check": "gate", "class": "noise"},
                "window": {"gate": {"timed_out": True}, "checks": {"gate": False}}}
        res = {"meta": {"status": "complete", "repo": {"sha": "a"}, "machine": {"cpu": "c"}},
               "frameworks": {"x": {"cores": {"1": {"sustainable": {"steps": [step]}}}}}}
        self.assertIn("a load gate failed", rules.refusals(res))
        self.assertIn("a window failed a noise check", rules.refusals(res))
        restore = {"meta": res["meta"], "frameworks": {"x": {"cores": {"1": {"starts": {"restore": {"timed_out": True}}}}}}}
        self.assertIn("a load gate failed", rules.refusals(restore))

    def test_f18_memory_failures_share_the_budget_of_the_repeat(self):
        s, st, rc = session(self, quick=False, params=STRICT, state={"oom": list(range(3, 60))})
        self.assertEqual(rc, 0)
        mem = [e for e in s.res["retry_book"]["entries"] if any(f["class"] == "memory" for f in e["failures"])]
        self.assertTrue(mem)
        self.assertTrue(all(len(e["key"]) == 4 for e in mem), mem)  # (id, cores, phase, index): no window name
        self.assertTrue(all(e["reruns"] <= 3 for e in mem))

    def test_f24_an_idle_timeout_of_r1_reruns_the_repeat_in_strict_mode(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        s, st = make(tmp.name, quick=False, cores=(1,), skip=FAST, params=STRICT)

        def change(proto):
            orig, count = proto.restore, {"n": 0}

            def restore(d):
                rec = orig(d)
                count["n"] += 1
                if count["n"] == 2:  # the first measured repeat (the pre-check is the first)
                    rec["timed_out"] = True
                return rec

            proto.restore = restore

        after_base(s, change)
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 0)
        dropped = s.res["frameworks"]["fakeapp"]["cores"]["1"]["dropped"]
        idle = [d for d in dropped if d["failure"] == protocol.IDLE_FAILURE]
        self.assertEqual(len(idle), 1)
        self.assertEqual(idle[0]["action"], "rerun_repeat")
        self.assertTrue(idle[0]["restore"]["timed_out"])
        self.assertIn("a load gate failed", rules.refusals(s.res))

    def test_f24_a_restore_that_never_settles_stops_the_session(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        s, st = make(tmp.name, quick=False, cores=(1,), skip=FAST, params=STRICT)

        def change(proto):
            orig = proto.restore
            proto.restore = lambda d: dict(orig(d), timed_out=True)

        after_base(s, change)
        rc, _ = run_guarded(s)
        self.assertIsInstance(rc, guard.SessionStopped)
        self.assertIn("not idle", str(rc))
        self.assertEqual(st["containers"], {})

    def test_f26_a_transient_start_failure_reruns_the_precheck(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        s, st = make(tmp.name, quick=False, cores=(1,), skip=FAST, params=STRICT)

        def change(proto):
            orig, count = proto.start, {"n": 0}

            def start(*args, **kw):
                count["n"] += 1
                if count["n"] == 1:
                    raise HarnessError("the app did not start", "a port was busy for a moment", "run again")
                return orig(*args, **kw)

            proto.start = start

        after_base(s, change)
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 0)
        self.assertTrue(s.res["frameworks"]["fakeapp"]["precheck"]["passed"])
        self.assertEqual(s.res["frameworks"]["fakeapp"]["status"], "ok")

    def test_f26_the_reference_message_gives_the_cause(self):
        s, st, rc = session(self, state={"conformance_fail": [1]})
        self.assertIsInstance(rc, guard.SessionStopped)
        self.assertIn("conformance", str(rc))

    def test_f25_a_setup_failure_stops_the_frameworks_that_seed_from_it(self):
        def change(apps):
            shutil.copytree(apps / "fakeapp", apps / "fakeseed")
            edit(apps / "fakeseed" / "fwbench.json", id="fakeseed", name="fake seed", reference=False, seed_from="fakeapp")

        root = apps_dir(self, change)
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        s, st = make(tmp.name, cores=(1,), skip=FAST)
        s.a.apps_dir, s.a.frameworks = str(root), ["fakeapp", "fakeseed"]

        def fail(proto):
            def data(fid):
                raise HarnessError("the data directory failed", "the disk is full", "free some disk")
            proto.data = data

        after_base(s, fail)
        rc, _ = run_guarded(s)
        self.assertIsInstance(rc, guard.SessionStopped)  # the reference stopped before the pre-check
        fws = s.res["frameworks"]
        self.assertEqual(fws["fakeapp"]["status"], "setup_failed")
        self.assertEqual(fws["fakeseed"]["status"], "setup_failed")
        self.assertIn("seed source fakeapp", fws["fakeseed"]["failure"]["detail"])
        self.assertEqual(st["containers"], {})

    def sweep_with(self, step_rates, passes=None, strict=False):
        """Runs a one-point sweep on fakes. passes is a list of step results (True or False) in step order."""
        point = {"id": "p1", "connections": 8, "knobs": {"POOL": "10"}}
        root = apps_dir(self, lambda apps: edit(apps / "fakeapp" / "fwbench.json", sweep={"1": [point], "2": []}))
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        s, st = make(tmp.name, cores=(1,), skip=FAST)
        s.a.apps_dir, s.a.step_rates = str(root), step_rates
        g = guard.Guard(s.topo, s.work / "runner.lock", write_result=s.write_final, out=lambda *_: None, sleep=lambda _s: None)
        try:
            with g:
                s.guard = g
                if passes is None:
                    rc = s.sweep()
                else:
                    results = iter(passes)
                    with mock.patch.object(rules, "step_passes", side_effect=lambda lg: next(results)):
                        rc = s.sweep()
        finally:
            g.restore_signals()
        self.assertEqual(rc, 0)
        return s, s.res["sweeps"]["fakeapp"]["1"]["points"][0]

    def test_step_rates_replace_the_pct_steps_of_every_point(self):
        s, pt = self.sweep_with((100, 200, 300))
        self.assertEqual([x["rate"] for x in pt["steps"]], [100, 200, 300])
        self.assertEqual([x["pct"] for x in pt["steps"]], [2.0, 4.0, 6.0])  # of the own saturation, for information
        self.assertTrue(all(x["fixed"] for x in pt["steps"]))
        self.assertEqual([x["window"]["name"] for x in pt["steps"]], ["sustain_r100", "sustain_r200", "sustain_r300"])
        self.assertEqual([x["window"]["target_rate"] for x in pt["steps"]], [100, 200, 300])
        self.assertEqual(pt["score"], 300)
        self.assertTrue(pt["sustainable"]["fixed"])
        self.assertEqual(s.res["meta"]["step_rates"], [100, 200, 300])
        self.assertEqual(s.res["sweeps"]["fakeapp"]["1"]["fixed_steps"], [100, 200, 300])
        self.assertEqual(result.validate(s.res), [])

    def test_a_fixed_step_stops_the_point_at_the_first_failure(self):
        s, pt = self.sweep_with((100, 200, 300, 400), passes=[True, False, True, True])
        self.assertEqual([x["rate"] for x in pt["steps"]], [100, 200])
        self.assertEqual([x["passed"] for x in pt["steps"]], [True, False])
        self.assertEqual(pt["score"], 100)
        self.assertEqual(pt["sustainable"]["stopped_at_rate"], 200)

    def test_a_fixed_step_has_a_retry_key_that_cannot_collide_with_a_pct_step(self):
        self.assertEqual(rules.step_label({"pct": 40, "rate": 40, "fixed": True}), "r40")
        self.assertEqual(rules.step_label({"pct": 40, "rate": 2000}), 40)
        self.assertNotEqual(rules.step_label({"pct": 40, "rate": 40, "fixed": True}), rules.step_label({"pct": 40, "rate": 2000}))

    def test_without_step_rates_the_plan_and_the_meta_are_unchanged(self):
        s, pt = self.sweep_with(None)
        self.assertEqual([x["pct"] for x in pt["steps"]], [40, 80, 120])
        self.assertTrue(all("fixed" not in x for x in pt["steps"]))
        self.assertNotIn("fixed", pt["sustainable"])
        self.assertEqual([x["window"]["name"] for x in pt["steps"]], ["sustain_40", "sustain_80", "sustain_120"])
        self.assertIsNone(s.res["meta"]["step_rates"])
        self.assertNotIn("fixed_steps", s.res["sweeps"]["fakeapp"]["1"])

    def test_f7_f13_the_score_of_a_sweep_point_is_its_sustainable_rate(self):
        point = {"id": "p1", "connections": 8, "knobs": {"POOL": "10"}}
        root = apps_dir(self, lambda apps: edit(apps / "fakeapp" / "fwbench.json", sweep={"1": [point], "2": []}))
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        s, st = make(tmp.name, cores=(1,), skip=FAST)
        s.a.apps_dir = str(root)
        g = guard.Guard(s.topo, s.work / "runner.lock", write_result=s.write_final, out=lambda *_: None, sleep=lambda _s: None)
        try:
            with g:
                s.guard = g
                rc = s.sweep()
        finally:
            g.restore_signals()
        self.assertEqual(rc, 0)
        pts = s.res["sweeps"]["fakeapp"]["1"]["points"]
        self.assertEqual(len(pts), 1)
        pt = pts[0]
        self.assertTrue(pt["steps"])
        self.assertEqual(pt["score"], pt["sustainable"]["rate"])
        self.assertNotEqual(pt["score"], pt["saturation"])  # not the saturation rate
        self.assertEqual(pt["score"], max(x["rate"] for x in pt["steps"] if x["passed"]))
        self.assertEqual(s.res["sweeps"]["fakeapp"]["1"]["winner"], "p1")
        self.assertEqual(st["containers"], {})
        runs = [c for c in st["calls"] if c[:1] == ["run"] and fwlib.APP in c]
        self.assertTrue(any("POOL=10" in c for c in runs[1:]))

    def test_f16_w3_run_b_has_repeats_and_counts_the_503_answers_apart(self):
        s, st, rc = session(self, skip=["sustainable", "starts"], params={"repeats": 3}, state={"w3_shed_share": 0.25})
        self.assertEqual(rc, 0)
        w3 = s.res["w3"]["frameworks"]["fakeapp"]["1"]
        run_b = w3["run_b"]
        self.assertEqual(len(run_b["repeats"]), 3)
        self.assertEqual(len(w3["restores"]), 3)
        self.assertEqual(run_b["kept"], 3)
        for rep in run_b["repeats"]:
            self.assertGreater(rep["shed_503"], 0)
            self.assertAlmostEqual(rep["ok"] / (rep["ok"] + rep["shed_503"]), 0.75, places=2)
            self.assertLess(rep["signins_per_s"], rep["answers_per_s"])
        self.assertEqual(run_b["signins_per_s"], run_b["signins_per_s_summary"]["median"])
        self.assertIsNotNone(run_b["shed_503_per_s"])
        from fw.runner import fwreport
        text = fwreport.build(s.res)
        self.assertIn("Shed 503", text)


if __name__ == "__main__":
    unittest.main()
