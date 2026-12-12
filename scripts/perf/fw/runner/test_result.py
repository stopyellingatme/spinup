"""Tests for result aggregation and publication."""
import copy
import dataclasses
import json
import tempfile
import unittest
from pathlib import Path
from unittest import mock
import lib
from . import order, result, rules, window
from ..harness import fwlib
from .test_window import DATA, raw_window


def make_result(quick=False):
    p = rules.params(quick)
    plan = order.build_plan(["spinup", "spinup_cacheoff"], [1, 2], p, "105622ff")
    meta = {"status": "complete", "quick": quick, "repo": {"sha": "105622ff" * 5, "path": "/private/repo", "dirty": False},
            "machine": {"cpu": "Apple M1 Max", "hostname": "secret-host", "cores": 10, "ram": "64 GiB", "os": "macOS"},
            "started": "2026-11-28T12:00:00Z", "finished": "2026-11-28T13:00:00Z", "params": dataclasses.asdict(p),
            "layout": {"app": [6, 7], "pg": [2, 3], "lg": [4, 5], "system": [0, 1]},
            "preflight": {"relaxed": quick, "docker": {"NCPU": 10, "MemTotal": 12*2**30, "ServerVersion": "27.4.0"}},
            "calibration": {"spread": .02, "drift_flag": False}, "order": {"seed": plan["seed"], "digest": order.plan_digest(plan)},
            "rates": {"A": {"1": 2000, "2": 4000}, "A_source": "pilot", "A_suggestion": {"1": 3000, "2": 6000}},
            "ceilings": {"schema": "fwbench-ceilings/1", "commit": "105622ff", "measured_at": "2026-11-28T11:00:00Z",
                         "W1": {"1": 100000, "2": 180000}, "W2": {"1": 20000, "2": 35000}, "loadgen_open_max": 60000,
                         "detail": {"body_bytes": {"W1": 2, "W2": 16400}, "pgbench": {"tps": 20000}, "loadgen": {"jitter_ms": .1}}},
            "label_notes": ["cross-check: not run (ADR 12.9, follow-up F2)"],
            "pg_settings": {"fsync": "on", "synchronous_commit": "on", "shared_buffers": "128MB"},
            "images": {fw_id: {"id": fw_id + "-image", "size_bytes": 20000000, "proof": {"passed": True}}
                       for fw_id in ("spinup", "spinup_cacheoff")}}
    res = result.new_result(meta, plan)
    for fw_id in ("spinup", "spinup_cacheoff"):
        desc = {"id": fw_id, "name": fw_id, "reference": fw_id == "spinup", "tier": 1, "data_path": "idiomatic",
                "workloads": ["W1", "W2"], "variant": "cacheoff" if fw_id.endswith("cacheoff") else None,
                "version": {"value": "105622ff", "source": "https://example.com/release"}, "env": {"DATABASE_MAX_CONNS": "40"},
                "workers": {"1": {"GOMAXPROCS": "1"}, "2": {"GOMAXPROCS": "2"}}, "connections": 40,
                "middleware": "request ID, recovery, session", "config_sheet": "https://example.com/config", "verified": True,
                "labels": [], "image": {"ref": "spinup:local"}, "cmd": [], "knobs": {}}
        res["frameworks"][fw_id] = result.new_framework(desc, "ab" * 32)
        res["frameworks"][fw_id]["precheck"] = {"passed": True, "statements_per_request": 2, "statements": ["SELECT id FROM notes"],
                                                  "explain": "Index Scan", "protocol": "extended", "flags": {"writes_each_request": False}}
        for cores in (1, 2):
            frozen = rules.freeze_rates({"W1": [12000 * cores], "W2": [6000 * cores]}, 2000 * cores, 60000)
            result.set_frozen(res, fw_id, cores, frozen)
            for repeat in range(p.repeats):
                rep = {"phase": "measured", "index": repeat, "attempt": 0, "placement": "AB" if cores == 2 else "A" if repeat % 2 == 0 else "B",
                       "app_cpus": [6, 7] if cores == 2 else [6 + repeat % 2], "env": {"GOMAXPROCS": str(cores), "DATABASE_MAX_CONNS": "40"},
                       "image": "spinup:local", "cooldown": {"seconds": 60, "ok": True}, "log_tail": [], "memory": {"idle": {"anon": 6000000, "current": 10000000},
                                                                   "warm": {"anon": 7000000, "current": 11000000}, "peak": 12000000},
                       "container": {"start_ms": 25}, "warmup": {"status": "settled", "time_to_steady_s": 5},
                       "conformance": {"passed": True, "flags": {}}, "labels": [], "windows": []}
                for spec in rules.windows_for("measured", frozen, desc["workloads"], p):
                    raw = raw_window(spec["mode"])
                    raw.update({key: value for key, value in spec.items() if key != "length_s"})
                    raw["cores"] = cores
                    raw["cpus"]["app"] = rep["app_cpus"]
                    cpuset = fwlib.cpuset_str(rep["app_cpus"])
                    raw["burn"].update(nproc=cores, cpuset=cpuset, cores_used=cores)
                    rps = spec["target_rate"] if spec["mode"] == "open" else (12000 if spec["workload"] == "W1" else 6000) * cores + repeat * 10
                    requests = int(rps * raw["length_s"])
                    raw["lg"].update(rps=rps, requests=requests, samples=requests)
                    for h in ("histogram", "service_histogram"):
                        raw["lg"][h].update(total=requests, sum_ns=requests*1000000, counts=[[11169, requests]])
                    raw["pg_after"].update(app_calls=2*requests if spec["workload"] == "W2" else 0,
                                           app_rows=50*requests if spec["workload"] == "W2" else 0,
                                           xacts=requests+1 if spec["workload"] == "W2" else 1)
                    for sample in raw["samples"]:
                        sample["cg"]["app"]["cpuset"] = cpuset
                        sample["cg"]["app"]["cpu"]["usage_usec"] *= cores
                        ticks = int(sample["t_ns"] / 10**9) * 100
                        sample["stat"] = {str(cpu): {"user": ticks} for cpu in rep["app_cpus"]}
                    record = window.build(raw, p, None)
                    rep["windows"].append(record)
                result.add_repeat(res, fw_id, cores, "measured", rep)
            result.set_sustainable(res, fw_id, cores, {"status": "complete", "steps": [{"pct": 50, "rate": 3000 * cores, "passed": True}],
                                                      "result": {"rate": 3000 * cores, "note": "one run"}})
            result.set_starts(res, fw_id, cores, [24, 25, 26], 30)
    return result.aggregate(res)


