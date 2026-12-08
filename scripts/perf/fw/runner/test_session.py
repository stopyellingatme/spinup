"""Tests of the session phases with fakes.py (design section 9, section 8 tests 1 and 4)."""

import dataclasses
import json
import signal
import tempfile
import unittest
from pathlib import Path

from fw.harness import fwlib
from fw.harness.fwlib import HarnessError
from fw.runner import fakes, fwreport, guard, order, result, rules, session, tools

HERE = Path(__file__).resolve().parent
APPS = HERE / "testdata" / "b"


def make(tmp, quick=True, cores=(1, 2), noise=None, state=None, skip=(), params=None, smoke=False, mac=True):
    st = fakes.new_state(**(state or {}))
    st["images"]["fwbench-fakeapp:test"] = {"id": "sha256:" + "a" * 64, "labels": {}, "size": 30 * 2**20}
    st["images"][tools.IMAGE] = {"id": "sha256:" + "b" * 64, "labels": {tools.LABEL: tools.pin()}, "size": 200 * 2**20}
    clock = fakes.FakeClock()
    docker = fakes.FakeDocker(st, clock, stop_exc=guard.Stop)
    host = fakes.FakeHost(st, clock)
    args = session.Args(quick=quick, frameworks=["fakeapp"], apps_dir=str(APPS), cores=list(cores),
                        out=str(Path(tmp) / "out.json"), work=str(Path(tmp) / "work"), relaxed=quick, skip=list(skip), smoke=smoke)
    factory = noise or (lambda sample: fakes.StubNoise())
    s = session.Session(args, docker, host, clock, out=lambda *_: None, noise_factory=factory, is_macos=mac)
    if params:
        s.p = dataclasses.replace(s.p, **params)
    return s, st


def run_guarded(s):
    """Runs the session as fwbench.py does. Returns (exit code or the exception, the guard)."""
    g = guard.Guard(s.topo, s.work / "runner.lock", write_result=s.write_final, out=lambda *_: None, sleep=lambda _s: None)
    rc = None
    try:
        with g:
            s.guard = g
            rc = s.run()
    except SystemExit as err:
        rc = err.code
    except (HarnessError, guard.SessionStopped) as err:
        rc = err
    finally:
        g.restore_signals()
    return rc, g


def lock_free(path):
    import fcntl
    import os
    fd = os.open(path, os.O_RDWR | os.O_CREAT)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        return True
    except OSError:
        return False
    finally:
        os.close(fd)


class QuickSessionTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)

    def test_copy_binary_keeps_a_full_copy_after_an_xattr_failure(self):
        s, st = make(self.tmp.name)
        st["cp_xattr_error"] = True
        notes = []
        s.out = notes.append
        d = {"id": "fakeapp", "_image": "fwbench-fakeapp:test", "image": {"binary": "/usr/local/bin/frankenphp"}}
        dest = s.copy_binary(d)
        self.assertEqual(dest.read_bytes(), fakes.ELF_AARCH64)
        self.assertTrue(any("extended attributes" in n for n in notes), notes)

    def test_copy_binary_fails_on_another_cp_error(self):
        s, st = make(self.tmp.name)
        st["cp_error"] = True
        d = {"id": "fakeapp", "_image": "fwbench-fakeapp:test", "image": {"binary": "/bin/app"}}
        with self.assertRaises(HarnessError):
            s.copy_binary(d)

    def test_quick_session_is_valid(self):
        s, st = make(self.tmp.name)
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 0, s.res["events"] if s.res else rc)
        res = json.loads(Path(s.out_path).read_text())
        self.assertEqual(result.validate(res), [])
        self.assertEqual(res["meta"]["status"], "complete")
        fw = res["frameworks"]["fakeapp"]
        self.assertEqual(fw["status"], "ok")
        for c in ("1", "2"):
            core = fw["cores"][c]
            self.assertEqual(len(core["rate_repeats"]), 1)
            self.assertEqual(len(core["repeats"]), 1)
            names = [w["name"] for w in core["repeats"][0]["windows"]]
            self.assertEqual(names, ["w1_sat", "w2_sat", "w2_open_b", "w2_open_c", "w1_open_b"])
            self.assertIsNotNone(core["sustainable"])
            self.assertEqual(len(core["starts"]["samples_ms"]), 3)
            self.assertIn("W2", core["summary"])
        self.assertEqual(res["w3"]["status"], "run")
        self.assertIn("run_b", res["w3"]["frameworks"]["fakeapp"]["2"])
        self.assertEqual(res["w3"]["frameworks"]["fakeapp"]["2"]["seed_env"], {"AUTH_RATE_LIMIT": "off"})
        w3_starts = [c for c in st["calls"] if c[:1] == ["run"] and "fwbench-app" in c and "--memory=4g" in c]
        self.assertTrue(w3_starts)
        self.assertTrue(all("AUTH_RATE_LIMIT=off" in c for c in w3_starts))
        measured = [c for c in st["calls"] if c[:1] == ["run"] and "fwbench-app" in c and "--memory=2g" in c]
        self.assertFalse(any("AUTH_RATE_LIMIT=off" in c for c in measured[1:]), "only the seed and W3 turn it off")
        text = fwreport.build(res)
        self.assertIn("| Framework |", text)
        signin = text.split("## Sign-in tables", 1)[1].split("## ", 1)[0]
        self.assertIn("Sign-ins/s (c8)", signin)
        self.assertRegex(signin, r"\| fakeapp \| 2 \| [0-9.]+ \| [0-9.]+ ")
        self.assertEqual(st["containers"], {})
        self.assertEqual(st["networks"], [])
        self.assertTrue(lock_free(s.work / "runner.lock"))
        # the effective env of each start is in the result (main loop ruling)
        self.assertEqual(fw["cores"]["2"]["repeats"][0]["env"]["GOMAXPROCS"], "2")
        self.assertEqual(fw["cores"]["2"]["repeats"][0]["env"]["POOL"], "20")

    def test_order_follows_the_plan(self):
        s, st = make(self.tmp.name)
        run_guarded(s)
        sha = s.res["meta"]["repo"]["sha"]
        plan = order.build_plan(["fakeapp"], [1, 2], s.p, order.seed_hex(sha))
        self.assertEqual(s.res["plan"], plan)
        starts = [c for c in st["calls"] if c[:1] == ["run"] and "fwbench-app" in c]
        cpusets = [next(a for a in c if a.startswith("--cpuset-cpus=")) for c in starts]
        self.assertTrue(cpusets)

    def test_command_audit(self):
        s, st = make(self.tmp.name)
        run_guarded(s)
        for call in st["calls"]:
            self.assertNotIn("pull", call[:1])
            if call[:1] == ["run"]:
                self.assertIn("--pull=never", call)
            if call[:1] == ["exec"]:
                self.assertNotEqual(call[1], "fwbench-app")
            self.assertNotEqual(call[:1], ["build"], "only tools-image and the spinup build may build")

    def test_w3_skip(self):
        s, _ = make(self.tmp.name, skip=["w3", "sustainable", "starts"])
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 0)
        self.assertEqual(s.res["w3"]["status"], "not run")


LINUX = {"arch": "x86_64", "host_os": "Linux", "host_kernel": "6.12.0"}


class LinuxSmokeTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)

    def test_a_darwin_session_records_the_platform(self):
        s, _ = make(self.tmp.name, cores=(1,))
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 0, s.res["events"])
        meta = s.res["meta"]
        self.assertEqual((meta["host_os"], meta["smoke"]), ("darwin", False))
        self.assertEqual(meta["platform"]["goarch"], "arm64")
        self.assertEqual(meta["tolerance"], 0.05)

    def test_a_smoke_session_on_an_amd64_linux_host(self):
        s, st = make(self.tmp.name, cores=(1,), smoke=True, mac=False, state={**LINUX, "host_ncpu": 4})
        self.assertTrue(s.p.smoke and s.p.relaxed and s.p.quick)
        self.assertIsNone(s.p.roles_retry_tolerance)
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 0, s.res["events"] if s.res else rc)
        res = json.loads(Path(s.out_path).read_text())
        self.assertEqual(result.validate(res), [])
        meta = res["meta"]
        self.assertTrue(meta["smoke"])
        self.assertEqual((meta["host_os"], meta["platform"]["goarch"]), ("linux", "amd64"))
        self.assertEqual(meta["tolerance"], fwlib.SMOKE_TOLERANCE)
        self.assertTrue(meta["layout"]["smoke"])
        self.assertTrue(meta["preflight"]["smoke"])
        self.assertTrue(fwreport.build(res).startswith(fwlib.SMOKE_BANNER))
        self.assertIn("smoke run", rules.refusals(res))
        self.assertEqual(st["containers"], {})

    def test_a_normal_report_has_no_banner(self):
        s, _ = make(self.tmp.name, cores=(1,))
        run_guarded(s)
        self.assertNotIn("SMOKE RUN", fwreport.build(s.res))

    def test_smoke_refuses_cores_2_on_a_small_host_before_the_build(self):
        s, st = make(self.tmp.name, cores=(1, 2), smoke=True, mac=False, state={**LINUX, "host_ncpu": 4})
        rc, _ = run_guarded(s)
        self.assertIsInstance(rc, HarnessError)
        self.assertIn("--cores 2", str(rc))
        self.assertIn("Try: run the smoke session with --cores 1", str(rc))
        self.assertFalse([c for c in st["calls"] if c[:1] == ["build"]])

    def test_smoke_allows_cores_2_on_six_cpus(self):
        s, _ = make(self.tmp.name, cores=(1, 2), smoke=True, mac=False, state={**LINUX, "host_ncpu": 6})
        s.init()  # the check runs in init
        self.assertEqual(s.res["meta"]["host_os"], "linux")


class BusyTest(unittest.TestCase):
    def test_a_refusal_leaves_the_containers_of_another_session(self):
        with tempfile.TemporaryDirectory() as tmp:
            s, st = make(tmp)
            st["containers"]["fwbench-calib-4"] = {"running": True, "image": "postgres"}
            rc, g = run_guarded(s)
            self.assertIsInstance(rc, HarnessError)
            self.assertIn("already up", str(rc))
            self.assertIn("fwbench-calib-4", st["containers"])
            self.assertFalse(g.armed)
            self.assertTrue(lock_free(Path(tmp) / "work" / "runner.lock"))


def three_apps(tmp):
    """Copies the fake app as fakeapp (the reference), fakeb, and fakec. Returns the apps dir."""
    root = Path(tmp) / "b3"
    for fid in ("fakeapp", "fakeb", "fakec"):
        dest = root / "apps" / fid
        dest.mkdir(parents=True)
        for src in (APPS / "apps" / "fakeapp").iterdir():
            text = src.read_text().replace("fakeapp", fid)
            if src.name == "fwbench.json" and fid != "fakeapp":
                body = json.loads(text)
                body["reference"] = False
                text = json.dumps(body, indent=2)
            (dest / src.name).write_text(text)
    return root


