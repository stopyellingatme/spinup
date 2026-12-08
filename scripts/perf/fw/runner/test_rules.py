"""Tests for rates, retries, placement, and labels."""
import copy
import unittest
from . import rules


class SmokeRulesTest(unittest.TestCase):
    def test_the_smoke_profile_is_quick_plus_smoke(self):
        p, q = rules.params(True, smoke=True), rules.params(True)
        self.assertTrue(p.smoke and p.relaxed and p.quick)
        self.assertIsNone(p.roles_retry_tolerance)
        self.assertEqual({**vars_of(p), "smoke": False, "roles_retry_tolerance": q.roles_retry_tolerance},
                         vars_of(q))
        self.assertFalse(rules.params(True).smoke)
        self.assertFalse(rules.params(False).smoke)

    def test_a_smoke_result_is_refused_for_a_baseline(self):
        res = {"meta": {"smoke": True, "status": "complete", "repo": {"sha": "a"}, "machine": {"cpu": "x"}}}
        self.assertIn("smoke run", rules.refusals(res))
        res["meta"]["smoke"] = False
        self.assertNotIn("smoke run", rules.refusals(res))


def vars_of(p):
    import dataclasses
    return dataclasses.asdict(p)


class RulesTest(unittest.TestCase):
    def test_rates_and_windows(self):
        p = rules.params(False)
        frozen = rules.freeze_rates({"W1": [200001], "W2": [5649, 6003]}, 6000, 60000)
        self.assertEqual(frozen["W2"]["B"], 2913)
        self.assertEqual(frozen["W2"]["C"], 4660)
        self.assertTrue(frozen["W2"]["below_A"])
        self.assertEqual(frozen["W1"]["B"], 60000)
        self.assertTrue(frozen["W1"]["B_capped"])
        self.assertEqual(rules.rate_a_suggestion([5649, 6003]), 2800)
        self.assertIsNone(rules.rate_a_suggestion([]))
        for rate, seconds in [(2000, 30), (500, 60), (250, 120), (83, 120)]:
            self.assertEqual(rules.open_window_s(rate, p), seconds)
        self.assertFalse(rules.p999_shown(9999))
        self.assertTrue(rules.p999_shown(10000))
        self.assertEqual(rules.open_window_s(500, rules.params(True)), 5)
        self.assertEqual([w["name"] for w in rules.windows_for("rate", None, ["W1", "W2"], p)], ["w1_sat", "w2_sat"])
        self.assertNotIn("w2_open_a", [w["name"] for w in rules.windows_for("measured", frozen, ["W2"], p)])
        frozen = rules.freeze_rates({"W1": [100], "W2": [6000]}, 2000, 60000)
        self.assertEqual([w["name"] for w in rules.windows_for("measured", frozen, ["W1", "W2"], p)],
                         ["w1_sat", "w2_sat", "w2_open_a", "w2_open_b", "w2_open_c", "w1_open_b"])
        frozen["W2"]["A"] = None
        self.assertEqual(len(rules.windows_for("measured", frozen, ["W2"], p)), 3)
        self.assertEqual(rules.ceiling_for({"W2": {"2": 99}}, "W2", 2), 99)
        self.assertIsNone(rules.ceiling_for(None, "W2", 2))
        self.assertIsNone(rules.ceiling_for({"W2": {}}, "W2", 2))

    def test_sweep(self):
        self.assertEqual([s["pct"] for s in rules.sweep_steps(1000, rules.params(False))], list(range(10, 121, 10)))
        steps = [{"pct": 10, "rate": 100, "passed": True}, {"pct": 20, "rate": 200, "passed": False}, {"pct": 30, "rate": 300, "passed": True}]
        self.assertEqual(rules.sustainable(steps)["rate"], 100)
        self.assertEqual(rules.sustainable(steps)["stopped_at_pct"], 20)
        self.assertTrue(rules.sustainable(steps[:1])["all_passed"])
        self.assertIsNone(rules.sustainable(steps[1:])["rate"])
        lg = {"latency_ms": {"p99": 99}, "errors": 0, "overload": False}
        self.assertTrue(rules.step_passes(lg))
        for bad in [None, dict(lg, errors=1), dict(lg, overload=True), dict(lg, latency_ms={"p99": 100})]:
            self.assertFalse(rules.step_passes(bad))
        self.assertEqual(rules.sweep_winner([{"score": 5, "connections": 8}, {"score": 5, "connections": 4}]), 1)
        self.assertIsNone(rules.sweep_winner([{"score": 0}]))
        self.assertTrue(rules.winner_holds(100, 105))
        self.assertFalse(rules.winner_holds(100, 105.1))

    def test_warmup_placement_scaling(self):
        p = rules.params(False)
        self.assertEqual(rules.warmup_next([100] * 12, p), ("more", 4))
        self.assertEqual(rules.warmup_next([100] * 16, p), ("settled", 0))
        self.assertEqual(rules.warmup_next([100] * 20 + [50, 50], p), ("more", 6))
        self.assertEqual(rules.warmup_next([100] * 34 + [50, 50], p), ("not settled", 0))
        self.assertEqual(rules.time_to_steady([1, 8, 9, 10], 5, 10), 15)
        self.assertIsNone(rules.time_to_steady([1], 5, 10))
        for i in range(4):
            self.assertEqual(rules.app_cpus([6, 7], 1, i), [6 + i % 2])
            self.assertEqual(rules.app_cpus([6, 7], 2, i), [6, 7])
        self.assertEqual(rules.placement_name([6, 7], [7]), "B")
        self.assertEqual(rules.placement_name([6, 7], [6, 7]), "AB")
        self.assertTrue(rules.scaling(100, 149)["flag"])
        self.assertFalse(rules.scaling(100, 150)["flag"])
        self.assertTrue(rules.needs_reseed(0, 50, 100))

    def test_labels_and_precedence(self):
        facts = {"app_share": .9, "pg_share": .69, "lg_share": .69, "rps": 70}
        self.assertEqual(rules.window_labels(facts, {}, "closed", None), ["CPU bound"])
        self.assertNotIn("CPU bound", rules.window_labels(facts, {}, "open", None))
        self.assertIn("limited by load generator or PostgreSQL", rules.window_labels(facts, {}, "open", 100))
        cases = [("app_share", .89, "pool or I/O limited"), ("pg_share", .7, "limited by load generator or PostgreSQL"),
                 ("lg_share", .7, "limited by load generator or PostgreSQL"), ("non_app_share", .05, "non-app share"),
                 ("max_backend_cores", .95, "PostgreSQL backend limit"), ("wal_bytes_per_req", 101, "writes on each request")]
        for key, value, label in cases:
            self.assertIn(label, rules.window_labels(dict(facts, **{key: value}), {}, "closed", None))
        self.assertEqual(rules.first_failure({"dial": False, "memory": False, "noise": False}), {"check": "noise", "class": "noise"})
        self.assertIsNone(rules.first_failure({"noise": True}))
        windows = [{"mode": "closed", "labels": ["CPU bound"]}]
        self.assertEqual(rules.row_labels(windows, 4, ["custom topology"], [], ["not settled"], True, True),
                         [x for x in rules.LABELS if x in ["CPU bound", "custom topology", "preliminary", "writes on each request", "warm-up not settled", "rate capped by load generator"]])
        self.assertNotIn("CPU bound", rules.row_labels(windows + [{"mode": "closed", "labels": []}], 5, [], [], [], False, False))

    def test_retries(self):
        for cls, check, retry, last in [("noise", "noise", "rerun_repeat", "stop_session"),
                ("memory", "memory", "rerun_repeat", "keep_with_label:memory limit"),
                ("app", "app_alive", "rerun_repeat", "stop_framework"),
                ("harness", "harness", "rerun_window", "stop_session"),
                ("window", "dial", "rerun_window", "keep_with_label:dial limit"),
                ("window", "overload", "rerun_window", "keep_with_label:overload")]:
            book = rules.RetryBook()
            failure = {"class": cls, "check": check}
            for _ in range(3):
                self.assertEqual(book.on_failure(("app", 1, "measured", 0), failure, True), retry)
            self.assertEqual(book.on_failure(("app", 1, "measured", 0), failure, True), last)
            self.assertEqual(book.on_failure(("other", 1, "measured", 0), failure, False), "keep")
            self.assertTrue(book.to_json())
        self.assertEqual(rules.RetryBook().on_failure((), None, True), "keep")

    def test_refusals(self):
        clean = {"meta": {"status": "complete", "repo": {"sha": "abcd", "dirty": False}, "machine": {"cpu": "test"}}, "frameworks": {}}
        self.assertEqual(rules.refusals(clean), [])
        for key, value, message in [("quick", True, "quick run"), ("layout_relaxed", True, "relaxed host checks"),
                ("stop_reason", "test", "session not complete")]:
            bad = copy.deepcopy(clean)
            bad["meta"][key] = value
            self.assertIn(message, rules.refusals(bad))
        bad = copy.deepcopy(clean)
        bad["frameworks"] = {"app": {"cores": {"1": {"dropped": [{"window_record": {"checks": {"noise": False}, "gate": {"timed_out": True}}}]}}}}
        self.assertIn("a load gate failed", rules.refusals(bad))
        self.assertIn("a window failed a noise check", rules.refusals(bad))


