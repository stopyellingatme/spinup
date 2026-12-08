"""Tests for monitor evidence and window checks."""
import json
import unittest
from pathlib import Path
from . import rules, window

DATA = Path(__file__).parent / "testdata" / "a"


def raw_window(mode="closed"):
    return {"name": "w2_sat", "workload": "W2", "mode": mode, "rate_name": None,
            "target_rate": None, "capped": False, "length_s": 5, "cores": 1, "attempt": 0,
            "lg": json.loads((DATA / f"lg_{mode}.json").read_text()), "lg_rc": 0,
            "samples": [json.loads(line) for line in (DATA / "monitor_window.jsonl").read_text().splitlines()],
            "ids": {"app": "app", "pg": "pg", "lg": "lg"}, "cpus": {"app": [6], "pg": [2, 3], "lg": [4, 5]},
            "burn": {"nproc": 1, "cpuset": "6", "cores_used": 1, "non_app_share": 0, "inner": 2},
            "calib_before": {"offenders": [], "ms": {}}, "calib_after": {"offenders": [], "ms": {}},
            "noise": {"values": [0, 0], "error": None}, "gate": {"waited_s": 0, "timed_out": False, "foreign": []},
            "pg_before": {"app_calls": 0, "app_rows": 0, "xacts": 0, "wal_bytes": 0, "backend_ticks": {42: 0}},
            "pg_after": {"app_calls": 60000, "app_rows": 1500000, "xacts": 30001, "wal_bytes": 0, "backend_ticks": {42: 250}},
            "pg_runner_xacts": 1, "container": {"running": True, "oom_killed": False, "exit_code": 0, "mem_limit_bytes": 2**31},
            "conformance_writes": False}


class WindowTest(unittest.TestCase):
    def test_facts(self):
        record = window.build(raw_window(), rules.params(True), None)
        self.assertIsNone(record["failure"])
        f = record["facts"]
        self.assertAlmostEqual(f["app_share"], .95)
        self.assertAlmostEqual(f["pg_share"], .2)
        self.assertAlmostEqual(f["non_app_share"], .05)
        self.assertEqual(f["samples"], 6)
        self.assertEqual(f["statements_per_req"], 2)
        self.assertEqual(f["xacts_per_req"], 1)
        self.assertEqual(f["rows_per_req"], 50)
        self.assertEqual(f["max_backend_cores"], .5)
        self.assertEqual(f["rps"], 6000)

    def test_parsers(self):
        self.assertEqual(window.parse_pid_stat((DATA / "pid_stat.txt").read_text()), {42: 150})
        self.assertEqual(window.backend_max_cores({1: 10}, {1: 20, 2: 100}, 1), 1)
        self.assertEqual(window.parse_docker_time("2026-01-01T00:00:00.123456789Z"), 1767225600123456789)
        self.assertEqual(window.parse_docker_time("2026-01-01T01:00:00.123456789+01:00"), 1767225600123456789)
        with self.assertRaises(ValueError):
            window.parse_docker_time("invalid")

    def test_memory_and_idle(self):
        samples = raw_window()["samples"]
        self.assertEqual(window.memory_at(samples, "app", 10000000000)["anon"], 7000000)
        for s in samples:
            s["cg"]["app"]["mem_peak"] = None
        self.assertEqual(window.memory_at(samples, "app", 10000000000)["peak_source"], "mem_max_sampled")
        self.assertIsNone(window.memory_at(samples, "app", 999999999999))
        self.assertFalse(window.pg_idle(samples, "pg"))
        for s in samples:
            s["cg"]["pg"]["cpu"]["usage_usec"] = 100
        self.assertTrue(window.pg_idle(samples, "pg"))
        self.assertFalse(window.pg_idle(samples[:2], "pg"))

    def test_checks(self):
        changes = [("calibration", "noise", lambda r: r["calib_before"].update(offenders=[6])),
                   ("gate", "noise", lambda r: r["gate"].update(foreign=["other"])),
                   ("noise", "noise", lambda r: r["noise"].update(error="no sample")),
                   ("memory", "memory", lambda r: r["container"].update(oom_killed=True)),
                   ("app_alive", "app", lambda r: r["container"].update(running=False)),
                   ("overload", "window", lambda r: r["lg"].update(overload=True)),
                   ("dial", "window", lambda r: r["lg"].update(window_failed=True))]
        for check, cls, change in changes:
            with self.subTest(check=check):
                raw = raw_window()
                change(raw)
                self.assertEqual(window.build(raw, rules.params(True), None)["failure"], {"check": check, "class": cls})
        raw = raw_window()
        raw["lg"] = None
        self.assertFalse(window.build(raw, rules.params(True), None)["checks"]["harness"])
        raw = raw_window()
        raw["lg"]["errors"] = 12
        self.assertIsNone(window.build(raw, rules.params(True), None)["failure"])

    def test_placement_evidence(self):
        for change in [lambda r: r.update(samples=r["samples"][:2]),
                       lambda r: r.update(samples=r["samples"][:3] + r["samples"][6:]),
                       lambda r: r["samples"][3]["cg"]["app"].update(cpuset="7"),
                       lambda r: r["burn"].update(nproc=2)]:
            raw = raw_window()
            change(raw)
            self.assertFalse(window.build(raw, rules.params(True), None)["checks"]["placement"])
        raw = raw_window()
        for s in raw["samples"]:
            s["cg"]["app"].update(mem_peak=None, mem_max_sampled=None)
        self.assertEqual(window.build(raw, rules.params(True), None)["failure"]["class"], "memory")


