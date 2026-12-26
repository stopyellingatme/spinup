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

    def test_a_sweep_with_fixed_steps_says_so_and_gives_no_headline_winner(self):
        res = make_result(True)
        res["kind"] = "sweep"
        step = {"pct": 45.6, "rate": 912, "fixed": True, "p99_ms": 12.0, "passed": True}
        res["sweeps"] = {"spinup": {"1": {"points": [{"id": "small", "connections": 4, "knobs": {}, "saturation": 2000,
            "steps": [step], "score": 912, "status": "run"}], "winner": "small", "time_box_s_used": 60}}}
        plain = fwreport.build(res)
        self.assertIn("Winner: small.\n", plain)
        self.assertNotIn("fixed", plain.split("## Tuning sweeps")[1].split("## Spinup cache rows")[0].replace("fixed 912", ""))
        res["meta"]["step_rates"] = [600, 912]
        text = fwreport.build(res).split("## Tuning sweeps")[1].split("## Spinup cache rows")[0]
        self.assertIn("fixed 912 req/s (45.6% of saturation)", text)
        self.assertIn("The steps were fixed at 600, 912 req/s (--step-rates)", text)
        self.assertIn("no headline winner", text)

    def test_the_fixed_steps_of_a_sweep_give_the_note_when_the_meta_has_no_step_rates(self):
        res = make_result(True)
        res["kind"] = "sweep"
        self.assertIsNone(res["meta"].get("step_rates"))
        step = {"pct": 45.6, "rate": 912, "fixed": True, "p99_ms": 12.0, "passed": True}
        res["sweeps"] = {"spinup": {"1": {"points": [{"id": "small", "connections": 4, "knobs": {}, "saturation": 2000,
                                                      "steps": [step], "score": 912, "status": "run"}],
                                          "winner": "small", "time_box_s_used": 60, "fixed_steps": [600, 912]},
                                  "2": {"points": [], "winner": "small", "time_box_s_used": 60}}}
        text = fwreport.build(res).split("## Tuning sweeps")[1].split("## Spinup cache rows")[0]
        self.assertIn("The steps were fixed at 600, 912 req/s (--step-rates)", text)
        self.assertEqual(text.count("no headline winner"), 1)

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


def add_nights(res, statuses=("complete", "complete"), anchor_rps=None):
    """Turns a one-night result into a result over several nights, with one anchor repeat for each night."""
    res["meta"]["nights"] = [
        {"n": i + 1, "started": f"2026-12-0{i + 1}T22:00:00Z", "ended": f"2026-12-0{i + 2}T07:00:00Z", "status": status,
         "reason": None, "deadline": "2026-12-09T07:00:00+00:00", "units": 5 + i, "setup_s": 600.0,
         "paused_containers": ["other-app"] if i else [], "harness_sha": "abc", "dirty": False,
         "calibration": None if i == 0 else {"max_diff_pct": 1.2, "offenders": [], "attempts": 1}}
        for i, status in enumerate(statuses)]
    res["meta"]["anchors"] = {"ids": ["spinup"], "windows": ["w1_sat", "w2_sat"]}
    core = res["frameworks"]["spinup"]["cores"]["1"]
    core["anchors"] = [{"phase": "anchors", "index": 2 * i, "night": i + 1, "image": "spinup:local", "env": {},
                        "windows": [{"mode": "closed", "status": "kept", "workload": "W2", "checks": {},
                                     "facts": {"rps": rps, "app_us_per_req": 90.0}}]}
                       for i, rps in enumerate(anchor_rps or [1000, 1020][:len(statuses)])]
    for i, rep in enumerate(core["repeats"]):
        rep["night"] = i % len(statuses) + 1
    return res


