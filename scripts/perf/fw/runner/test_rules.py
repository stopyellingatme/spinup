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

    def test_fixed_steps(self):
        steps = rules.fixed_steps((912, 1200), 2000)
        self.assertEqual([(s["rate"], s["pct"], s["fixed"]) for s in steps], [(912, 45.6, True), (1200, 60.0, True)])
        self.assertEqual(rules.fixed_steps((1,), 3)[0]["pct"], 33.3)
        done = [dict(s, passed=True) for s in steps]
        self.assertEqual(rules.sustainable(done), {"rate": 1200, "pct": 60.0, "stopped_at_pct": None, "all_passed": True,
                                                   "note": "one run", "fixed": True, "stopped_at_rate": None})
        done[1]["passed"] = False
        got = rules.sustainable(done)
        self.assertEqual((got["rate"], got["stopped_at_rate"], got["fixed"]), (912, 1200, True))
        self.assertNotIn("fixed", rules.sustainable([{"pct": 10, "rate": 100, "passed": True}]))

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
        for cls, check, retry, last in [("noise", "noise", "rerun_window", "defer"),
                ("memory", "memory", "rerun_repeat", "keep_with_label:memory limit"),
                ("app", "app_alive", "rerun_repeat", "stop_framework"),
                ("harness", "harness", "rerun_window", "defer"),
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
            "dial limit", "overload", "writes on each request", "warm-up not settled", "rate capped by load generator", "cross-check failed",
            "no sweep winner", "no sweep (control)", "winner check failed"))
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


class EarlyOverloadTest(unittest.TestCase):
    """ADR 0042 Amendment I: the overload flag stops a window early, and that is not noise."""

    SHORT = "the host noise sampler took too few samples: 12 samples, and the window needs at least 15"

    def record(self, **lg):
        facts = {"app_cores": .99, "pg_cores": .17, "lg_cores": .07, "non_app_share": 0, "app_cpuset_seen": ["1"],
                 "samples": 18, "first_after_start_s": .9, "last_before_end_s": .6, "gap_min_s": .99, "gap_max_s": 1.01}
        checks = {k: True for k in rules.CHECK_CLASSES} | {"noise": False, "placement": False, "overload": False}
        return {"mode": "open", "length_s": 30, "lg": {"overload": True, "duration_s": 18.5} | lg, "facts": facts,
                "burn": {"nproc": 1, "cpuset": "1", "cores_used": 1.0}, "checks": checks,
                "noise": {"error": self.SHORT, "values": [4.0] * 12}, "failure": {"check": "noise", "class": "noise"}}

    def test_an_early_stop_is_an_overload_and_not_noise(self):
        rec = rules.early_overload(self.record(), "1")
        self.assertEqual(rec["failure"], {"check": "overload", "class": "window"})
        self.assertTrue(rec["checks"]["noise"] and rec["checks"]["placement"])
        self.assertEqual(rec["early_overload"], {"duration_s": 18.5})

    def test_real_noise_and_lost_evidence_still_fail(self):
        changes = [("noise", lambda r: r["noise"].update(values=[4.0] * 9 + [11.0] * 3)),
                   ("noise", lambda r: r["noise"].update(values=[4.0] * 8)),
                   ("noise", lambda r: r["noise"].update(error="the host noise sampler failed: OSError")),
                   ("placement", lambda r: r["facts"].update(samples=14)),
                   ("placement", lambda r: r["facts"].update(gap_max_s=2.6)),
                   ("placement", lambda r: r["facts"].update(app_cores=1.06)),
                   ("placement", lambda r: r["facts"].update(app_cpuset_seen=["1", "2"])),
                   ("placement", lambda r: r["facts"].update(pg_cores=None)),
                   ("placement", lambda r: r["burn"].update(cores_used=.9))]
        for check, change in changes:
            with self.subTest(check=check, change=changes.index((check, change))):
                rec = self.record()
                change(rec)
                self.assertEqual(rules.early_overload(rec, "1")["failure"], {"check": check, "class": "noise"})

    def test_every_other_window_stays_as_it_is(self):
        for lg in ({"overload": False}, {"duration_s": 30.0}, {"duration_s": 0}):
            with self.subTest(lg=lg):
                rec = self.record(**lg)
                self.assertEqual(rules.early_overload(rec, "1"), self.record(**lg))
        closed = self.record() | {"mode": "closed"}
        self.assertEqual(rules.early_overload(closed, "1")["failure"], {"check": "noise", "class": "noise"})