class WindowBoundaryTest(unittest.TestCase):
    def test_edges_and_missing_container(self):
        for changes in [lambda r: r.update(samples=r["samples"][3:]),
                        lambda r: r.update(samples=r["samples"][:5]),
                        lambda r: r["samples"][3]["cg"].update(app=None)]:
            raw = raw_window()
            changes(raw)
            self.assertFalse(window.build(raw, rules.params(True), None)["checks"]["placement"])

    def test_memory_limit_and_open_cpu(self):
        raw = raw_window()
        raw["container"]["mem_limit_bytes"] = 12000000 + 2**20
        self.assertFalse(window.build(raw, rules.params(True), None)["checks"]["memory"])
        raw["container"]["mem_limit_bytes"] += 1
        self.assertTrue(window.build(raw, rules.params(True), None)["checks"]["memory"])
        raw = raw_window("open")
        for sample in raw["samples"]:
            sample["cg"]["app"]["cpu"]["usage_usec"] *= 2
        self.assertFalse(window.build(raw, rules.params(True), None)["checks"]["placement"])

    def test_dial_count_and_noise(self):
        raw = raw_window()
        self.assertEqual(window.build(raw, rules.params(True), None)["facts"]["dials"], 64)
        raw["noise"]["values"] = [11, 11, 11]
        self.assertFalse(window.build(raw, rules.params(True), None)["checks"]["noise"])


class ReviewFixTest(unittest.TestCase):
    def test_missing_load_output_with_a_ceiling(self):  # F3
        raw = raw_window()
        raw["lg"] = None
        record = window.build(raw, rules.params(True), 50000.0)
        self.assertEqual(record["failure"], {"check": "harness", "class": "harness"})
        self.assertNotIn("limited by load generator or PostgreSQL", record["labels"])
        self.assertIsNone(record["facts"]["rps"])

    def test_rps_counts_only_the_good_answers(self):  # F11
        raw = raw_window()
        raw["lg"].update(errors=6000, rps=6000)
        f = window.build(raw, rules.params(True), None)["facts"]
        self.assertEqual(f["rps"], 4800)
        self.assertEqual(f["answers_rps"], 6000)
        self.assertEqual(f["errors"], 6000)
        self.assertEqual(window.build(raw_window(), rules.params(True), None)["facts"]["rps"], 6000)

    def test_the_window_peak_is_a_fact(self):  # F21
        raw = raw_window()
        raw["samples"][3]["cg"]["app"]["mem_peak"] = 99 * 2**20
        f = window.build(raw, rules.params(True), None)["facts"]
        self.assertEqual(f["mem_peak"], 99 * 2**20)

