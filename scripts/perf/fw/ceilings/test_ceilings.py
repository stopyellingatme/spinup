"""Tests for the ceiling measure. They use fakes: no Docker, no network, no clock."""

import contextlib
import fcntl
import io
import json
import os
import re
import signal
import tempfile
import unittest
from pathlib import Path

from fw.harness import fwlib as fw
from fw.runner import fakes

from . import ceilings as ce

HERE = Path(__file__).resolve().parent

PGBENCH_OUT = """1795000000000000000
pgbench (18.6)
transaction type: /tmp/ceil_w2.sql
scaling factor: 1
query mode: prepared
number of clients: 40
number of threads: 2
maximum number of tries: 1
duration: 20 s
number of transactions actually processed: 400000
number of failed transactions: 0 (0.000%)
latency average = 2.000 ms
initial connection time = 30.000 ms
tps = 20000.123456 (without initial connection time)
1795000020100000000
"""


def window(rate=1000.0, **over):
    """A result of the load generator, with the keys that the ceiling program reads."""
    res = {"rps": rate, "requests": int(rate * 5), "errors": 0, "duration_s": 5.0, "warmup_s": 1.0,
           "gomaxprocs": 3, "mode": "closed", "bytes_received": int(rate * 5) * 16, "overload": False,
           "window_failed": False, "window_failure": "", "overload_reason": "", "start_ns": 10**18,
           "end_ns": 10**18 + 5 * 10**9, "latency_ms": {"p50": 1, "p99": 2, "max": 3},
           "dispatch_lag_ms": {"p50": 0.01, "p99": 0.2, "max": 0.5}, "target_rate": 0, "achieved_rate": 0,
           "connections": {"dials": 64, "redials": 0, "server_closed": 0, "peak_open": 64},
           "framing": {"content_length": 1, "chunked": 0, "other": 0}, "status": {"200": 1}}
    res.update(over)
    return res


