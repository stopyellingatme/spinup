"""Tests of the cleanup guarantees (design section 8, tests 2 and 3)."""

import json
import os
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

from fw.harness import fwlib
from fw.harness.fwlib import HarnessError
from fw.runner import fakes, guard, tools

HERE = Path(__file__).resolve().parent
REPO = HERE.parents[3]
FWBENCH = HERE / "fwbench.py"
APPS = HERE / "testdata" / "b"


def topo(state):
    return fwlib.Topology(fakes.FakeDocker(state), work=tempfile.gettempdir())


class GuardTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.lock = Path(self.tmp.name) / "runner.lock"

    def guard(self, state, **kw):
        kw.setdefault("armed", True)  # the cleanup tests run as an armed session
        g = guard.Guard(topo(state), self.lock, out=lambda *_: None, sleep=lambda _s: None, **kw)
        self.addCleanup(g.restore_signals)
        return g

    def test_late_container(self):
        st = fakes.new_state()
        for name in ("fwbench-app", "fwbench-calib-3"):
            st["containers"][name] = {"running": True, "image": "x"}
        st["hide_once"] = ["fwbench-calib-3"]
        st["foreign"] = ["other-db"]
        with self.guard(st):
            pass
        self.assertEqual(st["containers"], {})
        rm = [c for c in st["calls"] if c[:1] == ["rm"]]
        self.assertTrue(any("fwbench-calib-3" in c for c in rm))
        self.assertFalse(any("other-db" in c for c in rm), "down must not touch a name without the prefix")

    def test_a_left_container_sets_exit_1(self):
        st = fakes.new_state()
        g = self.guard(st)
        g.topo.bench_containers = lambda: ["fwbench-stuck"]
        g.topo.down = lambda: None
        with g:
            pass
        self.assertEqual(g.exit_code, 1)
        self.assertEqual(g.left, ["fwbench-stuck"])

    def test_a_disarmed_guard_removes_only_its_own_names(self):
        st = fakes.new_state()
        for name in ("fwbench-pg", "fwbench-calib-4", "fwbench-elf-x"):
            st["containers"][name] = {"running": True, "image": "x"}
        g = self.guard(st, armed=False)
        g.own("fwbench-elf-x")
        with self.assertRaises(HarnessError):
            with g:
                raise HarnessError("a build failed", "a test fault", "nothing to do")
        self.assertEqual(sorted(st["containers"]), ["fwbench-calib-4", "fwbench-pg"])
        with self.guard(st):
            with self.assertRaises(HarnessError) as ctx:
                with self.guard(st):
                    pass
        self.assertNotIn("another --work", str(ctx.exception))

    def test_the_lock_stops_a_second_runner(self):
        st = fakes.new_state()
        with self.guard(st):
            with self.assertRaises(HarnessError) as ctx:
                with self.guard(st):
                    pass
            self.assertIn("another runner holds the lock", str(ctx.exception))
            self.assertIn("Try:", str(ctx.exception))
        with self.guard(st):  # the lock is free again
            pass

    def test_cleanup_runs_once_and_ignores_signals(self):
        st = fakes.new_state()
        calls = []
        g = self.guard(st, write_result=lambda status, err: calls.append((status, signal.getsignal(signal.SIGINT))))
        with self.assertRaises(SystemExit) as ctx:
            with g:
                raise guard.Stop(signal.SIGINT)
        self.assertEqual(ctx.exception.code, 130)
        self.assertEqual(calls, [("interrupted", signal.SIG_IGN)])
        g.cleanup("error")
        self.assertEqual(len(calls), 1)

    def test_status_of_each_exit(self):
        for exc, status in ((guard.SessionStopped("noise"), "stopped"), (HarnessError("a", "b", "c"), "error")):
            with self.subTest(status=status):
                calls = []
                g = self.guard(fakes.new_state(), write_result=lambda s, e: calls.append(s))
                with self.assertRaises(type(exc)):
                    with g:
                        raise exc
                self.assertEqual(calls, [status])
        calls = []
        with self.guard(fakes.new_state(), write_result=lambda s, e: calls.append(s)):
            pass
        self.assertEqual(calls, [])  # a complete session writes its own result


class SignalTest(unittest.TestCase):
    """Section 8 test 3: real signals to fwbench.py with the script mode of fakes.py."""

    def start(self, tmp):
        state = Path(tmp) / "state.json"
        st = fakes.new_state(script_sleep=0.2)
        st["images"]["fwbench-fakeapp:test"] = {"id": "sha256:" + "a" * 64, "labels": {}, "size": 30 * 2**20}
        st["images"][tools.IMAGE] = {"id": "sha256:" + "b" * 64, "labels": {tools.LABEL: tools.pin()},
                                     "size": 200 * 2**20}
        state.write_text(json.dumps(st))
        env = {k: v for k, v in os.environ.items() if not k.startswith("FWBENCH_")}
        env["FWBENCH_DOCKER"] = fakes.shell_command("docker", state)
        env["FWBENCH_HOST"] = fakes.shell_command("host", state)
        out = Path(tmp) / "out.json"
        argv = [sys.executable, "-I", "-B", str(FWBENCH), "run", "--quick", "--frameworks", "fakeapp", "--apps-dir",
                str(APPS), "--cores", "1", "--skip", "sustainable,starts,w3", "--out", str(out), "--work",
                str(Path(tmp) / "work")]
        log = open(Path(tmp) / "log.txt", "w")
        self.addCleanup(log.close)
        proc = subprocess.Popen(argv, cwd=REPO, env=env, stdout=log, stderr=subprocess.STDOUT)
        self.addCleanup(lambda: proc.poll() is None and proc.kill())
        return proc, state, out

    @staticmethod
    def read(state):
        for _ in range(50):
            try:
                return json.loads(state.read_text())
            except ValueError:  # the fake replaces the file: read it again
                time.sleep(0.02)
        return {}

    def wait_for_app(self, proc, state, timeout=120):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if proc.poll() is not None:
                self.fail(f"fwbench.py ended with {proc.returncode} before fwbench-app started")
            if fwlib.APP in self.read(state).get("containers", {}):
                return
            time.sleep(0.05)
        self.fail("fwbench-app did not start")

    def check(self, sig, second=False):
        with tempfile.TemporaryDirectory() as tmp:
            proc, state, out = self.start(tmp)
            self.wait_for_app(proc, state)
            proc.send_signal(sig)
            if second:
                time.sleep(0.05)
                proc.send_signal(sig)
            rc = proc.wait(timeout=120)
            log = (Path(tmp) / "log.txt").read_text()
            self.assertEqual(rc, 128 + sig, log[-2000:])
            st = self.read(state)
            self.assertEqual(st["containers"], {}, log[-2000:])
            self.assertEqual(st["networks"], [])
            self.assertEqual(json.loads(out.read_text())["meta"]["status"], "interrupted")

    def test_sigint(self):
        self.check(signal.SIGINT)

    def test_sigterm(self):
        self.check(signal.SIGTERM)

    def test_sighup(self):
        self.check(signal.SIGHUP)

    def test_second_sigint(self):
        self.check(signal.SIGINT, second=True)


if __name__ == "__main__":
    unittest.main()
