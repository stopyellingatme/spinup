"""Tests for scripts/perf/bundle.py."""

import contextlib
import importlib.util
import io
import json
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent


def load(name):
    spec = importlib.util.spec_from_file_location(name, HERE / (name + ".py"))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


bundle = load("bundle")


def write(root, rel, size):
    p = Path(root) / rel
    p.parent.mkdir(parents=True, exist_ok=True)
    p.write_bytes(b"x" * size)


def spa_build(root):
    """An SPA build of adapter-static: the browser sees the build directory as /."""
    imm = "_app/immutable/"
    write(root, imm + "entry/start.js", 1000)
    write(root, imm + "entry/start.js.br", 300)
    write(root, imm + "entry/start.js.gz", 400)
    write(root, imm + "assets/0.css", 500)
    write(root, imm + "assets/0.css.br", 100)
    write(root, imm + "assets/0.css.gz", 150)
    write(root, imm + "chunks/tiny.js", 20)  # no siblings: the plain size counts
    write(root, imm + "assets/logo.svg", 9999)  # not .js or .css
    write(root, "_app/version.json", 50)  # not under immutable
    write(root, "index.html", 6666)  # not under immutable
    write(root, "index.html.br", 666)


def run_main(argv):
    out, err = io.StringIO(), io.StringIO()
    with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
        rc = bundle.main(argv)
    return rc, out.getvalue(), err.getvalue()


class MeasureTests(unittest.TestCase):
    def test_spa_build_sums_siblings_apart(self):
        with tempfile.TemporaryDirectory() as d:
            spa_build(d)
            r = bundle.measure(d)
            self.assertEqual(r["files"], 3)
            self.assertEqual(r["raw_bytes"], 1520)
            self.assertEqual(r["br_bytes"], 420)
            self.assertEqual(r["gz_bytes"], 570)
            self.assertEqual([f["file"] for f in r["largest"]],
                             ["_app/immutable/entry/start.js", "_app/immutable/assets/0.css",
                              "_app/immutable/chunks/tiny.js"])

    def test_spa_build_with_one_file(self):
        with tempfile.TemporaryDirectory() as d:
            write(d, "_app/immutable/a.js", 10)
            write(d, "_app/immutable/a.js.br", 4)
            write(d, "index.html", 100)
            r = bundle.measure(d)
            self.assertEqual((r["raw_bytes"], r["br_bytes"], r["gz_bytes"]), (10, 4, 10))

    def test_client_dir_is_not_searched(self):
        # The old layout with client/_app/immutable is not an SPA build.
        with tempfile.TemporaryDirectory() as d:
            write(d, "client/_app/immutable/a.js", 10)
            with self.assertRaises(bundle.BundleError) as cm:
                bundle.measure(d)
            self.assertIn("bun --bun run build", cm.exception.hint)

    def test_largest_keeps_five(self):
        with tempfile.TemporaryDirectory() as d:
            for i in range(8):
                write(d, f"_app/immutable/c{i}.js", 10 + i)
            r = bundle.measure(d)
            self.assertEqual([f["raw_bytes"] for f in r["largest"]], [17, 16, 15, 14, 13])

    def test_missing_build_is_an_error(self):
        with tempfile.TemporaryDirectory() as d:
            with self.assertRaises(bundle.BundleError):
                bundle.measure(Path(d) / "nope")
            with self.assertRaises(bundle.BundleError):
                bundle.measure(d)

    def test_measure_command_prints_json(self):
        with tempfile.TemporaryDirectory() as d:
            spa_build(d)
            rc, out, _ = run_main(["measure", d])
            self.assertEqual(rc, 0)
            self.assertEqual(json.loads(out)["br_bytes"], 420)


class AssetsTests(unittest.TestCase):
    def test_other_prefix_beside_default(self):
        with tempfile.TemporaryDirectory() as d:
            write(d, "assets/a.js", 10)
            write(d, "assets/a.js.br", 4)
            write(d, "_app/immutable/z.js", 999)
            r = bundle.measure(d, assets="assets")
            self.assertEqual((r["files"], r["raw_bytes"], r["br_bytes"]), (1, 10, 4))
            self.assertEqual(r["largest"][0]["file"], "assets/a.js")

    def test_other_prefix_at_top(self):
        with tempfile.TemporaryDirectory() as d:
            write(d, "static/js/a.js", 10)
            r = bundle.measure(d, assets="static/js/")
            self.assertEqual(r["largest"][0]["file"], "static/js/a.js")
            rc, out, _ = run_main(["--assets", "static/js", "measure", d])
            self.assertEqual((rc, json.loads(out)["raw_bytes"]), (0, 10))
            rc, out, _ = run_main(["measure", d, "--assets=static/js"])
            self.assertEqual((rc, json.loads(out)["raw_bytes"]), (0, 10))

    def test_default_does_not_see_other_prefix(self):
        with tempfile.TemporaryDirectory() as d:
            write(d, "assets/a.js", 10)
            with self.assertRaises(bundle.BundleError) as cm:
                bundle.measure(d)
            self.assertIn("_app/immutable", str(cm.exception))

    def test_first_load_with_other_prefix(self):
        with tempfile.TemporaryDirectory() as d:
            write(d, "assets/a.js", 50)
            write(d, "assets/a.js.br", 7)
            page = '<script src="/assets/a.js"></script>'
            self.assertEqual(bundle.first_load_br_bytes(page, "/", d, assets="assets"), (7, 1))

    def test_rejected_values(self):
        with tempfile.TemporaryDirectory() as d:
            write(d, "assets/a.js", 10)
            for bad in ("", "  ", "/assets", "\\assets", "a\\..\\b", "C:/assets", "..", "a/../b", "../x", ".", "/"):
                with self.assertRaises(bundle.BundleError, msg=bad) as cm:
                    bundle.measure(d, assets=bad)
                self.assertTrue(cm.exception.hint, bad)
                rc, _, err = run_main(["--assets", bad, "measure", d])
                self.assertEqual(rc, 2, bad)
                self.assertIn("Try:", err)
            rc, _, err = run_main(["measure", d, "--assets"])
            self.assertEqual(rc, 2)
            self.assertIn("Try:", err)


