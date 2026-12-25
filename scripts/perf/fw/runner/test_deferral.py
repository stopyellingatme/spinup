"""Deferred units and rate imports, using the protocol fakes without services."""
import copy
import dataclasses
import hashlib
import json
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import lib
from fw.harness import fwlib
from fw.runner import fwreport, guard, order, protocol, result, rules, session
from fw.runner.test_fwbench import run_main
from fw.runner.test_protocol import FAST, STRICT, after_base, mark_noise
from fw.runner.test_session import make, run_guarded


class DeferralTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.tmp = tmp.name

    def make(self, **kw):
        params = {"strict": True, "max_reruns": 3}
        params.update(kw.pop("params", {}))
        return make(self.tmp, params=params, **kw)

    def fail_repeats(self, s, failures, seen):
        def change(proto):
            original = proto.repeat

            def repeat(d, cores, phase, index, *args, **kw):
                if phase == "measured":
                    seen.append(index)
                    left = failures.get(index, 0)
                    if left:
                        failures[index] = left - 1
                        key = (d["id"], cores, phase, index, "w2_sat")
                        for _ in range(s.book.limit + 1):
                            action = s.book.on_failure(key, {"class": "noise", "check": "noise"}, True)
                        self.assertEqual(action, "defer")
                        raise protocol.UnitDeferred(key, "injected noise")
                return original(d, cores, phase, index, *args, **kw)
            proto.repeat = repeat
        after_base(s, change)

    def test_noise_retries_only_the_failed_window_in_one_container(self):
        s, st = self.make(cores=(1,), skip=FAST)
        after_base(s, mark_noise(1, prefix="w2_sat"))
        # A quick duration with strict retry policy keeps the fake test small.
        s.p = dataclasses.replace(s.p, strict=True, max_reruns=3)
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 0)
        core = result.core_of(s.res, "fakeapp", 1)
        rep = core["rate_repeats"][0]
        self.assertEqual([w["name"] for w in rep["windows"]], ["w1_sat", "w2_sat"])
        self.assertEqual(rep["attempt"], 0)
        self.assertEqual(rep["windows"][0]["attempt"], 0)
        self.assertEqual(rep["windows"][1]["attempt"], 1)
        self.assertEqual(len(core["dropped"]), 1)
        entry = s.book.entries[("fakeapp", 1, "rate", 0, "w2_sat")]
        self.assertEqual(entry["reruns"], 1)
        # Setup, precheck, rate, measured. The noise retry creates no container.
        starts = [c for c in st["calls"] if c[:1] == ["run"] and fwlib.APP in c]
        self.assertEqual(len(starts), 4)
        dropped = core["dropped"][0]["window_record"]
        kept = rep["windows"][1]
        self.assertGreaterEqual(kept["lg"]["start_ns"] - dropped["lg"]["start_ns"],
                                (s.p.sat_window_s + s.p.pause_s) * 10**9)

    def test_phase_retry_refreshes_budget_and_removes_success(self):
        s, _ = self.make(cores=(1,), skip=FAST, params={"repeats": 2})
        seen = []
        self.fail_repeats(s, {0: 1}, seen)
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 0)
        self.assertEqual(seen, [0, 1, 0])
        self.assertEqual(s.res["deferred"], [])
        key = ("fakeapp", 1, "measured", 0)
        self.assertEqual(s.book.entries[key]["deferrals"], 1)
        window = s.book.entries[key + ("w2_sat",)]
        self.assertEqual(window["reruns"], 0)
        self.assertEqual(window["past_reruns"], s.book.limit)
        report = fwreport.build(s.res)
        self.assertIn("1 units ran after their round because of a deferral", report)
        self.assertIn("| Re-runs | Deferrals |", report)

    def pending(self):
        s, st = self.make(cores=(1,), skip=FAST)
        self.fail_repeats(s, {0: 2}, [])
        with mock.patch.object(s, "finish", wraps=s.finish) as finish:
            rc, _ = run_guarded(s)
            self.assertEqual(rc, 4)
            finish.assert_not_called()
        self.assertEqual(s.res["meta"]["status"], "paused")
        self.assertEqual(s.res["meta"]["stop_reason"], "deferred units wait for the next night")
        self.assertEqual(s.res["deferred"][0]["count"], 2)
        self.assertFalse(result.has_repeat(s.res, "fakeapp", 1, "repeats", 0))
        self.assertIsNone(s.res["meta"]["calibration"]["end"])
        self.assertLess(*result.progress(s.res))
        return s, st

    def test_failed_phase_retry_remains_pending_and_never_finishes(self):
        s, _ = self.pending()
        text = fwreport.build(s.res)
        self.assertIn("## Deferred units", text)
        self.assertIn("| measured | fakeapp | 1 | 0 | 2 | injected noise |", text)

    def test_resume_refreshes_only_deferred_budgets_and_keeps_history(self):
        s, st = self.pending()
        other = ("fakeapp", 1, "rate", 0, "w1_sat")
        s.book.on_failure(other, {"class": "harness", "check": "harness"}, True)
        s.res["retry_book"] = s.book.to_json()
        s.write()
        again, _ = self.make(cores=(1,), skip=FAST, shared=(st, s.clock), resume=True)
        original = again.resume_init

        def resume_init():
            original()
            entry = again.book.entries[("fakeapp", 1, "measured", 0, "w2_sat")]
            self.assertEqual(entry["reruns"], 0)
            self.assertEqual(len(entry["failures"]), 2 * (s.book.limit + 1))
            self.assertEqual(again.book.entries[other]["reruns"], 1)
        again.resume_init = resume_init
        rc, _ = run_guarded(again)
        self.assertEqual(rc, 0, rc)
        self.assertEqual(again.res["deferred"], [])

    def test_a_unit_at_the_limit_runs_after_the_other_units_of_its_phase(self):
        s, st = self.make(cores=(1,), skip=FAST, params={"repeats": 3})
        seen = []
        self.fail_repeats(s, {0: 2, 1: 2}, seen)
        rc, _ = run_guarded(s)
        self.assertEqual((rc, seen), (4, [0, 1, 2, 0, 1]))
        s.res["deferred"][0]["count"] = rules.MAX_DEFERRALS
        s.write()
        again, _ = self.make(cores=(1,), skip=FAST, params={"repeats": 3}, shared=(st, s.clock), resume=True)
        seen = []
        self.fail_repeats(again, {}, seen)
        rc, _ = run_guarded(again)
        self.assertEqual((rc, seen), (0, [1, 0]))

    def test_the_phase_end_tries_the_unit_with_the_fewest_deferrals_first(self):
        s, _ = self.make(cores=(1,), skip=FAST)
        units = [{"fid": "fakeapp", "cores": 1, "phase": "measured", "index": i, "count": c} for i, c in enumerate((6, 5, 6, 4))]
        s.res, s.book = {"deferred": units}, rules.RetryBook(3)
        with mock.patch.object(s, "live", return_value=True), mock.patch.object(s, "execute_unit") as run:
            s.retry_deferred("measured")
        self.assertEqual([c.args[3] for c in run.call_args_list], [3, 1, 0, 2])

    def test_four_deferrals_pause_and_resume_runs_the_unit(self):
        s, st = self.pending()
        again, _ = self.make(cores=(1,), skip=FAST, shared=(st, s.clock), resume=True)
        self.fail_repeats(again, {0: 2}, [])
        rc, _ = run_guarded(again)
        self.assertEqual(rc, 4)
        self.assertEqual(again.res["meta"]["stop_reason"], "deferred units wait for the next night")
        self.assertEqual(again.res["meta"]["status"], "paused")
        self.assertEqual(again.res["deferred"][0]["count"], rules.MAX_DEFERRALS)
        noisy, _ = self.make(cores=(1,), skip=FAST, shared=(st, s.clock), resume=True)
        attempts = []
        self.fail_repeats(noisy, {0: 1}, attempts)
        rc, _ = run_guarded(noisy)
        self.assertEqual(rc, 4)
        self.assertEqual(attempts, [0])
        self.assertEqual(noisy.res["deferred"][0]["count"], rules.MAX_DEFERRALS + 1)
        resumed, _ = self.make(cores=(1,), skip=FAST, shared=(st, s.clock), resume=True)
        seen = []
        self.fail_repeats(resumed, {}, seen)
        rc, _ = run_guarded(resumed)
        self.assertEqual(rc, 0)
        self.assertEqual(seen, [0])
        self.assertEqual(resumed.res["deferred"], [])

    def test_four_consecutive_units_pause_a_noisy_night(self):
        s, _ = self.make(cores=(1,), skip=FAST, params={"repeats": 4})
        self.fail_repeats(s, {i: 1 for i in range(4)}, [])
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 4)
        self.assertEqual(s.res["meta"]["stop_reason"], "noisy night: 4 units in a row were deferred")
        self.assertEqual(len(s.res["deferred"]), 4)
        self.assertEqual(s.nrec()["units"], 5)  # One rate unit and four measured attempts.

    def test_successful_middle_drift_resets_the_streak(self):
        s, _ = self.make(cores=(1,), skip=FAST, params={"repeats": 4, "drift_points": ("middle", "end")})
        self.fail_repeats(s, {i: 1 for i in range(4)}, [])
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 0)

    def test_tuning_sweep_keeps_its_rule_stop_instead_of_an_unhandled_exception(self):
        s, _ = self.make(cores=(1,))
        with mock.patch.object(s, "_sweep", side_effect=protocol.UnitDeferred(("fakeapp", 1, "sweep", 0), "noise")):
            with self.assertRaisesRegex(guard.SessionStopped, "noise"):
                s.sweep()

    def test_tuning_sweep_stops_when_the_precheck_pauses(self):
        s, _ = self.make(cores=(1,))
        after_base(s, lambda proto: setattr(proto, "repeat", mock.Mock(
            side_effect=protocol.UnitDeferred(("fakeapp", 1, "precheck", 0), "PostgreSQL is not idle"))))
        with self.assertRaisesRegex(guard.SessionStopped, "PostgreSQL is not idle"):
            s.sweep()

    def test_w3_noise_defers_the_whole_run_and_cleans_the_container(self):
        s, st = self.make(cores=(1,), skip=["sustainable", "starts"])
        after_base(s, mark_noise(100, prefix="w3_sat"))
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 4)
        self.assertFalse(result.w3_done(s.res, "fakeapp", 1))
        self.assertEqual(s.res["deferred"][0]["phase"], "w3")
        self.assertEqual(s.res["deferred"][0]["count"], 2)
        dropped = [r for r in result.core_of(s.res, "fakeapp", 1)["dropped"] if r["phase"] == "w3"]
        self.assertEqual([len(r["cooldowns"]) for r in dropped if r["action"] == "defer"], [1, 1])
        self.assertFalse([r for r in dropped if r["action"] != "defer" and "cooldowns" in r])
        self.assertEqual(st["containers"], {})

    def test_starts_restore_defers_the_series_without_a_done_record(self):
        s, st = self.make(cores=(1,), skip=["sustainable", "w3"])
        def change(proto):
            original, restore = proto.checked_restore, proto.restore
            def checked(d, cores, phase):
                if phase != "starts":
                    return original(d, cores, phase)
                with mock.patch.object(proto, "restore", side_effect=lambda d: dict(restore(d), timed_out=True)):
                    return original(d, cores, phase)
            proto.checked_restore = checked
        after_base(s, change)
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 4)
        self.assertIsNone(result.core_of(s.res, "fakeapp", 1).get("starts"))
        self.assertEqual(s.res["deferred"][0]["phase"], "starts")
        dropped = result.core_of(s.res, "fakeapp", 1)["dropped"]
        restores = [d["restore"] for d in dropped if d["phase"] == "starts"]
        self.assertTrue(restores)
        self.assertTrue(all(r["action"] == "rerun_repeat" for rec in restores for r in rec["dropped"]))
        self.assertEqual(st["containers"], {})

    def test_anchor_deferral_drops_the_partial_repeat(self):
        s, _ = self.make(cores=(1,), skip=FAST, anchors=["fakeapp"], params={"drift_points": ()})
        def change(proto):
            original = proto.repeat
            def repeat(d, cores, phase, index, *args, **kw):
                if phase == "anchor":
                    raise protocol.UnitDeferred((d["id"], cores, phase, index), "anchor noise")
                return original(d, cores, phase, index, *args, **kw)
            proto.repeat = repeat
        after_base(s, change)
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 4)
        self.assertFalse(result.has_repeat(s.res, "fakeapp", 1, "anchors", 0))
        self.assertEqual(s.res["deferred"][0]["count"], 2)
        self.assertLess(*result.progress(s.res))


