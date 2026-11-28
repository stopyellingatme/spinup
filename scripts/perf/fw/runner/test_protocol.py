"""Tests of the protocol steps with fakes.py (design sections 4 and 9)."""

import json
import tempfile
import unittest

from fw.harness import fwlib
from fw.runner import guard, protocol, rules
from fw.runner import window as window_mod
from fw.runner.test_session import make, run_guarded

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


if __name__ == "__main__":
    unittest.main()