class CheckTests(unittest.TestCase):
    def budgets(self, d, data):
        p = Path(d) / "budgets.json"
        p.write_text(data if isinstance(data, str) else json.dumps(data))
        return str(p)

    def test_in_budget_prints_one_line(self):
        with tempfile.TemporaryDirectory() as d:
            spa_build(d)
            rc, out, err = run_main(["check", d, self.budgets(d, {"web_bundle_raw_bytes": 1520,
                                                                   "web_bundle_br_bytes": 420})])
            self.assertEqual(rc, 0, err)
            self.assertEqual(len(out.strip().splitlines()), 1)
            self.assertIn("in budget", out)

    def test_missing_key_means_no_limit(self):
        with tempfile.TemporaryDirectory() as d:
            spa_build(d)
            rc, out, _ = run_main(["check", d, self.budgets(d, {"other": 1})])
            self.assertEqual(rc, 0)
            self.assertIn("no limit", out)

    def test_raw_above_budget_fails(self):
        with tempfile.TemporaryDirectory() as d:
            spa_build(d)
            rc, _, err = run_main(["check", d, self.budgets(d, {"web_bundle_raw_bytes": 1519})])
            self.assertEqual(rc, 1)
            self.assertIn("raw_bytes 1,520 is above web_bundle_raw_bytes 1,519", err)
            self.assertIn("Try:", err)

    def test_br_above_budget_fails(self):
        with tempfile.TemporaryDirectory() as d:
            spa_build(d)
            rc, _, err = run_main(["check", d, self.budgets(d, {"web_bundle_br_bytes": 100})])
            self.assertEqual(rc, 1)
            self.assertIn("br_bytes 420 is above web_bundle_br_bytes 100", err)

    def test_bad_budgets_are_usage_errors(self):
        with tempfile.TemporaryDirectory() as d:
            spa_build(d)
            for data in ("{", "[]", {"web_bundle_br_bytes": -1}, {"web_bundle_raw_bytes": "big"},
                         {"web_bundle_raw_bytes": True}):
                rc, _, err = run_main(["check", d, self.budgets(d, data)])
                self.assertEqual(rc, 2, data)
                self.assertIn("Try:", err)
            rc, _, err = run_main(["check", d, str(Path(d) / "missing.json")])
            self.assertEqual(rc, 2)

    def test_usage(self):
        self.assertEqual(run_main([])[0], 2)
        self.assertEqual(run_main(["measure"])[0], 2)
        self.assertEqual(run_main(["check", "x"])[0], 2)
        self.assertEqual(run_main(["--help"])[0], 0)


PAGE = """<!doctype html><html><head>
<link href="./_app/immutable/entry/start.js" rel="modulepreload">
<link href="./_app/immutable/chunks/tiny.js" rel="modulepreload">
<link href="./_app/immutable/assets/0.css" rel="stylesheet">
<link href="https://cdn.example.com/x.js" rel="modulepreload">
</head><body>
<script>
  import("./_app/immutable/entry/start.js").then(async (kit) => {
    const app = await import("./_app/immutable/entry/app.js");
  });
</script>
<script src="/_app/immutable/chunks/tiny.js"></script>
</body></html>"""


class FirstLoadTests(unittest.TestCase):
    def test_targets_are_resolved_and_unique(self):
        self.assertEqual(bundle.page_targets(PAGE, "/login"),
                         ["/_app/immutable/entry/start.js", "/_app/immutable/chunks/tiny.js",
                          "/_app/immutable/entry/app.js"])

    def test_first_load_sums_brotli_siblings(self):
        with tempfile.TemporaryDirectory() as d:
            spa_build(d)
            write(d, "_app/immutable/entry/app.js", 900)
            write(d, "_app/immutable/entry/app.js.br", 200)
            self.assertEqual(bundle.first_load_br_bytes(PAGE, "/login", d), (300 + 20 + 200, 3))

    def test_first_load_missing_file_is_an_error(self):
        with tempfile.TemporaryDirectory() as d:
            spa_build(d)
            with self.assertRaises(bundle.BundleError):
                bundle.first_load_br_bytes(PAGE, "/login", d)


if __name__ == "__main__":
    unittest.main()