class RatesFromTest(unittest.TestCase):
    SOURCE_MS = {str(v): ms for v, ms in enumerate(
        (759.93, 756.455, 756.246, 757.44, 761.229, 764.381, 754.748, 757.268, 760.314, 761.936))}
    NEW_MS = {str(v): ms for v, ms in enumerate(
        (761.0, 756.0, 757.1, 752.4, 752.2, 753.9, 754.9, 754.8, 751.5, 753.5))}

    @classmethod
    def setUpClass(cls):
        cls.tmp = tempfile.TemporaryDirectory()
        s, _ = make(cls.tmp.name, quick=False, cores=(1,), skip=FAST, params=STRICT,
                    state={"calib_ms": cls.SOURCE_MS.copy()})
        rc, _ = run_guarded(s)
        if rc != 0:
            raise AssertionError(rc)
        cls.source = copy.deepcopy(s.res)
        cls.source["meta"].update(status="stopped", stop_reason="calibration failed")
        cls.source["meta"]["rates"]["frozen"]["rate_nights"] = [3]
        cls.source["frameworks"]["fakeapp"]["cores"]["1"]["rate_repeats"][0]["night"] = 3
        cls.repo = dict(cls.source["meta"]["repo"], dirty=False)

    @classmethod
    def tearDownClass(cls):
        cls.tmp.cleanup()

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.tmpdir = tmp.name
        self.path = Path(tmp.name) / "source.json"
        self.data = copy.deepcopy(self.source)

    def candidate(self):
        self.path.write_text(json.dumps(self.data))
        s, _ = make(self.tmpdir, quick=False, cores=(1,), skip=FAST, params=STRICT,
                    state={"calib_ms": self.SOURCE_MS.copy()})
        s.a.rates_from = str(self.path)
        return s

    def test_new_calibration_keeps_source_roles_and_imports_rates(self):
        s = self.candidate()
        s.docker.state["calib_ms"] = self.NEW_MS.copy()
        with mock.patch.object(lib, "repo_info", return_value=self.repo), \
                mock.patch.object(fwlib, "assign_roles", side_effect=AssertionError("must keep the source roles")), \
                mock.patch.object(s.topo, "calibrate", wraps=s.topo.calibrate) as calibrate:
            rc, _ = run_guarded(s)
        self.assertEqual(rc, 0, rc)
        self.assertEqual(calibrate.call_args_list[0], mock.call(10, s.p.calib_session_runs))
        self.assertEqual(s.layout.system, [0, 5])
        self.assertEqual(s.layout.app, [1, 2])
        self.assertEqual(s.layout.pg, [3, 4, 6])
        self.assertEqual(s.layout.lg, [7, 8, 9])
        meta = s.res["meta"]
        self.assertAlmostEqual(meta["layout"]["median_ms"], 754.35)
        expected = dict(self.data["meta"]["layout"], ms=self.NEW_MS, median_ms=meta["layout"]["median_ms"])
        self.assertEqual(meta["layout"], expected)
        self.assertEqual(s.proto.layout.to_json(), expected)
        self.assertEqual(json.loads(s.topo.layout_file.read_text())["layout"], expected)
        self.assertEqual(meta["tolerance"], expected["tolerance"])
        self.assertEqual(meta["calibration"]["start"], self.NEW_MS)
        self.assertEqual(meta["calibration"]["runs"], s.p.calib_session_runs)
        self.assertFalse(meta["calibration"]["drift_flag"])
        old = result.core_of(self.data, "fakeapp", 1)
        core = result.core_of(s.res, "fakeapp", 1)
        self.assertEqual(core["rate_repeats"], old["rate_repeats"])
        self.assertEqual(core["frozen"], old["frozen"])
        details = [e["detail"] for e in s.res["events"] if e["kind"] == "calibration"]
        self.assertTrue(any("roles come from the rate source" in d and "1 attempt" in d
                            and "1.186 percent" in d for d in details), details)
        public = json.dumps(result.public(s.res, s.repo, Path.home(), ""))
        self.assertNotIn(str(self.path), public)

    def test_persistent_pool_differences_refuse_after_retries(self):
        self.data["meta"]["layout"]["tolerance"] = .03
        s = self.candidate()
        s.docker.state["calib_ms"].update({"1": self.SOURCE_MS["1"] * 1.04,
                                         "2": self.SOURCE_MS["2"] * .92})
        before = s.clock.time()
        with mock.patch.object(lib, "repo_info", return_value=self.repo), \
                mock.patch.object(s.topo, "calibrate", wraps=s.topo.calibrate) as calibrate:
            rc, _ = run_guarded(s)
        self.assertIsInstance(rc, fwlib.HarnessError)
        self.assertIn("the rate source is refused", str(rc))
        self.assertIn("vCPU 1: +4.0 percent", str(rc))
        self.assertIn("vCPU 2: -8.0 percent", str(rc))
        self.assertGreater(calibrate.call_count, 1)
        self.assertIn(f"after {calibrate.call_count} attempts", str(rc))
        self.assertGreaterEqual(s.clock.time() - before, s.p.cool_max_s)
        self.assertNotIn("source", s.res["meta"]["rates"])
        self.assertEqual(s.res["meta"]["status"], "stopped")

    def test_pool_calibration_recovers_on_second_attempt(self):
        s = self.candidate()
        s.docker.state["calib_ms"]["1"] = self.SOURCE_MS["1"] * 1.08
        sleep = s.clock.sleep
        waits = []

        def recover(seconds):
            if seconds == session.CAL_RETRY_S:
                waits.append(seconds)
                s.docker.state["calib_ms"] = self.NEW_MS.copy()
            sleep(seconds)

        s.clock.sleep = recover
        with mock.patch.object(lib, "repo_info", return_value=self.repo):
            rc, _ = run_guarded(s)
        self.assertEqual(rc, 0, rc)
        self.assertTrue(waits)
        self.assertEqual(s.res["meta"]["calibration"]["start"], self.NEW_MS)
        self.assertTrue(any(e["kind"] == "calibration" and "rate source" in e["detail"]
                            and "2 attempts" in e["detail"] for e in s.res["events"]))

    def test_new_session_without_rate_source_assigns_roles(self):
        s, _ = make(self.tmpdir, quick=False, cores=(1,), skip=FAST, params=STRICT,
                    state={"calib_ms": self.NEW_MS.copy()})
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 0, rc)
        self.assertEqual(s.layout.system, [0, 2])
        self.assertEqual(s.layout.app, [1, 3])
        self.assertEqual(s.layout.pg, [4, 5, 6])
        self.assertEqual(s.layout.lg, [7, 8, 9])
        self.assertEqual(s.res["meta"]["calibration"]["start"], self.NEW_MS)
        self.assertNotIn("source", s.res["meta"]["rates"])

    def test_imported_rate_units_skip_rate_measurement(self):
        self.data["meta"]["order"]["seed"] = "12345678"
        p = rules.params(False)
        p = dataclasses.replace(p, **STRICT)
        self.data["plan"] = order.build_plan(["fakeapp"], [1], p, "12345678")
        self.data["meta"]["order"]["digest"] = order.plan_digest(self.data["plan"])
        old_core = self.data["frameworks"]["fakeapp"]["cores"]["1"]
        old_core["dropped"] = [{"phase": "rate", "index": 0, "action": "rerun_window"},
                               {"phase": "measured", "index": 0, "action": "rerun_window"}]
        self.data["retry_book"] = {"entries": [{"key": ["do not import"]}]}
        s = self.candidate()
        original = s.run_repeat
        phases = []

        def repeat(d, cores, phase, *args, **kw):
            phases.append(phase)
            return original(d, cores, phase, *args, **kw)
        s.run_repeat = repeat
        with mock.patch.object(lib, "repo_info", return_value=self.repo):
            rc, _ = run_guarded(s)
        self.assertEqual(rc, 0, rc)
        self.assertEqual(phases, ["measured"])
        self.assertEqual(s.res["meta"]["order"]["seed"], "12345678")
        self.assertEqual(s.res["meta"]["order"]["digest"], order.plan_digest(s.res["plan"]))
        core = result.core_of(s.res, "fakeapp", 1)
        self.assertEqual(core["rate_repeats"], old_core["rate_repeats"])
        self.assertEqual(core["frozen"], old_core["frozen"])
        self.assertEqual(core["dropped"], old_core["dropped"][:1])
        self.assertEqual(s.res["retry_book"]["entries"], [])
        rates = s.res["meta"]["rates"]
        self.assertEqual(rates["frozen"], self.data["meta"]["rates"]["frozen"])
        self.assertEqual(rates["source"]["file"], "source.json")
        self.assertEqual(rates["source"]["sha256"], hashlib.sha256(self.path.read_bytes()).hexdigest())
        self.assertEqual(rates["source"]["nights"], [3])
        self.assertNotIn(str(self.path), json.dumps(result.public(s.res, s.repo, Path.home(), "")))
        self.assertIn("That session stopped at calibration failed.", fwreport.build(s.res))
        self.assertIn("nights 3.", fwreport.build(s.res))

    def test_incompatible_sources_are_refused(self):
        changes = {
            "CPU": lambda d: d["meta"]["machine"].update(cpu="other CPU"),
            "OS": lambda d: d["meta"]["machine"].update(os="other OS"),
            "vCPU": lambda d: d["meta"]["layout"]["ms"].pop("0"),
            "descriptor": lambda d: d["frameworks"]["fakeapp"]["descriptor"].update(sha256="other"),
            "rate A": lambda d: d["meta"]["rates"].update(A={"1": 999}),
            "status": lambda d: d["meta"].update(status="complete"),
            "frozen": lambda d: d["meta"]["rates"].pop("frozen"),
            "knobs": lambda d: d["meta"].update(knobs="default"),
            "winners": lambda d: d["frameworks"]["fakeapp"]["descriptor"]["body"].update(winner={"1": "other"}),
            "parameters": lambda d: d["meta"]["params"].update(sat_window_s=9),
            "cap": lambda d: d["meta"]["rates"].update(cap=1),
            "rounds": lambda d: d["plan"]["phases"][0]["rounds"].clear(),
            "framework": lambda d: d["frameworks"].clear(),
            "rate units": lambda d: d["frameworks"]["fakeapp"]["cores"]["1"]["rate_repeats"].clear(),
        }
        for expected, change in changes.items():
            with self.subTest(expected=expected):
                self.data = copy.deepcopy(self.source)
                change(self.data)
                s = self.candidate()
                with mock.patch.object(lib, "repo_info", return_value=self.repo):
                    with self.assertRaises(fwlib.HarnessError) as err:
                        s.init()
                self.assertIn(expected, str(err.exception))
                self.assertIn("Try:", str(err.exception))

    def test_dirty_tree_and_disallowed_diff_and_nonancestor_are_refused(self):
        for dirty, ancestor, paths, expected in ((True, True, "", "dirty"),
                (False, True, "kit/httpx/server.go\n", "outside"), (False, False, "", "ancestor")):
            with self.subTest(expected=expected):
                s = self.candidate()
                def git(*args, **kw):
                    return fwlib.Result(0 if ancestor else 1, paths if args[0] == "diff" else "", "")
                with mock.patch.object(lib, "repo_info", return_value=dict(self.repo, dirty=dirty)), \
                        mock.patch.object(fwlib, "Cmd", return_value=git):
                    with self.assertRaisesRegex(fwlib.HarnessError, expected):
                        s.init()

    def test_dataset_is_checked_after_calibration(self):
        self.data["meta"]["nights"][0]["seed_digests"]["fakeapp"] = "different"
        s = self.candidate()
        with mock.patch.object(lib, "repo_info", return_value=self.repo):
            rc, _ = run_guarded(s)
        self.assertIsInstance(rc, fwlib.HarnessError)
        self.assertIn("dataset", str(rc))

    def test_invalid_flag_combinations_have_hints_before_services_start(self):
        for flag in ("--resume", "--quick", "--smoke"):
            argv = ["run", "--rates-from", "source.json", flag]
            if flag == "--resume":
                argv.append("partial.json")
            rc, _, err = run_main(*argv)
            self.assertEqual(rc, 1)
            self.assertIn("--rates-from requires a new full session", err)
            self.assertIn("Try:", err)
