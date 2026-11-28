"""Tests for the framework benchmark harness (fwlib.py). They use a fake docker command."""

import importlib.util
import json
import sys
import tempfile
import time
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent


def load(name):
    spec = importlib.util.spec_from_file_location(name, HERE / (name + ".py"))
    module = importlib.util.module_from_spec(spec)
    sys.modules[name] = module
    spec.loader.exec_module(module)
    return module


fw = load("fwlib")
Result = fw.Result

PG_IMAGE = "postgres:18.6-trixie@sha256:" + "ab" * 32
ELF_ARM64 = b"\x7fELF\x02\x01\x01" + b"\x00" * 11 + (183).to_bytes(2, "little") + b"\x00" * 8
ELF_AMD64 = b"\x7fELF\x02\x01\x01" + b"\x00" * 11 + (62).to_bytes(2, "little") + b"\x00" * 8

# Calibration times of the first-step machine: two slow vCPUs (efficiency cores) and a fast set.
GOOD_MS = {0: 810.0, 1: 812.0, 2: 805.0, 3: 806.0, 4: 808.0, 5: 807.0, 6: 809.0, 7: 804.0, 8: 811.0, 9: 806.0}


class FakeDocker:
    """Replaces the docker command. A rule is (text, reply). The first rule whose text is a
    substring of the joined arguments answers. A reply is a Result, a string, or a function."""

    def __init__(self, rules=()):
        self.rules = list(rules)
        self.calls = []

    def __call__(self, *args, check=True, timeout=120, input=None, env=None, cwd=None):
        args = [str(a) for a in args]
        self.calls.append(args)
        line = " ".join(args)
        for text, reply in self.rules:
            if text in line:
                if callable(reply):
                    reply = reply(args)
                return reply if isinstance(reply, Result) else Result(0, reply, "")
        return Result(0, "", "")

    def had(self, text):
        return any(text in " ".join(c) for c in self.calls)

    def lines(self, text):
        return [" ".join(c) for c in self.calls if text in " ".join(c)]


def info_json(ncpu=10, arch="aarch64"):
    return json.dumps({"NCPU": ncpu, "MemTotal": 12 * 2**30, "ServerVersion": "27.4.0",
                       "OperatingSystem": "Docker Desktop", "KernelVersion": "6.10.14", "Architecture": arch})


def loop_reply(ms=GOOD_MS):
    """A calibration reply that depends on the --cpuset-cpus flag of the call."""
    def reply(args):
        cpu = next(a for a in args if a.startswith("--cpuset-cpus=")).split("=")[1]
        value = ms[int(cpu)]
        return json.dumps({"mode": "loop", "ms": [value, value + 1, value - 1]})
    return reply


class FakeHost:
    def __init__(self, battery=False, caffeinate=True, low_power=0, speed=100):
        self.battery, self.caffeinate, self.low_power, self.speed = battery, caffeinate, low_power, speed
        self.calls = []

    def __call__(self, *args, check=True, timeout=120, input=None, env=None, cwd=None):
        self.calls.append(list(args))
        text = " ".join(str(a) for a in args)
        if text == "sw_vers -productVersion":
            return Result(0, "26.4.1\n")
        if text == "pmset -g batt":
            return Result(0, "Now drawing from '%s'\n" % ("Battery Power" if self.battery else "AC Power"))
        if text == "pmset -g":
            return Result(0, f" lowpowermode         {self.low_power}\n")
        if text == "pmset -g therm":
            return Result(0, f"CPU_Speed_Limit = {self.speed}\n")
        if text.startswith("pgrep"):
            return Result(0 if self.caffeinate else 1)
        return Result(0, "")


def write_arm_tools(bindir):
    bindir.mkdir(parents=True, exist_ok=True)
    for name in ("calib", "monitor", "loadgen"):
        (bindir / name).write_bytes(ELF_ARM64)


