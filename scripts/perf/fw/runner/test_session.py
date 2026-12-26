"""Tests of the session phases with fakes.py (design section 9, section 8 tests 1 and 4)."""

import dataclasses
import json
import re
import signal
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from fw.harness import fwlib
from fw.harness.fwlib import HarnessError
import lib
from fw.runner import fakes, fwreport, guard, order, result, rules, session, tools

HERE = Path(__file__).resolve().parent
APPS = HERE / "testdata" / "b"


def make(tmp, quick=True, cores=(1, 2), noise=None, state=None, skip=(), params=None, smoke=False, mac=True,
         shared=None, deadline_in=None, anchors=(), resume=False, pause=(), frameworks=("fakeapp",), apps=None):
    """A Session on fakes. With `shared` (state, clock) a second Session runs on the state and the clock of the first.

    deadline_in is a number of fake seconds from now. resume=True makes the second night of a session.
    """
    if shared:
        st, clock = shared
    else:
        st = fakes.new_state(**(state or {}))
        st["images"]["fwbench-fakeapp:test"] = {"id": "sha256:" + "a" * 64, "labels": {}, "size": 30 * 2**20}
        st["images"][tools.IMAGE] = {"id": "sha256:" + "b" * 64, "labels": {tools.LABEL: tools.pin()}, "size": 200 * 2**20}
        clock = fakes.FakeClock()
    docker = fakes.FakeDocker(st, clock, stop_exc=guard.Stop)
    host = fakes.FakeHost(st, clock)
    out = str(Path(tmp) / "out.json")
    args = session.Args(quick=quick, frameworks=list(frameworks), apps_dir=str(apps or APPS), cores=list(cores),
                        out=out, work=str(Path(tmp) / "work"), relaxed=quick, skip=list(skip), smoke=smoke,
                        deadline=None if deadline_in is None else clock.time() + deadline_in, anchors=list(anchors),
                        resume=out if resume else None, pause_containers=list(pause))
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

    def test_noise_reruns_then_defers_and_pauses(self):
        noisy = lambda sample: fakes.StubNoise([50.0] * 10)  # noqa: E731
        s, st = make(self.tmp.name, quick=False, cores=(1,), noise=noisy,
                     params={"rate_repeats": 1, "repeats": 1, "calib_session_runs": 1, "calib_window_runs": 1})
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 4)
        res = json.loads(Path(s.out_path).read_text())
        self.assertEqual(res["meta"]["status"], "paused")
        self.assertEqual(res["deferred"][0]["count"], 2)
        dropped = res["frameworks"]["fakeapp"]["cores"]["1"]["dropped"]
        self.assertEqual(len(dropped), 2 * (1 + 3))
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


# --- multi-night sessions (ADR 0042 Amendment B) ---------------------------------------------------

# Two rate repeats, two measured repeats, and both drift points: 16 units for the cores 1 and 2.
P = {"repeats": 2, "rate_repeats": 2, "drift_points": ("middle", "end")}
UNITS = 16
NIGHT_S = session.NIGHT_MIN_S + 10  # a deadline that is just far enough


def limit_units(s, n):
    """Pauses the night at the unit n + 1, as a deadline would. The estimate and the clock stay out of the test."""
    count = [0]

    def room(est_s, what):
        if count[0] >= n:
            raise session.SessionPaused(f"test limit; next unit {what}")
        count[0] += 1

    s.room = room
    return s


def load(s):
    return json.loads(Path(s.out_path).read_text())


def keys(res):
    """Every unit of a result as a sorted list. A duplicate shows up as a repeated item."""
    out = []
    for fid, fw in sorted(res["frameworks"].items()):
        for core_id, core in sorted(fw.get("cores", {}).items()):
            for key in ("rate_repeats", "repeats", "anchors"):
                out += [(fid, core_id, key, rep["index"]) for rep in core.get(key, [])]
            out += [(fid, core_id, name, 0) for name in ("sustainable", "starts") if core.get(name) is not None]
            out += [(fid, core_id, "w3", 0)] if core_id in (res.get("w3", {}).get("frameworks") or {}).get(fid, {}) else []
    return sorted(out)


def frozen_of(res):
    return {fid: {c: core["frozen"] for c, core in fw.get("cores", {}).items()} for fid, fw in res["frameworks"].items()}


class MultiNightBase(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)

    def night1(self, units=None, **kw):
        s, st = make(self.tmp.name, params=kw.pop("params", P), **kw)
        if units is not None:
            limit_units(s, units)
        rc, _ = run_guarded(s)
        return s, st, rc

    def resume(self, s, st, units=None, params=P, **kw):
        s2, _ = make(self.tmp.name, params=params, shared=(st, s.clock), resume=True, **kw)
        if units is not None:
            limit_units(s2, units)
        rc, g = run_guarded(s2)
        return s2, rc

    def baseline(self):
        with tempfile.TemporaryDirectory() as tmp:
            s, _ = make(tmp, params=P)
            rc, _ = run_guarded(s)
            self.assertEqual(rc, 0)
            return load(s)


