"""Winner settings and the W2 saturation ratio check, without real containers."""

import copy
import tempfile
import unittest
from unittest import mock

from fw.harness.fwlib import HarnessError
from fw.runner import descriptor, fwbench, fwreport, protocol, result, rules
from fw.runner.test_session import limit_units, load, make, run_guarded


def with_winners(d):
    d = copy.deepcopy(d)
    d["sweep"] = {c: [{"id": "p" + c, "connections": n, "knobs": {"POOL": str(n), "TUNED": c}}]
                  for c, n in (("1", 8), ("2", 12))}
    d["winner"] = {c: {"point": "p" + c, "score": 80, "saturation": 100} for c in ("1", "2")}
    return d


class WinnerSettingsTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        real_load = descriptor.load
        self.patch = mock.patch.object(descriptor, "load", side_effect=lambda *a, **kw: with_winners(real_load(*a, **kw)))
        self.patch.start()
        self.addCleanup(self.patch.stop)

    def observe_starts(self, s, st):
        observed = {}
        base = s.base

        def configure():
            base()
            for name in ("repeat", "sustain", "starts", "w3"):
                original = getattr(s.proto, name)

                def observe(*args, _name=name, _original=original, **kw):
                    before = len(st["calls"])
                    value = _original(*args, **kw)
                    phase = args[2] if _name == "repeat" else _name
                    calls = [c for c in st["calls"][before:] if c[:1] == ["run"] and "fwbench-app" in c]
                    observed.setdefault(phase, []).extend(calls)
                    return value

                setattr(s.proto, name, observe)

        s.base = configure
        return observed

    def assert_settings(self, observed, default=False):
        for phase, calls in observed.items():
            self.assertTrue(calls, phase)
            for call in calls:
                env = dict(call[i + 1].split("=", 1) for i, item in enumerate(call) if item == "-e")
                core = env["GOMAXPROCS"]
                self.assertEqual(env["POOL"], "20" if default else {"1": "8", "2": "12"}[core], phase)
                self.assertEqual(env.get("TUNED"), None if default else core, phase)

    def test_run_and_resume_apply_winners_to_every_phase(self):
        s, st = make(self.tmp.name, anchors=["fakeapp"])
        first = self.observe_starts(s, st)
        limit_units(s, 4)
        self.assertEqual(run_guarded(s)[0], 4)
        s2, _ = make(self.tmp.name, anchors=["fakeapp"], shared=(st, s.clock), resume=True)
        later = self.observe_starts(s2, st)
        self.assertEqual(run_guarded(s2)[0], 0)
        self.assert_settings(first)
        self.assert_settings(later)
        self.assertEqual(set(first) | set(later), {"precheck", "anchor", "rate", "measured", "sustain", "starts", "w3"})
        res = load(s2)
        self.assertEqual(res["meta"]["knobs"], "winner")
        for c, n in (("1", 8), ("2", 12)):
            self.assertEqual(res["frameworks"]["fakeapp"]["cores"][c]["applied"],
                             {"point": "p" + c, "knobs": {"POOL": str(n), "TUNED": c}, "connections": n, "source": "winner"})
        text = fwreport.build(res)
        self.assertIn('"POOL":"8"', text.replace(" ", ""))
        self.assertIn('"POOL":"12"', text.replace(" ", ""))

    def test_default_knobs_and_resume_mismatch(self):
        s, st = make(self.tmp.name)
        s.a.default_knobs = True
        observed = self.observe_starts(s, st)
        limit_units(s, 3)
        self.assertEqual(run_guarded(s)[0], 4)
        self.assert_settings(observed, default=True)
        before = s.out_path.read_bytes()
        s2, _ = make(self.tmp.name, shared=(st, s.clock), resume=True)
        rc, _ = run_guarded(s2)
        self.assertIsInstance(rc, HarnessError)
        self.assertIn("knobs", str(rc))
        self.assertIn("\nTry:", str(rc))
        self.assertEqual(s.out_path.read_bytes(), before)
        s2.a.default_knobs = True
        observed = self.observe_starts(s2, st)
        self.assertEqual(run_guarded(s2)[0], 0)
        self.assert_settings(observed, default=True)
        applied = load(s2)["frameworks"]["fakeapp"]["cores"]["1"]["applied"]
        self.assertEqual(applied, {"point": None, "knobs": {"POOL": "20"}, "connections": 20, "source": "default"})

    def test_sweep_ignores_a_descriptor_winner(self):
        s, st = make(self.tmp.name, cores=(1,))
        original = s._load_inputs

        def inputs(sha):
            original(sha)
            s.descs["fakeapp"]["sweep"]["1"].append({"id": "other", "connections": 4, "knobs": {"POOL": "4"}})

        s._load_inputs = inputs
        self.assertEqual(s.sweep(), 0)
        self.assertEqual(s.proto.points, {})
        calls = [c for c in st["calls"] if c[:1] == ["run"] and "fwbench-app" in c]
        self.assertTrue(any("POOL=20" in c and "TUNED=1" not in c for c in calls))
        self.assertTrue(any("POOL=8" in c and "TUNED=1" in c for c in calls))
        self.assertTrue(any("POOL=4" in c and "TUNED=1" not in c for c in calls))

    def test_resume_cli_uses_the_stored_choice(self):
        s, _ = make(self.tmp.name)
        s.init()
        s.res["meta"].update(args=["run", "--default-knobs"], knobs="default")
        s.write()
        argv = ["run", "--resume", str(s.out_path)]
        merged = fwbench.merge_resume(fwbench.parser().parse_args(argv), argv)
        self.assertTrue(merged.default_knobs)
        argv.append("--default-knobs")
        self.assertTrue(fwbench.merge_resume(fwbench.parser().parse_args(argv), argv).default_knobs)
        s.res["meta"]["knobs"] = "winner"
        s.write()
        with self.assertRaises(HarnessError) as ctx:
            fwbench.merge_resume(fwbench.parser().parse_args(argv), argv)
        self.assertIn("\nTry:", str(ctx.exception))


