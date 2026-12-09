"""Tests of the fwbench.py command line: smoke flag, check, baseline, caffeinate."""

import argparse
import contextlib
import io
import json
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from fw.harness import fwlib
from . import fwbench, result
from .test_result import make_result


def run_main(*argv):
    out, err = io.StringIO(), io.StringIO()
    with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
        rc = fwbench.main(list(argv))
    return rc, out.getvalue(), err.getvalue()


class FwbenchTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)

    def write(self, smoke):
        res = make_result()
        if smoke:
            res["meta"]["smoke"] = True
        path = Path(self.tmp.name) / "r.json"
        result.write_atomic(path, res)
        return str(path)

    def test_run_takes_smoke(self):
        a = fwbench.parser().parse_args(["run", "--smoke", "--cores", "1"])
        self.assertTrue(a.smoke)
        self.assertFalse(fwbench.parser().parse_args(["run"]).smoke)
        self.assertIn("macOS only", fwbench.parser().format_help() + [
            act for act in fwbench.parser()._subparsers._group_actions[0].choices["run"]._actions
            if "--vm-process" in act.option_strings][0].help)

    def test_check_prints_the_smoke_state(self):
        rc, out, _ = run_main("check", self.write(True))
        self.assertEqual(rc, 0, out)
        self.assertIn("smoke: yes. " + fwlib.SMOKE_BANNER, out)
        rc, out, _ = run_main("check", self.write(False))
        self.assertIn("smoke: no", out)

    def test_check_passes_for_a_result_with_and_without_step_rates(self):
        path = Path(self.write(False))
        res = json.loads(path.read_text())
        res["meta"].pop("step_rates", None)  # an old result
        result.write_atomic(path, res)
        self.assertEqual(run_main("check", str(path))[0], 0)
        res["meta"]["step_rates"] = [600, 912]
        result.write_atomic(path, res)
        self.assertEqual(run_main("check", str(path))[0], 0)
        res["meta"]["step_rates"] = [912, 600]
        result.write_atomic(path, res)
        rc, out, _ = run_main("check", str(path))
        self.assertEqual(rc, 1)
        self.assertIn("$.meta.step_rates", out)

    def test_baseline_refuses_a_smoke_result(self):
        rc, out, err = run_main("baseline", self.write(True))
        self.assertEqual(rc, 1)
        self.assertIn("smoke result", err)
        self.assertIn("Try:", err)

    def test_caffeinate_runs_only_on_a_mac_without_a_host_command(self):
        with mock.patch.object(fwbench.sys, "platform", "linux"), mock.patch.object(fwbench.subprocess, "Popen") as popen:
            self.assertIsNone(fwbench.start_caffeinate())
            popen.assert_not_called()


class DeadlineEpochTest(unittest.TestCase):
    def setUp(self):
        # 2026-12-09 12:00:00 local time
        self.now = fwbench.datetime.datetime(2026, 12, 9, 12, 0, 0).timestamp()

    def at(self, y, mo, d, h, mi):
        return fwbench.datetime.datetime(y, mo, d, h, mi).timestamp()

    def test_a_clock_time_after_now_is_today(self):
        self.assertEqual(fwbench.deadline_epoch("13:30", self.now), self.at(2026, 12, 9, 13, 30))

    def test_a_clock_time_before_now_is_tomorrow(self):
        self.assertEqual(fwbench.deadline_epoch("07:30", self.now), self.at(2026, 12, 10, 7, 30))

    def test_a_clock_time_equal_to_now_is_tomorrow(self):
        self.assertEqual(fwbench.deadline_epoch("12:00", self.now), self.at(2026, 12, 10, 12, 0))

    def test_an_iso_time_without_an_offset_is_local(self):
        self.assertEqual(fwbench.deadline_epoch("2026-12-11T07:30", self.now), self.at(2026, 12, 11, 7, 30))

    def test_an_iso_time_with_an_offset_keeps_the_offset(self):
        self.assertEqual(fwbench.deadline_epoch("2026-12-11T07:30:00+00:00", self.now), 1796974200.0)

    def test_a_relative_time(self):
        self.assertEqual(fwbench.deadline_epoch("+9h", self.now), self.now + 9 * 3600)
        self.assertEqual(fwbench.deadline_epoch("+30m", self.now), self.now + 1800)
        self.assertEqual(fwbench.deadline_epoch("+1.5h", self.now), self.now + 5400)

    def test_a_bad_text_gives_a_try_line(self):
        for text in ("tomorrow", "25:99", "9h", "", "+h"):
            with self.subTest(text=text), self.assertRaises(fwbench.HarnessError) as ctx:
                fwbench.deadline_epoch(text, self.now)
            self.assertIn("Try: --deadline 07:30", str(ctx.exception))