class RolesTest(unittest.TestCase):
    def test_roles_of_a_good_machine(self):
        layout = fw.assign_roles(GOOD_MS)
        self.assertEqual(layout.system, [0, 1])  # vCPU 0 and the slowest other vCPU (812 ms)
        self.assertEqual(layout.app, [2, 3])
        self.assertEqual(layout.pg, [4, 5, 6])
        self.assertEqual(layout.lg, [7, 8, 9])
        self.assertEqual(layout.excluded, [])

    def test_slowest_vcpu_joins_vcpu_zero(self):
        ms = dict(GOOD_MS)
        ms[6] = 860.0  # 6 percent slower than the others: the slowest, so it takes the system role
        layout = fw.assign_roles(ms)
        self.assertEqual(layout.system, [0, 6])
        self.assertNotIn(6, layout.app + layout.pg + layout.lg)
        self.assertEqual(layout.excluded, [])

    def test_five_percent_rule_excludes_a_vcpu(self):
        ms = dict(GOOD_MS)
        ms[9] = 900.0  # the slowest other vCPU: system role
        ms[3] = 860.0  # 6 percent above the median: excluded from the pools
        layout = fw.assign_roles(ms)
        self.assertEqual(layout.system, [0, 9])
        self.assertEqual(layout.excluded, [3])
        self.assertNotIn(3, layout.app + layout.pg + layout.lg)
        self.assertEqual(layout.app, [1, 2])
        self.assertEqual(len(layout.pg) + len(layout.lg), 5)

    def test_exactly_five_percent_passes(self):
        ms = {v: 1000.0 for v in range(10)}
        ms[5] = 1049.0
        ms[9] = 1100.0  # system role
        self.assertEqual(fw.assign_roles(ms).excluded, [])
        ms[5] = 1051.0
        self.assertEqual(fw.assign_roles(ms).excluded, [5])

    def test_a_faster_vcpu_is_not_excluded(self):
        ms = dict(GOOD_MS)
        ms[4] = 700.0  # the rule of ADR 0042 names vCPUs that are slower than the median
        self.assertEqual(fw.assign_roles(ms).excluded, [])

    def test_more_than_two_failed_vcpus_stop_the_session(self):
        ms = dict(GOOD_MS)
        for v in (3, 4, 5, 6):  # the slowest of them takes the system role, so 3 are excluded
            ms[v] = 1000.0 + v
        with self.assertRaises(fw.HarnessError) as ctx:
            fw.assign_roles(ms)
        text = str(ctx.exception)
        self.assertIn("3 vCPUs differ by more than 5 percent", text)
        self.assertIn("8 vCPUs", text)
        self.assertIn("\nTry: ", text)

    def test_two_failed_vcpus_are_allowed_and_the_pools_shrink(self):
        ms = dict(GOOD_MS)
        ms[3], ms[4], ms[5] = 1000.0, 1000.0, 1001.0  # vCPU 5 takes the system role
        layout = fw.assign_roles(ms)
        self.assertEqual(layout.system, [0, 5])
        self.assertEqual(layout.excluded, [3, 4])
        # The load generator gives up vCPUs first. PostgreSQL keeps 3 (ADR 0042, section 6, item 5).
        self.assertEqual((len(layout.app), len(layout.pg), len(layout.lg)), (2, 3, 1))
        self.assertEqual(layout.pg, [6, 7, 8])
        self.assertEqual(layout.lg, [9])

    def test_one_failed_vcpu_takes_one_load_generator_vcpu(self):
        ms = dict(GOOD_MS)
        ms[9] = 900.0
        ms[4] = 1000.0
        layout = fw.assign_roles(ms)
        self.assertEqual((len(layout.app), len(layout.pg), len(layout.lg)), (2, 3, 2))

    def test_the_eight_vcpu_fallback_splits_two_and_two(self):
        layout = fw.assign_roles({v: 800.0 + v for v in range(8)})
        self.assertEqual((len(layout.app), len(layout.pg), len(layout.lg)), (2, 2, 2))

    def test_the_eight_vcpu_fallback_with_failures_keeps_two_for_postgres(self):
        ms = {v: 800.0 for v in range(8)}
        ms[7] = 900.0  # the system role
        ms[3] = 1000.0
        layout = fw.assign_roles(ms)
        self.assertEqual((len(layout.pg), len(layout.lg)), (2, 1))
        ms[4] = 1000.0
        with self.assertRaises(fw.HarnessError) as ctx:
            fw.assign_roles(ms)
        self.assertIn("\nTry: ", str(ctx.exception))

    def test_the_median_counts_all_vcpus(self):
        # The median of all 10 times is 1080 (threshold 1134). The median of the 8 candidates
        # would be 1040 (threshold 1092) and would exclude vCPU 8 at 1095.
        ms = {0: 1500.0, 9: 1500.0, 1: 1000.0, 2: 1000.0, 3: 1000.0, 4: 1000.0,
              5: 1080.0, 6: 1080.0, 7: 1080.0, 8: 1095.0}
        layout = fw.assign_roles(ms)
        self.assertEqual(layout.median_ms, 1080.0)
        self.assertEqual(layout.excluded, [])

    def test_too_few_vcpus(self):
        with self.assertRaises(fw.HarnessError) as ctx:
            fw.assign_roles({0: 1.0, 1: 1.0, 2: 1.0})
        self.assertIn("Try:", str(ctx.exception))

    def test_layout_round_trip_and_cpuset_text(self):
        layout = fw.assign_roles(GOOD_MS)
        self.assertEqual(fw.Layout.from_json(json.loads(json.dumps(layout.to_json()))), layout)
        self.assertEqual(fw.cpuset_str([2, 3, 4, 7]), "2-4,7")
        self.assertEqual(fw.cpuset_str([2, 3]), "2-3")
        self.assertEqual(fw.parse_cpuset("2-4,7"), [2, 3, 4, 7])
        self.assertEqual(fw.parse_cpuset("5"), [5])


class WindowCalibrationTest(unittest.TestCase):
    def test_reject_rule(self):
        base = {2: 800.0, 3: 800.0}
        self.assertEqual(fw.calibration_offenders(base, {2: 839.0, 3: 761.0}, [2, 3]), [])  # 4.9 percent
        bad = fw.calibration_offenders(base, {2: 841.0, 3: 759.0}, [2, 3])  # 5.1 percent
        self.assertEqual([v for v, _ in bad], [2, 3])
        self.assertAlmostEqual(bad[0][1], 5.125, places=2)

    def test_missing_time_is_an_offender(self):
        self.assertEqual(fw.calibration_offenders({2: 800.0}, {}, [2]), [(2, None)])

    def test_spread(self):
        self.assertAlmostEqual(fw.spread_percent({0: 100.0, 1: 104.0, 2: 102.0}), 4.0 / 102.0 * 100)

    def test_topology_window_calibration(self):
        with tempfile.TemporaryDirectory() as tmp:
            docker = FakeDocker([("-mode loop", loop_reply())])
            topo = fw.Topology(docker, FakeHost(), work=tmp, pg_image=PG_IMAGE, out=lambda *_: None)
            layout = fw.assign_roles(GOOD_MS)
            offenders, now = topo.window_calibration(layout)
            self.assertEqual(offenders, [])
            self.assertEqual(sorted(now), [2, 3, 4, 5, 6, 7, 8, 9])  # the pool vCPUs, not the system vCPUs
            slow = dict(GOOD_MS)
            slow[4] = GOOD_MS[4] * 1.08
            topo.docker = FakeDocker([("-mode loop", loop_reply(slow))])
            offenders, _ = topo.window_calibration(layout)
            self.assertEqual([v for v, _ in offenders], [4])


class NoiseTest(unittest.TestCase):
    def test_a_failing_sampler_is_an_error_not_a_quiet_window(self):
        def broken():
            raise RuntimeError("top timed out")

        sampler = fw.NoiseSampler(broken).start()
        time.sleep(0.2)
        with self.assertRaises(fw.HarnessError) as ctx:
            sampler.stop()
        self.assertIn("top timed out", str(ctx.exception))
        self.assertIn("\nTry: ", str(ctx.exception))

    def test_too_few_samples_is_an_error(self):
        sampler = fw.NoiseSampler(lambda: (time.sleep(0.05), 1.0)[1]).start()
        time.sleep(0.2)
        with self.assertRaises(fw.HarnessError):
            sampler.stop(min_samples=1000)

    def test_a_working_sampler_reports_noise(self):
        sampler = fw.NoiseSampler(lambda: (time.sleep(0.01), 50.0)[1]).start()
        time.sleep(0.2)
        self.assertTrue(sampler.stop())

    def test_three_in_a_row_fail(self):
        self.assertTrue(fw.noise_violation([1, 11, 12, 13, 1]))
        self.assertTrue(fw.noise_violation([50, 50, 50]))

    def test_two_in_a_row_pass_and_a_gap_resets(self):
        self.assertFalse(fw.noise_violation([11, 12, 3, 11, 12]))
        self.assertFalse(fw.noise_violation([10.0, 10.0, 10.0, 10.0]))  # at the limit is not above it
        self.assertFalse(fw.noise_violation([]))

    def test_parse_top_excludes_the_vm_and_top(self):
        text = """Processes: 800 total
PID    COMMAND          %CPU
1      stale_first      99.0
Processes: 800 total
PID    COMMAND          %CPU
4001   com.apple.Virtu  780.0
123    Google Chrome H  25.5
456    top              6.0
789    WindowServer     8.3
900    harness          40.0
"""
        host, vm = fw.parse_top(text, skip_pids={900})
        self.assertAlmostEqual(host, 33.8)
        self.assertAlmostEqual(vm, 780.0)

    def test_sample_host_cpu_divides_by_host_cores(self):
        text = "PID COMMAND %CPU\n5 busy 200.0\n6 com.apple.Virtu 900.0\n"

        def host(*args, **kw):
            return Result(0, text)

        self.assertAlmostEqual(fw.sample_host_cpu(host, 10, skip_pids=()), 20.0)


