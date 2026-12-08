"""Tests of the spinup image builds (design section 3.3). No test runs a real build."""

import json
import tempfile
import unittest
from pathlib import Path

import lib
from fw.harness import fwlib
from fw.runner import fakes, spinupimg

REPO = Path(__file__).resolve().parents[4]
LINE = "\tsessionCacheMaxBytes   = 1024\n"


class FakeRun:
    """lib.run with a fixed exit code for go test and for the overlay go build.

    As lib.run does, a non-zero exit raises lib.Failure when check is true (F15).
    """

    def __init__(self, test_rc=0, overlay_build_rc=0):
        self.test_rc = test_rc
        self.overlay_build_rc = overlay_build_rc
        self.calls = []

    def __call__(self, argv, cwd=None, env=None, capture=False, check=True, timeout=None):
        self.calls.append((list(argv), cwd, dict(env or {})))
        rc, out = 0, "go version go1.27.2 darwin/arm64\n"
        if argv[:2] == ["git", "-C"]:
            rc, out = 0, "0123456789abcdef\n" if "rev-parse" in argv else ""
        elif argv[:2] == ["go", "test"]:
            rc, out = self.test_rc, "--- FAIL: TestFwbenchCacheOff\n" if self.test_rc else "ok\n"
        elif argv[:2] == ["go", "build"] and "-overlay" in argv:
            rc, out = self.overlay_build_rc, ""
        if check and rc != 0:
            raise lib.Failure(f"{' '.join(argv)} exited with code {rc}")
        return rc, out, ""


class PatchTest(unittest.TestCase):
    def test_the_line_must_match_one_time(self):
        self.assertIn("= 0", spinupimg.patch_codec("const (\n" + LINE + ")\n"))
        for text in ("no line\n", LINE + LINE, LINE.replace("1024", "2048"), LINE.replace("   ", " ")):
            with self.subTest(text=text), self.assertRaises(spinupimg.ImageError) as ctx:
                spinupimg.patch_codec(text)
            self.assertEqual(ctx.exception.check, "patch")
            self.assertIn("Try:", str(ctx.exception))

    def test_the_real_kit_line_matches(self):
        text = (REPO / spinupimg.CODEC).read_text()
        self.assertEqual(len(spinupimg.CODEC_LINE.findall(text)), 1)

    def test_overlays(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp) / "repo"
            (repo / "kit" / "auth").mkdir(parents=True)
            (repo / spinupimg.CODEC).write_text("package auth\n" + LINE)
            control, full, build = spinupimg.overlays(repo, Path(tmp) / "c")
            codec = str(repo / spinupimg.CODEC)
            test = str(repo / "kit" / "auth" / spinupimg.TEST_NAME)
            self.assertEqual(set(json.loads(control.read_text())["Replace"]), {test})
            self.assertEqual(set(json.loads(full.read_text())["Replace"]), {test, codec})
            self.assertEqual(set(json.loads(build.read_text())["Replace"]), {codec})
            patched = Path(json.loads(build.read_text())["Replace"][codec]).read_text()
            self.assertIn("sessionCacheMaxBytes   = 0", patched)
            text = (Path(tmp) / "c" / spinupimg.TEST_NAME).read_text()
            self.assertTrue(text.startswith("package auth\n"))
            self.assertIn("FWBENCH_WANT_ENTRIES", text)
            self.assertIn("c.Encode(deadline, values)", text)


class KeyAndEnvTest(unittest.TestCase):
    def test_cache_key(self):
        clean = {"rev-parse": "0123456789abcdef\n", "diff": ""}
        self.assertEqual(spinupimg.cache_key(REPO, lambda *a: clean[a[0]]), "0123456789ab")
        dirty = {"rev-parse": "0123456789abcdef\n", "diff": "diff --git a b\n"}
        key = spinupimg.cache_key(REPO, lambda *a: dirty[a[0]])
        self.assertRegex(key, r"^0123456789ab-dirty-[0-9a-f]{8}$")

    def test_the_key_has_the_goarch(self):
        clean = {"rev-parse": "0123456789abcdef\n", "diff": ""}
        self.assertEqual(spinupimg.cache_key(REPO, lambda *a: clean[a[0]], "amd64"), "0123456789ab-amd64")

    def test_build_env_for_the_platform(self):
        self.assertEqual(spinupimg.build_env_for(fwlib.AMD64), {"CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": "amd64"})
        self.assertEqual(spinupimg.build_env_for(fwlib.ARM64)["GOARCH"], "arm64")

    def test_build_env_and_dockerfile(self):
        env = spinupimg.build_env(REPO, jobs=2)
        self.assertEqual(env["GOFLAGS"], "-p=2")
        self.assertEqual(spinupimg.BUILD_ENV, {"CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": "arm64"})
        self.assertEqual(spinupimg.DOCKERFILE, 'FROM scratch\nCOPY api /api\nENTRYPOINT ["/api"]\n')


class CacheOffTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.repo = Path(self.tmp.name) / "repo"
        (self.repo / "kit" / "auth").mkdir(parents=True)
        (self.repo / spinupimg.CODEC).write_text("package auth\n" + LINE)
        self.cacheon = {"tag": "fwbench-spinup:k", "binary_sha256": "f" * 64}

    def builder(self, run):
        b = spinupimg.Builder(self.repo, Path(self.tmp.name) / "work", fakes.FakeDocker(), run=run, out=lambda *_: None)
        b._cacheon = lambda env: dict(self.cacheon)
        return b

    def test_a_failed_proof_refuses_the_variant(self):
        run = FakeRun(test_rc=1)
        recs = self.builder(run).build(cacheoff=True)
        off = recs["spinup_cacheoff"]
        self.assertIsNone(off["tag"])
        self.assertEqual(off["check"], "proof control")
        self.assertFalse(off["proof"]["passed"])
        tests = [c for c in run.calls if c[0][:2] == ["go", "test"]]
        self.assertEqual(tests[0][2]["FWBENCH_WANT_ENTRIES"], "1")
        self.assertEqual(tests[0][2]["GOWORK"], "off")

    def test_equal_binary_hashes_refuse_the_variant(self):
        b = self.builder(FakeRun())
        b._image = lambda env, img, tag, overlay, labels=(): {"tag": tag, "binary_sha256": "f" * 64}
        off = b.build(cacheoff=True)["spinup_cacheoff"]
        self.assertIsNone(off["tag"])
        self.assertEqual(off["check"], "binary hash")

    def test_a_passed_proof_gives_the_variant(self):
        run = FakeRun()
        b = self.builder(run)
        seen = {}

        def image(env, img, tag, overlay, labels=()):
            seen.update(overlay=overlay, labels=labels)
            return {"tag": tag, "binary_sha256": "e" * 64}

        b._image = image
        off = b.build(cacheoff=True)["spinup_cacheoff"]
        self.assertEqual(off["tag"], "fwbench-spinup-cacheoff:0123456789ab-arm64")
        self.assertTrue(off["proof"]["passed"])
        self.assertTrue(off["proof"]["binary_differs"])
        self.assertEqual(Path(seen["overlay"]).name, "overlay-build.json")
        self.assertIn("fwbench.cacheoff_proof=passed", seen["labels"])
        wants = [c[2]["FWBENCH_WANT_ENTRIES"] for c in run.calls if c[0][:2] == ["go", "test"]]
        self.assertEqual(wants, ["1", "0"])

    def test_a_failed_overlay_build_refuses_the_variant(self):
        # F15: lib.run raises lib.Failure. The session goes on without the variant.
        b = self.builder(FakeRun(overlay_build_rc=2))
        off = b.build(cacheoff=True)["spinup_cacheoff"]
        self.assertIsNone(off["tag"])
        self.assertEqual(off["status"], "not built")
        self.assertEqual(off["check"], "build")
        self.assertIn("exited with code 2", off["detail"])
        self.assertFalse(off["proof"]["passed"])

    def test_a_failed_docker_build_refuses_the_variant(self):
        b = self.builder(FakeRun())

        def image(env, img, tag, overlay, labels=()):
            raise spinupimg.HarnessError("docker build failed", "no space left on device", "free some disk")

        b._image = image
        off = b.build(cacheoff=True)["spinup_cacheoff"]
        self.assertIsNone(off["tag"])
        self.assertEqual(off["check"], "build")