class StepRatesFlagTest(unittest.TestCase):
    def parse(self, *rest):
        return fwbench.parser().parse_args(["sweep", "--framework", "spinup", *rest])

    def test_the_default_is_none_and_a_list_is_a_tuple(self):
        self.assertIsNone(self.parse().step_rates)
        self.assertEqual(self.parse("--step-rates", "600,912,1200").step_rates, (600, 912, 1200))
        self.assertEqual(self.parse("--step-rates", "912").step_rates, (912,))
        self.assertEqual(len(self.parse("--step-rates", ",".join(str(i) for i in range(1, 13))).step_rates), 12)

    def test_a_bad_list_gives_what_why_and_a_try_line(self):
        cases = {"": "empty", "a,b": "whole numbers", "0,5": "not positive", "-5": "not positive",
                 "912,912": "strictly ascending", "1200,912": "strictly ascending", "9.5": "whole numbers",
                 ",".join(str(i) for i in range(1, 14)): "limit is 12"}
        for text, why in cases.items():
            with self.subTest(text=text), self.assertRaises(argparse.ArgumentTypeError) as ctx:
                fwbench.step_rates(text)
            self.assertIn(why, str(ctx.exception))
            self.assertIn("Try:", str(ctx.exception))

    def test_a_bad_list_exits_with_the_message(self):
        with contextlib.redirect_stderr(io.StringIO()) as err, self.assertRaises(SystemExit):
            self.parse("--step-rates", "5,3")
        self.assertIn("Try: --step-rates", err.getvalue())

    def test_run_does_not_take_the_option(self):
        with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
            fwbench.parser().parse_args(["run", "--step-rates", "912"])


class RunFlagsTest(unittest.TestCase):
    def test_the_parser_takes_the_new_flags(self):
        a = fwbench.parser().parse_args(["run", "--deadline", "07:30", "--anchors", "spinup,django",
                                         "--pause-container", "one", "--pause-container", "two"])
        self.assertEqual((a.deadline, a.anchors, a.pause_container, a.resume), ("07:30", ["spinup", "django"], ["one", "two"], None))
        b = fwbench.parser().parse_args(["run"])
        self.assertEqual((b.deadline, b.anchors, b.pause_container, b.resume), (None, [], [], None))

    def test_an_abbreviation_resolves_to_the_full_name(self):
        self.assertEqual(fwbench.run_flags(["run", "--dead", "07:30", "--pause-container=x", "--resume", "f"]),
                         ["--deadline", "--pause-container", "--resume"])


class ResumeFlagsTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        res = make_result()
        res["meta"]["status"] = "paused"
        res["meta"]["args"] = ["run", "--frameworks", "spinup,spinup_cacheoff", "--cores", "1,2", "--jobs", "3"]
        self.path = Path(self.tmp.name) / "r.json"
        result.write_atomic(self.path, res)

    def merge(self, *flags):
        argv = ["run", "--resume", str(self.path), *flags]
        return fwbench.merge_resume(fwbench.parser().parse_args(argv), argv)

    def test_the_flags_of_night_1_carry_over(self):
        first = self.merge("--deadline", "07:30")
        self.assertEqual(first.frameworks, ["spinup", "spinup_cacheoff"])
        self.assertEqual(first.jobs, 3)
        self.assertEqual(first.out, str(self.path))
        self.assertEqual((first.resume, first.deadline), (str(self.path), "07:30"))

    def test_the_allowed_flags_change(self):
        first = self.merge("--jobs", "1", "--pause-container", "other", "--allow-container", "x")
        self.assertEqual((first.jobs, first.pause_container, first.allow_container), (1, ["other"], ["x"]))

    def test_a_flag_of_night_1_cannot_change(self):
        for flag, value in (("--frameworks", "spinup"), ("--cores", "1"), ("--quick", None), ("--anchors", "spinup")):
            with self.subTest(flag=flag), self.assertRaises(fwbench.HarnessError) as ctx:
                self.merge(*([flag, value] if value else [flag]))
            self.assertIn(f"the flag {flag} cannot change on resume", str(ctx.exception))
            self.assertIn("Try:", str(ctx.exception))

    def test_a_file_without_the_flags_of_night_1_is_refused(self):
        res = result.load(self.path)
        res["meta"]["args"] = []
        result.write_atomic(self.path, res)
        with self.assertRaises(fwbench.HarnessError) as ctx, contextlib.redirect_stderr(io.StringIO()):
            self.merge()
        self.assertIn("Try:", str(ctx.exception))

    def test_main_reports_a_refused_flag_with_a_try_line(self):
        rc, _, err = run_main("run", "--resume", str(self.path), "--frameworks", "spinup")
        self.assertEqual(rc, 1)
        self.assertIn("--frameworks", err)
        self.assertIn("Try:", err)

    def test_main_reports_a_bad_deadline_with_a_try_line(self):
        rc, _, err = run_main("run", "--deadline", "soon")
        self.assertEqual(rc, 1)
        self.assertIn("Try: --deadline 07:30", err)