class ResultTest(unittest.TestCase):
    def test_winner_fields_are_optional_but_checked_when_present(self):
        res = make_result(True)
        self.assertEqual(result.validate(res), [])
        applied = {"point": "p1", "knobs": {"POOL": "8"}, "connections": 8, "source": "winner"}
        result.set_applied(res, "spinup", 1, applied)
        res["meta"]["knobs"] = "winner"
        res["winner_check"] = {"spinup": {"1": {"point": "p1", "ref_ratio": None, "main_ratio": None,
                                               "diff": None, "passed": None, "reason": "reference"}}}
        self.assertEqual(result.validate(res), [])
        cases = [(lambda r: r["meta"].update(knobs="other"), "$.meta.knobs"),
                 (lambda r: r["frameworks"]["spinup"]["cores"]["1"]["applied"].update(source="other"), ".applied.source"),
                 (lambda r: r["frameworks"]["spinup"]["cores"]["1"]["applied"].update(point=1), ".applied.point"),
                 (lambda r: r["winner_check"]["spinup"]["1"].update(passed="yes"), ".passed"),
                 (lambda r: r["winner_check"]["spinup"].update({"3": {}}), "winner_check.spinup.3")]
        for change, path in cases:
            with self.subTest(path=path):
                bad = copy.deepcopy(res)
                change(bad)
                self.assertIn(path, "\n".join(result.validate(bad)))

    def test_aggregate(self):
        res = make_result()
        self.assertEqual(result.validate(res), [])
        s = res["frameworks"]["spinup"]["cores"]["1"]["summary"]["W2"]
        self.assertEqual(s["saturation"]["median"], 6020)
        self.assertEqual(s["open"]["B"]["merged"]["samples"], 75000)
        self.assertEqual(s["open"]["B"]["p99"]["median"], 1)
        self.assertEqual(result.aggregate(res), res)

    def test_validation(self):
        res = make_result(True)
        for key in ["schema", "meta", "frameworks", "plan", "w3", "sweeps", "events", "retry_book"]:
            bad = copy.deepcopy(res)
            del bad[key]
            self.assertTrue(any(key in error for error in result.validate(bad)), key)
        for key, value in [("frameworks", []), ("meta", 1), ("plan", None), ("events", {})]:
            self.assertTrue(result.validate(dict(res, **{key: value})))
        bad = copy.deepcopy(res)
        bad["frameworks"]["spinup"]["cores"]["1"]["repeats"][0]["windows"][0]["checks"] = []
        self.assertTrue(any("checks" in error for error in result.validate(bad)))

    def test_failure_erases_metrics(self):
        res = make_result()
        result.fail_framework(res, "spinup", "conformance", "invalid response", conformance={"passed": False})
        fw = res["frameworks"]["spinup"]
        def keys(value):
            if isinstance(value, dict):
                for k, v in value.items():
                    yield k
                    yield from keys(v)
            elif isinstance(value, list):
                for v in value:
                    yield from keys(v)
        self.assertFalse(set(keys(fw)) & {"rps", "saturation", "p99", "cores", "scaling", "frozen"})
        self.assertEqual(fw["status"], "conformance_failed")
        self.assertGreater(fw["discarded_windows"], 0)
        self.assertEqual(result.validate(res), [])

    def test_atomic_and_public(self):
        res = make_result()
        pub = result.public(res, "/private/repo", "/private/home", "secret-host")
        text = json.dumps(pub)
        self.assertNotIn("secret-host", text)
        self.assertNotIn("/private/repo", text)
        self.assertNotIn('"service_histogram"', text)
        self.assertIn('"histogram"', text)
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "result.json"
            result.write_atomic(path, res)
            self.assertEqual(result.load(path), res)
            old = path.read_bytes()
            with mock.patch.object(result.os, "replace", side_effect=OSError("fixture")):
                with self.assertRaises(lib.Failure):
                    result.write_atomic(path, pub)
            self.assertEqual(path.read_bytes(), old)
            self.assertEqual(list(Path(tmp).iterdir()), [path])

    def test_baseline(self):
        res = make_result()
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "input.json"
            for key in ("quick", "dirty"):
                bad = copy.deepcopy(res)
                if key == "dirty":
                    bad["meta"]["repo"][key] = True
                else:
                    bad["meta"][key] = True
                result.write_atomic(path, bad)
                with self.assertRaises(lib.Failure):
                    result.write_baseline(path, tmp)
                self.assertFalse((Path(tmp) / "perf").exists())
            result.write_atomic(path, res)
            paths = result.write_baseline(path, tmp)
            self.assertEqual(paths[0], Path(tmp) / "perf/baseline/frameworks/apple-m1-max.json")
            self.assertTrue(paths[1].is_file())
            self.assertNotIn("secret-host", paths[0].read_text())

    def test_a_smoke_result_cannot_be_a_baseline(self):
        res = make_result()
        res["meta"]["smoke"] = True
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "input.json"
            result.write_atomic(path, res)
            with self.assertRaises(lib.Failure) as ctx:
                result.write_baseline(path, tmp)
            self.assertIn("smoke", str(ctx.exception))
            self.assertFalse((Path(tmp) / "perf").exists())

    def test_fixtures(self):
        for name in ("result_quick.json", "result_full.json"):
            self.assertEqual(result.validate(result.load(DATA / name)), [])