class MultiNightReportTest(unittest.TestCase):
    def test_a_one_night_result_has_none_of_the_new_text(self):
        text = fwreport.build(make_result(True))
        for part in ("## Nights", "Anchors between nights", "PARTIAL RESULT", "| Night |", "repeats by night", "spans"):
            self.assertNotIn(part, text)
        self.assertIn("Difference between sessions: one session in this result (issue #102)", text)

    def test_the_nights_table_lists_each_night(self):
        text = fwreport.build(add_nights(make_result(True)))
        self.assertIn("## Nights", text)
        self.assertIn("| Night | Started | Ended | Status | Units | Deadline | Calibration against night 1 | Window reference | Setup minutes | Paused containers | Reason |", text)
        self.assertRegex(text, r"\| 1 \| 2026-12-01T22:00:00Z \| 2026-12-02T07:00:00Z \| complete \| 5 \| .* \| start of session \| night 1 \| 10\.0 \| none \| none \|")
        self.assertRegex(text, r"\| 2 \| .* \| complete \| 6 \| .* \| largest difference 1\.20 percent, attempts 1 \| night 1 \| 10\.0 \| 1 container \| none \|")
        self.assertIn("this result spans 2 nights", text)
        self.assertIn("one session over 2 nights", text)
        self.assertNotIn("other-app", text)

    def test_a_public_result_holds_the_count_of_paused_containers_only(self):
        res = add_nights(make_result(True))
        clean = result.public(res, "/repo", "/home/x", "host")
        self.assertEqual([n["paused_containers"] for n in clean["meta"]["nights"]], [0, 1])
        self.assertNotIn("other-app", json.dumps(clean))
        self.assertEqual(res["meta"]["nights"][1]["paused_containers"], ["other-app"])  # the local result keeps the names
        text = fwreport.build(clean)
        self.assertNotIn("other-app", text)
        self.assertRegex(text, r"10\.0 \| 1 container \| none \|")

    def test_the_anchor_section_shows_the_difference_to_night_1(self):
        text = fwreport.build(add_nights(make_result(True)))
        self.assertIn("## Anchors between nights", text)
        self.assertRegex(text, r"\| spinup c1 W2 \| 1 \| 1,000 \| 90\.0 \| 0\.00 \| n/a \| no \|")
        self.assertRegex(text, r"\| spinup c1 W2 \| 2 \| 1,020 \| 90\.0 \| 2\.00 \| n/a \| no \|")
        self.assertIn("They correct no other row.", text)

    def test_an_anchor_above_the_tolerance_is_flagged(self):
        text = fwreport.build(add_nights(make_result(True), anchor_rps=[1000, 900]))
        self.assertRegex(text, r"\| spinup c1 W2 \| 2 \| 900 \| 90\.0 \| -10\.0 \| n/a \| yes \|")

    def test_a_night_with_no_anchor_value_shows_no_data(self):
        res = add_nights(make_result(True), anchor_rps=[1000])
        text = fwreport.build(res)
        self.assertRegex(text, r"\| spinup c1 W2 \| 2 \| no data \| no data \| no data \| no data \| no data \|")

    def test_a_refused_night_has_no_anchor_row(self):
        res = add_nights(make_result(True), statuses=("complete", "refused"), anchor_rps=[1000])
        text = fwreport.build(res)
        self.assertNotRegex(text, r"\| spinup c1 W2 \| 2 \|")
        self.assertIn("| refused |", text)

    def test_the_repeat_table_has_a_night_column_and_the_count_by_night(self):
        text = fwreport.build(add_nights(make_result()))
        self.assertIn("| Cores | Phase | Index | Night | Image | Environment |", text)
        self.assertRegex(text, r"\| 1 \| anchors \| 0 \| 1 \| spinup:local \|")
        self.assertRegex(text, r"- cores 1: repeats by night: 1:\d+ 2:\d+")

    def test_a_paused_result_has_the_partial_banner_first(self):
        res = add_nights(make_result(True), statuses=("paused",), anchor_rps=[1000])
        res["meta"]["status"] = "paused"
        text = fwreport.build(res)
        first = text.splitlines()[0]
        self.assertRegex(first, r"^PARTIAL RESULT: \d+ of \d+ units, not for publication$")
        self.assertIn("## Nights", text)
        self.assertIn("Status: paused.", text)

    def test_the_report_is_stable(self):
        res = add_nights(make_result(True))
        self.assertEqual(fwreport.build(res), fwreport.build(json.loads(json.dumps(res, sort_keys=True))))

    def test_the_text_holds_no_banned_claim(self):
        text = fwreport.build(add_nights(make_result(True)))
        self.assertIsNone(re.search(r"(?i)\b(best|fastest|winner overall)\b", text))