class PreflightRefusalTest(unittest.TestCase):
    """Issue #111: a failed app check refuses that framework. The others run."""

    def make3(self, tmp, bad=("fakeb",)):
        s, st = make(tmp)
        s.a = dataclasses.replace(s.a, frameworks=["fakeapp", "fakeb", "fakec"], apps_dir=str(three_apps(tmp)))
        for fid in ("fakeb", "fakec"):
            st["images"][f"fwbench-{fid}:test"] = dict(st["images"]["fwbench-fakeapp:test"])
        for fid in bad:
            st["images"][f"fwbench-{fid}:test"]["platform"] = "linux/amd64"
        return s, st

    def test_one_failed_app_check_refuses_only_that_framework(self):
        with tempfile.TemporaryDirectory() as tmp:
            s, st = self.make3(tmp)
            lines = []
            s.out = lines.append
            rc, _ = run_guarded(s)
            self.assertEqual(rc, 3, s.res["events"] if s.res else rc)
            res = json.loads(Path(s.out_path).read_text())
            self.assertEqual(result.validate(res), [])
            self.assertEqual(res["meta"]["status"], "complete")
            fws = res["frameworks"]
            self.assertEqual(fws["fakeapp"]["status"], "ok")
            self.assertEqual(fws["fakec"]["status"], "ok")
            self.assertEqual(fws["fakeb"]["status"], "setup_failed")
            self.assertEqual(fws["fakeb"]["failure"]["step"], "preflight")
            detail = fws["fakeb"]["failure"]["detail"]
            self.assertIn("linux/amd64", detail)
            self.assertIn("Try:", detail)
            self.assertEqual(res["meta"]["preflight"]["refused"], ["fakeb"])
            self.assertTrue(any("partial session: fakeb" in n for n in res["meta"]["label_notes"]))
            self.assertTrue(any(line.startswith("refused fakeb:") for line in lines), lines)
            for fid in ("fakeapp", "fakec"):
                self.assertEqual(len(fws[fid]["cores"]["1"]["repeats"]), 1)
            self.assertFalse([c for c in st["calls"] if c[:1] == ["run"] and "fwbench-fakeb:test" in c])
            text = fwreport.build(res)
            self.assertIn("partial session: fakeb", text)
            self.assertEqual(st["containers"], {})

    def test_every_app_refused_stops_the_session(self):
        with tempfile.TemporaryDirectory() as tmp:
            s, st = self.make3(tmp, bad=("fakeapp", "fakeb", "fakec"))
            rc, _ = run_guarded(s)
            self.assertIsInstance(rc, HarnessError)
            self.assertIn("refused every framework", str(rc))

    def test_a_failed_host_check_still_stops_the_session(self):
        with tempfile.TemporaryDirectory() as tmp:
            s, st = self.make3(tmp, bad=())
            del st["images"][tools.IMAGE]  # a host-wide check fails: no tools image
            rc, _ = run_guarded(s)
            self.assertIsInstance(rc, HarnessError)


class EarlyFailureTest(unittest.TestCase):
    """F2, F5: an error or a signal before the busy check removes no container of another session."""

    def other_session(self, st):
        for name in ("fwbench-calib-4", "fwbench-pg"):
            st["containers"][name] = {"running": True, "image": "postgres"}

    def test_a_failed_preflight_leaves_the_containers_of_another_session(self):
        with tempfile.TemporaryDirectory() as tmp:
            s, st = make(tmp)
            self.other_session(st)
            del st["images"][tools.IMAGE]  # the preflight fails: no tools image
            rc, g = run_guarded(s)
            self.assertIsInstance(rc, HarnessError)
            self.assertFalse(g.armed)
            self.assertIn("fwbench-calib-4", st["containers"])
            self.assertIn("fwbench-pg", st["containers"])
            self.assertFalse([c for c in st["calls"] if c[:2] == ["rm", "-f"] and "fwbench-pg" in c])
            self.assertNotIn("fwbench-elf-fakeapp", st["containers"])

    def test_a_signal_in_the_build_leaves_the_containers_of_another_session(self):
        with tempfile.TemporaryDirectory() as tmp:
            s, st = make(tmp)
            self.other_session(st)
            orig = s.build

            def build():
                orig()
                raise guard.Stop(signal.SIGINT)

            s.build = build
            rc, g = run_guarded(s)
            self.assertEqual(rc, 128 + signal.SIGINT)
            self.assertIn("fwbench-calib-4", st["containers"])
            self.assertIn("fwbench-pg", st["containers"])

    def test_a_signal_in_the_binary_copy_removes_the_copy_container(self):
        with tempfile.TemporaryDirectory() as tmp:
            s, st = make(tmp)
            orig = s.docker

            class Docker:
                argv = orig.argv

                def __call__(self, *args, **kw):
                    # the signal comes in the 'docker rm' of the finally block, after the create
                    if args[:1] == ("rm",) and "fwbench-elf-fakeapp" in st["containers"]:
                        raise guard.Stop(signal.SIGTERM)
                    return orig(*args, **kw)

                def __getattr__(self, name):
                    return getattr(orig, name)

            s.docker = Docker()
            rc, g = run_guarded(s)
            self.assertEqual(rc, 128 + signal.SIGTERM)
            self.assertFalse(g.armed)
            self.assertEqual(st["containers"], {})