class RuleTest(unittest.TestCase):
    def test_median(self):
        self.assertEqual(ce.median([3, 1, 2]), 2)
        self.assertEqual(ce.median([10, 20]), 15)
        self.assertEqual(ce.median([7]), 7)
        with self.assertRaises(fw.HarnessError) as ctx:
            ce.median([])
        self.assertIn("Try:", str(ctx.exception))

    def test_open_loop_rates(self):
        self.assertEqual(ce.open_loop_rates(1000), [100, 200, 300, 400, 500, 600, 700, 800, 900, 1000])
        self.assertEqual(ce.open_loop_rates(45000.4)[0], 4500)
        small = ce.open_loop_rates(7)
        self.assertEqual(small, sorted(set(small)))
        self.assertGreaterEqual(small[0], 1)
        self.assertEqual(ce.open_loop_rates(0), [])

    def test_step_rule(self):
        good = window(mode="open", target_rate=1000, achieved_rate=999)
        self.assertEqual(ce.step_passes(good), (True, ""))
        # the lag limit is 1 ms: 0.999 passes and 1.0 fails
        self.assertTrue(ce.step_passes(window(target_rate=10, achieved_rate=10, dispatch_lag_ms={"p99": 0.999}))[0])
        ok, reason = ce.step_passes(window(target_rate=10, achieved_rate=10, dispatch_lag_ms={"p99": 1.0}))
        self.assertFalse(ok)
        self.assertIn("dispatch lag", reason)
        for over, text in [({"errors": 3}, "errors"), ({"overload": True, "overload_reason": "backlog"}, "overload"),
                           ({"window_failed": True, "window_failure": "dials"}, "connection check"),
                           ({"achieved_rate": 900}, "achieved"), ({"dispatch_lag_ms": {}}, "no dispatch lag")]:
            ok, reason = ce.step_passes(window(**{"target_rate": 1000, "achieved_rate": 1000, **over}))
            self.assertFalse(ok, over)
            self.assertIn(text, reason)

    def test_highest_open_rate_stops_at_the_first_failure(self):
        steps = [{"rate": 100, "ok": True}, {"rate": 200, "ok": True}, {"rate": 300, "ok": False},
                 {"rate": 400, "ok": True}]
        self.assertEqual(ce.highest_open_rate(steps), 200)
        loose = [{"rate": 100, "ok": False, "ok_loose": True}, {"rate": 200, "ok": False, "ok_loose": True},
                 {"rate": 300, "ok": False, "ok_loose": False}]
        self.assertEqual(ce.highest_open_rate(loose, "ok_loose"), 200)
        self.assertIsNone(ce.highest_open_rate(loose))
        self.assertIsNone(ce.highest_open_rate([{"rate": 100, "ok": False}]))
        self.assertIsNone(ce.highest_open_rate([]))
        self.assertEqual(ce.highest_open_rate([{"rate": 5, "ok": True}]), 5)

    def test_lower_peer(self):
        self.assertEqual(ce.lower_peer([60000.0, 45000.0]), 45000.0)
        self.assertEqual(ce.lower_peer([None, 45000.0]), 45000.0)
        self.assertIsNone(ce.lower_peer([None, None]))
        self.assertIsNone(ce.lower_peer([]))
        self.assertEqual(ce.w2_ceiling(30000.0, 20000.0), 20000.0)
        self.assertEqual(ce.w2_ceiling(10000.0, 20000.0), 10000.0)
        self.assertEqual(ce.w2_ceiling(10000.0, None), 10000.0)

    def test_ceiling_for(self):
        data = {"W2": {"1": 100.0, "2": 180.0}, "W1": {"1": 500.0}}
        self.assertEqual(ce.ceiling_for(data, "W2", 2), 180.0)
        self.assertEqual(ce.ceiling_for(data, "W1", 1), 500.0)
        self.assertIsNone(ce.ceiling_for(data, "W1", 2))
        self.assertIsNone(ce.ceiling_for(data, "W3", 1))
        self.assertIsNone(ce.ceiling_for(None, "W2", 1))
        self.assertIsNone(ce.ceiling_for({}, "W2", 1))

    def test_bodies(self):
        w1, w2 = ce.make_body(16, w1=True), ce.make_body(ce.W2_BYTES)
        self.assertLessEqual(len(w1), ce.W1_MAX_BYTES)
        self.assertEqual(len(w2), 16400)
        json.loads(w1)
        json.loads(w2)
        self.assertTrue(ce.make_body(3))  # a size that is too small gives the smallest valid body

    def test_go_and_python_bodies_agree(self):
        """The Go peer and the Nginx files have the same sizes. The constants must match the Go source."""
        source = (HERE / "static" / "main.go").read_text()
        self.assertIn(f"DefaultW2Bytes = {ce.W2_BYTES}", source)
        self.assertIn("W1Bytes = 16", source)

    def test_parse_pgbench(self):
        r = ce.parse_pgbench(PGBENCH_OUT)
        self.assertAlmostEqual(r["tps"], 20000.123456)
        self.assertEqual((r["transactions"], r["failed"]), (400000, 0))
        self.assertEqual(r["end_ns"] - r["start_ns"], 20_100_000_000)
        self.assertAlmostEqual(r["latency_ms"], 2.0)
        with self.assertRaises(fw.HarnessError) as ctx:
            ce.parse_pgbench("pgbench: error: connection failed\n")
        self.assertIn("Try:", str(ctx.exception))

    def test_window_cores(self):
        def sample(t, app, pg):
            return {"t_ns": t, "cg": {"A": {"cpu": {"usage_usec": app}}, "P": {"cpu": {"usage_usec": pg}}}}

        samples = [sample(0, 0, 0), sample(10**9, 10**6, 2 * 10**6), sample(2 * 10**9, 2 * 10**6, 4 * 10**6),
                   sample(5 * 10**9, 5 * 10**6, 10 * 10**6)]
        got = ce.window_cores(samples, {"app": "A", "pg": "P", "lg": "L"}, 10**9, 2 * 10**9)
        self.assertEqual(got, {"app": 1.0, "pg": 2.0})  # the container L has no sample, so it is left out
        self.assertEqual(ce.window_cores(samples, {"app": "A"}, 10**9, 10**9 + 5), {})

    def test_the_sql_and_the_config(self):
        sql = (HERE / "pgbench.sql").read_text()
        self.assertIn("ceil_sessions", sql)
        self.assertIn("LIMIT 50", sql)
        self.assertIn("\\gset", sql)
        conf = (HERE / "nginx.conf").read_text()
        self.assertIn("keepalive_requests", conf)
        self.assertNotRegex(conf, r"(?m)^\s*worker_processes")  # the command line sets the workers
        self.assertIn("location = /w1", conf)
        self.assertIn("location = /w2", conf)


def case(rps, open_max):
    return {"median_rps": rps, "open_max": open_max}