class RetryBookJsonTest(unittest.TestCase):
    def test_a_book_survives_a_round_trip(self):
        book = rules.RetryBook(2)
        book.on_failure(("fakeapp", 1, "measured", 0), {"class": "window", "check": "gate"}, True)
        book.on_failure(("fakeapp", 1, "measured", 0), {"class": "noise", "check": "noise"}, True)
        again = rules.RetryBook.from_json(book.to_json())
        self.assertEqual(again.limit, 2)
        self.assertEqual(again.to_json(), book.to_json())
        self.assertEqual(again.entries[("fakeapp", 1, "measured", 0)]["reruns"], 2)

    def test_a_resumed_book_keeps_the_reruns_that_were_spent(self):
        book = rules.RetryBook(1)
        key = ("fakeapp", 1, "measured", 0)
        self.assertEqual(book.on_failure(key, {"class": "noise", "check": "noise"}, True), "rerun_window")
        again = rules.RetryBook.from_json(book.to_json())
        self.assertEqual(again.on_failure(key, {"class": "noise", "check": "noise"}, True), "defer")

    def test_no_data_gives_an_empty_book(self):
        for data in (None, {}):
            book = rules.RetryBook.from_json(data)
            self.assertEqual((book.limit, book.entries), (3, {}))
        self.assertEqual(rules.RetryBook.from_json(None, 5).limit, 5)
        self.assertEqual(rules.RetryBook.from_json({"limit": 2}, 4).limit, 4)


class AnchorDriftTest(unittest.TestCase):
    def test_a_small_change_passes(self):
        rows = rules.anchor_drift({1: {"rps": 1000, "app_us": 900}, 2: {"rps": 1020, "app_us": 880}}, 50)
        self.assertEqual([r["night"] for r in rows], [1, 2])
        self.assertEqual(rows[0]["diff_pct"], 0)
        self.assertAlmostEqual(rows[1]["diff_pct"], 2.0)
        self.assertEqual((rows[1]["flag_spread"], rows[1]["flag_tolerance"]), (False, False))
        self.assertEqual(rows[1]["app_us"], 880)

    def test_a_change_above_the_spread_and_the_tolerance_flags_both(self):
        rows = rules.anchor_drift({1: {"rps": 1000}, 2: {"rps": 900}}, 20)
        self.assertEqual((rows[1]["flag_spread"], rows[1]["flag_tolerance"]), (True, True))
        self.assertAlmostEqual(rows[1]["diff_pct"], -10.0)

    def test_the_two_flags_are_separate(self):
        rows = rules.anchor_drift({1: {"rps": 1000}, 2: {"rps": 1040}}, 10)
        self.assertEqual((rows[1]["flag_spread"], rows[1]["flag_tolerance"]), (True, False))
        rows = rules.anchor_drift({1: {"rps": 1000}, 2: {"rps": 1040}}, 10, tolerance=.03)
        self.assertTrue(rows[1]["flag_tolerance"])

    def test_the_tolerance_is_a_fraction_of_night_1(self):
        self.assertFalse(rules.anchor_drift({1: {"rps": 1000}, 2: {"rps": 1049}}, None)[1]["flag_tolerance"])
        self.assertTrue(rules.anchor_drift({1: {"rps": 1000}, 2: {"rps": 1051}}, None)[1]["flag_tolerance"])

    def test_no_spread_leaves_that_flag_open(self):
        rows = rules.anchor_drift({1: {"rps": 1000}, 2: {"rps": 1100}}, None)
        self.assertIsNone(rows[1]["flag_spread"])
        self.assertTrue(rows[1]["flag_tolerance"])

    def test_no_night_1_value_leaves_every_flag_open(self):
        rows = rules.anchor_drift({2: {"rps": 1100}, 3: {"rps": 1000}}, 10)
        for row in rows:
            self.assertEqual((row["diff_pct"], row["flag_spread"], row["flag_tolerance"]), (None, None, None))


