"""The cleanup guarantees of the runner (issue #86, design section 8).

Guard takes the lock of the work directory, turns SIGINT, SIGTERM, and SIGHUP into Stop, and runs
cleanup() one time on every exit path. cleanup() ignores the signals first, so a second Ctrl-C
cannot stop 'docker rm'.

The topology names are global on the machine, so the guard starts disarmed. The session arms it
after the busy check passed (Session.calibrate), before it makes its first topology container.
An armed cleanup removes every fwbench- container, also one that a 'docker run -d' in flight made
after the first list. A disarmed cleanup removes only the one-shot containers that this session
named with own(), so an early error or a signal leaves the containers of another session alone.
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
    def __init__(self, topo, lock_path, write_result=None, out=print, sleep=None, armed=False):
        self.topo = topo
        self.lock_path = Path(lock_path)
        self.write_result = write_result
        self.out = out
        self.sleep = sleep or __import__("time").sleep
        self.noise = None  # the running noise sampler, set by the protocol
        self.left = []  # fwbench- containers that stayed after the cleanup
        # False until the busy check of the session passed. Before that, the fwbench- containers on
        # the machine can belong to another session (design section 8: the next run fails in
        # refuse_if_busy, and the user runs 'down').
        self.armed = armed
        self.owned = []  # one-shot containers of this session before the guard is armed
        # Functions that run after the topology is gone, on every exit path (--pause-container starts
        # the paused containers again here). A hook must not raise. The guard prints the error if it does.
        self.hooks = []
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
                               "wait for the other session to end. The topology names are global, "
                               "so two sessions cannot run at the same time") from None
        os.ftruncate(fd, 0)
        os.write(fd, f"{os.getpid()}\n".encode())
        self._fd = fd
        for sig in SIGNALS:
            self._old[sig] = signal.signal(sig, self._on_signal)
        atexit.register(self.cleanup)
        return self

    def own(self, name):
        """Records a container that this session makes before the guard is armed."""
        if name not in self.owned:
            self.owned.append(name)

    def disown(self, name):
        if name in self.owned:
            self.owned.remove(name)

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
        if not self.armed and self.owned:  # only the names that this session made
            try:
                self.topo.docker("rm", "-f", *self.owned, check=False)
            except HarnessError as err:
                self.out(f"cleanup: {err}")
                left = list(self.owned)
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
        for hook in self.hooks:  # d2. the containers that the session paused run again
            try:
                hook()
            except Exception as err:  # noqa: BLE001 - the result and the lock must still go
                self.out(f"cleanup: a cleanup hook failed: {err}")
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