class DeadlineTest(MultiNightBase):
    def test_deadline_pauses_between_units(self):
        s, st = make(self.tmp.name, params=P, deadline_in=NIGHT_S)
        s.estimate = lambda key, static: 1000
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 4)
        res = load(s)
        self.assertEqual(result.validate(res), [])
        meta = res["meta"]
        self.assertEqual(meta["status"], "paused")
        self.assertRegex(meta["stop_reason"], r"^deadline .*; next unit fakeapp c\d measured r0$")
        self.assertIsNone(meta["finished"])
        night = meta["nights"][0]
        self.assertEqual((night["status"], night["n"]), ("paused", 1))
        done, total = result.progress(res)
        self.assertEqual((night["units"], total), (done, UNITS))
        self.assertGreater(night["units"], 0)
        self.assertLess(night["units"], UNITS)
        self.assertEqual(st["containers"], {})
        self.assertEqual(st["networks"], [])
        self.assertTrue(lock_free(s.work / "runner.lock"))
        report = Path(s.out_path).with_suffix(".md").read_text()
        self.assertTrue(report.startswith(f"PARTIAL RESULT: {done} of {total} units, not for publication"))

    def test_the_deadline_is_checked_with_the_unit_estimate(self):
        short, long_ = [], []
        for est, bucket in ((10, short), (1000, long_)):
            with tempfile.TemporaryDirectory() as tmp:
                s, _ = make(tmp, params=P, deadline_in=NIGHT_S)
                s.estimate = lambda key, static, est=est: est
                run_guarded(s)
                bucket.append(s.night_units)
        self.assertGreater(short[0], long_[0])

    def test_a_deadline_that_is_too_near_stops_before_any_work(self):
        s, st = make(self.tmp.name, params=P, deadline_in=100)
        rc, _ = run_guarded(s)
        self.assertIsInstance(rc, HarnessError)
        self.assertIn("the deadline is too near", str(rc))
        self.assertTrue(str(rc).rstrip().split("\n")[-1].startswith("Try: pass a later --deadline"))
        self.assertFalse(Path(s.out_path).exists())
        self.assertEqual(st["calls"], [])

    def test_a_night_with_no_room_for_any_unit_pauses_with_zero_units(self):
        s, st = make(self.tmp.name, params=P, deadline_in=NIGHT_S, anchors=["fakeapp"])
        s.estimate = lambda key, static: 5000
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 4)
        res = load(s)
        self.assertEqual(res["meta"]["nights"][0]["units"], 0)
        self.assertIn("next unit fakeapp c", res["meta"]["stop_reason"])
        self.assertIn("anchor", res["meta"]["stop_reason"])
        self.assertTrue(any(e["kind"] == "deadline" and "no unit fitted" in e["detail"] for e in res["events"]))
        s2, rc = self.resume(s, st)
        self.assertEqual(rc, 0, str(rc))

    def test_the_estimate_is_one_and_a_quarter_times_the_longest_unit_seen(self):
        s, _, rc = self.night1(units=6)
        s2, _ = make(self.tmp.name, params=P, shared=(s.clock.__class__() and (fakes.new_state(), s.clock)))
        s2.res = load(s)
        seen = s2.res["meta"]["nights"][0]["unit_max_s"]
        self.assertEqual(s2.estimate("rate:2", 7), session.UNIT_MARGIN * seen["rate:2"])
        self.assertEqual(s2.estimate("never-seen", 7), 7)

    def test_a_unit_that_overruns_is_recorded_and_not_killed(self):
        s, _ = make(self.tmp.name, params=P, deadline_in=10 * 3600)
        s.estimate = lambda key, static: 1  # every unit takes more than 1 s of fake time
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 0)
        self.assertTrue(any(e["kind"] == "deadline" and "more than its estimate" in e["detail"] for e in s.res["events"]))


class ResumeTest(MultiNightBase):
    def test_resume_completes_with_the_same_plan(self):
        s, st, rc = self.night1(units=6)
        self.assertEqual(rc, 4)
        paused = load(s)
        s2, rc = self.resume(s, st)
        self.assertEqual(rc, 0, str(rc))
        done = load(s2)
        self.assertEqual(result.validate(done), [])
        self.assertEqual(done["meta"]["status"], "complete")
        self.assertEqual((done["meta"]["order"], done["plan"]), (paused["meta"]["order"], paused["plan"]))
        self.assertEqual(keys(done), sorted(set(keys(done))))
        self.assertEqual(frozen_of(done), frozen_of(paused))
        self.assertEqual(done["meta"]["rates"]["frozen"], paused["meta"]["rates"]["frozen"])
        self.assertEqual([n["status"] for n in done["meta"]["nights"]], ["paused", "complete"])
        self.assertEqual([n["n"] for n in done["meta"]["nights"]], [1, 2])
        self.assertEqual(st["containers"], {})
        self.assertTrue(Path(str(s.out_path) + ".night1.bak").exists())
        self.assertEqual(json.loads(Path(str(s.out_path) + ".night1.bak").read_text()), paused)

    def test_resume_equals_one_night_run(self):
        base = self.baseline()
        s, st, _ = self.night1(units=9)
        s2, rc = self.resume(s, st)
        self.assertEqual(rc, 0, str(rc))
        done = load(s2)
        self.assertEqual(keys(done), keys(base))
        self.assertEqual(frozen_of(done), frozen_of(base))
        self.assertEqual(done["w3"]["status"], "run")

    def test_pause_in_each_phase(self):
        base = self.baseline()
        # units: rate 1 to 4, measured 5 to 8 with the middle drift after the second, sustainable, starts, w3, end drift
        for k in (1, 4, 5, 6, 8, 10, 12, 14, 15):
            with self.subTest(units_before_the_pause=k), tempfile.TemporaryDirectory() as tmp:
                s, st = make(tmp, params=P)
                limit_units(s, k)
                rc, _ = run_guarded(s)
                self.assertEqual(rc, 4)
                s2, _ = make(tmp, params=P, shared=(st, s.clock), resume=True)
                rc, _ = run_guarded(s2)
                self.assertEqual(rc, 0, str(rc))
                done = load(s2)
                self.assertEqual(keys(done), keys(base))
                self.assertEqual(sum(n["units"] for n in done["meta"]["nights"]), UNITS)
                self.assertEqual(frozen_of(done), frozen_of(base))

    def test_freeze_happens_once(self):
        s, st, _ = self.night1(units=4)  # all four rate repeats ran, so the rates froze on night 1
        paused = load(s)
        self.assertEqual(paused["meta"]["rates"]["frozen"], {"night": 1, "rate_nights": [1]})
        st["rps_per_core"] = 9000.0
        s2, rc = self.resume(s, st)
        self.assertEqual(rc, 0, str(rc))
        done = load(s2)
        self.assertEqual(done["meta"]["rates"]["frozen"], {"night": 1, "rate_nights": [1]})
        self.assertEqual(frozen_of(done), frozen_of(paused))
        self.assertEqual(done["meta"]["rates"]["A_suggestion"], paused["meta"]["rates"]["A_suggestion"])

    def test_a_pause_inside_the_rate_phase_freezes_on_the_next_night(self):
        s, st, _ = self.night1(units=2)
        self.assertNotIn("frozen", load(s)["meta"]["rates"])
        self.assertEqual(load(s)["frameworks"]["fakeapp"]["cores"]["1"]["frozen"], {})
        s2, rc = self.resume(s, st)
        self.assertEqual(rc, 0, str(rc))
        done = load(s2)
        self.assertEqual(done["meta"]["rates"]["frozen"], {"night": 2, "rate_nights": [1, 2]})
        self.assertEqual({rep["night"] for core in done["frameworks"]["fakeapp"]["cores"].values()
                          for rep in core["rate_repeats"]}, {1, 2})

    def test_the_middle_drift_is_taken_once(self):
        for k, taken in ((6, False), (7, True)):  # the 7th unit is the middle drift
            with self.subTest(units_before_the_pause=k), tempfile.TemporaryDirectory() as tmp:
                s, st = make(tmp, params=P)
                limit_units(s, k)
                run_guarded(s)
                paused = load(s)
                self.assertEqual(paused["meta"]["calibration"]["middle"] is not None, taken)
                s2, _ = make(tmp, params=P, shared=(st, s.clock), resume=True)
                rc, _ = run_guarded(s2)
                self.assertEqual(rc, 0)
                cal = load(s2)["meta"]["calibration"]
                self.assertIsNotNone(cal["middle"])
                if taken:
                    self.assertEqual(cal["middle"], paused["meta"]["calibration"]["middle"])
                self.assertEqual(sum(n["units"] for n in load(s2)["meta"]["nights"]), UNITS)

    def test_the_nights_keep_the_retry_book(self):
        s, st, _ = self.night1(units=6)
        book = rules.RetryBook(3)
        book.entries[("fakeapp", 1, "measured", 0)] = {"key": ["fakeapp", 1, "measured", 0], "failures": [{"class": "noise"}],
                                                       "reruns": 2, "labels": [], "action": "rerun_repeat"}
        res = load(s)
        res["retry_book"] = book.to_json()
        result.write_atomic(s.out_path, res)
        s2, _ = make(self.tmp.name, params=P, shared=(st, s.clock), resume=True)
        s2.resume_init()
        self.assertEqual(s2.book.entries[("fakeapp", 1, "measured", 0)]["reruns"], 2)
        self.assertEqual(s2.book.limit, s2.p.max_reruns)


