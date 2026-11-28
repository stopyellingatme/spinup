"""The cleanup guarantees of the runner (issue #86, design section 8).

Guard takes the lock of the work directory, turns SIGINT, SIGTERM, and SIGHUP into Stop, and runs
cleanup() one time on every exit path. cleanup() ignores the signals first, so a second Ctrl-C
cannot stop 'docker rm'. It removes every fwbench- container, also one that a 'docker run -d' in
flight made after the first list.
"""

import atexit
import fcntl
import os
import signal
from pathlib import Path

import lib
from fw.harness.fwlib import HarnessError

SIGNALS = (signal.SIGINT, signal.SIGTERM, signal.SIGHUP)
PASSES = 3


class Stop(BaseException):
    """A signal stopped the session. It is not an Exception, so 'except Exception' cannot catch it."""

    def __init__(self, signum):
        super().__init__(f"signal {signum}")
        self.signum = signum


class SessionStopped(Exception):
    """The runner stopped the session on purpose (a rule of the protocol). The message has a Try: line."""

    def __init__(self, reason, hint="read the events of the result file, fix the cause, and run the session again"):
        super().__init__(f"the session stopped: {reason}\nTry: {hint}")
        self.reason = reason


class Guard:
    def __init__(self, topo, lock_path, write_result=None, out=print, sleep=None):
        self.topo = topo
        self.lock_path = Path(lock_path)
        self.write_result = write_result
        self.out = out
        self.sleep = sleep or __import__("time").sleep
        self.noise = None  # the running noise sampler, set by the protocol
        self.left = []  # fwbench- containers that stayed after the cleanup
        # False while the session checks that no fwbench- container exists yet. A refusal in that
        # check then leaves the containers of the other session alone (design section 8: the next
        # run fails in refuse_if_busy, and the user runs 'down').
        self.armed = True
        self.exit_code = None
        self._fd = None
        self._done = False
        self._old = {}

    # the lock and the handlers

    def __enter__(self):
        self.lock_path.parent.mkdir(parents=True, exist_ok=True)
        fd = os.open(self.lock_path, os.O_RDWR | os.O_CREAT, 0o644)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError:
            os.close(fd)
            raise HarnessError("another runner holds the lock",
                               f"{self.lock_path} is locked by a running fwbench.py process",
                               "wait for the other session to end, or use another --work directory") from None
        os.ftruncate(fd, 0)
        os.write(fd, f"{os.getpid()}\n".encode())
        self._fd = fd
        for sig in SIGNALS:
            self._old[sig] = signal.signal(sig, self._on_signal)
        atexit.register(self.cleanup)
        return self

    @staticmethod
    def _on_signal(signum, _frame):
        raise Stop(signum)

    def __exit__(self, et, ev, tb):
        if ev is None:
            status = None
        elif isinstance(ev, Stop):
            status = "interrupted"
        elif isinstance(ev, SessionStopped):
            status = "stopped"
        else:
            status = "error"
        self.cleanup(status, ev)
        if isinstance(ev, Stop):
            raise SystemExit(128 + ev.signum)
        return False

    # the cleanup

    def cleanup(self, status=None, error=None):
        """Runs one time. Removes the fwbench- containers and the network, then writes the result."""
        if self._done:
            return
        self._done = True
        for sig in SIGNALS:  # a. children inherit SIG_IGN through exec, so 'docker rm' finishes
            try:
                signal.signal(sig, signal.SIG_IGN)
            except (ValueError, OSError):  # not the main thread
                pass
        try:  # b. the noise sampler and the tracked children (probe, caffeinate, builds)
            if self.noise is not None:
                self.noise._stop.set()
        except Exception:  # noqa: BLE001 - a broken sampler must not stop the cleanup
            pass
        lib.kill_children()
        left = []
        for i in range(PASSES if self.armed else 0):  # c. a 'docker run -d' in flight can make its container after the first list
            try:
                self.topo.down()
                left = self.topo.bench_containers()
            except HarnessError as err:
                self.out(f"cleanup: pass {i + 1}: {err}")
                left = ["(unknown: docker did not answer)"]
            if not left:
                break
            self.sleep(1)
        self.left = left
        if left:  # d.
            self.out("cleanup: these fwbench containers stayed: " + ", ".join(left)
                     + "\nTry: run 'fwbench.py down'")
            self.exit_code = 1
        if status and self.write_result is not None:  # e.
            try:
                self.write_result(status, error)
            except Exception as err:  # noqa: BLE001 - the lock must still go
                self.out(f"cleanup: cannot write the result: {err}")
        self.release()

    def restore_signals(self):
        """Puts back the handlers from before __enter__. The CLI exits instead, an in-process caller uses it."""
        for sig, old in self._old.items():
            signal.signal(sig, old)

    def release(self):
        if self._fd is not None:
            try:
                fcntl.flock(self._fd, fcntl.LOCK_UN)
            finally:
                os.close(self._fd)
                self._fd = None
        try:
            atexit.unregister(self.cleanup)
        except Exception:  # noqa: BLE001
            pass