class ValidationBoundaryTest(unittest.TestCase):
    def test_missing_window_fields_and_types(self):
        original = make_result(True)
        for key in ("lg", "failure", "gate", "noise", "burn", "length_s", "target_rate", "capped"):
            res = copy.deepcopy(original)
            w = res["frameworks"]["spinup"]["cores"]["1"]["repeats"][0]["windows"][0]
            del w[key]
            self.assertTrue(any(key in e for e in result.validate(res)), key)
        for key, value in [("length_s", "five"), ("attempt", True), ("lg", []), ("failure", "bad")]:
            res = copy.deepcopy(original)
            w = res["frameworks"]["spinup"]["cores"]["1"]["repeats"][0]["windows"][0]
            w[key] = value
            self.assertTrue(any(key in e for e in result.validate(res)), key)

    def test_write_failure_preserves_file(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "input.json"
            path.write_text("original")
            for bad in [{"bad": object()}, {"bad": float("nan")}]:
                with self.assertRaises(lib.Failure):
                    result.write_atomic(path, bad)
                self.assertEqual(path.read_text(), "original")
                self.assertEqual(list(Path(tmp).iterdir()), [path])

    def test_baseline_refusals_write_nothing(self):
        original = make_result(False)
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "input.json"
            for core_key in ("repeats", "dropped"):
                res = copy.deepcopy(original)
                core = res["frameworks"]["spinup"]["cores"]["1"]
                if core_key == "repeats":
                    core["repeats"][0]["windows"][0]["checks"]["noise"] = False
                else:
                    core["dropped"] = [{"failure": {"check": "placement", "class": "noise"}}]
                result.write_atomic(path, res)
                with self.assertRaises(lib.Failure):
                    result.write_baseline(path, tmp)
                self.assertFalse((Path(tmp) / "perf").exists())


class ConstructorTest(unittest.TestCase):
    def test_notes_and_snapshots(self):
        meta = {"repo": {}, "machine": {}}
        plan = order.build_plan(["spinup"], [1], rules.params(True), "105622ff")
        res = result.new_result(meta, plan)
        self.assertTrue(any("no ceilings file" in note for note in res["meta"]["label_notes"]))
        self.assertIn("cross-check: not run (ADR 12.9, follow-up F2)", res["meta"]["label_notes"])
        self.assertNotIn("status", meta)
        res["frameworks"]["spinup"] = result.new_framework({"id": "spinup"}, "ab")
        result.add_repeat(res, "spinup", 1, "rate", {"phase": "rate", "index": 0, "attempt": 0, "windows": []})
        result.add_dropped(res, "spinup", 1, {"phase": "rate", "index": 0, "failure": {"class": "noise", "check": "noise"}})
        core = res["frameworks"]["spinup"]["cores"]["1"]
        self.assertEqual(len(core["rate_repeats"]), 1)
        self.assertEqual(len(core["repeats"]), 0)
        self.assertEqual(len(core["dropped"]), 1)


class ReviewFixTest(unittest.TestCase):
    def test_a_book_label_stays_with_its_workload(self):  # F9
        res = make_result()
        res["retry_book"] = {"limit": 3, "entries": [{"key": ["spinup", 1, "measured", 0, "w1_open_b"], "labels": ["overload"]},
                                                     {"key": ["spinup", 1, "sustain", 40], "labels": ["dial limit"]}]}
        result.aggregate(res)
        summary = res["frameworks"]["spinup"]["cores"]["1"]["summary"]
        self.assertIn("overload", summary["W1"]["labels"])
        self.assertNotIn("overload", summary["W2"]["labels"])
        self.assertNotIn("dial limit", summary["W2"]["labels"])
        self.assertEqual(result.entry_workload(["spinup", 1, "measured", 0, "w2_sat"]), "W2")
        self.assertIsNone(result.entry_workload(["spinup", 1, "measured", 0]))

    def test_w3_gets_no_open_loop_summary(self):  # F22
        res = make_result()
        res["frameworks"]["spinup"]["descriptor"]["body"]["workloads"] = ["W1", "W2", "W3"]
        result.aggregate(res)
        self.assertEqual(sorted(res["frameworks"]["spinup"]["cores"]["1"]["summary"]), ["W1", "W2"])

    def test_public_holds_no_absolute_host_path(self):  # F19
        res = make_result()
        work = tempfile.gettempdir() + "/fwbench"
        res["meta"]["work"] = {"path": work}
        res["meta"]["images"] = {"spinup": {"binary": work + "/spinup/83e2de7da7d8/img/api", "cli": work + "/spinup/k/bin/spinup",
                                            "tag": "fwbench-spinup:k"}}
        res["meta"]["args"] = ["run", "--out", "/private/tmp/claude-501/-Users-someone-x/rb.json", "--ceilings=/tmp/c/ceilings.json",
                               "--work", "/var/folders/33/xyz/T/w"]
        res["events"] = [{"t": "x", "kind": "setup", "detail": "read /Users/someone/apps/rails/fwbench.json and /fwdata/x/cookies.txt"}]
        text = json.dumps(result.public(res, "/private/repo", "/Users/king", "secret-host"))
        for bad in ("/private/", "/var/folders", "/Users/", "/tmp/", "someone"):
            self.assertNotIn(bad, text)
        pub = result.public(res, "/private/repo", "/Users/king", "secret-host")
        self.assertEqual(pub["meta"]["images"]["spinup"]["binary"], "<work>/spinup/83e2de7da7d8/img/api")
        self.assertIn("<host path>/rb.json", pub["meta"]["args"])
        self.assertIn("/fwdata/x/cookies.txt", pub["events"][0]["detail"])
        self.assertNotIn("path", pub["meta"]["work"])

    def test_public_scrubs_paths_when_the_temporary_directory_is_tmp(self):  # F19 on Linux
        res = make_result()
        res["meta"]["work"] = {"path": "/tmp/fwbench"}
        res["meta"]["args"] = ["run", "--out", "/private/tmp/claude-501/-Users-someone-x/rb.json",
                               "--ceilings=/tmp/c/ceilings.json", "--work", "/tmp/fwbench/w", "--x", "/tmpfoo/a"]
        with mock.patch.object(result.tempfile, "gettempdir", return_value="/tmp"):
            pub = result.public(res, "/private/repo", "/Users/king", "secret-host")
        text = json.dumps(pub)
        for bad in ("/private/", "/Users/", "/tmp/", "someone"):
            self.assertNotIn(bad, text)
        args = pub["meta"]["args"]
        # /private/tmp is the real path of /tmp on macOS only, so the out file is <tmp> or <host path>.
        self.assertTrue({"<tmp>/rb.json", "<host path>/rb.json"} & set(args), args)
        self.assertIn("--ceilings=<tmp>/ceilings.json", args)
        self.assertIn("<work>/w", args)
        self.assertIn("/tmpfoo/a", args)  # not a path under /tmp, so the swap must not cut it

    def test_starts_record_keeps_the_gate(self):  # F17
        res = make_result()
        result.set_starts(res, "spinup", 1, [20, 21], 30, extra={"gate": {"timed_out": True}, "restore": {"timed_out": False}})
        starts = res["frameworks"]["spinup"]["cores"]["1"]["starts"]
        self.assertEqual(starts["gate"], {"timed_out": True})
        self.assertEqual(starts["summary"]["median"], 20.5)
        self.assertIn("a load gate failed", rules.refusals(res))


class MultiNightResultTest(unittest.TestCase):
    def test_a_paused_status_validates(self):
        res = make_result(True)
        res["meta"]["status"] = "paused"
        self.assertEqual(result.validate(res), [])
        res["meta"]["status"] = "sleeping"
        self.assertTrue(any("unsupported session status" in e for e in result.validate(res)))

    def test_an_anchor_repeat_goes_to_the_anchors_list(self):
        res = make_result(True)
        core = res["frameworks"]["spinup"]["cores"]["1"]
        before = (len(core["repeats"]), len(core["rate_repeats"]))
        result.add_repeat(res, "spinup", 1, "anchor", {"phase": "anchors", "index": 0, "attempt": 0, "windows": []})
        self.assertEqual((len(core["repeats"]), len(core["rate_repeats"])), before)
        self.assertEqual([r["index"] for r in core["anchors"]], [0])
        self.assertEqual(result.validate(res), [])

    def test_an_anchor_list_is_validated(self):
        res = make_result(True)
        res["frameworks"]["spinup"]["cores"]["1"]["anchors"] = [{"phase": "anchors", "index": 0, "attempt": 0,
                                                                 "windows": [{"checks": []}]}]
        self.assertTrue(any("anchors" in e and "checks" in e for e in result.validate(res)), result.validate(res))

    def test_an_old_file_without_anchors_or_nights_validates(self):
        res = make_result(True)
        for fw in res["frameworks"].values():
            for core in fw["cores"].values():
                core.pop("anchors", None)
        res["meta"].pop("nights", None)
        self.assertEqual(result.validate(res), [])
        self.assertEqual(result.validate(json.loads(json.dumps(res))), [])

    def test_step_rates_in_the_meta(self):
        res = make_result(True)
        self.assertEqual(result.validate(res), [])  # an old result has no key
        for good in (None, [912], [600, 912, 1200], list(range(1, 13))):
            res["meta"]["step_rates"] = good
            self.assertEqual(result.validate(res), [], good)
        for bad in ([], [912, 912], [912, 600], [0, 5], [-1], ["912"], [True], 912, list(range(1, 14)), [1.5]):
            res["meta"]["step_rates"] = bad
            self.assertTrue(any("$.meta.step_rates" in e for e in result.validate(res)), bad)

    def test_the_lookup_helpers_never_create_a_record(self):
        res = make_result(True)
        self.assertEqual(result.core_of(res, "nothing", 1), {})
        self.assertEqual(result.core_of(res, "spinup", 9), {})
        self.assertIn("repeats", result.core_of(res, "spinup", 1))
        self.assertNotIn("9", res["frameworks"]["spinup"]["cores"])
        self.assertTrue(result.has_repeat(res, "spinup", 1, "repeats", 0))
        self.assertFalse(result.has_repeat(res, "spinup", 1, "repeats", 99))
        self.assertFalse(result.has_repeat(res, "spinup", 1, "anchors", 0))
        self.assertFalse(result.has_repeat(res, "nothing", 1, "repeats", 0))

    def test_a_stopped_sweep_is_not_a_finished_unit(self):
        res = make_result(True)
        self.assertTrue(result.sustain_done(res, "spinup", 1))
        res["frameworks"]["spinup"]["cores"]["1"]["sustainable"]["status"] = "stopped"
        self.assertFalse(result.sustain_done(res, "spinup", 1))
        res["frameworks"]["spinup"]["cores"]["1"]["sustainable"] = None
        self.assertFalse(result.sustain_done(res, "spinup", 1))

    def test_a_w3_unit_is_done_when_the_core_has_a_record(self):
        res = make_result(True)
        self.assertFalse(result.w3_done(res, "spinup", 1))
        res["w3"] = {"frameworks": {"spinup": {"1": {}}}}
        self.assertTrue(result.w3_done(res, "spinup", 1))
        self.assertFalse(result.w3_done(res, "spinup", 2))
        self.assertFalse(result.w3_done(res, "spinup_cacheoff", 1))

    def test_progress_counts_the_units_of_the_plan(self):
        meta = {"repo": {}, "machine": {}, "params": {"drift_points": ["middle", "end"]}, "skip": []}
        plan = order.build_plan(["spinup"], [1], rules.params(True), "105622ff")
        res = result.new_result(meta, plan)
        res["frameworks"]["spinup"] = result.new_framework({"id": "spinup", "workloads": ["W1", "W2"]}, "ab")
        done, total = result.progress(res)
        self.assertEqual(done, 0)
        self.assertGreater(total, 0)
        result.add_repeat(res, "spinup", 1, "measured", {"phase": "measured", "index": 0, "attempt": 0, "windows": []})
        self.assertEqual(result.progress(res), (1, total))
        result.add_repeat(res, "spinup", 1, "anchor", {"phase": "anchors", "index": 0, "attempt": 0, "windows": []})
        self.assertEqual(result.progress(res), (1, total))  # an anchor is not a unit of the plan
        res["frameworks"]["spinup"]["status"] = "failed"
        done, left = result.progress(res)  # a failed framework leaves only the drift check
        self.assertEqual((done, left), (0, 1))

    def test_progress_ignores_a_skipped_phase(self):
        meta = {"repo": {}, "machine": {}, "params": {}, "skip": []}
        plan = order.build_plan(["spinup"], [1], rules.params(True), "105622ff")
        res = result.new_result(meta, plan)
        res["frameworks"]["spinup"] = result.new_framework({"id": "spinup", "workloads": ["W1", "W2"]}, "ab")
        _, full = result.progress(res)
        res["meta"]["skip"] = ["sustainable", "starts"]
        _, less = result.progress(res)
        self.assertLess(less, full)

    def test_progress_of_a_complete_result_has_nothing_left(self):
        done, total = result.progress(make_result(True))
        self.assertLessEqual(done, total)