class CliTest(unittest.TestCase):
    """F12, F23: the sweep takes --reference-expect, and a file error ends with a Try line."""

    def test_the_sweep_takes_reference_expect(self):
        from fw.runner import fwbench
        a = fwbench.parser().parse_args(["sweep", "--framework", "fakeapp", "--reference-expect", "/x/expect.txt"])
        self.assertEqual(a.reference_expect, "/x/expect.txt")

    def test_a_file_error_ends_with_a_try_line(self):
        import contextlib
        import io
        from unittest import mock
        from fw.runner import fwbench
        err = io.StringIO()
        with mock.patch.object(fwbench, "cmd_plan", side_effect=PermissionError(13, "Permission denied", "/x/out.json")), \
                mock.patch.object(fwbench.os, "nice"), contextlib.redirect_stderr(err):
            rc = fwbench.main(["plan", "--seed", "ab"])
        self.assertEqual(rc, 1)
        self.assertIn("Permission denied", err.getvalue())
        self.assertIn("\nTry: ", err.getvalue())

    def test_a_missing_reference_expect_file_fails_before_the_build(self):
        with tempfile.TemporaryDirectory() as tmp:
            s, st = make(tmp)
            s.a.reference_expect = str(Path(tmp) / "missing.txt")
            with self.assertRaises(HarnessError) as ctx:
                s.init()
            self.assertIn("--reference-expect", str(ctx.exception))
            self.assertIn("Try:", str(ctx.exception))
            self.assertFalse([c for c in st["calls"] if c[:1] == ["build"]])


class StrictSessionTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)

    def test_noise_reruns_then_stops(self):
        noisy = lambda sample: fakes.StubNoise([50.0] * 10)  # noqa: E731
        s, st = make(self.tmp.name, quick=False, cores=(1,), noise=noisy,
                     params={"rate_repeats": 1, "repeats": 1, "calib_session_runs": 1, "calib_window_runs": 1})
        rc, _ = run_guarded(s)
        self.assertIsInstance(rc, guard.SessionStopped)
        res = json.loads(Path(s.out_path).read_text())
        self.assertEqual(res["meta"]["status"], "stopped")
        dropped = res["frameworks"]["fakeapp"]["cores"]["1"]["dropped"]
        self.assertEqual(len(dropped), 1 + 3)  # the first window and the three reruns of RetryBook
        self.assertTrue(all(d["failure"]["class"] == "noise" for d in dropped))
        self.assertIn("a window failed a noise check", rules.refusals(res))
        self.assertEqual(st["containers"], {})


class InjectionTest(unittest.TestCase):
    """Section 8 test 1: a fault at call k leaves no container, no network, and a free lock."""

    def test_fault_at_each_call(self):
        with tempfile.TemporaryDirectory() as tmp:
            s, st = make(tmp, skip=["sustainable", "starts", "w3"], cores=(1,))
            run_guarded(s)
            total = st["n"]
        self.assertGreater(total, 50)
        stride = max(1, total // 40)
        for kind in ("fail_at", "stop_at"):
            for k in range(1, total + 1, stride):
                with self.subTest(kind=kind, k=k), tempfile.TemporaryDirectory() as tmp:
                    s, st = make(tmp, skip=["sustainable", "starts", "w3"], cores=(1,), state={kind: k})
                    rc, _ = run_guarded(s)
                    self.assertEqual(st["containers"], {}, f"{kind} at {k}")
                    self.assertEqual(st["networks"], [])
                    self.assertTrue(lock_free(Path(tmp) / "work" / "runner.lock"))
                    if st.get("stopped"):
                        self.assertEqual(rc, 128 + signal.SIGTERM)
                        if Path(s.out_path).exists():
                            self.assertEqual(json.loads(Path(s.out_path).read_text())["meta"]["status"], "interrupted")


if __name__ == "__main__":
    unittest.main()
