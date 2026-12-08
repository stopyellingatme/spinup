"""Tests of the tools image and the tools container (design section 3.4)."""

import tempfile
import unittest
from pathlib import Path

from fw.harness import fwlib
from fw.runner import fakes, tools

DIGEST = "sha256:" + "c" * 64


class PlatformTest(unittest.TestCase):
    def test_build_argv_names_the_platform_only_when_given(self):
        self.assertNotIn("--platform", tools.build_argv("python:x@" + DIGEST, "/tmp"))
        argv = tools.build_argv("python:x@" + DIGEST, "/tmp", fwlib.AMD64)
        self.assertEqual(argv[1:3], ["--platform", "linux/amd64"])

    def test_the_image_must_match_the_engine(self):
        st = fakes.new_state(arch="x86_64")
        st["images"][tools.IMAGE] = {"id": "sha256:" + "b" * 64, "labels": {tools.LABEL: "python:new@" + DIGEST},
                                     "size": 1, "platform": "linux/arm64"}
        checks, _ = tools.check_image(fakes.FakeDocker(st), "python:new@" + DIGEST, fwlib.AMD64)
        self.assertEqual(checks[0].status, "fail")
        self.assertIn("linux/arm64", checks[0].detail)
        self.assertIn("tools-image --force", checks[0].hint)


class ToolsTest(unittest.TestCase):
    def test_pin_from_a_fixture(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "stackversions.yaml"
            path.write_text("images:\n"
                            f'  python:            {{ image: python, tag: "3.15.2-slim-trixie", digest: "{DIGEST}" }}   # x\n')
            self.assertEqual(tools.pin(path), f"python:3.15.2-slim-trixie@{DIGEST}")
            path.write_text("images:\n")
            with self.assertRaises(Exception) as ctx:
                tools.pin(path)
            self.assertIn("Try:", str(ctx.exception))

    def test_stale_label_fails_the_preflight(self):
        st = fakes.new_state()
        st["images"][tools.IMAGE] = {"id": "sha256:" + "b" * 64, "labels": {tools.LABEL: "python:old@" + DIGEST},
                                     "size": 1}
        checks, _ = tools.check_image(fakes.FakeDocker(st), "python:new@" + DIGEST)
        base = next(c for c in checks if c.name == "tools base")
        self.assertEqual(base.status, "fail")
        self.assertIn("tools-image --force", base.hint)
        st["images"][tools.IMAGE]["labels"][tools.LABEL] = "python:new@" + DIGEST
        checks, rec = tools.check_image(fakes.FakeDocker(st), "python:new@" + DIGEST)
        self.assertTrue(all(c.status == "ok" for c in checks), checks)
        self.assertEqual(rec["base"], "python:new@" + DIGEST)

    def test_missing_image_names_the_command(self):
        checks, _ = tools.check_image(fakes.FakeDocker(fakes.new_state()), "python:new@" + DIGEST)
        self.assertEqual(checks[0].status, "fail")
        self.assertIn("fwbench.py tools-image", checks[0].hint)

    def test_argv(self):
        t = tools.Tools(fakes.FakeDocker(), "/repo", "/work", [8, 9])
        argv = t.argv("seed", ["--db", "x"])
        self.assertIn("--pull=never", argv)
        self.assertIn("--cpuset-cpus=8-9", argv)
        self.assertIn("/repo/scripts/perf:/perf:ro", argv)
        self.assertIn("/work/data:/fwdata", argv)
        self.assertEqual(argv[-5:], ["-I", "-B", "/perf/fw/dataset/seed.py", "--db", "x"])
        self.assertEqual(argv[argv.index("--name") + 1], "fwbench-tools")
        with self.assertRaises(Exception):
            t.argv("other", [])

    def test_build_skips_a_current_image(self):
        st = fakes.new_state()
        st["images"][tools.IMAGE] = {"id": "sha256:" + "b" * 64, "labels": {tools.LABEL: "python:x@" + DIGEST},
                                     "size": 1}
        docker = fakes.FakeDocker(st)
        self.assertFalse(tools.build_image(docker, "python:x@" + DIGEST, out=lambda *_: None))
        self.assertFalse(any(c[:1] == ["build"] for c in st["calls"]))
        argv = tools.build_argv("python:x@" + DIGEST, "/empty")
        self.assertIn("PYTHON_IMAGE=python:x@" + DIGEST, argv)
        self.assertIn(f"{tools.LABEL}=python:x@{DIGEST}", argv)
        self.assertEqual(argv[-5:], ["-t", tools.IMAGE, "-f", "-", "/empty"])


if __name__ == "__main__":
    unittest.main()