class GateTest(unittest.TestCase):
    def make(self, values):
        state = {"t": 0.0, "i": 0}

        def sample():
            state["t"] += 1.0  # each sample takes one second
            value = values[min(state["i"], len(values) - 1)]
            state["i"] += 1
            return value

        return sample, (lambda: state["t"]), state

    def test_opens_after_ten_quiet_seconds(self):
        sample, clock, state = self.make([2.0])
        waited = fw.load_gate(sample, clock=clock, sleep=lambda s: None)
        self.assertEqual(state["i"], 11)  # the first quiet sample starts the 10 s
        self.assertEqual(waited, 11.0)

    def test_a_spike_restarts_the_quiet_time(self):
        sample, clock, state = self.make([1.0] * 6 + [30.0] + [1.0] * 20)
        fw.load_gate(sample, clock=clock, sleep=lambda s: None)
        self.assertEqual(state["i"], 7 + 11)

    def test_times_out_after_the_limit(self):
        sample, clock, _ = self.make([40.0])
        with self.assertRaises(fw.HarnessError) as ctx:
            fw.load_gate(sample, clock=clock, sleep=lambda s: None, timeout=900)
        self.assertIn("load gate did not open", str(ctx.exception))
        self.assertIn("\nTry: ", str(ctx.exception))
        self.assertGreaterEqual(clock(), 900)


class ImageTest(unittest.TestCase):
    def test_arm64_image_passes(self):
        docker = FakeDocker([("image inspect", "linux/arm64 sha256:" + "1" * 64)])
        self.assertEqual(fw.image_check(docker, "x", "app").status, "ok")

    def test_amd64_image_fails(self):
        docker = FakeDocker([("image inspect", "linux/amd64 sha256:" + "1" * 64)])
        check = fw.image_check(docker, "x", "app")
        self.assertEqual(check.status, "fail")
        self.assertIn("emulate", check.detail)
        self.assertIn("Try:", check.line())

    def test_missing_image_fails_and_never_pulls(self):
        docker = FakeDocker([("image inspect", Result(1, "", "No such image"))])
        check = fw.image_check(docker, "x", "app")
        self.assertEqual(check.status, "fail")
        self.assertFalse(docker.had("pull x"))  # the hint names the command, the harness does not run it

    def test_elf_machine(self):
        with tempfile.TemporaryDirectory() as tmp:
            arm, amd, text = Path(tmp, "arm"), Path(tmp, "amd"), Path(tmp, "text")
            arm.write_bytes(ELF_ARM64)
            amd.write_bytes(ELF_AMD64)
            text.write_text("#!/bin/sh\n" * 5)
            self.assertEqual(fw.binary_check(arm, "a").status, "ok")
            self.assertEqual(fw.binary_check(amd, "a").status, "fail")
            self.assertEqual(fw.binary_check(text, "a").status, "fail")
            self.assertEqual(fw.binary_check(Path(tmp, "none"), "a").status, "fail")


class PreflightTest(unittest.TestCase):
    rules = [("info --format", info_json()), ("image inspect", "linux/arm64 sha256:" + "1" * 64),
             ("memory.peak", "yes\n")]

    def run_preflight(self, host, relaxed=False, docker=None, app_image=None, app_binary=None):
        return fw.preflight(docker or FakeDocker(self.rules), host, PG_IMAGE, app_image, app_binary, relaxed, True)

    def status(self, checks, name):
        return next(c.status for c in checks if c.name == name)

    def test_a_good_host_passes(self):
        checks, record = self.run_preflight(FakeHost())
        self.assertFalse([c for c in checks if c.status == "fail"], [c.line() for c in checks])
        self.assertEqual(record["docker"]["ncpu"], 10)
        self.assertEqual(record["macos"], "26.4.1")

    def test_the_vm_manager_is_recorded(self):
        host = FakeHost()
        base = host.__call__
        host.__class__ = type("H", (FakeHost,), {"__call__": lambda self, *a, **k: Result(
            0, "/usr/libexec/x\n/System/Library/com.apple.Virtualization.VirtualMachine\n")
            if a[:1] == ("ps",) else base(*a, **k)})
        checks, record = self.run_preflight(host)
        self.assertEqual(record["vm_manager"], "Apple Virtualization")
        self.assertEqual(self.status(checks, "vm manager"), "ok")

    def test_an_unknown_vm_manager_is_a_warning(self):
        checks, record = self.run_preflight(FakeHost())
        self.assertEqual(record["vm_manager"], "unknown")
        self.assertEqual(self.status(checks, "vm manager"), "warn")

    def test_battery_low_power_thermal_and_caffeinate_fail(self):
        checks, _ = self.run_preflight(FakeHost(battery=True, caffeinate=False, low_power=1, speed=80))
        for name in ("power", "low power mode", "thermal state", "caffeinate"):
            self.assertEqual(self.status(checks, name), "fail", name)

    def test_relaxed_makes_host_state_failures_warnings(self):
        checks, record = self.run_preflight(FakeHost(battery=True, caffeinate=False), relaxed=True)
        self.assertEqual(self.status(checks, "power"), "warn")
        self.assertTrue(record["relaxed"])

    def test_no_memory_peak_is_a_warning_with_the_fallback(self):
        docker = FakeDocker([("info --format", info_json()), ("image inspect", "linux/arm64 sha256:" + "1" * 64),
                             ("memory.peak", "no\n")])
        checks, _ = self.run_preflight(FakeHost(), docker=docker)
        peak = next(c for c in checks if c.name == "memory.peak")
        self.assertEqual(peak.status, "warn")
        self.assertIn("100 ms sampler", peak.detail)

    def test_an_x86_image_fails_the_preflight(self):
        docker = FakeDocker([("info --format", info_json()), ("image inspect", "linux/amd64 sha256:" + "1" * 64),
                             ("memory.peak", "yes\n")])
        checks, _ = self.run_preflight(FakeHost(), docker=docker)
        self.assertEqual(self.status(checks, "image postgres"), "fail")

    def test_too_few_vcpus_and_an_x86_vm_fail(self):
        docker = FakeDocker([("info --format", info_json(ncpu=4, arch="x86_64")),
                             ("image inspect", "linux/arm64 sha256:" + "1" * 64), ("memory.peak", "yes\n")])
        checks, _ = self.run_preflight(FakeHost(), docker=docker)
        self.assertEqual(self.status(checks, "vcpus"), "fail")
        self.assertEqual(self.status(checks, "vm architecture"), "fail")

    def test_docker_that_does_not_answer(self):
        docker = FakeDocker([("info --format", Result(1, "", "Cannot connect to the Docker daemon"))])
        checks, _ = self.run_preflight(FakeHost(), docker=docker)
        self.assertEqual(checks[0].status, "fail")
        self.assertIn("Cannot connect", checks[0].detail)

    def test_app_binary_is_checked(self):
        with tempfile.TemporaryDirectory() as tmp:
            binary = Path(tmp, "api")
            binary.write_bytes(ELF_AMD64)
            checks, _ = self.run_preflight(FakeHost(), app_image="app:1", app_binary=binary)
            self.assertEqual(self.status(checks, "binary app"), "fail")


