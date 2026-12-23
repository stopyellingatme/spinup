"""Shared-host recovery and timeout policy, without external services."""
import copy
import json
import tempfile
import unittest
from types import SimpleNamespace
from unittest import mock

from fw.runner import fakes, fwreport, protocol, result, rules
from fw.runner.test_protocol import FAST, after_base
from fw.runner.test_session import make, run_guarded


TIMEOUT = {"ok": False, "seconds": 600, "passes": 109, "offenders": [[[1, 4.0]]]}


class CooldownTest(unittest.TestCase):
    def proto(self, calibrate):
        p = protocol.Protocol.__new__(protocol.Protocol)
        p.clock = fakes.FakeClock()
        p.p = rules.params(False)
        p.layout = SimpleNamespace(app=[0, 1], pg=[2, 3, 4], lg=[5, 6, 7], ms={v: 100 for v in range(8)})
        p.topo = SimpleNamespace(calibrate=mock.Mock(side_effect=calibrate))
        p.sleep = p.clock.sleep
        return p

    def test_changing_spikes_latch_without_one_clean_pass(self):
        calls = []
        def calibrate(n, runs, cpus):
            calls.append(list(cpus))
            # The host spikes on alternating groups. No full-pool pass is clean.
            bad = {0, 1, 2, 3} if len(calls) % 2 else {4, 5, 6, 7}
            return {v: 104 if v in bad else 100 for v in cpus}
        p = self.proto(calibrate)
        rec = p.cooldown()
        self.assertTrue(rec["ok"])
        self.assertEqual(rec["passes"], 2)
        self.assertEqual(calls, [list(range(8)), [0, 1, 2, 3]])
        self.assertEqual(rec["offenders"], [[[v, 4.0] for v in range(4)], []])
        self.assertGreaterEqual(rec["seconds"], p.p.cool_min_s)
        self.assertTrue(all(call.args == (0, p.p.calib_window_runs)
                            for call in p.topo.calibrate.call_args_list))
        json.dumps(rec, allow_nan=False)

    def test_steady_offset_times_out(self):
        p = self.proto(lambda n, runs, cpus: {v: 104 for v in cpus})
        rec = p.cooldown()
        self.assertFalse(rec["ok"])
        self.assertGreaterEqual(rec["seconds"], p.p.cool_max_s)
        self.assertEqual(len(rec["offenders"]), rec["passes"])
        self.assertTrue(all(len(x) == 8 for x in rec["offenders"]))

    def test_missing_time_remains_an_offender(self):
        p = self.proto(lambda n, runs, cpus: {})
        rec = p.cooldown()
        self.assertFalse(rec["ok"])
        self.assertEqual(rec["offenders"][0], [[v, None] for v in range(8)])


class TimeoutTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)

    def make(self, **kwargs):
        return make(self.tmp.name, cores=(1,), skip=FAST, params={"strict": True, "repeats": 2}, **kwargs)

    def test_repeat_timeout_defers_once_and_next_unit_runs(self):
        for phase in ("rate", "measured", "anchor"):
            with self.subTest(phase=phase), tempfile.TemporaryDirectory() as tmp:
                s, st = make(tmp, cores=(1, 2) if phase == "anchor" else (1,), skip=FAST, anchors=["fakeapp"] if phase == "anchor" else [],
                             params={"strict": True, "repeats": 2, "rate_repeats": 2})
                seen, completed = [], []
                def change(proto):
                    original = proto.repeat
                    def repeat(d, cores, actual, index, *args, **kw):
                        if cores == 1:
                            seen.append((actual, index))
                        if actual == phase and index == 0 and cores == 1:
                            with mock.patch.object(proto, "cooldown", return_value=copy.deepcopy(TIMEOUT)):
                                return original(d, cores, actual, index, *args, **kw)
                        status = original(d, cores, actual, index, *args, **kw)
                        if status == "ok":
                            completed.append((actual, cores, index))
                        return status
                    proto.repeat = repeat
                after_base(s, change)
                rc, _ = run_guarded(s)
                self.assertEqual(rc, 4)
                self.assertEqual(seen.count((phase, 0)), 2)  # Plan and one phase retry.
                if phase != "anchor":
                    self.assertIn((phase, 1, 1), completed)
                else:
                    self.assertIn((phase, 2, 0), completed)
                dropped = result.core_of(s.res, "fakeapp", 1)["dropped"]
                failures = [r for r in dropped if r.get("failure", {}).get("check") == "cooldown"]
                self.assertEqual(len(failures), 2)
                self.assertTrue(all(r["action"] == "defer" for r in failures))
                self.assertEqual(result.validate(s.res), [])
                self.assertEqual(result.validate(result.load(s.out_path)), [])
                entry = s.book.entries[("fakeapp", 1, phase, 0)]
                self.assertEqual(entry["reruns"], 0)
                self.assertEqual(len(entry["failures"]), 2)
                report = fwreport.build(s.res)
                self.assertIn("Cool-down seconds", report)
                table = report.split("| Framework | Cores | Cool-down seconds | Passes | Timeouts |", 1)[1]
                row = table.strip().splitlines()[1].split("|")
                self.assertGreaterEqual(float(row[3].strip().replace(",", "")), 1200)
                self.assertGreaterEqual(int(row[4]), 218)
                self.assertEqual(int(row[5]), 2)
                self.assertEqual(st["containers"], {})

    def test_precheck_skips_cooldown_and_keeps_conformance_in_all_profiles(self):
        for quick, smoke in ((True, False), (False, False), (False, True)):
            with self.subTest(quick=quick, smoke=smoke), tempfile.TemporaryDirectory() as tmp:
                s, _ = make(tmp, quick=quick, smoke=smoke, cores=(1,), skip=FAST,
                            params={"rate_repeats": 1, "repeats": 1, "calib_session_runs": 1, "calib_window_runs": 1})
                def change(proto):
                    original = proto.repeat
                    def repeat(d, cores, phase, index, *args, **kwargs):
                        if phase == "precheck":
                            with mock.patch.object(proto, "cooldown", side_effect=AssertionError("precheck calibration")):
                                status = original(d, cores, phase, index, *args, **kwargs)
                            self.assertTrue(proto.last_repeat["cooldown"]["skipped"])
                            self.assertTrue(proto.last_repeat["conformance"]["passed"])
                            return status
                        return original(d, cores, phase, index, *args, **kwargs)
                    proto.repeat = repeat
                after_base(s, change)
                rc, _ = run_guarded(s)
                self.assertEqual(rc, 0)

    def test_prepared_and_w3_timeout_drop_and_stop(self):
        for phase in ("sustain", "starts", "sweep:point", "w3"):
            with self.subTest(phase=phase), tempfile.TemporaryDirectory() as tmp:
                s, st = make(tmp, cores=(1,), skip=FAST, params={"strict": True})
                def change(proto):
                    original = proto.repeat
                    def repeat(d, cores, actual, index, *args, **kw):
                        if actual == "rate":
                            with mock.patch.object(proto, "cooldown", return_value=copy.deepcopy(TIMEOUT)):
                                with self.assertRaises(protocol.UnitDeferred):
                                    if phase == "w3":
                                        proto.w3(d, cores)
                                    else:
                                        proto.prepared(d, cores, 0, phase=phase)
                            self.assertFalse(st["containers"].get("fwbench-app"))
                        return original(d, cores, actual, index, *args, **kw)
                    proto.repeat = repeat
                after_base(s, change)
                rc, _ = run_guarded(s)
                self.assertEqual(rc, 0)
                self.assertEqual(result.validate(s.res), [])
                self.assertTrue(any(r.get("cooldown") == TIMEOUT
                                    for r in result.core_of(s.res, "fakeapp", 1)["dropped"]))

    def test_sustain_and_w3_timeouts_defer_through_session(self):
        for phase, method in (("sustainable", "prepared"), ("w3", "w3")):
            with self.subTest(phase=phase), tempfile.TemporaryDirectory() as tmp:
                s, st = make(tmp, cores=(1,), skip=["starts", "w3" if phase == "sustainable" else "sustainable"],
                             params={"strict": True})
                def change(proto):
                    original = getattr(proto, method)
                    def run(*args, **kwargs):
                        with mock.patch.object(proto, "cooldown", return_value=copy.deepcopy(TIMEOUT)):
                            return original(*args, **kwargs)
                    setattr(proto, method, run)
                after_base(s, change)
                rc, _ = run_guarded(s)
                self.assertEqual(rc, 4)
                self.assertEqual(s.res["deferred"][0]["phase"], phase)
                self.assertEqual(s.res["deferred"][0]["count"], 2)
                self.assertEqual(result.validate(s.res), [])
                self.assertEqual(st["containers"], {})

    def test_quick_labels_timeout_and_continues(self):
        s, _ = make(self.tmp.name, cores=(1,), skip=FAST)
        after_base(s, lambda proto: setattr(proto, "cooldown", lambda: copy.deepcopy(TIMEOUT)))
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 0)
        self.assertEqual(s.res["deferred"], [])
        self.assertIn("cool-down timeout", result.core_of(s.res, "fakeapp", 1)["repeats"][0]["labels"])

    def test_old_cooldown_loads_renders_and_resumes(self):
        s, st = self.make()
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 0)
        for phase in ("rate_repeats", "repeats"):
            for rec in result.core_of(s.res, "fakeapp", 1)[phase]:
                rec["cooldown"] = {"seconds": 60, "ok": True}
        s.res["meta"].update(status="paused", finished=None)
        s.write()
        loaded = json.loads(s.out_path.read_text())
        self.assertEqual(result.validate(loaded), [])
        self.assertIn("Cool-down seconds", fwreport.build(loaded))
        again, _ = self.make(shared=(st, s.clock), resume=True)
        rc, _ = run_guarded(again)
        self.assertEqual(rc, 0)