class CacheMissTest(unittest.TestCase):
    """F27: a cache miss removes the old app of the key, so a pruned image or a stopped build rebuilds."""

    def test_a_cache_miss_removes_the_old_generated_app(self):
        with tempfile.TemporaryDirectory() as tmp:
            seen = {}

            def gen_app(shim, gen, modules, api_only):
                seen["stale"] = (gen / "app" / "stale.go").exists()
                seen["old_img"] = (gen.parent / "img" / "api").exists()
                (gen / "app").mkdir(parents=True)

            b = spinupimg.Builder(Path(tmp) / "repo", Path(tmp) / "work", fakes.FakeDocker(), run=FakeRun(),
                                  out=lambda *_: None, gen_app=gen_app, resources={})
            b.key = "0123456789ab"
            for rel in ("gen/app/stale.go", "img/api"):
                (b.dir / rel).parent.mkdir(parents=True, exist_ok=True)
                (b.dir / rel).write_text("old\n")
            (b.dir / "spinup.json").write_text("{}")
            b._image = lambda env, img, tag, overlay, labels=(): {"tag": tag, "id": "sha256:1", "binary_sha256": "e" * 64}
            rec = b._cacheon({"GOFLAGS": "-p=2"})
            self.assertEqual(seen, {"stale": False, "old_img": False})
            self.assertEqual(rec["tag"], "fwbench-spinup:0123456789ab")
            self.assertTrue((b.dir / "done").exists())
            self.assertEqual(json.loads((b.dir / "spinup.json").read_text())["id"], "sha256:1")


class PlatformBuildTest(unittest.TestCase):
    """D1: the build follows the engine architecture, and a binary of another machine is refused."""

    def make(self, tmp, arch, platform=None):
        st = fakes.new_state(arch=arch)
        run = FakeRun()

        def go(argv, cwd=None, env=None, capture=False, check=True, timeout=None):
            if argv[:2] == ["go", "build"] and "-o" in argv:
                Path(argv[argv.index("-o") + 1]).parent.mkdir(parents=True, exist_ok=True)
                Path(argv[argv.index("-o") + 1]).write_bytes(fakes.state_elf(st, (env or {}).get("GOARCH")))
            return run(argv, cwd, env, capture, check, timeout)

        docker = fakes.FakeDocker(st)
        b = spinupimg.Builder(Path(tmp) / "repo", Path(tmp) / "work", docker, run=go, out=lambda *_: None,
                              platform=platform)
        b.key = "0123456789ab-" + fwlib.platform_for_arch(arch).goarch
        return b, run, st

    def test_an_amd64_engine_builds_an_amd64_binary(self):
        with tempfile.TemporaryDirectory() as tmp:
            b, run, st = self.make(tmp, "x86_64")
            (b.dir / "gen" / "app" / "api").mkdir(parents=True)
            rec = b._image({"GOFLAGS": "-p=2"}, b.dir / "img", "fwbench-spinup:k", overlay=None)
            builds = [c for c in run.calls if c[0][:2] == ["go", "build"]]
            self.assertEqual(builds[0][2]["GOARCH"], "amd64")
            self.assertEqual(rec["goarch"], "amd64")
            docker_build = [c for c in st["calls"] if c[:1] == ["build"]][0]
            self.assertIn("linux/amd64", docker_build)

    def test_a_wrong_binary_is_refused(self):
        with tempfile.TemporaryDirectory() as tmp:
            b, run, _ = self.make(tmp, "x86_64", platform=fwlib.AMD64)
            img = b.dir / "img"
            img.mkdir(parents=True)
            orig = b.run

            def wrong(argv, cwd=None, env=None, **kw):
                rc = orig(argv, cwd, env, **kw)
                (img / "api").write_bytes(fakes.ELF_AARCH64)
                return rc

            b.run = wrong
            with self.assertRaises(spinupimg.ImageError) as ctx:
                b._binary({"GOFLAGS": "-p=2"}, img, None)
            self.assertEqual(ctx.exception.check, "binary")
            self.assertIn("GOARCH=amd64", str(ctx.exception))


if __name__ == "__main__":
    unittest.main()