def anchor_window(rps, workload="W2", status="kept", mode="closed"):
    return {"mode": mode, "status": status, "workload": workload, "facts": {"rps": rps, "app_us_per_req": 100}}


def night_result(rps_by_night, spread=(1000, 1010), nights=2, **overrides):
    """A small multi-night result: one framework, one core count, one anchor repeat for each night."""
    anchors = [{"phase": "anchors", "index": 2 * (n - 1), "windows": [anchor_window(rps)]}
               for n, rps in sorted(rps_by_night.items())]
    saturation = {"n": 2, "min": spread[0], "max": spread[1]} if spread else {"n": 1}
    recs = [{"n": n, "status": "complete", "harness_sha": "abc", "dirty": False,
             "calibration": None if n == 1 else {"max_diff_pct": 1.0, "offenders": []}} for n in range(1, nights + 1)]
    res = {"meta": {"status": "complete", "repo": {"sha": "abc", "dirty": False}, "machine": {"cpu": "test"},
                    "nights": recs, "anchors": {"ids": ["fakeapp"]}, "tolerance": .03},
           "frameworks": {"fakeapp": {"cores": {"1": {"anchors": anchors, "summary": {"W2": {"saturation": saturation}}}}}}}
    for key, value in overrides.items():
        res["meta"][key] = value
    return res