class WinnerCheckTest(unittest.TestCase):
    def make_check(self, tmp):
        s, _ = make(tmp, cores=(1,))
        s.init()
        base = with_winners(s.descs["fakeapp"])
        s.descs = {fid: dict(copy.deepcopy(base), id=fid) for fid in ("spinup", "fakeapp")}
        s.descs["fakeapp"]["winner"]["1"]["saturation"] = 50
        s.res["frameworks"] = {fid: result.new_framework(descriptor.public(d), "test") for fid, d in s.descs.items()}
        s.proto = mock.Mock(stopped=set())
        for fid, values in (("spinup", [90, 100, 110]), ("fakeapp", [40, 50, 60])):
            windows = [{"mode": "closed", "status": "kept", "workload": "W2", "facts": {"rps": n}} for n in values]
            windows += [{"mode": mode, "status": status, "workload": "W2", "facts": {"rps": 9999}}
                        for mode, status in (("closed", "dropped"), ("open", "kept"))]
            result.add_repeat(s.res, fid, 1, "rate", {"windows": windows})
        return s

    def test_ratio_boundary(self):
        for now, passed in ((.5, True), (.525, True), (.475, True), (.526, False), (.474, False)):
            self.assertEqual(rules.ratio_holds(.5, now), passed)
        self.assertFalse(rules.ratio_holds(0, 1))

    def test_pass_fail_labels_and_check_only_at_freeze(self):
        for saturation, passed in ((50, True), (40, False)):
            with self.subTest(passed=passed), tempfile.TemporaryDirectory() as tmp:
                s = self.make_check(tmp)
                s.descs["fakeapp"]["winner"]["1"]["saturation"] = saturation
                s.freeze()
                check = load(s)["winner_check"]["fakeapp"]["1"]
                self.assertEqual(check["passed"], passed)
                self.assertEqual(check["point"], "p1")
                self.assertEqual(check["ref_ratio"], saturation / 100)
                self.assertEqual(check["main_ratio"], .5)
                self.assertAlmostEqual(check["diff"], 0 if passed else .25)
                # Full records for aggregation and report tests come from the fake session.
                other, _ = make(tmp)
                self.assertEqual(run_guarded(other)[0], 0)
                other.res["winner_check"] = s.res["winner_check"]
                result.aggregate(other.res)
                labels = other.res["frameworks"]["fakeapp"]["cores"]["1"]["summary"]["W2"]["labels"]
                self.assertEqual("winner check failed" in labels, not passed)
                text = fwreport.build(other.res)
                self.assertIn("## Winner check", text)
                self.assertIn("| Framework | Cores | Point | Reference ratio | Main ratio | Difference (percent) | Passed |", text)
                self.assertIn("| fakeapp | 1 | p1 |", text)
                self.assertEqual(len([n for n in s.res["meta"]["label_notes"] if n.startswith("winner check:")]), 1)
                notes = list(s.res["meta"]["label_notes"])
                saved = copy.deepcopy(s.res["winner_check"])
                s.night = 2
                with mock.patch.object(s, "sat_values", side_effect=AssertionError("already frozen")):
                    s.freeze()
                self.assertEqual(s.res["winner_check"], saved)
                self.assertEqual(s.res["meta"]["label_notes"], notes)

    def test_no_check_reasons(self):
        cases = [
            ("reference", lambda s: None, "spinup"),
            ("no sweep winner", lambda s: s.descs["fakeapp"].update(winner=None), "fakeapp"),
            ("no sweep winner", lambda s: s.descs["fakeapp"]["winner"].pop("1"), "fakeapp"),
            ("winner has no saturation", lambda s: s.descs["fakeapp"]["winner"]["1"].pop("saturation"), "fakeapp"),
            ("spinup is not in the session", lambda s: s.descs.pop("spinup"), "fakeapp"),
            ("spinup has no winner saturation", lambda s: s.descs["spinup"].update(winner=None), "fakeapp"),
            ("spinup has no winner saturation", lambda s: s.descs["spinup"]["winner"]["1"].pop("saturation"), "fakeapp"),
            ("no kept W2 saturation for fakeapp", lambda s: s.res["frameworks"]["fakeapp"]["cores"]["1"].update(rate_repeats=[]), "fakeapp"),
            ("no kept W2 saturation for spinup", lambda s: s.res["frameworks"]["spinup"]["cores"]["1"].update(rate_repeats=[]), "fakeapp"),
            ("--default-knobs", lambda s: s.res["meta"].update(knobs="default"), "fakeapp"),
            ("--skip winner", lambda s: s.a.skip.append("winner"), "fakeapp"),
        ]
        with tempfile.TemporaryDirectory() as tmp:
            full, _ = make(tmp)
            self.assertEqual(run_guarded(full)[0], 0)
        for reason, change, fid in cases:
            with self.subTest(reason=reason), tempfile.TemporaryDirectory() as tmp:
                s = self.make_check(tmp)
                change(s)
                s.freeze()
                check = s.res["winner_check"][fid]["1"]
                self.assertEqual(check["reason"], reason)
                self.assertIsNone(check["passed"])
                self.assertIsNone(check["diff"])
                self.assertIn(reason, s.res["meta"]["label_notes"][-1])
                full.res["winner_check"] = s.res["winner_check"]
                result.aggregate(full.res)
                labels = full.res["frameworks"]["fakeapp"]["cores"]["1"]["summary"]["W2"]["labels"]
                self.assertNotIn("winner check failed", labels)

    def test_no_winner_and_control_labels(self):
        for default, static, expected in ((False, [], "no sweep winner"),
                                          (False, ["no sweep (control)"], "no sweep (control)"),
                                          (False, ["no sweep (other control)"], "no sweep (other control)"),
                                          (True, [], None)):
            with self.subTest(default=default, static=static), tempfile.TemporaryDirectory() as tmp:
                s, _ = make(tmp)
                s.a.default_knobs = default
                original = s._load_inputs

                def inputs(sha):
                    original(sha)
                    s.descs["fakeapp"]["labels"] = static

                s._load_inputs = inputs
                self.assertEqual(run_guarded(s)[0], 0)
                for core in s.res["frameworks"]["fakeapp"]["cores"].values():
                    labels = core["summary"]["W2"]["labels"]
                    self.assertEqual([l for l in labels if l.startswith("no sweep")], [expected] if expected else [])
