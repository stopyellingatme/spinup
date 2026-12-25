"""Amendment F: separate rerun budgets, and a resume with a later runner commit."""
import json
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import lib
from fw.harness import fwlib
from fw.harness.fwlib import HarnessError
from fw.runner import fakes, fwbench, fwreport, rules, session, spinupimg
from fw.runner.test_session import NIGHT_S, P, load, make, run_guarded
from fw.runner.test_spinupimg import FakeRun

DIAL = {"class": "window", "check": "dial"}
NOISE = {"class": "noise", "check": "calibration"}
KEY = ("rails", 1, "measured", 0, "w1_sat")


class BudgetTest(unittest.TestCase):
    def feed(self, book, *failures):
        return [book.on_failure(KEY, f, True) for f in failures]

    def test_noise_after_three_dial_reruns_does_not_defer(self):
        book = rules.RetryBook(3)
        actions = self.feed(book, DIAL, DIAL, DIAL, NOISE, DIAL)
        self.assertEqual(actions, ["rerun_window"] * 4 + ["keep_with_label:dial limit"])
        self.assertEqual(book.entries[KEY]["reruns"], 4)

    def test_dial_after_three_noise_reruns_gets_its_own_reruns(self):
        actions = self.feed(rules.RetryBook(3), NOISE, NOISE, NOISE, DIAL, DIAL, DIAL, DIAL)
        self.assertEqual(actions, ["rerun_window"] * 6 + ["keep_with_label:dial limit"])

    def test_the_fourth_noise_failure_still_defers(self):
        for failures in ([NOISE] * 4, [DIAL, NOISE, NOISE, DIAL, NOISE, NOISE]):
            self.assertEqual(self.feed(rules.RetryBook(3), *failures)[-1], "defer")

    def test_harness_failures_use_the_noise_budget(self):
        harness = {"class": "harness", "check": "harness"}
        self.assertEqual(self.feed(rules.RetryBook(3), NOISE, harness, NOISE, harness)[-1], "defer")

    def test_a_reset_restores_both_budgets(self):
        overload = {"class": "window", "check": "overload"}
        book = rules.RetryBook(3)
        self.feed(book, overload, overload, overload, NOISE, NOISE, NOISE, NOISE)
        book.reset_unit(KEY[:4])
        entry = book.entries[KEY]
        self.assertEqual((entry["reruns"], entry["past_reruns"], entry["spent"]), (0, 6, {"noise": 0, "rule": 0}))
        self.assertEqual(self.feed(book, overload, NOISE), ["rerun_window"] * 2)

    def test_dial_failures_of_earlier_attempts_count_for_the_label(self):
        book = rules.RetryBook(3)
        self.feed(book, DIAL, NOISE, DIAL, NOISE, NOISE, NOISE)
        book.reset_unit(KEY[:4])
        self.assertEqual(self.feed(book, NOISE, DIAL, DIAL), ["rerun_window"] * 2 + ["keep_with_label:dial limit"])

    def test_noise_and_other_rule_failures_of_earlier_attempts_do_not_count(self):
        overload = {"class": "window", "check": "overload"}
        book = rules.RetryBook(3)
        self.feed(book, DIAL, DIAL, DIAL, NOISE, NOISE, NOISE, NOISE)
        book.reset_unit(KEY[:4])
        self.assertEqual(self.feed(book, NOISE, NOISE, NOISE, overload), ["rerun_window"] * 4)
        self.assertEqual(self.feed(book, NOISE), ["defer"])

    def test_an_older_book_keeps_the_spent_reruns_by_class(self):
        old = {"limit": 3, "entries": [
            {"key": list(KEY), "failures": [NOISE, DIAL, DIAL, NOISE], "reruns": 3, "labels": [], "action": "rerun_window"}]}
        book = rules.RetryBook.from_json(json.loads(json.dumps(old)))
        self.assertEqual(self.feed(book, DIAL, NOISE, NOISE, NOISE),
                         ["rerun_window"] * 3 + ["defer"])

    def test_an_older_book_does_not_count_a_label_as_a_rerun(self):
        old = {"limit": 3, "entries": [{"key": list(KEY), "failures": [NOISE, DIAL, DIAL, DIAL], "reruns": 3,
                                        "labels": ["dial limit"], "action": "keep_with_label:dial limit"}]}
        book = rules.RetryBook.from_json(old)
        self.assertEqual(book.spent(book.entries[KEY]), {"noise": 1, "rule": 2})

    def test_an_older_book_with_a_reset_unit_has_full_budgets(self):
        old = {"limit": 3, "entries": [{"key": list(KEY), "failures": [DIAL] * 3 + [NOISE], "reruns": 0, "past_reruns": 3,
                                        "labels": [], "action": "defer"}]}
        self.assertEqual(self.feed(rules.RetryBook.from_json(old), *[NOISE] * 4), ["rerun_window"] * 3 + ["defer"])