class NightRefusalTest(unittest.TestCase):
    def texts(self, res):
        return rules.refusals(res)

    def test_a_clean_two_night_result_has_no_refusal(self):
        self.assertEqual(self.texts(night_result({1: 1000, 2: 1010})), [])

    def test_a_one_night_result_has_no_new_refusal(self):
        clean = {"meta": {"status": "complete", "repo": {"sha": "abc", "dirty": False}, "machine": {"cpu": "test"}}, "frameworks": {}}
        self.assertEqual(rules.refusals(clean), [])
        one = night_result({1: 1000}, nights=1)
        one["meta"].pop("anchors")
        self.assertEqual(rules.refusals(one), [])
        one["meta"]["nights"] = []
        self.assertEqual(rules.refusals(one), [])

    def test_a_night_on_a_dirty_tree_is_refused(self):
        res = night_result({1: 1000, 2: 1010})
        res["meta"]["nights"][1]["dirty"] = True
        self.assertIn("a night ran on a dirty tree", self.texts(res))

    def test_a_changed_harness_commit_is_refused(self):
        res = night_result({1: 1000, 2: 1010})
        res["meta"]["nights"][1]["harness_sha"] = "def"
        self.assertIn("the harness commit changed between nights", self.texts(res))

    def test_a_missing_calibration_is_refused(self):
        res = night_result({1: 1000, 2: 1010})
        res["meta"]["nights"][1]["calibration"] = None
        self.assertIn("night 2 has no calibration against night 1", self.texts(res))

    def test_a_failed_calibration_is_refused(self):
        res = night_result({1: 1000, 2: 1010})
        res["meta"]["nights"][1]["calibration"] = {"max_diff_pct": 4.0, "offenders": []}
        self.assertTrue(any("did not pass the calibration against night 1" in t for t in self.texts(res)))
        res["meta"]["nights"][1]["calibration"] = {"max_diff_pct": 1.0, "offenders": [3]}
        self.assertTrue(any("did not pass the calibration against night 1" in t for t in self.texts(res)))
        res["meta"]["nights"][1]["calibration"] = {"max_diff_pct": 2.9, "offenders": []}
        self.assertFalse(any("calibration" in t for t in self.texts(res)))
        res["meta"]["nights"][1]["reference"] = {"ms": {}, "readings": 16, "max_diff_pct": 5.2}
        self.assertTrue(any("reference of night 2" in t for t in self.texts(res)))
        res["meta"]["nights"][1]["reference"] = {"ms": {}, "readings": 16, "max_diff_pct": 2.3}
        self.assertFalse(any("reference" in t for t in self.texts(res)))

    def test_the_night_reference_is_the_median_of_the_anchor_calibrations(self):
        def rep(*pairs):
            return {"windows": [{"calib_before": {"ms": {"1": a, "2": 100}}, "calib_after": {"ms": {"1": b, "2": 100}}} for a, b in pairs]}

        reps = [rep((101, 103), (102, 104)), rep((102, 103), (150, 102))]
        self.assertEqual(rules.night_reference(reps, {1: 100, 2: 100}, [1, 2]),
                         {"ms": {"1": 102.5, "2": 100}, "readings": 8, "max_diff_pct": 2.5})
        self.assertIsNone(rules.night_reference(reps[:1], {1: 100, 2: 100}, [1, 2]))
        self.assertIsNone(rules.night_reference(reps, {1: 100, 2: 100, 3: 100}, [1, 2, 3]))
        self.assertIsNone(rules.night_reference([], {1: 100}, [1]))

    def test_a_changed_dataset_digest_or_expect_hash_is_refused(self):
        for key, text in (("seed_digests", "the dataset digest of fakeapp differs between nights"),
                          ("expect_sha256", "the expect hash of fakeapp differs between nights")):
            res = night_result({1: 1000, 2: 1010})
            res["meta"]["nights"][0][key] = {"fakeapp": "aa"}
            res["meta"]["nights"][1][key] = {"fakeapp": "aa"}
            self.assertNotIn(text, self.texts(res))
            res["meta"]["nights"][1][key] = {"fakeapp": "bb"}
            self.assertIn(text, self.texts(res))

    def test_anchor_drift_above_the_tolerance_is_refused(self):
        res = night_result({1: 1000, 2: 920})
        texts = self.texts(res)
        self.assertIn("anchor drift between nights: fakeapp c1 W2 night 2 differs by 8.0 percent", texts)
        self.assertEqual(self.texts(night_result({1: 1000, 2: 1040})), [])

    def test_a_dropped_anchor_window_is_not_compared(self):
        res = night_result({1: 1000, 2: 500})
        res["frameworks"]["fakeapp"]["cores"]["1"]["anchors"][1]["windows"][0]["status"] = "dropped"
        self.assertEqual(self.texts(res), [])

    def test_several_nights_without_anchors_are_refused(self):
        res = night_result({1: 1000, 2: 1010})
        res["meta"]["anchors"] = {"ids": []}
        self.assertIn("a session over several nights needs anchors", self.texts(res))

    def test_night_of_reads_the_field_or_the_index(self):
        self.assertEqual(rules.night_of({"night": 3, "index": 0}), 3)
        self.assertEqual([rules.night_of({"index": i}) for i in (0, 1, 2, 3, 4)], [1, 1, 2, 2, 3])

    def test_the_anchor_table_uses_the_saturation_spread(self):
        table = rules.anchor_table(night_result({1: 1000, 2: 1030}, spread=(1000, 1010)))
        self.assertEqual([(f, c, w) for f, c, w, _ in table], [("fakeapp", "1", "W2")])
        self.assertTrue(table[0][3][1]["flag_spread"])
        table = rules.anchor_table(night_result({1: 1000, 2: 1030}, spread=None))
        self.assertIsNone(table[0][3][1]["flag_spread"])