class BoundaryRulesTest(unittest.TestCase):
    def test_exact_label_order(self):
        self.assertEqual(rules.LABELS, ("CPU bound", "pool or I/O limited", "limited by load generator or PostgreSQL",
            "custom topology", "preliminary", "memory limit", "non-app share", "PostgreSQL backend limit",
            "dial limit", "overload", "writes on each request", "warm-up not settled", "rate capped by load generator", "cross-check failed"))
        for pg, lg in [(.7, .1), (.1, .7)]:
            labels = rules.window_labels({"app_share": .99, "pg_share": pg, "lg_share": lg}, {}, "closed", None)
            self.assertNotIn("CPU bound", labels)
        self.assertNotIn("preliminary", rules.row_labels([], 5, [], [], [], False, False))

    def test_failure_precedence_and_independent_keys(self):
        checks = {key: False for key in rules.CHECK_CLASSES}
        for key in rules.CHECK_CLASSES:
            failure = rules.first_failure(checks)
            self.assertEqual(failure["check"], key)
            checks[key] = True
        book = rules.RetryBook(1)
        failure = {"class": "window", "check": "dial"}
        a, b = ("app", 1, "measured", 0, "a"), ("app", 1, "measured", 0, "b")
        self.assertEqual(book.on_failure(a, failure, True), "rerun_window")
        self.assertEqual(book.on_failure(b, failure, True), "rerun_window")
        self.assertEqual(book.on_failure(a, failure, True), "keep_with_label:dial limit")
        record = book.to_json()
        record["entries"][0]["labels"].clear()
        self.assertEqual(book.to_json()["entries"][0]["labels"], ["dial limit"])
        self.assertEqual(book.on_failure(a, {"class": "conformance", "check": "conformance"}, False), "stop_framework")

    def test_all_refusals(self):
        clean = {"meta": {"status": "complete", "repo": {"sha": "abc", "dirty": False}, "machine": {"cpu": "test"}}, "frameworks": {}}
        for field, value, expected in [("repo", {"sha": "abc", "dirty": True}, "dirty tree"),
                ("machine", {}, "no commit or no CPU name"), ("preflight", {"relaxed": True}, "relaxed host checks"),
                ("preflight", {"allowed_containers": ["other"]}, "relaxed host checks")]:
            res = copy.deepcopy(clean)
            res["meta"][field] = value
            self.assertIn(expected, rules.refusals(res))
        for check in ("calibration", "noise", "placement", "gate"):
            res = copy.deepcopy(clean)
            res["events"] = [{"window_record": {"checks": {check: False}, "failure": None}}]
            message = "a load gate failed" if check == "gate" else "a window failed a noise check"
            self.assertIn(message, rules.refusals(res))
        res = copy.deepcopy(clean)
        res["frameworks"]["spinup_cacheoff"] = {"descriptor": {"body": {"variant": "cacheoff"}}}
        self.assertIn("cache-off proof missing", rules.refusals(res))
        res["meta"]["images"] = {"spinup_cacheoff": {"proof": {"passed": True}}}
        self.assertNotIn("cache-off proof missing", rules.refusals(res))

    def test_quick_parameters_and_cap(self):
        p = rules.params(True)
        self.assertEqual((p.repeats, p.rate_repeats, p.max_reruns, p.start_samples), (1, 1, 0, 3))
        self.assertFalse(p.strict)
        self.assertEqual(rules.warmup_next([100, 100], p), ("more", 2))
        self.assertEqual(rules.warmup_next([100]*4, p), ("settled", 0))
        self.assertEqual(rules.warmup_next([100, 100, 100, 50], p), ("not settled", 0))
        frozen = rules.freeze_rates({"W2": [200000]}, 100000, 60000)
        for w in rules.windows_for("measured", frozen, ["W2"], p):
            if w["mode"] == "open":
                self.assertLessEqual(w["target_rate"], 60000)
                self.assertTrue(w["capped"])
