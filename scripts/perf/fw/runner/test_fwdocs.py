"""Tests for the generated benchmark page and accessible charts."""
import copy
import contextlib
import io
import json
import re
import tempfile
import unittest
import xml.etree.ElementTree as ET
from pathlib import Path
from . import fwbench, fwdocs, fwreport, result

FIXTURE = Path(__file__).parent / "testdata" / "docs-placeholder.json"
NS = {"s": "http://www.w3.org/2000/svg"}


class DocsTest(unittest.TestCase):
    def fixture(self):
        return result.load(FIXTURE)

    def test_page_matches_report(self):
        res = self.fixture()
        page = fwdocs.build(res)["framework-benchmark.md"]
        report = []
        fwreport._headline(report, res, "W2")
        rows = [line for line in report if line.startswith("| ")][1:]
        for row in rows:
            cells = re.split(r"(?<!\\)\|", row)[1:-1]
            expected = "|" + "|".join(cells[i] for i in (0, 1, 2, 3, 4, 7, 14)) + "|"
            self.assertIn(expected, page)
        self.assertIn("spinup_cacheoff", page)
        self.assertIn("**Preliminary.**", page)
        self.assertIn("placeholder", page.lower())
        self.assertIn(res["meta"]["repo"]["sha"], page)
        self.assertNotIn("```", page)
        for limit in fwreport.LIMITS:
            self.assertIn(limit, page)

    def test_publication_conditions(self):
        res = self.fixture()
        res["meta"].update(status="complete", label_notes=[])
        for fw in res["frameworks"].values():
            fw.setdefault("descriptor", {}).setdefault("body", {})["verified"] = True
        self.assertNotIn("**Preliminary.**", fwdocs.build(res)["framework-benchmark.md"])
        for change in ("status", "verified", "label"):
            altered = copy.deepcopy(res)
            if change == "status":
                altered["meta"]["status"] = "paused"
            elif change == "verified":
                altered["frameworks"]["spinup"]["descriptor"]["body"]["verified"] = False
            else:
                altered["frameworks"]["spinup"]["cores"]["1"]["summary"]["W2"]["labels"] = ["not for publication"]
            self.assertIn("**Preliminary.**", fwdocs.build(altered)["framework-benchmark.md"])

    def test_charts_and_missing_values(self):
        res = self.fixture()
        res["frameworks"]["spinup"]["descriptor"]["body"]["name"] = 'spinup <& "test"'
        for name, source in fwdocs.build(res).items():
            if not name.endswith(".svg"):
                continue
            root = ET.fromstring(source)
            self.assertEqual(root.attrib["role"], "img")
            for ident in root.attrib["aria-labelledby"].split():
                self.assertIsNotNone(root.find(f".//*[@id='{ident}']"))
            self.assertIn("@media (prefers-color-scheme: dark)", source)
            bars = root.findall(".//s:g[@class='bar']", NS)
            self.assertEqual(len(bars), 5)  # two spinup pairs, one django core, no failed row
            for bar in bars:
                title = bar.find("s:title", NS)
                self.assertIsNotNone(title)
                self.assertRegex(title.text, r"[12] core")
                self.assertNotIn("rails", title.text)
            self.assertIn('spinup &lt;&amp; &quot;test&quot;', source)
            self.assertIn("not run (core count)", source)
            self.assertIn("failed: conformance_failed", source)

    def test_command_and_determinism(self):
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp) / "docs"
            args = ["docs", str(FIXTURE), "--out-dir", str(out)]
            with contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(fwbench.main(args), 0)
                first = {p.name: p.read_bytes() for p in out.iterdir()}
                self.assertEqual(fwbench.main(args), 0)
            self.assertEqual(len(first), 3)
            self.assertEqual(first, {p.name: p.read_bytes() for p in out.iterdir()})
            res = self.fixture()
            self.assertEqual(fwdocs.build(res), fwdocs.build(json.loads(json.dumps(res, sort_keys=True))))

    def test_pending_and_below_rate_a_have_no_latency_bar(self):
        for frozen, status in (({"A": None}, "pending (pilot #99)"),
                               ({"A": 2000, "below_A": True}, "n/a (below rate A)")):
            res = self.fixture()
            res["frameworks"]["spinup"]["cores"]["1"]["frozen"]["W2"].update(frozen)
            source = fwdocs.build(res)["framework-benchmark-latency.svg"]
            root = ET.fromstring(source)
            self.assertEqual(len(root.findall(".//s:g[@class='bar']", NS)), 4)
            self.assertIn(status, source)

    def test_default_output_directory(self):
        args = fwbench.parser().parse_args(["docs", str(FIXTURE)])
        self.assertEqual(Path(args.out_dir), fwbench.REPO / "docs" / "reference")

    def test_smoke_refusal_matches_baseline(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "smoke.json"
            res = self.fixture()
            res["meta"]["smoke"] = True
            path.write_text(json.dumps(res))
            messages = []
            for cmd in ("baseline", "docs"):
                with contextlib.redirect_stderr(io.StringIO()) as errors:
                    self.assertEqual(fwbench.main([cmd, str(path)]), 1)
                messages.append(errors.getvalue())
            self.assertEqual(*messages)
            self.assertIn("Try:", messages[0])