class RunExitTest(unittest.TestCase):
    def fake_session(self, rc, night_units, restart_failed=()):
        s = mock.MagicMock()
        s.run.return_value = rc
        s.night_units = night_units
        s.restart_failed = list(restart_failed)
        s.res = {"meta": {"stop_reason": "the deadline is near"}}
        s.work = Path("/nonexistent-work")
        s.topo.bench_containers.return_value = []
        return s

    def run_with(self, s, *argv):
        guard = mock.MagicMock()
        guard.__enter__.return_value = guard
        guard.armed, guard.exit_code = True, 0
        with mock.patch.object(fwbench.session, "Session", return_value=s), mock.patch.object(fwbench.guardmod, "Guard", return_value=guard), \
                mock.patch.object(fwbench, "start_caffeinate"):
            return run_main("run", "--out", "/tmp/fwbench-test-out.json", *argv)

    def test_a_pause_prints_the_resume_command(self):
        rc, out, _ = self.run_with(self.fake_session(4, 5))
        self.assertEqual(rc, 4)
        self.assertIn("paused: the deadline is near", out)
        self.assertIn("Try: python3 -I -B scripts/perf/fw/runner/fwbench.py run --resume /tmp/fwbench-test-out.json --deadline HH:MM", out)
        self.assertNotIn("use a later --deadline", out)

    def test_a_pause_with_no_work_done_asks_for_a_later_deadline(self):
        rc, out, _ = self.run_with(self.fake_session(4, 0))
        self.assertEqual(rc, 4)
        self.assertIn("Try: use a later --deadline.", out)

    def test_a_complete_run_prints_no_resume_hint(self):
        rc, out, _ = self.run_with(self.fake_session(0, 9))
        self.assertEqual(rc, 0)
        self.assertNotIn("paused:", out)

    def test_a_container_that_did_not_start_fails_the_command(self):
        rc, _, err = self.run_with(self.fake_session(0, 9, restart_failed=["one", "two"]))
        self.assertEqual(rc, 1)
        self.assertIn("one, two", err)
        self.assertIn("Try: run 'docker start one two'", err)


class CheckNightsTest(unittest.TestCase):
    def test_check_shows_the_nights_and_the_units_left_of_a_paused_result(self):
        with tempfile.TemporaryDirectory() as tmp:
            res = make_result()
            res["meta"]["status"] = "paused"
            res["meta"]["nights"] = [{"n": 1, "status": "paused", "started": "2026-12-08T22:00:00Z", "units": 3}]
            path = Path(tmp) / "r.json"
            result.write_atomic(path, res)
            rc, out, _ = run_main("check", str(path))
            self.assertEqual(rc, 0, out)
            self.assertIn("status paused, night 1,", out)
            self.assertIn("units left", out)
            self.assertIn("nights: 1", out)

    def test_check_of_an_old_result_prints_no_nights(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "r.json"
            result.write_atomic(path, make_result())
            rc, out, _ = run_main("check", str(path))
            self.assertEqual(rc, 0, out)
            self.assertNotIn("nights:", out)
            self.assertNotIn("units left", out)