class RefusalTest(unittest.TestCase):
    def topo(self, tmp, docker):
        return fw.Topology(docker, FakeHost(), work=tmp, pg_image=PG_IMAGE, out=lambda *_: None)

    def test_up_refuses_when_another_container_runs(self):
        with tempfile.TemporaryDirectory() as tmp:
            docker = FakeDocker([("ps -a", ""), ("ps --format", "spinup-orch-pg\nweb\n")])
            with self.assertRaises(fw.HarnessError) as ctx:
                self.topo(tmp, docker).up(1)
            text = str(ctx.exception)
            self.assertIn("spinup-orch-pg", text)
            self.assertIn("web", text)
            self.assertIn("test database of the owner", text)
            self.assertIn("--allow-container", text)
            self.assertIn("headline run never uses it", text)
            self.assertIn("\nTry: ", text)
            # nothing was started or created
            self.assertFalse(docker.had("network create"))
            self.assertFalse(docker.had("run "))

    def test_the_owner_note_appears_only_for_that_container(self):
        with tempfile.TemporaryDirectory() as tmp:
            docker = FakeDocker([("ps -a", ""), ("ps --format", "web\n")])
            with self.assertRaises(fw.HarnessError) as ctx:
                self.topo(tmp, docker).refuse_if_busy()
            self.assertNotIn("owner", str(ctx.exception))

    def test_allow_container_lets_a_named_container_stay(self):
        with tempfile.TemporaryDirectory() as tmp:
            docker = FakeDocker([("ps -a", ""), ("ps --format", "spinup-orch-pg\n")])
            self.topo(tmp, docker).refuse_if_busy(allow=["spinup-orch-pg"])
            with self.assertRaises(fw.HarnessError):
                self.topo(tmp, docker).refuse_if_busy(allow=["other"])

    def test_up_refuses_when_the_topology_exists(self):
        with tempfile.TemporaryDirectory() as tmp:
            docker = FakeDocker([("ps -a", "fwbench-pg\nfwbench-net-helper\n"), ("ps --format", "fwbench-pg\n")])
            with self.assertRaises(fw.HarnessError) as ctx:
                self.topo(tmp, docker).refuse_if_busy()
            self.assertIn("already up", str(ctx.exception))
            self.assertIn("topology.py down", str(ctx.exception))

    def test_down_removes_only_fwbench_names(self):
        with tempfile.TemporaryDirectory() as tmp:
            docker = FakeDocker([("ps -a", "fwbench-pg\nspinup-orch-pg\nfwbench-app\n"),
                                 ("network ls", "bridge\nfwbench-net\nfwbench-net-2\nspinup-bench\n")])
            self.topo(tmp, docker).down()
            self.assertEqual(docker.lines("rm -f"), ["rm -f fwbench-pg fwbench-app"])
            self.assertEqual(docker.lines("network rm"), ["network rm fwbench-net"])

    def test_down_with_nothing_to_remove(self):
        with tempfile.TemporaryDirectory() as tmp:
            docker = FakeDocker([("ps -a", "other\n"), ("network ls", "bridge\n")])
            self.topo(tmp, docker).down()
            self.assertFalse(docker.had("rm -f"))
            self.assertFalse(docker.had("network rm"))


class UpTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.work = Path(self.tmp.name)
        write_arm_tools(self.work / "bin")
        self.messages = []
        self.docker = FakeDocker([
            ("ps -a", ""), ("ps --format", ""), ("info --format {{json .}}", info_json()),
            ("info --format {{.NCPU}}", "10\n"), ("image inspect", "linux/arm64 sha256:" + "1" * 64),
            ("memory.peak", "yes\n"), ("-mode loop", loop_reply()), ("pg_isready", Result(0, "accepting")),
            ("{{.State.Running}}", "true\n"),
        ])
        self.topo = fw.Topology(self.docker, FakeHost(), work=self.work, pg_image=PG_IMAGE, sleep=lambda s: None,
                                out=self.messages.append)

    def tearDown(self):
        self.tmp.cleanup()

    def test_t1_starts_every_role_on_its_vcpus(self):
        session = self.topo.up(1, repeat=1)
        self.assertEqual(session["app_cpus"], [3])  # T1 alternates between the two app vCPUs
        pg = self.docker.lines("--name fwbench-pg")[0]
        self.assertIn("--cpuset-cpus=4-6", pg)
        self.assertIn("--memory=2g", pg)
        self.assertIn("--network fwbench-net", pg)
        self.assertIn("--pull=never", pg)
        for setting in ("shared_preload_libraries=pg_stat_statements", "pg_stat_statements.track=all",
                        "pg_stat_statements.track_utility=on"):
            self.assertIn("-c " + setting, pg)
        self.assertIn(PG_IMAGE, pg)
        mon = self.docker.lines("--name fwbench-monitor")[0]
        self.assertIn("--cpuset-cpus=0-1", mon)
        self.assertIn("--cgroupns=host", mon)
        self.assertIn("/sys/fs/cgroup:/hcg:ro", mon)
        self.assertIn("--network none", mon)
        self.assertIn("--cpuset-cpus=7-9", self.docker.lines("--name fwbench-lg")[0])
        self.assertIn("--cpuset-cpus=0-1", self.docker.lines("--name fwbench-probe")[0])
        self.assertTrue(self.docker.had("network create fwbench-net"))
        self.assertTrue(self.docker.had("drop_caches"))

    def test_no_container_publishes_a_port(self):
        self.topo.up(2, app_image="app:1", app_env=["GOMAXPROCS=2"], app_cmd=["/api"])
        for call in self.docker.calls:
            self.assertNotIn("-p", call)
            self.assertNotIn("--publish", call)
            self.assertNotIn("-P", call)
            self.assertFalse(any(a.startswith("--publish") for a in call))

    def test_t2_app_uses_both_vcpus_and_the_limits_of_the_adr(self):
        session = self.topo.up(2, app_image="app:1", app_env=["GOMAXPROCS=2"], app_cmd=["/api", "serve"])
        self.assertEqual(session["app_cpus"], [2, 3])
        app = self.docker.lines("--name fwbench-app")[0]
        for flag in ("--cpuset-cpus=2-3", "--memory=2g", "--memory-swap=2g", "--network fwbench-net", "-e GOMAXPROCS=2"):
            self.assertIn(flag, app)
        self.assertTrue(app.endswith("app:1 /api serve"))
        settings = json.loads((self.work / "session.json").read_text())["pg_settings"]
        self.assertEqual(settings["pg_stat_statements.track"], "all")
        self.assertNotIn("max_connections", settings)  # ADR 0042, section 8.3: the image default

    def test_an_x86_app_image_stops_the_start_before_any_container(self):
        self.docker.rules.insert(0, ("image inspect app:1", "linux/amd64 sha256:" + "1" * 64))
        with self.assertRaises(fw.HarnessError) as ctx:
            self.topo.up(1, app_image="app:1")
        self.assertIn("linux/arm64", str(ctx.exception))
        self.assertFalse(self.docker.had("network create"))
        self.assertFalse(self.docker.had("--name fwbench-pg"))

    def test_a_failed_start_removes_what_it_created(self):
        self.docker.rules.insert(0, ("pg_isready", Result(1, "", "no")))
        self.docker.rules.insert(0, ("ps -a", "fwbench-pg\n"))
        # "ps -a" now lists a container, so the refusal fires first. Reset it for the start itself.
        calls = {"n": 0}

        def ps_a(args):
            calls["n"] += 1
            return "" if calls["n"] == 1 else "fwbench-pg\n"

        self.docker.rules[0] = ("ps -a", ps_a)
        with self.assertRaises(fw.HarnessError):
            self.topo.up(1)
        self.assertTrue(self.docker.had("rm -f fwbench-pg"))

    def test_a_calibration_failure_stops_the_session(self):
        bad = dict(GOOD_MS)
        for v in (3, 4, 5, 6):
            bad[v] = 1000.0 + v
        self.docker.rules.insert(0, ("-mode loop", loop_reply(bad)))
        with self.assertRaises(fw.HarnessError) as ctx:
            self.topo.up(1)
        self.assertIn("8 vCPUs", str(ctx.exception))
        self.assertFalse(self.docker.had("network create"))

    def test_a_stopped_app_container_fails_the_start(self):
        self.docker.rules.insert(0, ("{{.State.Running}}", "false\n"))
        with self.assertRaises(fw.HarnessError) as ctx:
            self.topo.up(1, app_image="app:1")
        self.assertIn("does not run", str(ctx.exception))
        self.assertIn("\nTry: ", str(ctx.exception))
        self.assertTrue(self.docker.had("network ls"))  # down ran

    def test_an_interrupt_removes_the_containers(self):
        def interrupt(args):
            raise KeyboardInterrupt

        self.docker.rules.insert(0, ("--name fwbench-lg", interrupt))
        with self.assertRaises(KeyboardInterrupt):
            self.topo.up(1)
        self.assertTrue(self.docker.had("network ls"))

    def test_up_calibrates_in_each_session_and_ignores_an_old_layout(self):
        (self.work / "layout.json").write_text(json.dumps({"vcpus": 8, "layout": fw.assign_roles(GOOD_MS).to_json()}))
        self.topo.up(1)
        self.assertTrue(self.docker.had("-mode loop"))

    def test_reuse_layout_stops_when_the_vcpu_count_changed(self):
        (self.work / "layout.json").write_text(json.dumps({"vcpus": 8, "layout": fw.assign_roles(GOOD_MS).to_json()}))
        with self.assertRaises(fw.HarnessError) as ctx:
            self.topo.up(1, reuse_layout=True)
        self.assertIn("8 vCPUs", str(ctx.exception))
        self.assertIn("\nTry: ", str(ctx.exception))
        self.assertFalse(self.docker.had("-mode loop"))

    def test_reuse_layout_loads_a_layout_of_the_same_size(self):
        (self.work / "layout.json").write_text(json.dumps({"vcpus": 10, "layout": fw.assign_roles(GOOD_MS).to_json()}))
        self.topo.up(1, reuse_layout=True)
        self.assertFalse(self.docker.had("-mode loop"))

    def test_calib_refuses_when_another_container_runs(self):
        self.docker.rules.insert(0, ("ps --format", "spinup-orch-pg\n"))
        with self.assertRaises(fw.HarnessError) as ctx:
            self.topo.session_calibration()
        self.assertIn("spinup-orch-pg", str(ctx.exception))
        self.assertFalse(self.docker.had("-mode loop"))

    def test_session_calibration_writes_the_layout_file(self):
        self.topo.up(1)
        data = json.loads((self.work / "layout.json").read_text())
        self.assertEqual(data["layout"]["app"], [2, 3])


def burn_samples(burn_id, app_id_used_usec, busy_extra=0, t0=1_000_000_000, n=6):
    """Monitor samples around a burn of 4 threads on vCPUs 2 and 3, one sample each second."""
    samples = []
    for i in range(n):
        ticks = i * 100  # each vCPU is busy 100 ticks each second
        stat = {str(c): {"user": ticks, "nice": 0, "system": 0, "irq": 0, "softirq": 0, "idle": 0}
                for c in (2, 3)}
        stat["2"]["softirq"] = i * busy_extra
        samples.append({"t_ns": t0 + i * 1_000_000_000, "stat": stat,
                        "cg": {burn_id: {"cpu": {"usage_usec": i * app_id_used_usec}, "cpuset": "2-3"}}})
    return samples


class VerifyTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.work = Path(self.tmp.name)
        write_arm_tools(self.work / "bin")
        layout = fw.assign_roles(GOOD_MS)
        (self.work / "layout.json").write_text(json.dumps({"vcpus": 10, "runs": 5, "layout": layout.to_json()}))
        (self.work / "session.json").write_text(json.dumps({"cores": 2, "app_cpus": [2, 3]}))
        self.lines = []

    def tearDown(self):
        self.tmp.cleanup()

    def topo(self, burn=None, samples=None, ms=GOOD_MS, running="fwbench-pg\nfwbench-monitor\n"):
        burn_id = "b" * 64
        burn = burn or {"mode": "burn", "nproc": 2, "cpuset": "2-3", "threads": 4, "start_ns": 1_000_000_000,
                        "end_ns": 6_000_000_000, "wall_us": 5_000_000, "cpu_usec": 10_000_000, "cores_used": 2.0}
        samples = samples if samples is not None else burn_samples(burn_id, 2_000_000)
        docker = FakeDocker([
            ("ps --format", running), ("logs fwbench-burn", json.dumps(burn)),
            ("--name fwbench-burn", burn_id + "\n"),
            ("inspect --format {{.Id}} fwbench-burn", burn_id + "\n"),
            ("logs --tail", "\n".join(json.dumps(s) for s in samples)),
            ("-mode loop", loop_reply(ms)),
        ])
        return fw.Topology(docker, FakeHost(), work=self.work, pg_image=PG_IMAGE, sleep=lambda s: None,
                           out=self.lines.append), docker

    def test_a_good_machine_passes_every_check(self):
        topo, docker = self.topo()
        ok, lines = topo.verify()
        self.assertTrue(ok, lines)
        text = "\n".join(lines)
        for part in ("nproc 2", "cpuset.cpus.effective 2-3", "4 thread burn used 2.00 cores of 2",
                     "non-app share", "calibration of the pool vCPUs: spread"):
            self.assertIn(part, text)
        self.assertTrue(docker.had("--entrypoint /fwbin/calib"))
        burn = docker.lines("--name fwbench-burn")[0]
        self.assertIn("--cpuset-cpus=2-3", burn)
        self.assertIn("-threads 4", burn)
        self.assertTrue(docker.had("rm -f fwbench-burn"))  # the burn container does not stay
        self.assertFalse(docker.had("exec fwbench-app"))  # no docker exec into the app

    def test_a_missing_app_container_fails_when_the_session_has_an_app_image(self):
        (self.work / "session.json").write_text(json.dumps({"cores": 2, "app_cpus": [2, 3], "app_image": "app:1"}))
        ok, lines = self.topo()[0].verify()
        self.assertFalse(ok)
        self.assertTrue(any(l.startswith("[fail]") and "app container" in l for l in lines), lines)

    def test_no_app_image_gives_a_warning_line(self):
        ok, lines = self.topo()[0].verify()
        self.assertTrue(ok)
        self.assertTrue(any(l.startswith("[warn]") and "no app container" in l for l in lines), lines)

    def test_allowed_containers_fail_a_headline_run(self):
        (self.work / "session.json").write_text(json.dumps({"cores": 2, "app_cpus": [2, 3],
                                                            "allowed_containers": ["web"]}))
        ok, lines = self.topo()[0].verify()
        self.assertFalse(ok)
        self.assertTrue(any(l.startswith("[fail]") and "web" in l for l in lines), lines)
        (self.work / "session.json").write_text(json.dumps({"cores": 2, "app_cpus": [2, 3],
                                                            "allowed_containers": ["web"], "relaxed": True}))
        self.assertTrue(self.topo()[0].verify()[0])

    def test_the_burn_container_is_removed_when_the_burn_fails(self):
        topo, docker = self.topo()
        docker.rules.insert(0, ("logs fwbench-burn", Result(0, "not json")))
        with self.assertRaises(ValueError):
            topo.verify()
        self.assertTrue(docker.had("rm -f fwbench-burn"))

    def test_a_burn_that_uses_too_much_or_too_little_fails(self):
        for used in (1.5, 2.4):
            burn = {"mode": "burn", "nproc": 2, "cpuset": "2-3", "threads": 4, "start_ns": 1_000_000_000,
                    "end_ns": 6_000_000_000, "wall_us": 5_000_000, "cpu_usec": 1, "cores_used": used}
            ok, lines = self.topo(burn=burn)[0].verify()
            self.assertFalse(ok)
            self.assertTrue(any(l.startswith("[fail]") and "burn used" in l for l in lines))

    def test_a_wrong_cpuset_fails(self):
        burn = {"mode": "burn", "nproc": 10, "cpuset": "0-9", "threads": 4, "start_ns": 1_000_000_000,
                "end_ns": 6_000_000_000, "wall_us": 5_000_000, "cpu_usec": 1, "cores_used": 4.0}
        ok, lines = self.topo(burn=burn)[0].verify()
        self.assertFalse(ok)
        self.assertEqual(len([l for l in lines if l.startswith("[fail]")]), 3)  # nproc, cpuset, burn

    def test_a_high_non_app_share_fails(self):
        # The app uses 2 cores = 200 ticks each second. Add 20 softirq ticks each second: 9 percent.
        topo, _ = self.topo(samples=burn_samples("b" * 64, 2_000_000, busy_extra=20))
        ok, lines = topo.verify()
        self.assertFalse(ok)
        self.assertTrue(any("non-app share" in l and l.startswith("[fail]") for l in lines), lines)

    def test_a_drifting_vcpu_fails_the_calibration_check(self):
        slow = dict(GOOD_MS)
        slow[5] = GOOD_MS[5] * 1.09
        ok, lines = self.topo(ms=slow)[0].verify()
        self.assertFalse(ok)
        self.assertTrue(any("calibration" in l and l.startswith("[fail]") for l in lines), lines)

    def test_verify_needs_a_running_topology(self):
        topo, _ = self.topo(running="")
        with self.assertRaises(fw.HarnessError) as ctx:
            topo.verify()
        self.assertIn("Try:", str(ctx.exception))