def full_run():
    peers = {
        1: {"W1": {"go": case(50000.0, 40000), "nginx": case(45000.0, 36000)},
            "W2": {"go": case(30000.0, 24000), "nginx": case(35000.0, 28000)}},
        2: {"W1": {"go": case(90000.0, 70000), "nginx": case(88000.0, 66000)},
            "W2": {"go": case(52000.0, 41000), "nginx": case(51000.0, 40000)}},
    }
    pgbench = {1: {"tps": 20000.0}, 2: {"tps": 60000.0}}
    return peers, pgbench


class FileTest(unittest.TestCase):
    def test_format_and_rules(self):
        peers, pgbench = full_run()
        data = ce.build_ceilings("abc123", "2026-11-28T12:00:00Z", peers, pgbench, True)
        self.assertEqual(ce.validate_file(data), [])
        self.assertEqual(data["schema"], "fwbench-ceilings/1")
        self.assertEqual(data["W1"], {"1": 45000.0, "2": 88000.0})  # the lower peer
        self.assertEqual(data["W2"], {"1": 20000.0, "2": 51000.0})  # the lower of the peers and pgbench
        self.assertEqual(data["loadgen_open_max"], 70000.0)
        self.assertIs(data["preliminary"], True)
        self.assertEqual(data["detail"]["body_bytes"], {"W1": 16, "W2": 16400})
        self.assertEqual(data["detail"]["loadgen"]["1"]["W2"]["limit"], "pgbench")
        self.assertEqual(data["detail"]["loadgen"]["2"]["W2"]["limit"], "loadgen")
        self.assertIn("go", data["detail"]["loadgen"]["1"]["W1"]["peers"])
        self.assertEqual(data["detail"]["pgbench"]["2"]["tps"], 60000.0)
        again = json.loads(json.dumps(data))
        self.assertEqual(ce.ceiling_for(again, "W2", 1), 20000.0)
        self.assertEqual(ce.ceiling_for(again, "W1", 2), 88000.0)

    def test_open_max_basis(self):
        peers, pgbench = full_run()
        for workloads in peers.values():
            for cases in workloads.values():
                for c in cases.values():
                    c["open_max_loose"] = c["open_max"] * 2
                    c["open_max"] = None  # a loaded machine: no step under 1 ms
        final = ce.build_ceilings("abc", "t", peers, pgbench, False)
        self.assertEqual((final["loadgen_open_max"], final["detail"]["open_max_basis"]), (0.0, "none"))
        prelim = ce.build_ceilings("abc", "t", peers, pgbench, True)
        self.assertEqual((prelim["loadgen_open_max"], prelim["detail"]["open_max_basis"]), (140000.0, "loose"))
        self.assertEqual(prelim["detail"]["open_max_loose"], 140000.0)
        full = full_run()[0]
        self.assertEqual(ce.build_ceilings("abc", "t", full, pgbench, True)["detail"]["open_max_basis"], "strict")

    def test_the_keys_of_the_contract(self):
        peers, pgbench = full_run()
        data = ce.build_ceilings("abc", "2026-11-28T12:00:00Z", peers, pgbench, False)
        for key in ("schema", "commit", "measured_at", "W1", "W2", "loadgen_open_max", "detail"):
            self.assertIn(key, data)
        for key in ("body_bytes", "loadgen", "pgbench"):
            self.assertIn(key, data["detail"])
        self.assertIs(data["preliminary"], False)
        self.assertTrue(re.fullmatch(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ", data["measured_at"]))
        for table in (data["W1"], data["W2"]):
            self.assertTrue(all(isinstance(k, str) for k in table))

    def test_a_missing_peer_and_a_missing_core_count(self):
        peers, pgbench = full_run()
        del peers[2]
        data = ce.build_ceilings("abc", "t", peers, {1: pgbench[1]}, False)
        self.assertNotIn("2", data["W1"])
        self.assertIsNone(ce.ceiling_for(data, "W2", 2))
        peers, pgbench = full_run()
        peers[1]["W1"]["nginx"] = case(None, None)
        data = ce.build_ceilings("abc", "t", peers, pgbench, False)
        self.assertEqual(data["W1"]["1"], 50000.0)  # only the Go peer counts

    def test_validate_finds_problems(self):
        peers, pgbench = full_run()
        data = ce.build_ceilings("abc", "t", peers, pgbench, False)
        bad = json.loads(json.dumps(data))
        bad["schema"] = "other"
        bad["W2"]["3"] = 5
        bad["W1"]["1"] = 0
        del bad["detail"]["pgbench"]
        text = " ".join(ce.validate_file(bad))
        for part in ("schema", "'3'", "W1[1]", "detail.pgbench"):
            self.assertIn(part, text)
        self.assertTrue(ce.validate_file([]))
        self.assertTrue(ce.validate_file({}))

    def test_summarize_window(self):
        out = ce.summarize_window(window(1000.0))
        self.assertEqual(out["rps"], 1000.0)
        self.assertEqual(out["bytes_per_request"], 16.0)
        self.assertEqual(out["latency_ms"], {"p50": 1, "p99": 2, "max": 3})
        self.assertEqual(out["connections"]["redials"], 0)
        json.dumps(out)


# --- the whole run with a fake topology ------------------------------------------------------


class FakeDocker:
    def __init__(self):
        self.calls = []
        self.topo = None  # set by FakeTopo: 'docker rm -f' removes the containers there
        self.networks = [fw.NET]

    def __call__(self, *args, check=True, timeout=120, input=None, env=None, cwd=None):
        args = [str(a) for a in args]
        self.calls.append((args, input))
        line = " ".join(args)
        if args[:2] == ["rm", "-f"] and self.topo is not None:
            self.topo.bench = [n for n in self.topo.bench if n not in args[2:]]
            return fw.Result(0, "")
        if args[:2] == ["network", "ls"]:
            return fw.Result(0, "\n".join(self.networks) + "\n")
        if args[:2] == ["exec", fw.PG] and "pgbench" in line:
            return fw.Result(0, PGBENCH_OUT)
        if "count(*) FROM notes" in line:
            return fw.Result(0, "10000\n")
        if args[:1] == ["logs"]:
            return fw.Result(0, f"listening on :8080 gomaxprocs={self.cores} w1=16 w2=16400\n")
        if "ginx: worker" in line:
            return fw.Result(0, f"{self.cores}\n")
        return fw.Result(0, "")

    cores = 1


class FakeTopo:
    def __init__(self, docker):
        self.docker = docker
        docker.topo = self
        self.host = lambda *a, **k: fw.Result(0, "")
        self.work = Path("/nonexistent-fwbench-work")
        self.repo = Path("/nonexistent-repo")
        self.ups = []
        self.downs = 0
        self.bench = []  # the fwbench- containers that exist on the fake machine
        self.created = []  # the containers that up() created, for the check of the owner
        self.platform = fw.ARM64
        self.os_name = "darwin"

    def down(self):
        self.downs += 1
        self.bench = []

    def bench_containers(self):
        return list(self.bench)

    def refuse_if_busy(self, allow=()):
        if self.bench:
            raise fw.HarnessError("the topology is already up", "these fwbench containers exist: "
                                  + ", ".join(self.bench), "run 'topology.py down' first")

    def up(self, cores, **kwargs):
        self.refuse_if_busy()  # the real up() runs the busy check first
        self.docker.cores = cores
        self.ups.append((cores, kwargs))
        self.created = [fw.PG, fw.APP, fw.LG]
        self.bench = list(self.created)
        return {"cores": cores, "app_cpus": [2, 3][:cores], "pg_cpus": [4, 5, 6], "lg_cpus": [7, 8, 9],
                "system_cpus": [0, 1], "allowed_containers": kwargs.get("allow"), "relaxed": kwargs.get("relaxed")}

    def container_id(self, name):
        return name

    running_names = ["spinup-orch-pg", "fwdev-a-pg", "other"]

    def running(self):
        return list(self.running_names)

    def monitor_samples(self, tail=60):
        return []

    def verify(self):
        return True, ["[ok  ] fake"]


class FakeMeasure(ce.Measure):
    """Replaces the load generator and the image builds. Both peers saturate at fixed rates."""

    RPS = {("go", "W1"): 50000.0, ("go", "W2"): 30000.0, ("nginx", "W1"): 45000.0, ("nginx", "W2"): 35000.0}

    def __init__(self, *a, **k):
        super().__init__(*a, **k)
        self.peer = None
        self.lg_calls = []

    def build_static(self):
        self.images["go"] = {"image": "fwbench-ceil-static:x", "binary": "/x/static"}

    def build_nginx(self):
        self.images["nginx"] = {"image": "fwbench-ceil-nginx:x", "base": {}}

    def start(self, cores, peer):
        self.peer = peer
        super().start(cores, peer)

    def lg(self, args, timeout=600):
        self.lg_calls.append(args)
        url = args[args.index("-url") + 1]
        workload = "W1" if url.endswith("/w1") else "W2"
        sat = self.RPS[(self.peer, workload)]
        if "-rate" in args:
            rate = float(args[args.index("-rate") + 1])
            # the lag stays low up to 60 percent of the saturation, then it grows
            lag = 0.2 if rate <= 0.6 * sat else 3.0 if rate <= 0.8 * sat else 9.0
            return window(rate, mode="open", target_rate=rate, achieved_rate=rate,
                          dispatch_lag_ms={"p99": lag})
        return window(sat)


def rm_calls(docker):
    """The name lists of all 'docker rm -f' calls, sorted."""
    return [sorted(args[2:]) for args, _ in docker.calls if args[:2] == ["rm", "-f"]]


def other_session(topo):
    """Puts the containers of another fwbench session on the fake machine."""
    topo.bench = [fw.PG, fw.APP, fw.LG, fw.MONITOR]


class RunTest(unittest.TestCase):
    def run_all(self, **kwargs):
        docker = FakeDocker()
        topo = FakeTopo(docker)
        logs = []
        measure = FakeMeasure(topo, ce.Params.quick(), allow=["spinup-orch-pg"], relaxed=True, log=logs.append,
                              sleep=lambda s: None, **kwargs)
        results, pgbench = measure.run()
        return docker, topo, measure, results, pgbench

    def test_run(self):
        docker, topo, measure, results, pgbench = self.run_all()
        self.assertEqual([c for c, _ in topo.ups], [1, 1, 2, 2])
        # the first start calibrates, and the later starts reuse the layout
        self.assertEqual([kw["reuse_layout"] for _, kw in topo.ups], [False, True, True, True])
        self.assertTrue(all(kw["allow"] == ["spinup-orch-pg"] and kw["relaxed"] for _, kw in topo.ups))
        self.assertEqual(topo.ups[0][1]["app_env"], ["GOMAXPROCS=1"])
        self.assertEqual(topo.ups[3][1]["app_cmd"], ["-g", "worker_processes 2; daemon off;"])
        self.assertEqual(topo.downs, 0)  # the tool never runs a general down
        self.assertEqual(rm_calls(docker).count(sorted(topo.created)), 4)  # the 3 later starts and the end
        self.assertEqual(sorted(results), [1, 2])
        go_w2 = results[1]["W2"]["go"]
        self.assertEqual(go_w2["median_rps"], 30000.0)
        self.assertEqual(go_w2["open_max"], 18000)  # 60 percent, the last step with a low lag
        self.assertEqual(go_w2["open_max_loose"], 24000)  # 80 percent: under 5 ms, over 1 ms
        self.assertFalse(go_w2["server_limited"])
        self.assertEqual(go_w2["steps"][-1]["ok_loose"], False)  # the sweep stops at 90 percent
        self.assertEqual(len(go_w2["steps"]), 9)
        self.assertEqual(len(go_w2["saturation"]), 1)
        self.assertEqual(pgbench[1]["tps"], 20000.123456)
        self.assertEqual(pgbench[1]["pg_vcpus"], 3)
        data = ce.build_ceilings("c", "t", results, pgbench, True)
        self.assertEqual(ce.validate_file(data), [])
        self.assertEqual(data["W1"]["1"], 45000.0)
        self.assertEqual(data["W2"]["1"], 20000.1)
        self.assertEqual(data["loadgen_open_max"], 30000.0)  # nginx W1 at T1: 60 percent of 50000

    def test_allow_prefix_is_checked_at_each_start(self):
        docker = FakeDocker()
        topo = FakeTopo(docker)
        measure = FakeMeasure(topo, ce.Params.quick(), allow=["spinup-orch-pg"], allow_prefix=["fwdev-"],
                              relaxed=True, log=lambda s: None, sleep=lambda s: None)
        measure.run(cores_list=(1,), peers=("go",))
        self.assertEqual(topo.ups[0][1]["allow"], ["spinup-orch-pg", "fwdev-a-pg"])  # "other" is not allowed

    def test_pgbench_runs_once_for_each_core_count_on_seeded_data(self):
        docker, *_ = self.run_all()
        lines = [" ".join(a) for a, _ in docker.calls]
        self.assertEqual(sum("pgbench" in x and "-T 5" in x for x in lines), 2)  # one run for each core count
        inputs = [i for a, i in docker.calls if i]
        self.assertTrue(any("CREATE TABLE IF NOT EXISTS notes" in i for i in inputs))
        self.assertTrue(any("\\gset" in i for i in inputs))
        self.assertTrue(any("-c 40" in x and "-f /tmp/ceil_w2.sql" in x for x in lines))
        for line in lines:
            if "ceil_sessions" in line or "DROP DATABASE" in line:
                self.assertIn("exec -i " + fw.PG, line)  # nothing outside the PostgreSQL container

    def test_a_wrong_thread_count_stops_the_run(self):
        class Wrong(FakeDocker):
            def __call__(self, *args, **kw):
                if args and args[0] == "logs":
                    return fw.Result(0, "listening on :8080 gomaxprocs=10\n")
                return super().__call__(*args, **kw)

        docker = Wrong()
        topo = FakeTopo(docker)
        measure = FakeMeasure(topo, ce.Params.quick(), log=lambda s: None, sleep=lambda s: None)
        with self.assertRaises(fw.HarnessError) as ctx:
            measure.run()
        self.assertIn("Try:", str(ctx.exception))
        self.assertIn("wrong thread count", str(ctx.exception))
        self.assertEqual(topo.downs, 0)
        self.assertEqual(rm_calls(docker), [sorted(topo.created)])  # the topology of this run is removed

    def test_a_failed_verify_stops_the_run(self):
        docker = FakeDocker()
        topo = FakeTopo(docker)
        topo.verify = lambda: (False, ["[fail] nproc 3 (expected 1)"])
        measure = FakeMeasure(topo, ce.Params.quick(), log=lambda s: None, sleep=lambda s: None)
        with self.assertRaises(fw.HarnessError) as ctx:
            measure.run()
        self.assertIn("CPU limit check failed", str(ctx.exception))

    def test_a_failed_verify_in_a_relaxed_run_is_kept_as_a_warning(self):
        docker = FakeDocker()
        topo = FakeTopo(docker)
        topo.verify = lambda: (False, ["[fail] calibration of the pool vCPUs: spread 96 percent"])
        logs = []
        measure = FakeMeasure(topo, ce.Params.quick(), relaxed=True, log=logs.append, sleep=lambda s: None)
        results, _ = measure.run(cores_list=(1,), peers=("go",))
        self.assertTrue(any("warning" in x for x in logs))
        self.assertIs(measure.sessions["T1-go"]["verify_ok"], False)
        self.assertEqual(results[1]["W1"]["go"]["median_rps"], 50000.0)

    def test_every_saturation_window_failed(self):
        class Bad(FakeMeasure):
            def lg(self, args, timeout=600):
                res = super().lg(args, timeout)
                if "-rate" not in args and "-n" not in args:
                    res.update(errors=5, first_error="boom")
                return res

        docker = FakeDocker()
        measure = Bad(FakeTopo(docker), ce.Params.quick(), log=lambda s: None, sleep=lambda s: None)
        with self.assertRaises(fw.HarnessError) as ctx:
            measure.run()
        self.assertIn("saturation window failed", str(ctx.exception))

    def test_the_busy_check_runs_before_any_removal(self):
        docker = FakeDocker()
        topo = FakeTopo(docker)
        other_session(topo)
        measure = FakeMeasure(topo, ce.Params.quick(), log=lambda s: None, sleep=lambda s: None)
        with self.assertRaises(fw.HarnessError) as ctx:
            measure.run()
        self.assertIn("already up", str(ctx.exception))
        self.assertIn("Try:", str(ctx.exception))
        self.assertEqual(topo.downs, 0)
        self.assertEqual(rm_calls(docker), [])  # a refusal removes nothing
        self.assertFalse([a for a, _ in docker.calls if a[:2] == ["network", "rm"]])
        self.assertEqual(topo.ups, [])
        self.assertEqual(topo.bench, [fw.PG, fw.APP, fw.LG, fw.MONITOR])

    def test_a_refusal_inside_up_removes_nothing(self):
        # Another session starts between the first check and up(): up() refuses, and this run owns nothing.
        docker = FakeDocker()
        topo = FakeTopo(docker)
        topo.refuse_if_busy = lambda allow=(): None
        other_session(topo)
        measure = FakeMeasure(topo, ce.Params.quick(), log=lambda s: None, sleep=lambda s: None)
        orig_up = topo.up

        def up(cores, **kw):
            raise fw.HarnessError("the topology is already up", "a second session started", "run 'topology.py down'")

        topo.up = up
        with self.assertRaises(fw.HarnessError):
            measure.run()
        self.assertEqual(measure.owned, [])
        self.assertEqual(rm_calls(docker), [])
        self.assertEqual(topo.downs, 0)
        topo.up = orig_up

    def test_an_error_removes_only_the_containers_of_this_run(self):
        class Wrong(FakeDocker):
            def __call__(self, *args, **kw):
                if args and args[0] == "logs":
                    self.topo.bench.append("fwbench-foreign")  # appears after up(): this run did not create it
                    return fw.Result(0, "listening on :8080 gomaxprocs=10\n")
                return super().__call__(*args, **kw)

        docker = Wrong()
        topo = FakeTopo(docker)
        measure = FakeMeasure(topo, ce.Params.quick(), log=lambda s: None, sleep=lambda s: None)
        with self.assertRaises(fw.HarnessError):
            measure.run()
        self.assertEqual(rm_calls(docker), [sorted([fw.PG, fw.APP, fw.LG])])
        self.assertEqual(topo.bench, ["fwbench-foreign"])  # the other container stays
        self.assertFalse([a for a, _ in docker.calls if a[:2] == ["network", "rm"]])  # it still uses the network
        self.assertEqual(topo.downs, 0)

    def test_a_signal_removes_only_the_containers_of_this_run(self):
        class Signalled(FakeMeasure):
            def lg(self, args, timeout=600):
                raise ce.Stopped("SIGTERM")

        docker = FakeDocker()
        topo = FakeTopo(docker)
        measure = Signalled(topo, ce.Params.quick(), log=lambda s: None, sleep=lambda s: None)
        with self.assertRaises(KeyboardInterrupt):
            measure.run()
        self.assertEqual(rm_calls(docker), [sorted(topo.created)])
        self.assertEqual(topo.downs, 0)
        self.assertEqual(measure.owned, [])

    def test_release_removes_the_network_when_no_container_is_left(self):
        docker = FakeDocker()
        topo = FakeTopo(docker)
        measure = FakeMeasure(topo, ce.Params.quick(), log=lambda s: None, sleep=lambda s: None)
        topo.up(1)
        measure.owned = sorted(topo.bench)
        measure.release()
        self.assertEqual([a for a, _ in docker.calls if a[:2] == ["network", "rm"]], [["network", "rm", fw.NET]])
        measure.release()  # a second call does nothing
        self.assertEqual(len(rm_calls(docker)), 1)

    def test_the_lock_is_shared_with_the_runner(self):
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "runner.lock"
            fd = os.open(lock, os.O_RDWR | os.O_CREAT, 0o644)
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)  # the runner holds the lock
            try:
                docker = FakeDocker()
                err = io.StringIO()
                with contextlib.redirect_stderr(err):
                    code = ce.main(["--out", str(Path(tmp) / "c.json"), "--work", tmp, "--quick"],
                                   docker=docker, host=lambda *a, **k: fw.Result(0, ""))
                self.assertEqual(code, 1)
                self.assertIn("another fwbench program holds the lock", err.getvalue())
                self.assertIn("Try:", err.getvalue())
                self.assertEqual(docker.calls, [])  # nothing ran, nothing was removed
                self.assertFalse((Path(tmp) / "c.json").exists())
            finally:
                os.close(fd)
            with ce.WorkLock(tmp):
                with self.assertRaises(fw.HarnessError):
                    with ce.WorkLock(tmp):
                        pass
            with ce.WorkLock(tmp):  # the lock is free again
                pass

    def test_sigterm_and_sighup_run_the_cleanup(self):
        with tempfile.TemporaryDirectory() as tmp:
            before = signal.getsignal(signal.SIGTERM)
            for sig in (signal.SIGTERM, signal.SIGHUP):
                with self.assertRaises(ce.Stopped) as ctx:
                    with ce.WorkLock(tmp):
                        os.kill(os.getpid(), sig)
                self.assertEqual(ctx.exception.name, sig.name)
                self.assertIsInstance(ctx.exception, KeyboardInterrupt)
            self.assertEqual(signal.getsignal(signal.SIGTERM), before)  # the handler is restored

    def test_command_line_checks(self):
        with self.assertRaises(fw.HarnessError):
            ce.parse_list("3", ["1", "2"], "cores")
        self.assertEqual(ce.parse_list("1, 2", ["1", "2"], "cores"), ["1", "2"])
        args = ce.build_parser().parse_args(["--out", "x.json", "--allow-container", "a", "--allow-container", "b"])
        self.assertEqual(args.allow_container, ["a", "b"])


class PlatformTest(unittest.TestCase):
    """The Go peer, the Nginx pull, and the smoke pass-through follow the engine platform."""

    def measure(self, platform, tmp, **kwargs):
        docker = FakeDocker()
        topo = FakeTopo(docker)
        topo.platform = platform
        topo.work = Path(tmp)
        topo.repo = Path(tmp)
        self.builds = []

        def host(*args, env=None, **k):
            if args[:2] == ("go", "build"):
                self.builds.append(env)
                Path(args[args.index("-o") + 1]).write_bytes(
                    fakes.ELF_AMD64 if env["GOARCH"] == "amd64" else fakes.ELF_AARCH64)
            return fw.Result(0, "go version go1.27.2\n")

        topo.host = host
        return docker, ce.Measure(topo, ce.Params.quick(), log=lambda m: None, sleep=lambda s: None, **kwargs)

    def test_build_static_uses_the_platform(self):
        for platform in (fw.AMD64, fw.ARM64):
            with tempfile.TemporaryDirectory() as tmp:
                _, measure = self.measure(platform, tmp)
                measure.build_static()
                self.assertEqual(self.builds[0]["GOARCH"], platform.goarch)

    def test_a_binary_of_the_wrong_machine_is_refused(self):
        with tempfile.TemporaryDirectory() as tmp:
            _, measure = self.measure(fw.AMD64, tmp)
            measure.host = lambda *a, **k: (
                Path(a[a.index("-o") + 1]).write_bytes(fakes.ELF_AARCH64) and None) or fw.Result(0, "")
            with self.assertRaises(ce.CeilingError):
                measure.build_static()

    def test_nginx_pull_uses_the_platform(self):
        for platform in (fw.AMD64, fw.ARM64):
            with tempfile.TemporaryDirectory() as tmp:
                docker, measure = self.measure(platform, tmp)
                inspected = []

                def call(*args, check=True, **k):
                    inspected.append(list(args))
                    if args[0] == "image" and args[1] == "inspect":
                        n = sum(1 for a in inspected if a[:2] == ["image", "inspect"])
                        return fw.Result(1 if n == 1 else 0, "" if n == 1 else platform.oci + "\n")
                    return fw.Result(0, "")

                measure.docker = call
                measure.ensure_nginx_base()
                pull = next(a for a in inspected if a[0] == "pull")
                self.assertEqual(pull[2], platform.oci)

    def test_the_nginx_image_of_another_platform_is_refused(self):
        with tempfile.TemporaryDirectory() as tmp:
            _, measure = self.measure(fw.AMD64, tmp)
            measure.docker = lambda *a, **k: fw.Result(0, "linux/arm64\n")
            with self.assertRaises(ce.CeilingError):
                measure.ensure_nginx_base()

    def test_smoke_flows_to_up(self):
        docker = FakeDocker()
        topo = FakeTopo(docker)
        measure = FakeMeasure(topo, ce.Params.quick(), relaxed=True, smoke=True, log=lambda m: None,
                              sleep=lambda s: None)
        measure.run()
        self.assertTrue(all(kw["smoke"] for _, kw in topo.ups))
        topo2 = FakeTopo(FakeDocker())
        FakeMeasure(topo2, ce.Params.quick(), relaxed=True, log=lambda m: None, sleep=lambda s: None).run()
        self.assertFalse(any(kw["smoke"] for _, kw in topo2.ups))

    def test_smoke_flag_and_order(self):
        args = ce.build_parser().parse_args(["--out", "x.json", "--smoke"])
        self.assertTrue(args.smoke)
        self.assertFalse(ce.build_parser().parse_args(["--out", "x.json"]).smoke)

    def test_the_gate_sampler_follows_the_host_os(self):
        calls = []
        orig = fw.host_cpu_sampler
        fw.host_cpu_sampler = lambda host, os_name, **k: calls.append((os_name, k)) or (lambda: 0.0)
        self.addCleanup(setattr, fw, "host_cpu_sampler", orig)
        docker = FakeDocker()
        topo = FakeTopo(docker)
        topo.os_name = "linux"
        args = ce.build_parser().parse_args(["--out", "x.json", "--gate", "--smoke", "--cores", "1,2",
                                             "--peers", "go"])
        orig_run = ce.Measure.run
        seen = {}

        def fake_run(self, cores_list, peers):
            seen["cores"] = cores_list
            return {}, None

        ce.Measure.run = fake_run
        self.addCleanup(setattr, ce.Measure, "run", orig_run)
        try:
            ce.measure_all(args, topo, topo.host)
        except Exception:
            pass
        self.assertEqual(calls[0][0], "linux")
        self.assertIs(calls[0][1]["docker"], docker)
        self.assertEqual(seen["cores"], [2, 1])


if __name__ == "__main__":
    unittest.main()
