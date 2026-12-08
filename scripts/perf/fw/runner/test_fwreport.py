"""Tests for the deterministic Markdown report."""
import contextlib
import io
import json
import re
import tempfile
import unittest
from pathlib import Path
from . import fwreport, result
from .test_result import make_result
from .test_window import DATA


class ReportTest(unittest.TestCase):
    def test_golden_and_sections(self):
        res = result.load(DATA / "result_full.json")
        text = fwreport.build(res)
        self.assertEqual(text + "\n", (DATA / "report_full.md").read_text())
        self.assertIn("| Framework | Data path | 1 core req/s | 2 core req/s | Scaling | App CPU/request us (1c / 2c) | Sustainable rate, p99 < 100 ms (1c / 2c) | p99 at rate A ms (1c / 2c) | p99 at rate B ms (1c / 2c) | Idle / warm memory MiB (1c / 2c) | Start time ms (1c / 2c) | Statements/request | Writes/request (WAL bytes) | Repeats | Label |", text)
        self.assertIn("W1: a floor measure", text)
        self.assertIn("default middleware", text)
        self.assertIn("Ceilings", text)
        self.assertNotIn("no data", text)
        self.assertEqual(fwreport.build(res), fwreport.build(json.loads(json.dumps(res, sort_keys=True))))
        banned = r"(?i)" + "|".join(("no" + "de", "p" + "n" + "pm", "core" + "pack", "n" + "pm", "n" + "px"))
        self.assertIsNone(re.search(banned, text))
        self.assertIsNone(re.search(r"(?i)\b(best|fastest|winner overall)\b", text))

    def test_scope_line_names_the_host_kind(self):
        res = result.load(DATA / "result_full.json")
        self.assertIn("covers one laptop, one VM, and one", fwreport.build(res))
        res["meta"]["host_os"] = "linux"
        text = fwreport.build(res)
        self.assertIn("covers one Linux host, no VM, and one", text)
        self.assertNotIn("one laptop", text)

    def test_absent_and_failed(self):
        res = make_result(True)
        res["meta"]["ceilings"] = None
        for fw in res["frameworks"].values():
            for core in fw["cores"].values():
                core["frozen"]["W2"]["A"] = None
                core["summary"]["W2"]["open"].pop("A", None)
                core["starts"] = {"status": "not run", "reason": "quick"}
                core["summary"]["W2"]["start_ms"] = None
        result.fail_framework(res, "spinup_cacheoff", "conformance", "invalid response")
        text = fwreport.build(res)
        self.assertIn("pending (pilot #99)", text)
        self.assertIn("Not measured: issue #83", text)
        self.assertIn("conformance failed: no number", text)
        failed = [line for line in text.splitlines() if line.startswith("| spinup_cacheoff | failed:")]
        self.assertTrue(failed)
        self.assertFalse(any(re.search(r"\d", line) for line in failed))
        self.assertIn("not run (quick)", text)

    def test_low_samples_and_below_a(self):
        res = make_result(True)
        for fw in res["frameworks"].values():
            for core in fw["cores"].values():
                core["frozen"]["W2"]["below_A"] = True
                core["summary"]["W2"]["open"]["B"]["merged"]["p999"] = None
        text = fwreport.build(res)
        self.assertIn("n/a (below rate A)", text)
        self.assertIn("n/a (under 10,000 samples)", text)

    def test_main(self):
        with tempfile.TemporaryDirectory() as tmp:
            target = Path(tmp) / "report.md"
            self.assertEqual(fwreport.main(DATA / "result_full.json", target, echo=False), 0)
            self.assertTrue(target.is_file())
            with contextlib.redirect_stderr(io.StringIO()) as errors:
                self.assertEqual(fwreport.main(Path(tmp) / "missing", echo=False), 1)
            self.assertIn("Try:", errors.getvalue())


class ReportBoundaryTest(unittest.TestCase):
    def test_sweep_and_marks(self):
        res = make_result(True)
        res["kind"] = "sweep"
        res["sweeps"] = {"spinup": {"1": {"points": [{"id": "small", "connections": 4, "knobs": {"GOGC": "100"},
            "saturation": 6000, "steps": [], "score": 3000, "status": "complete"},
            {"id": "large", "connections": 8, "score": None, "status": "not run (time box)"}],
            "winner": 0, "time_box_s_used": 7200}}}
        res["frameworks"]["spinup"]["cores"]["1"]["dropped"].append({"phase": "measured", "index": 0,
            "window": "w2_sat", "failure": {"check": "placement", "class": "noise"}, "action": "rerun_repeat"})
        text = fwreport.build(res)
        self.assertIn("not run (time box)", text)
        self.assertIn("Winner: 0", text)
        self.assertIn("placement", text)
        self.assertIn("rerun_repeat", text)

    def test_f20_a_sweep_that_did_not_run_makes_no_latency_claim(self):
        cases = {"failed (container start)": "failed (container start)",
                 "not run (no W2 saturation)": "not run (no W2 saturation)",
                 "stopped": "failed: stopped"}
        for status, want in cases.items():
            with self.subTest(status=status):
                got = fwreport._sustainable({"sustainable": {"status": status, "result": None}}, "W2")
                self.assertEqual(got, want)
                self.assertNotIn("no passing step", got)
        ran = {"status": "run", "result": {"rate": None}}
        self.assertEqual(fwreport._sustainable({"sustainable": ran}, "W2"), "n/a (no passing step) one run")
        self.assertEqual(fwreport._sustainable({"sustainable": {"status": "run", "result": {"rate": 1200}}}, "W2"),
                         "1,200 one run")

    def test_unverified_and_missing_data(self):
        res = make_result(True)
        res["frameworks"]["spinup"]["descriptor"]["body"]["verified"] = False
        res["frameworks"]["spinup"]["cores"]["1"]["summary"]["W2"]["app_us_per_req"] = None
        text = fwreport.build(res)
        self.assertIn("not verified, not for publication", text)
        self.assertIn("no data", text)
