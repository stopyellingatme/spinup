"""Tests of the fwbench.py command line: smoke flag, check, baseline, caffeinate."""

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

    def test_baseline_refuses_a_smoke_result(self):
        rc, out, err = run_main("baseline", self.write(True))
        self.assertEqual(rc, 1)
        self.assertIn("smoke result", err)
        self.assertIn("Try:", err)

    def test_caffeinate_runs_only_on_a_mac_without_a_host_command(self):
        with mock.patch.object(fwbench.sys, "platform", "linux"), mock.patch.object(fwbench.subprocess, "Popen") as popen:
            self.assertIsNone(fwbench.start_caffeinate())
            popen.assert_not_called()