class MonitorMathTest(unittest.TestCase):
    def sample(self, t, user, usage):
        return {"t_ns": t, "stat": {"2": {"user": user, "system": 0, "irq": 0, "softirq": 0, "nice": 0}},
                "cg": {"app": {"cpu": {"usage_usec": usage}}}}

    def test_non_app_share(self):
        s0, s1 = self.sample(0, 0, 0), self.sample(10**9, 100, 950_000)  # 100 ticks busy, app used 95 ticks
        self.assertAlmostEqual(fw.non_app_share(s0, s1, [2], "app"), 0.05)

    def test_no_busy_time_gives_zero(self):
        s0 = self.sample(0, 5, 0)
        self.assertEqual(fw.non_app_share(s0, s0, [2], "app"), 0.0)

    def test_cgroup_cores_and_window_selection(self):
        s0, s1 = self.sample(0, 0, 0), self.sample(10**9, 100, 1_500_000)
        self.assertAlmostEqual(fw.cgroup_cores(s0, s1, "app"), 1.5)
        samples = [self.sample(t, 0, 0) for t in (1, 5, 9, 12)]
        self.assertEqual([s["t_ns"] for s in fw.inner_samples(samples, 4, 10)], [5, 9])

    def test_parse_samples_skips_noise(self):
        text = 'log line\n{"t_ns": 1}\n{broken\n{"t_ns": 2}\n'
        self.assertEqual([s["t_ns"] for s in fw.parse_samples(text)], [1, 2])


class RunnerTest(unittest.TestCase):
    def test_docker_command_comes_from_the_environment(self):
        import os

        old = os.environ.get("FWBENCH_DOCKER")
        os.environ["FWBENCH_DOCKER"] = "/usr/bin/env fake-docker"
        try:
            self.assertEqual(fw.Docker().argv, ["/usr/bin/env", "fake-docker"])
        finally:
            if old is None:
                del os.environ["FWBENCH_DOCKER"]
            else:
                os.environ["FWBENCH_DOCKER"] = old

    def test_a_missing_program_says_what_why_and_try(self):
        with self.assertRaises(fw.HarnessError) as ctx:
            fw.Cmd(["/nonexistent/fwbench-docker"])("info")
        text = str(ctx.exception)
        self.assertIn("cannot start", text)
        self.assertIn("\nTry: ", text)

    def test_a_failed_command_has_a_try_line(self):
        with self.assertRaises(fw.HarnessError) as ctx:
            fw.Cmd(["/bin/sh", "-c", "echo oops >&2; exit 3"])()
        self.assertIn("exit 3", str(ctx.exception))
        self.assertIn("oops", str(ctx.exception))
        self.assertIn("\nTry: ", str(ctx.exception))

    def test_postgres_image_comes_from_the_stack_versions(self):
        image = fw.postgres_image()
        self.assertRegex(image, r"^postgres:[\w.\-]+@sha256:[0-9a-f]{64}$")


class ParserTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.top = load("topology")

    def parse(self, *argv):
        return self.top.parse_args(self.top.build_parser(), list(argv))

    def test_the_documented_up_command_with_options_before_the_dashes(self):
        args = self.parse("up", "t2", "--app-image", "myapp:bench", "--app-binary", "build/api",
                          "--app-env", "GOMAXPROCS=2", "--", "/api")
        self.assertEqual(args.topology, "t2")
        self.assertEqual(args.app_cmd, ["/api"])
        self.assertEqual(args.app_env, ["GOMAXPROCS=2"])

    def test_the_app_command_keeps_its_own_options(self):
        args = self.parse("up", "t2", "--app-image", "x", "--", "/api", "serve", "--port", "8080")
        self.assertEqual(args.app_cmd, ["/api", "serve", "--port", "8080"])

    def test_up_without_a_command_and_the_lg_command(self):
        self.assertEqual(self.parse("up", "t1").app_cmd, [])
        self.assertEqual(self.parse("lg", "--", "-url", "http://app").args, ["--", "-url", "http://app"])
        self.assertTrue(self.parse("up", "t1", "--reuse-layout").reuse_layout)


    def run_lg(self, reply):
        import contextlib
        import io
        docker = FakeDocker([("exec", reply)])
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            code = self.top.run(self.parse("lg", "--", "-url", "http://app"), docker=docker, host=FakeHost())
        return code, out.getvalue(), err.getvalue(), docker

    def test_lg_keeps_the_json_of_a_failed_run_and_its_exit_code(self):
        code, out, err, docker = self.run_lg(Result(1, '{"errors": 3}\n', "loadgen: 3 errors"))
        self.assertEqual(code, 1)
        self.assertEqual(out, '{"errors": 3}\n')
        self.assertIn("Try:", err)
        self.assertTrue(docker.had("fwbench-lg"))

    def test_lg_passes_on_a_good_run(self):
        code, out, _, _ = self.run_lg(Result(0, '{"errors": 0}\n', ""))
        self.assertEqual((code, out), (0, '{"errors": 0}\n'))

    def test_lg_without_a_result_is_an_error_with_a_try_line(self):
        with self.assertRaises(self.top.fw.HarnessError) as ctx:
            self.run_lg(Result(125, "", "Error: no such container"))
        self.assertIn("\nTry: ", str(ctx.exception))