class RefusalTest(MultiNightBase):
    def edit(self, change):
        res = json.loads(Path(self.s.out_path).read_text())
        change(res)
        result.write_atomic(self.s.out_path, res)

    def refused(self, change=None, params=P, patch=None):
        self.s, self.st, rc = self.night1(units=6)
        self.assertEqual(rc, 4)
        if change:
            self.edit(change)
        before = Path(self.s.out_path).read_bytes()
        n0 = len(self.st["calls"])
        s2, _ = make(self.tmp.name, params=params, shared=(self.st, self.s.clock), resume=True)
        if patch:
            with patch:
                rc, _ = run_guarded(s2)
        else:
            rc, _ = run_guarded(s2)
        self.assertIsInstance(rc, HarnessError)
        self.assertIn("\nTry: ", str(rc))
        self.assertEqual(Path(self.s.out_path).read_bytes(), before, "a refused resume must not change the file")
        self.assertFalse(list(Path(self.tmp.name).glob("*.bak")))
        self.assertFalse([c for c in self.st["calls"][n0:] if c[:1] == ["run"] and "fwbench-app" in c])
        self.assertEqual(self.st["containers"], {})
        self.assertTrue(lock_free(self.s.work / "runner.lock"))
        return str(rc)

    def test_each_mismatch_refuses_the_resume_and_leaves_the_file(self):
        real = lib.repo_info(session.REPO)
        cases = {
            "harness commit": (None, P, mock.patch.object(session.lib, "repo_info", lambda _p: {**real, "sha": "f" * 40}), "harness commit"),
            "dirty tree": (None, P, mock.patch.object(session.lib, "repo_info", lambda _p: {**real, "dirty": not real["dirty"]}), "tree"),
            "descriptor": (lambda r: r["frameworks"]["fakeapp"]["descriptor"].update(sha256="0" * 64), P, None, "descriptor"),
            "image id": (lambda r: r["meta"]["images"]["fakeapp"].update(id="sha256:" + "c" * 64), P, None, "image of fakeapp"),
            "tools image": (lambda r: r["meta"]["images"]["tools"].update(id="sha256:" + "d" * 64), P, None, "tools image"),
            "binary": (lambda r: r["meta"]["binaries"].update(loadgen="0" * 64), P, None, "binary"),
            "docker version": (lambda r: r["meta"]["preflight"]["docker"].update(server_version="1.0"), P, None, "Docker server version"),
            "profile": (None, {**P, "repeats": 3}, None, "profile"),
            "plan digest": (lambda r: r["meta"]["order"].update(digest="0" * 64), P, None, "plan"),
            "machine": (lambda r: r["meta"]["machine"].update(cpu="Other CPU"), P, None, "machine differs"),
            "vcpu count": (lambda r: r["meta"]["layout"]["ms"].pop("9"), P, None, "vCPUs"),
            "stopped": (lambda r: r["meta"].update(status="stopped", stop_reason="a noise stop"), P, None, "ended with stopped"),
            "complete": (lambda r: r["meta"].update(status="complete"), P, None, "ended with complete"),
            "no night records": (lambda r: r["meta"].pop("nights"), P, None, "no night records"),
        }
        for name, (change, params, patch, text) in cases.items():
            with self.subTest(name):
                self.tmp.cleanup()
                self.tmp = tempfile.TemporaryDirectory()
                message = self.refused(change, params, patch)
                self.assertIn(text, message)

    def test_every_mismatch_is_in_one_error(self):
        message = self.refused(lambda r: (r["meta"]["binaries"].update(loadgen="0"), r["frameworks"]["fakeapp"]["descriptor"].update(sha256="0")))
        self.assertIn("descriptor", message)

    def test_a_stopped_session_cannot_resume(self):
        strict = {"rate_repeats": 1, "repeats": 1, "calib_session_runs": 1, "calib_window_runs": 1}
        s, st = make(self.tmp.name, quick=False, cores=(1,), params=strict)
        with mock.patch.object(s, "precheck", side_effect=guard.SessionStopped("injected conformance stop")):
            rc, _ = run_guarded(s)
        self.assertIsInstance(rc, guard.SessionStopped)
        res = load(s)
        self.assertEqual(res["meta"]["status"], "stopped")
        self.assertEqual(res["meta"]["nights"][0]["status"], "stopped")
        before = Path(s.out_path).read_bytes()
        s2, _ = make(self.tmp.name, quick=False, cores=(1,), params=strict, shared=(st, s.clock), resume=True)
        rc, _ = run_guarded(s2)
        self.assertIsInstance(rc, HarnessError)
        self.assertIn("ended with stopped", str(rc))
        self.assertIn("Try: a stopped or complete session cannot continue", str(rc))
        self.assertEqual(Path(s.out_path).read_bytes(), before)

    def test_an_interrupted_session_resumes_with_no_duplicate(self):
        with tempfile.TemporaryDirectory() as tmp:
            s, st = make(tmp, params=P)
            run_guarded(s)
            total = st["n"]
        s, st = make(self.tmp.name, params=P, state={"stop_at": total // 2})
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 128 + signal.SIGTERM)
        res = load(s)
        self.assertEqual((res["meta"]["status"], res["meta"]["nights"][0]["status"]), ("interrupted", "interrupted"))
        st["stop_at"] = None
        s2, _ = make(self.tmp.name, params=P, shared=(st, s.clock), resume=True)
        rc, _ = run_guarded(s2)
        self.assertEqual(rc, 0, str(rc))
        done = load(s2)
        self.assertEqual(keys(done), keys(self.baseline()))
        self.assertEqual([n["status"] for n in done["meta"]["nights"]], ["interrupted", "complete"])

    def test_a_running_status_resumes_after_a_hard_kill(self):
        s, st, _ = self.night1(units=6)
        res = load(s)
        res["meta"].update(status="running", stop_reason=None)
        res["meta"]["nights"][0].update(status="running", ended=None, reason=None)
        result.write_atomic(s.out_path, res)
        s2, rc = self.resume(s, st)
        self.assertEqual(rc, 0, str(rc))
        self.assertEqual([n["status"] for n in load(s2)["meta"]["nights"]], ["interrupted", "complete"])


class UnitErrorTest(MultiNightBase):
    """An error that is not a rule stop leaves the session resumable (ADR 15.4: only SessionStopped is final)."""

    def fail_at(self, s, count, error):
        calls = [0]
        orig = s.room

        def room(est_s, what):
            if calls[0] >= count:
                raise error
            calls[0] += 1
            orig(est_s, what)

        s.room = room

    def test_a_harness_error_after_the_first_unit_of_a_later_night_stays_resumable(self):
        s, st, _ = self.night1(units=6)
        s2, _ = make(self.tmp.name, params=P, shared=(st, s.clock), resume=True)
        self.fail_at(s2, 2, HarnessError("docker did not answer", "a test fault", "start docker"))
        rc, _ = run_guarded(s2)
        self.assertIsInstance(rc, HarnessError)
        res = load(s2)
        self.assertEqual(res["meta"]["status"], "interrupted")
        self.assertEqual([n["status"] for n in res["meta"]["nights"]], ["paused", "interrupted"])
        self.assertEqual(res["meta"]["nights"][1]["units"], 2)
        self.assertEqual(result.validate(res), [])
        s3, rc = self.resume(s2, st)
        self.assertEqual(rc, 0, str(rc))
        done = load(s3)
        self.assertEqual(done["meta"]["status"], "complete")
        self.assertEqual(keys(done), keys(self.baseline()))

    def test_an_unexpected_error_on_night_1_stays_resumable(self):
        s, st = make(self.tmp.name, params=P)
        self.fail_at(s, 3, OSError("a test fault"))
        with self.assertRaises(OSError):
            run_guarded(s)
        self.assertEqual(load(s)["meta"]["status"], "interrupted")
        s2, rc = self.resume(s, st)
        self.assertEqual(rc, 0, str(rc))
        self.assertEqual(keys(load(s2)), keys(self.baseline()))

    def test_an_error_before_the_layout_exists_is_final(self):
        s, st = make(self.tmp.name, params=P)
        s.res = {"meta": {"status": "running", "nights": [{"status": "running"}], "layout": None}, "events": [], "frameworks": {}}
        s.write_final("error", HarnessError("a", "b", "c"))
        self.assertEqual(s.res["meta"]["status"], "stopped")


class NightCalibrationTest(MultiNightBase):
    def pool(self, s):
        return s.layout.app + s.layout.pg + s.layout.lg

    def scale(self, s, st, factor):
        st["calib_ms"] = {str(v): s.layout.ms[v] * factor for v in self.pool(s)}

    def test_a_small_change_passes_and_is_recorded(self):
        s, st, _ = self.night1(units=6)
        self.scale(s, st, 1.025)
        n0 = len(st["calls"])
        s2, rc = self.resume(s, st)
        self.assertEqual(rc, 0, str(rc))
        done = load(s2)
        cal = done["meta"]["nights"][1]["calibration"]
        self.assertAlmostEqual(cal["max_diff_pct"], 2.5, places=2)
        self.assertEqual((cal["attempts"], cal["offenders"]), (1, []))
        self.assertEqual(set(cal["ms"]), {str(v) for v in self.pool(s)})
        self.assertIsNone(done["meta"]["nights"][0]["calibration"])
        # the layout of night 1 is the layout of the session: no new role assignment, only the pool is measured
        self.assertEqual(done["meta"]["layout"], s.layout.to_json())
        calibrated = {int(c[c.index("--name") + 1].rsplit("-", 1)[1]) for c in st["calls"][n0:]
                      if c[:1] == ["run"] and "--name" in c and c[c.index("--name") + 1].startswith("fwbench-calib-")}
        self.assertTrue(calibrated)
        self.assertLessEqual(calibrated, set(self.pool(s)))

    def test_a_big_change_refuses_the_night_and_leaves_the_file(self):
        s, st, _ = self.night1(units=6)
        self.scale(s, st, 1.08)
        before = Path(s.out_path).read_bytes()
        s2, rc = self.resume(s, st)
        self.assertIsInstance(rc, HarnessError)
        self.assertIn("does not match night 1", str(rc))
        self.assertRegex(str(rc), r"after ([2-9]|\d\d+) attempts")
        self.assertIn("+8.0 percent", str(rc))
        self.assertIn("\nTry: ", str(rc))
        self.assertEqual(Path(s.out_path).read_bytes(), before)
        self.assertFalse(list(Path(self.tmp.name).glob("*.bak")))

    def test_a_calibration_that_recovers_on_the_second_attempt_passes(self):
        s, st, _ = self.night1(units=6)
        self.scale(s, st, 1.08)
        s2, _ = make(self.tmp.name, params=P, shared=(st, s.clock), resume=True)
        orig = s2.clock.sleep

        def sleep(seconds):
            if seconds == session.CAL_RETRY_S:
                st["calib_ms"] = {}
            orig(seconds)

        s2.clock.sleep = sleep
        rc, _ = run_guarded(s2)
        self.assertEqual(rc, 0, str(rc))
        done = load(s2)
        self.assertEqual(done["meta"]["nights"][1]["calibration"]["attempts"], 2)
        self.assertTrue(any(e["kind"] == "calibration" and "attempt 2" in e["detail"] for e in done["events"]))

    def shifted_night(self, later, anchors=("fakeapp",)):
        """Night 2: the anchors run 4 percent above night 1. The later windows run at the factor `later`."""
        s, st, _ = self.night1(units=6, anchors=list(anchors))
        self.scale(s, st, 1.04)
        s2, _ = make(self.tmp.name, params=P, shared=(st, s.clock), resume=True, anchors=list(anchors))
        orig = s2.night_reference

        def reference():
            orig()
            self.scale(s, st, later)

        s2.night_reference = reference
        rc, _ = run_guarded(s2)
        return s, s2, rc

    def calibration_checks(self, res, *lists):
        """The calibration check of every window of night 2 in the lists."""
        return {w["checks"]["calibration"] for core in res["frameworks"]["fakeapp"]["cores"].values() for key in lists
                for rep in core[key] if rep["night"] == 2 for w in rep["windows"]}

    def test_the_anchors_give_the_reference_of_the_later_windows(self):
        s, s2, rc = self.shifted_night(1.07)  # 7 percent above night 1, 2.9 percent above the anchors
        self.assertEqual(rc, 0, str(rc))
        done = load(s2)
        self.assertEqual(self.calibration_checks(done, "anchors"), {True})
        self.assertEqual(self.calibration_checks(done, "repeats"), {True})
        ref = done["meta"]["nights"][1]["reference"]
        self.assertAlmostEqual(ref["max_diff_pct"], 4.0, places=2)
        self.assertEqual(ref["readings"], 8)
        self.assertEqual(set(ref["ms"]), {str(v) for v in self.pool(s)})
        # the calibration of night 1 stays in the result, and the drift check still compares with it
        self.assertEqual(done["meta"]["layout"], s.layout.to_json())
        self.assertEqual(s2.layout.ms, s.layout.ms)
        self.assertTrue(done["meta"]["calibration"]["drift_flag"])
        for v in self.pool(s):
            self.assertAlmostEqual(s2.proto.layout.ms[v], 1.04 * s.layout.ms[v], places=2)
        self.assertEqual((s2.proto.layout.app, s2.proto.layout.pg, s2.proto.layout.lg), (s.layout.app, s.layout.pg, s.layout.lg))

    def test_the_tolerance_stays_for_the_new_reference(self):
        s, s2, rc = self.shifted_night(.98)  # 2 percent from night 1, but 5.8 percent from the anchors
        self.assertEqual(rc, 0, str(rc))
        done = load(s2)
        self.assertEqual(self.calibration_checks(done, "anchors"), {True})
        self.assertEqual(self.calibration_checks(done, "repeats"), {False})

    def test_without_anchors_the_windows_use_night_1(self):
        s, st, _ = self.night1(units=6)
        self.scale(s, st, 1.025)
        s2, rc = self.resume(s, st)
        self.assertEqual(rc, 0, str(rc))
        done = load(s2)
        self.assertIsNone(done["meta"]["nights"][1]["reference"])
        self.assertTrue(any("no anchor reference" in e["detail"] for e in done["events"]))
        self.assertEqual(s2.proto.layout.ms, s.layout.ms)

    def test_every_window_of_a_later_night_is_compared_with_night_1(self):
        s, st, _ = self.night1(units=6)
        s2, rc = self.resume(s, st)
        self.assertEqual(rc, 0)
        self.assertEqual(s2.proto.layout.ms, s.layout.ms)
        self.assertIs(s2.proto.layout, s2.layout)
        self.assertEqual(s2.proto.night, 2)
        nights = {rep["night"] for core in load(s2)["frameworks"]["fakeapp"]["cores"].values()
                  for rep in core["repeats"] + core["rate_repeats"]}
        self.assertEqual(nights, {1, 2})


class RefusedNightTest(MultiNightBase):
    def test_a_refused_night_stays_resumable(self):
        s, st, _ = self.night1(units=6)
        paused = load(s)
        s2, _ = make(self.tmp.name, params=P, shared=(st, s.clock), resume=True)
        orig = s2.setup

        def setup(d):
            ok = orig(d)
            s2.res["frameworks"][d["id"]]["seed"]["digest"] = "ffff0000"  # another dataset than night 1
            return ok

        s2.setup = setup
        rc, _ = run_guarded(s2)
        self.assertIsInstance(rc, HarnessError)
        self.assertIn("the dataset of fakeapp differs from night 1", str(rc))
        self.assertIn("\nTry: ", str(rc))
        res = load(s2)
        self.assertEqual(res["meta"]["status"], "paused")
        self.assertEqual(res["meta"]["stop_reason"], paused["meta"]["stop_reason"])
        self.assertIsNone(res["meta"]["finished"])
        self.assertEqual([n["status"] for n in res["meta"]["nights"]], ["paused", "refused"])
        self.assertEqual(res["frameworks"], paused["frameworks"])
        self.assertEqual(result.validate(res), [])
        s3, rc = self.resume(s, st)
        self.assertEqual(rc, 0, str(rc))
        self.assertEqual([n["status"] for n in load(s3)["meta"]["nights"]], ["paused", "refused", "complete"])

    def test_the_expect_file_of_a_later_night_must_match_night_1(self):
        s, st, _ = self.night1(units=6)
        s2, _ = make(self.tmp.name, params=P, shared=(st, s.clock), resume=True)
        s2.resume_init()
        s2.nrec = lambda: {"seed_digests": {}, "expect_sha256": {}}  # the night record of this test
        s2.night = 2
        s2.res["meta"]["nights"][0]["expect_sha256"] = {"fakeapp": "aa" * 32}
        with self.assertRaises(HarnessError) as ctx:
            s2.check_night_dataset("expect_sha256", "fakeapp", "bb" * 32, "expect file")
        self.assertIn("expect file of fakeapp differs from night 1", str(ctx.exception))
        s2.check_night_dataset("expect_sha256", "fakeapp", "aa" * 32, "expect file")

    def test_a_framework_that_fails_at_the_start_of_a_night_keeps_its_data(self):
        s, st, _ = self.night1(units=6)
        paused = load(s)
        s2, _ = make(self.tmp.name, params=P, shared=(st, s.clock), resume=True)
        orig = s2.precheck

        def precheck():
            orig()
            result.fail_framework(s2.res, "fakeapp", "conformance", "a test failure")

        s2.precheck = precheck
        rc, _ = run_guarded(s2)
        self.assertIsInstance(rc, HarnessError)
        self.assertIn("failed at the start of night 2", str(rc))
        res = load(s2)
        self.assertEqual(res["frameworks"], paused["frameworks"])
        self.assertEqual(res["meta"]["status"], "paused")


class AnchorTest(MultiNightBase):
    def test_anchors_run_on_each_night(self):
        s, st, rc = self.night1(units=6, anchors=["fakeapp"])  # night 1: 2 anchors and 4 rate repeats
        self.assertEqual(rc, 4)
        self.assertEqual(load(s)["meta"]["anchors"], {"ids": ["fakeapp"], "windows": ["w1_sat", "w2_sat"]})
        s2, rc = self.resume(s, st, units=3)  # night 2: 2 anchors and one more unit
        self.assertEqual(rc, 4)
        s3, rc = self.resume(s, st)
        self.assertEqual(rc, 0, str(rc))
        done = load(s3)
        cores = done["frameworks"]["fakeapp"]["cores"]
        self.assertEqual(sorted(rep["index"] for rep in cores["1"]["anchors"]), [0, 2, 4])
        for core in cores.values():
            for rep in core["anchors"]:
                self.assertEqual(rep["phase"], "anchor")
                self.assertEqual(rep["night"], rep["index"] // 2 + 1)
                self.assertEqual([w["name"] for w in rep["windows"]], ["w1_sat", "w2_sat"])
        self.assertEqual({rep["placement"] for rep in cores["1"]["anchors"]}, {"A"})
        self.assertEqual({rep["placement"] for rep in cores["2"]["anchors"]}, {"AB"})
        # an anchor never enters a headline row
        self.assertEqual(done["frameworks"]["fakeapp"]["cores"]["1"]["summary"]["W2"]["saturation"]["n"], 2)
        self.assertIsNone(result.entry_workload(("fakeapp", 1, "anchor", 0, "w2_sat")))
        self.assertEqual(keys(done), sorted(keys(self.baseline()) + [("fakeapp", c, "anchors", i) for c in ("1", "2") for i in (0, 2, 4)]))
        self.assertEqual(result.validate(done), [])
        self.assertEqual(done["meta"]["nights"][0]["units"], 6)

    def test_the_anchor_order_is_seeded(self):
        s, st, _ = self.night1(units=1, anchors=["fakeapp"])
        res = load(s)
        seed = res["meta"]["order"]["seed"]
        first = order.shuffle([["fakeapp", 1], ["fakeapp", 2]], seed, "anchor1", 0)[0]
        got = [(fid, core_id) for fid, fw in res["frameworks"].items() for core_id, core in fw["cores"].items() if core.get("anchors")]
        self.assertEqual(got, [(first[0], str(first[1]))])

    def test_an_anchor_that_is_not_in_the_frameworks_is_refused(self):
        s, st = make(self.tmp.name, params=P, anchors=["django"])
        rc, _ = run_guarded(s)
        self.assertIsInstance(rc, HarnessError)
        self.assertIn("the anchor django is not in --frameworks", str(rc))
        self.assertIn("Try: add the id to --frameworks", str(rc))
        self.assertEqual(st["calls"], [])

    def test_a_night_with_nothing_left_skips_the_anchors(self):
        s, st, rc = self.night1(anchors=["fakeapp"])
        self.assertEqual(rc, 0)
        res = load(s)  # every unit is done. A signal in finish() leaves such a file
        res["meta"].update(status="interrupted", finished=None)
        res["meta"]["nights"][0].update(status="interrupted")
        result.write_atomic(s.out_path, res)
        s2, rc = self.resume(s, st)
        self.assertEqual(rc, 0, str(rc))
        done = load(s2)
        self.assertEqual(done["meta"]["nights"][1]["units"], 0)
        self.assertEqual([rep["index"] for rep in done["frameworks"]["fakeapp"]["cores"]["1"]["anchors"]], [0])
        self.assertEqual(done["meta"]["status"], "complete")

    def test_a_big_anchor_drift_refuses_a_baseline_and_a_small_one_does_not(self):
        for factor, flagged in ((1.08, True), (1.02, False)):
            with self.subTest(factor=factor), tempfile.TemporaryDirectory() as tmp:
                s, st = make(tmp, params=P, anchors=["fakeapp"])
                limit_units(s, 6)
                run_guarded(s)
                st["rps_per_core"] = 5000.0 * factor
                s2, _ = make(tmp, params=P, shared=(st, s.clock), resume=True)
                rc, _ = run_guarded(s2)
                self.assertEqual(rc, 0, str(rc))
                done = load(s2)
                table = {(fid, c, w): rows for fid, c, w, rows in rules.anchor_table(done)}
                row = table[("fakeapp", "1", "W2")][1]
                self.assertEqual((row["night"], row["flag_tolerance"]), (2, flagged))
                self.assertAlmostEqual(row["diff_pct"], (factor - 1) * 100, places=1)
                drift = [t for t in rules.refusals(done) if t.startswith("anchor drift between nights")]
                self.assertEqual(bool(drift), flagged, drift)
                if flagged:
                    self.assertTrue(any("fakeapp c1 W2 night 2 differs by 8.0 percent" in d for d in drift), drift)


class FailedFrameworkTest(MultiNightBase):
    def test_a_failed_framework_stays_failed_and_the_exit_code_is_3(self):
        apps = three_apps(self.tmp.name)
        kw = {"frameworks": ("fakeapp", "fakeb", "fakec"), "apps": apps}
        s, st = make(self.tmp.name, params=P, state={"conformance_fail": [2]}, **kw)  # the pre-check of fakeb
        for fid in ("fakeb", "fakec"):
            st["images"][f"fwbench-{fid}:test"] = dict(st["images"]["fwbench-fakeapp:test"])
        limit_units(s, 5)
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 4)
        self.assertEqual(load(s)["frameworks"]["fakeb"]["status"], "conformance_failed")
        n0 = len(st["calls"])
        s2, _ = make(self.tmp.name, params=P, shared=(st, s.clock), resume=True, **kw)
        rc, _ = run_guarded(s2)
        self.assertEqual(rc, 3, str(rc))
        done = load(s2)
        self.assertEqual(done["frameworks"]["fakeb"]["status"], "conformance_failed")
        self.assertIn("fakeb", s2.stopped())
        self.assertFalse([c for c in st["calls"][n0:] if (c[:1] == ["run"] and "fwbench-fakeb:test" in c) or "seed_fakeb" in " ".join(c)])
        self.assertEqual(done["meta"]["status"], "complete")


class CompatibilityTest(MultiNightBase):
    def old_result(self):
        s, _ = make(self.tmp.name, params=P)
        rc, _ = run_guarded(s)
        res = load(s)
        res["meta"].pop("nights")
        res["meta"].pop("anchors")
        res["meta"]["rates"].pop("frozen")
        for fw in res["frameworks"].values():
            for core in fw["cores"].values():
                for rep in core["rate_repeats"] + core["repeats"]:
                    rep.pop("night")
        return res

    def test_old_result_still_loads(self):
        res = self.old_result()
        path = Path(self.tmp.name) / "old.json"
        result.write_atomic(path, res)
        self.assertEqual(result.validate(res), [])
        self.assertEqual(result.load(path)["meta"]["status"], "complete")
        text = fwreport.build(res)
        for new in ("## Nights", "Anchors between nights", "PARTIAL RESULT", "this result spans"):
            self.assertNotIn(new, text)
        self.assertIn("Difference between sessions: one session in this result (issue #102)", text)
        self.assertEqual(rules.refusals(res), ["dirty tree", "quick run", "relaxed host checks"] if res["meta"]["repo"]["dirty"]
                         else ["quick run", "relaxed host checks"])
        self.assertEqual(result.progress(res), (UNITS, UNITS))

    def test_an_old_file_cannot_resume(self):
        res = self.old_result()
        res["meta"]["status"] = "paused"
        path = Path(self.tmp.name) / "out.json"
        result.write_atomic(path, res)
        before = path.read_bytes()
        s2, _ = make(self.tmp.name, params=P, resume=True)
        rc, _ = run_guarded(s2)
        self.assertIsInstance(rc, HarnessError)
        self.assertIn("no night records", str(rc))
        self.assertIn("\nTry: only a file from this runner version can resume", str(rc))
        self.assertEqual(path.read_bytes(), before)

    def test_a_run_with_no_new_flag_differs_only_by_the_new_keys(self):
        s, st = make(self.tmp.name, params=P)
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 0)
        res = load(s)
        meta = res["meta"]
        self.assertEqual(meta["anchors"], {"ids": [], "windows": ["w1_sat", "w2_sat"]})
        self.assertEqual([(n["n"], n["status"], n["deadline"], n["calibration"]) for n in meta["nights"]],
                         [(1, "complete", None, None)])
        self.assertEqual(meta["nights"][0]["units"], UNITS)
        self.assertTrue(meta["nights"][0]["seed_digests"]["fakeapp"])
        self.assertTrue(meta["nights"][0]["expect_sha256"]["fakeapp"])
        self.assertEqual(meta["rates"]["frozen"], {"night": 1, "rate_nights": [1]})
        for core in res["frameworks"]["fakeapp"]["cores"].values():
            self.assertEqual({rep["night"] for rep in core["rate_repeats"] + core["repeats"]}, {1})
            self.assertNotIn("anchors", core)
        text = fwreport.build(res)
        for new in ("## Nights", "Anchors between nights", "PARTIAL RESULT", "this result spans"):
            self.assertNotIn(new, text)
        self.assertNotIn('"frozen"', text.split("- Frozen rates:")[1].split("\n")[0])
        self.assertFalse(list(Path(self.tmp.name).glob("*.bak")))