class CommitRuleTest(unittest.TestCase):
    """runner_change_problems against a real git repository."""

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.repo = Path(tmp.name)
        self.git("init", "-q", "-b", "main")
        self.base = self.commit(session.RUNNER + "rules.py", "1")

    def git(self, *args):
        return subprocess.run(["git", "-C", str(self.repo), "-c", "user.name=t", "-c", "user.email=t@example.com",
                               "-c", "commit.gpgsign=false", *args], check=True, capture_output=True, text=True).stdout.strip()

    def commit(self, path, text):
        p = self.repo / path
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text)
        self.git("add", "-A")
        self.git("commit", "-q", "-m", path)
        return self.git("rev-parse", "HEAD")

    def problems(self, sha, base=None, prior=None, dirty=False):
        me = mock.Mock(repo=self.repo)
        base = base or self.base
        return session.Session.runner_change_problems(me, base, prior or base, sha, dirty)

    def test_retry_code_tests_and_docs_pass(self):
        self.commit(session.RUNNER + "rules.py", "2")
        self.commit(session.RUNNER + "test_rules.py", "2")
        self.assertEqual(self.problems(self.commit("docs/adr/x.md", "2")), [])

    def test_measurement_and_product_files_are_refused(self):
        for path in (session.RUNNER + "window.py", session.RUNNER + "protocol.py", session.RUNNER + "tools.Dockerfile",
                     session.RUNNER + "descriptors/spinup.toml", "scripts/perf/fw/harness/fwlib.py", "kit/auth/a.go"):
            with self.subTest(path):
                base = self.git("rev-parse", "HEAD")
                self.assertIn(path, " ".join(self.problems(self.commit(path, "2"), base)))

    def test_a_moved_measurement_file_is_refused(self):
        base = self.commit(session.RUNNER + "window.py", "long text\n" * 20)
        self.git("mv", session.RUNNER + "window.py", session.RUNNER + "test_window.py")
        self.git("commit", "-q", "-m", "move")
        self.assertIn("window.py", " ".join(self.problems(self.git("rev-parse", "HEAD"), base)))

    def test_a_dirty_tree_an_unrelated_commit_and_a_step_back_are_refused(self):
        new = self.commit(session.RUNNER + "rules.py", "2")
        self.assertIn("dirty", " ".join(self.problems(new, dirty=True)))
        self.assertIn("not an ancestor", " ".join(self.problems(new, base="f" * 40)))
        self.assertIn("not an ancestor", " ".join(self.problems(self.base, prior=new)))


class ResumeTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.tmp = tmp.name
        self.real = {**lib.repo_info(session.REPO), "dirty": False}

    def night(self, sha, change=False, problems=(), shared=None, deadline_in=None):
        s, st = make(self.tmp, params=P, cores=(1,), shared=shared, resume=bool(shared), deadline_in=deadline_in)
        s.a.runner_change = change
        with mock.patch.object(session.lib, "repo_info", lambda _p: {**self.real, "sha": sha}), \
                mock.patch.object(s, "runner_change_problems", return_value=list(problems)) as check:
            rc, _ = run_guarded(s)
        return s, st, rc, check

    def test_a_later_commit_needs_the_flag_and_is_recorded(self):
        old, new = "a" * 40, "b" * 40
        s, st, rc, _ = self.night(old, deadline_in=NIGHT_S)
        self.assertEqual(rc, 4)
        before = Path(s.out_path).read_bytes()
        _, _, rc, _ = self.night(new, shared=(st, s.clock))
        self.assertIsInstance(rc, HarnessError)
        self.assertIn("harness commit", str(rc))
        _, _, rc, _ = self.night(new, True, ["the commits also differ in x"], shared=(st, s.clock))
        self.assertIsInstance(rc, HarnessError)
        self.assertIn("differ in x", str(rc))
        self.assertEqual(Path(s.out_path).read_bytes(), before, "a refused resume must not change the file")
        real, builds = fakes.FakeHost.__call__, []

        def host(me, *argv, **kw):
            builds.extend([argv] if argv[:2] == ("go", "build") else [])
            return real(me, *argv, **kw)
        with mock.patch.object(fakes.FakeHost, "__call__", host):
            s2, _, rc, check = self.night(new, True, shared=(st, s.clock))
        self.assertEqual(rc, 0, rc)
        check.assert_called_once_with(old, old, new, False)
        self.assertEqual(s2.image_commit, old)
        self.assertEqual(builds, [], "the resume must keep the tool binaries of night 1")
        res = load(s2)
        self.assertEqual(res["meta"]["repo"]["sha"], old)
        self.assertEqual([c["sha"] for c in res["meta"]["runner_commits"]], [old, new])
        self.assertIn("runner", [e["kind"] for e in res["events"]])
        self.assertIn("Runner commits: night 1: aaaaaaaaaaaa, night 2: bbbbbbbbbbbb", fwreport.build(res))

    def test_the_next_night_needs_no_flag_and_a_step_back_is_checked(self):
        old, new = "a" * 40, "b" * 40
        s, st, _, _ = self.night(old, deadline_in=NIGHT_S)
        res = load(s)
        res["meta"]["runner_commits"] = [{"night": 1, "sha": old}, {"night": 1, "sha": new}]
        Path(s.out_path).write_text(json.dumps(res))
        _, _, rc, _ = self.night(old, shared=(st, s.clock))
        self.assertIsInstance(rc, HarnessError)
        _, _, rc, check = self.night(old, True, ["not an ancestor"], shared=(st, s.clock))
        self.assertIsInstance(rc, HarnessError)
        check.assert_called_once_with(old, new, old, False)
        s2, _, rc, check = self.night(new, shared=(st, s.clock))
        self.assertEqual(rc, 0, rc)
        check.assert_called_once_with(old, new, new, False)
        self.assertEqual(len(load(s2)["meta"]["runner_commits"]), 2)

    def test_the_flag_needs_a_resume(self):
        with self.assertRaises(fwbench.HarnessError) as ctx:
            argv = ["run", "--runner-change"]
            fwbench.cmd_run(fwbench.parser().parse_args(argv), argv)
        self.assertIn("Try:", str(ctx.exception))


class PinnedImageTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.run = FakeRun()
        self.builder = spinupimg.Builder(Path(tmp.name) / "repo", Path(tmp.name) / "work", fakes.FakeDocker(), run=self.run,
                                         out=lambda *_: None, resources={}, platform=fwlib.ARM64,
                                         commit="0123456789abcdef" * 2 + "01234567")

    def test_the_images_of_night_1_are_used(self):
        self.builder._cached = lambda variant, tag: {"tag": tag, "variant": variant}
        out = self.builder.build(cacheoff=True)
        self.assertEqual(out["spinup"]["tag"], "fwbench-spinup:0123456789ab-arm64")
        self.assertIn("0123456789ab-arm64", out["spinup_cacheoff"]["tag"])

    def test_a_missing_image_is_an_error_and_not_a_build(self):
        self.builder._cacheon = mock.Mock()
        with self.assertRaises(HarnessError) as ctx:
            self.builder.build()
        self.assertIn("missing or changed", str(ctx.exception))
        self.builder._cacheon.assert_not_called()


if __name__ == "__main__":
    unittest.main()