class RunnerAdditionsTest(unittest.TestCase):
    """The additions for the runner of issue #86 (design section 1.2, items 1 to 8)."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.work = Path(self.tmp.name)
        write_arm_tools(self.work / "bin")
        self.layout = fw.assign_roles(GOOD_MS)
        (self.work / "layout.json").write_text(json.dumps({"vcpus": 10, "runs": 5, "layout": self.layout.to_json()}))

    def tearDown(self):
        self.tmp.cleanup()

    def topo(self, rules=()):
        docker = FakeDocker(list(rules) + [("pg_isready", Result(0, "accepting")), ("{{.State.Running}}", "true\n")])
        return fw.Topology(docker, FakeHost(), work=self.work, pg_image=PG_IMAGE, sleep=lambda s: None,
                           out=lambda *a: None), docker

    def test_stack_image_reads_any_key(self):
        path = self.work / "stackversions.yaml"
        path.write_text('images:\n  python:            { image: python, tag: "3.15.2-slim-trixie", digest: "sha256:'
                        + "c" * 64 + '" }   # note\n  postgres:          { image: postgres, tag: "18.6-trixie",  '
                        'digest: "sha256:' + "d" * 64 + '" }\n')
        self.assertEqual(fw.stack_image("python", path), "python:3.15.2-slim-trixie@sha256:" + "c" * 64)
        self.assertEqual(fw.postgres_image(path), "postgres:18.6-trixie@sha256:" + "d" * 64)
        with self.assertRaises(fw.HarnessError) as ctx:
            fw.stack_image("py.hon", path)  # the key is a literal, not a pattern
        self.assertIn("Try:", str(ctx.exception))

    def test_only_the_load_generator_mounts_the_data_directory(self):
        topo, docker = self.topo()
        topo.start_base(self.layout)
        self.assertEqual(topo.datadir, self.work / "data")
        self.assertTrue(topo.datadir.is_dir())
        mount = f"{self.work / 'data'}:/fwdata:ro"
        self.assertIn(mount, docker.lines("--name fwbench-lg")[0])
        for name in ("fwbench-pg", "fwbench-monitor", "fwbench-probe"):
            self.assertNotIn("/fwdata", docker.lines("--name " + name)[0])
        self.assertTrue(docker.had("network create fwbench-net"))

    def test_start_base_removes_everything_on_a_failure(self):
        def boom(args):
            raise fw.HarnessError("docker run failed", "boom", "try again")

        topo, docker = self.topo([("ps -a", "fwbench-pg\n"), ("--name fwbench-monitor", boom)])
        with self.assertRaises(fw.HarnessError):
            topo.start_base(self.layout)
        self.assertTrue(docker.had("rm -f fwbench-pg"))

    def test_start_app_sets_the_memory_limit_and_returns_the_id(self):
        topo, docker = self.topo([("--name fwbench-app", "f" * 64 + "\n")])
        cid = topo.start_app([2, 3], "app:1", {"GOMAXPROCS": "2"}, ["serve"], memory="4g")
        self.assertEqual(cid, "f" * 64)
        line = docker.lines("--name fwbench-app")[0]
        for part in ("--cpuset-cpus=2-3", "--memory=4g", "--memory-swap=4g", "-e GOMAXPROCS=2", "--pull=never",
                     "app:1 serve"):
            self.assertIn(part, line)
        topo.start_app([2], "app:1", ["A=1"], [])
        self.assertIn("--memory=2g --memory-swap=2g", docker.lines("--name fwbench-app")[1])

    def test_stop_app_returns_the_log_tail_and_removes_the_container(self):
        topo, docker = self.topo([("logs --tail 50 fwbench-app", "one\ntwo\n")])
        self.assertEqual(topo.stop_app(), ["one", "two"])
        self.assertTrue(docker.had("rm -f fwbench-app"))

    def test_burn_check_gives_the_facts_as_data(self):
        burn_id = "b" * 64
        burn = {"mode": "burn", "nproc": 2, "cpuset": "2-3", "threads": 4, "start_ns": 1_000_000_000,
                "end_ns": 6_000_000_000, "cores_used": 2.0}
        samples = burn_samples(burn_id, 2_000_000)
        topo, docker = self.topo([("logs fwbench-burn", json.dumps(burn)), ("--name fwbench-burn", burn_id + "\n"),
                                  ("logs --tail", "\n".join(json.dumps(s) for s in samples))])
        facts = topo.burn_check([2, 3], 2)
        self.assertEqual(set(facts), {"nproc", "cpuset", "cores_used", "non_app_share", "irq_ticks", "busy_ticks",
                                      "inner"})
        self.assertEqual((facts["nproc"], facts["cpuset"], facts["cores_used"]), (2, "2-3", 2.0))
        self.assertGreaterEqual(facts["inner"], 2)
        self.assertLess(facts["non_app_share"], fw.NON_APP_LIMIT)
        self.assertIn("-d 2s", docker.lines("--name fwbench-burn")[0])
        self.assertTrue(docker.lines("rm -f fwbench-burn"))

    def test_session_calibration_passes_the_tolerance(self):
        ms = dict(GOOD_MS)
        ms[9] = 900.0
        ms[3] = 870.0  # 7.6 percent above the median: fails at 5 percent, passes at 25 percent
        ms[4] = 870.0
        ms[5] = 870.0
        topo, _ = self.topo([("info --format {{.NCPU}}", "10\n"), ("-mode loop", loop_reply(ms))])
        with self.assertRaises(fw.HarnessError):
            topo.session_calibration(busy_check=False)
        layout = topo.session_calibration(busy_check=False, tolerance=0.25)
        self.assertEqual(layout.excluded, [])

    def test_build_tools_with_jobs(self):
        host = FakeHost()
        topo = fw.Topology(FakeDocker(), host, work=self.work, pg_image=PG_IMAGE, sleep=lambda s: None,
                           out=lambda *a: None)
        seen = []
        real = host.__call__

        def spy(*args, **kw):
            seen.append(kw.get("env"))
            return real(*args, **kw)

        topo.host = spy
        topo.build_tools(force=True, jobs=2)
        self.assertEqual(len(seen), 3)
        self.assertTrue(all("-p=2" in env["GOFLAGS"] and "-mod=readonly" in env["GOFLAGS"] for env in seen))
        seen.clear()
        topo.build_tools(force=True)
        self.assertTrue(all("-p=" not in env["GOFLAGS"] for env in seen))

    def test_run_loadgen_keeps_the_json_of_a_failed_run(self):
        topo, docker = self.topo([("exec fwbench-lg", Result(1, '{"errors": 3}\n', "loadgen: 3 errors"))])
        self.assertEqual(topo.run_loadgen(["-url", "http://fwbench-app:8080/healthz"], timeout=30), (1, {"errors": 3}))
        self.assertTrue(docker.had("exec fwbench-lg /fwbin/loadgen -url http://fwbench-app:8080/healthz"))

    def test_run_loadgen_without_json_is_an_error(self):
        topo, _ = self.topo([("exec fwbench-lg", Result(1, "", "panic"))])
        with self.assertRaises(fw.HarnessError) as ctx:
            topo.run_loadgen(["-url", "http://x"])
        self.assertIn("Try:", str(ctx.exception))
        topo, _ = self.topo([("exec fwbench-lg", Result(0, "not json", ""))])
        with self.assertRaises(fw.HarnessError):
            topo.run_loadgen(["-url", "http://x"])

    def test_restart_lg_recreates_the_container(self):
        topo, docker = self.topo()
        topo.restart_lg(self.layout)
        self.assertTrue(docker.had("rm -f fwbench-lg"))
        self.assertIn(":/fwdata:ro", docker.lines("--name fwbench-lg")[0])


if __name__ == "__main__":
    unittest.main()