class PauseContainerTest(unittest.TestCase):
    """--pause-container: stop a container before the preflight, start it again on every exit path."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)

    def other(self, st, name="otherdb", running=True):
        st["containers"][name] = {"id": "x" * 64, "name": name, "running": running, "image": "postgres"}

    def verbs(self, st, verb):
        return [c for c in st["calls"] if c[:1] == [verb]]

    def test_the_container_stops_before_the_preflight_and_starts_after_the_session(self):
        s, st = make(self.tmp.name, params=P, pause=["otherdb"])
        self.other(st)
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 0, str(rc))
        self.assertEqual(self.verbs(st, "stop"), [["stop", "otherdb"]])
        self.assertEqual(self.verbs(st, "start"), [["start", "otherdb"]])
        calls = st["calls"]
        first_preflight = next(i for i, c in enumerate(calls) if tools.IMAGE in c)
        self.assertLess(calls.index(["stop", "otherdb"]), first_preflight)
        self.assertGreater(calls.index(["start", "otherdb"]), max(i for i, c in enumerate(calls) if c[:2] == ["rm", "-f"]))
        self.assertTrue(st["containers"]["otherdb"]["running"])
        self.assertEqual(load(s)["meta"]["nights"][0]["paused_containers"], ["otherdb"])

    def test_without_the_flag_a_running_container_refuses_the_session(self):
        s, st = make(self.tmp.name, params=P)
        self.other(st)
        rc, _ = run_guarded(s)
        self.assertIsInstance(rc, HarnessError)
        self.assertIn("other containers run: otherdb", str(rc))
        self.assertEqual(self.verbs(st, "stop") + self.verbs(st, "start"), [])

    def test_a_container_that_is_not_running_stays_as_it_is(self):
        s, st = make(self.tmp.name, params=P, pause=["otherdb"])
        self.other(st, running=False)
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 0, str(rc))
        self.assertEqual(self.verbs(st, "stop") + self.verbs(st, "start"), [])
        self.assertFalse(st["containers"]["otherdb"]["running"])
        self.assertEqual(load(s)["meta"]["nights"][0]["paused_containers"], [])

    def test_a_container_that_does_not_exist_is_an_error_and_nothing_stops(self):
        s, st = make(self.tmp.name, params=P, pause=["otherdb", "ghost"])
        self.other(st)
        rc, _ = run_guarded(s)
        self.assertIsInstance(rc, HarnessError)
        self.assertIn("the container ghost does not exist", str(rc))
        self.assertIn("\nTry: run 'docker ps -a'", str(rc))
        self.assertEqual(self.verbs(st, "stop") + self.verbs(st, "start"), [])
        self.assertTrue(st["containers"]["otherdb"]["running"])

    def test_the_container_starts_again_when_the_preflight_fails(self):
        s, st = make(self.tmp.name, params=P, pause=["otherdb"])
        self.other(st)
        del st["images"][tools.IMAGE]  # the preflight fails: no tools image
        rc, _ = run_guarded(s)
        self.assertIsInstance(rc, HarnessError)
        self.assertEqual(self.verbs(st, "stop"), [["stop", "otherdb"]])
        self.assertEqual(self.verbs(st, "start"), [["start", "otherdb"]])
        self.assertTrue(st["containers"]["otherdb"]["running"])

    def test_the_container_starts_again_after_a_signal(self):
        s, st = make(self.tmp.name, params=P, pause=["otherdb"])
        self.other(st)

        def preflight():
            raise guard.Stop(signal.SIGINT)

        s.preflight = preflight
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 128 + signal.SIGINT)
        self.assertEqual(self.verbs(st, "start"), [["start", "otherdb"]])
        self.assertTrue(st["containers"]["otherdb"]["running"])

    def test_the_container_starts_again_after_a_rule_stop(self):
        strict = {"rate_repeats": 1, "repeats": 1, "calib_session_runs": 1, "calib_window_runs": 1}
        s, st = make(self.tmp.name, quick=False, cores=(1,), params=strict, pause=["otherdb"])
        self.other(st)
        with mock.patch.object(s, "precheck", side_effect=guard.SessionStopped("injected conformance stop")):
            rc, _ = run_guarded(s)
        self.assertIsInstance(rc, guard.SessionStopped)
        self.assertEqual(self.verbs(st, "start"), [["start", "otherdb"]])
        self.assertTrue(st["containers"]["otherdb"]["running"])

    def test_the_container_starts_again_on_a_pause_and_each_night_records_its_names(self):
        s, st = make(self.tmp.name, params=P, pause=["otherdb"])
        self.other(st)
        limit_units(s, 6)
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 4)
        self.assertEqual(self.verbs(st, "start"), [["start", "otherdb"]])
        self.assertTrue(st["containers"]["otherdb"]["running"])
        s2, _ = make(self.tmp.name, params=P, shared=(st, s.clock), resume=True, pause=["otherdb"])
        rc, _ = run_guarded(s2)
        self.assertEqual(rc, 0, str(rc))
        self.assertEqual(len(self.verbs(st, "stop")), 2)
        self.assertEqual(len(self.verbs(st, "start")), 2)
        self.assertTrue(st["containers"]["otherdb"]["running"])
        self.assertEqual([n["paused_containers"] for n in load(s2)["meta"]["nights"]], [["otherdb"], ["otherdb"]])

    def test_a_refused_resume_starts_the_container_again_and_leaves_the_file(self):
        s, st = make(self.tmp.name, params=P)
        limit_units(s, 6)
        run_guarded(s)
        before = Path(s.out_path).read_bytes()
        self.other(st)
        s2, _ = make(self.tmp.name, params={**P, "repeats": 3}, shared=(st, s.clock), resume=True, pause=["otherdb"])
        rc, _ = run_guarded(s2)
        self.assertIsInstance(rc, HarnessError)  # the profile differs. The refusal comes before the stop
        self.assertEqual(Path(s.out_path).read_bytes(), before)
        self.assertTrue(st["containers"]["otherdb"]["running"])

    def test_a_failed_start_is_reported_with_a_try_line(self):
        s, st = make(self.tmp.name, params=P, pause=["otherdb"])
        self.other(st)
        orig, lines = s.docker, []

        class Docker:
            argv = orig.argv

            def __call__(self, *args, **kw):
                if args[:1] == ("start",):
                    raise HarnessError("docker start failed", "a test fault", "run 'docker start otherdb'")
                return orig(*args, **kw)

            def __getattr__(self, name):
                return getattr(orig, name)

        s.docker = Docker()
        s.out = lines.append
        rc, g = run_guarded(s)
        self.assertEqual(rc, 0, str(rc))
        self.assertEqual(s.restart_failed, ["otherdb"])
        self.assertTrue(any("cannot start otherdb" in x and "Try: run 'docker start otherdb'" in x for x in lines), lines)

    def test_a_name_that_repeats_stops_once(self):
        s, st = make(self.tmp.name, params=P, pause=["otherdb", "otherdb"])
        self.other(st)
        rc, _ = run_guarded(s)
        self.assertEqual(rc, 0)
        self.assertEqual(len(self.verbs(st, "stop")), 1)
        self.assertEqual(len(self.verbs(st, "start")), 1)

    def test_a_session_with_no_guard_still_starts_the_container(self):
        s, st = make(self.tmp.name, params=P, pause=["otherdb"])
        self.other(st)
        s.guard = None
        s.run()
        self.assertTrue(st["containers"]["otherdb"]["running"])
        self.assertEqual(len(self.verbs(st, "start")), 1)


class WriteFastTest(unittest.TestCase):
    """write_fast changes only the layout of the session file."""

    RES = {"z": {"b": [1, 2.5, None, True], "a": {"10": "x", "9": "\u00e9 \u2028"}}, "deferred": [], "meta": {"nights": [{"units": 6}]}}

    def test_same_data_as_write_atomic(self):
        with tempfile.TemporaryDirectory() as tmp:
            for i, res in enumerate((self.RES, {})):
                fast, slow = Path(tmp) / f"{i}.fast.json", Path(tmp) / f"{i}.slow.json"
                session.write_fast(fast, res)
                result.write_atomic(slow, res)
                self.assertEqual(json.loads(fast.read_text(encoding="utf-8")), res)
                # The same bytes after one more round trip, so key order, numbers, and text are equal too.
                self.assertEqual(json.dumps(json.loads(fast.read_text(encoding="utf-8"))),
                                 json.dumps(json.loads(slow.read_text(encoding="utf-8"))))

    def test_one_line_for_each_top_level_key(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "s.json"
            session.write_fast(path, self.RES)
            lines = path.read_text(encoding="utf-8").split("\n")
            self.assertEqual([x.split(":")[0] for x in lines[1:-2]], ['  "deferred"', '  "meta"', '  "z"'])

    def test_a_failed_write_keeps_the_old_file(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "s.json"
            session.write_fast(path, self.RES)
            old = path.read_bytes()
            with self.assertRaises(lib.Failure):
                session.write_fast(path, {"a": 1, "b": float("nan")})
            with mock.patch.object(session.os, "replace", side_effect=OSError("fixture")):
                with self.assertRaises(lib.Failure):
                    session.write_fast(path, {"a": 1})
            self.assertEqual(path.read_bytes(), old)
            self.assertEqual(list(Path(tmp).iterdir()), [path])


if __name__ == "__main__":
    unittest.main()
