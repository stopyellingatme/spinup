"""Tests of the framework descriptors (design section 3.1)."""

import copy
import json
import re
import subprocess
import tempfile
import unittest
from pathlib import Path

from fw.runner import descriptor as dm

HERE = Path(__file__).resolve().parent
APPS = HERE / "testdata" / "b"
REPOCHECK = re.compile(r"(?i)" + "|".join(("no" + "de", "p" + "n" + "pm", "core" + "pack", "n" + "pm", "n" + "px")))


def fake():
    return dm.fill(json.loads((APPS / "apps" / "fakeapp" / "fwbench.json").read_text()))


class DescriptorTest(unittest.TestCase):
    def test_spinup_descriptors_are_valid(self):
        for fid in ("spinup", "spinup_cacheoff"):
            with self.subTest(fid=fid):
                d = dm.load(fid, harness_sha="abc123")
                self.assertEqual(d["id"], fid)
                self.assertEqual(dm.validate(d), [])
                self.assertNotIn("{harness_sha}", json.dumps(d["version"]))
        self.assertTrue(dm.load("spinup")["reference"])
        self.assertFalse(dm.load("spinup_cacheoff")["reference"])

    def test_external_descriptor_with_a_relative_mapping(self):
        d = dm.load("fakeapp", apps_dir=str(APPS))
        self.assertEqual(Path(d["_dir"]), APPS / "apps" / "fakeapp")
        self.assertIsNotNone(d["_mapping"])
        self.assertEqual(d["sweep"], {"1": [], "2": []})
        self.assertEqual(d["session_lifetime_s"], 86400)
        self.assertNotIn("_dir", dm.public(d))
        with self.assertRaises(dm.DescriptorError) as ctx:
            dm.load("fakeapp")
        self.assertIn("--apps-dir", str(ctx.exception))

    def errors(self, change):
        d = fake()
        change(d)
        return " | ".join(dm.validate(d))

    def test_errors(self):
        cases = {
            "does not match": lambda d: d.update(id="Bad-Id"),
            "workloads": lambda d: d.update(workloads=["W1", "W4"]),
            "env sets it too": lambda d: d["knobs"].update(PORT="1"),
            "workers sets it too": lambda d: d["knobs"].update(GOMAXPROCS="1"),
            "the limit is 6": lambda d: d.update(sweep={"1": [{"id": f"p{i}", "connections": 4, "knobs": {}}
                                                             for i in range(7)], "2": []}),
            "workers needs both keys": lambda d: d["workers"].pop("2"),
            "uses the tag latest": lambda d: d["image"].update(ref="fwbench-fakeapp:latest"),
            "has no tag": lambda d: d["image"].update(ref="fwbench-fakeapp"),
            "data_path": lambda d: d.update(data_path="orm"),
            "connections": lambda d: d.update(connections=41),
        }
        for want, change in cases.items():
            with self.subTest(want=want):
                self.assertIn(want, self.errors(change))
        self.assertEqual(self.errors(lambda d: None), "")

    def test_review_fix_f28_types_and_names(self):
        point = {"id": "p1", "connections": 8, "knobs": {}}
        cases = {
            "a knob value must be a text": lambda d: d["knobs"].update(FWBENCH_X=4),
            "sweep['1'][0].knobs.FWBENCH_X is 4": lambda d: d.update(sweep={"1": [dict(point, knobs={"FWBENCH_X": 4})], "2": []}),
            "sweep['1'][0].id 5 does not match": lambda d: d.update(sweep={"1": [dict(point, id=5)], "2": []}),
            "sweep['1'][0].id 'P 1' does not match": lambda d: d.update(sweep={"1": [dict(point, id="P 1")], "2": []}),
            "must be table names": lambda d: d.update(prewarm=["notes", "notes; DROP TABLE users"]),
        }
        for want, change in cases.items():
            with self.subTest(want=want):
                self.assertIn(want, self.errors(change))
        self.assertEqual(self.errors(lambda d: d.update(prewarm=["notes", "users_idx"])), "")

    def test_sweep_point_may_change_a_worker_key(self):
        point = {"id": "p1", "connections": 8, "knobs": {"GOMAXPROCS": "4"}}
        self.assertEqual(self.errors(lambda d: d.update(sweep={"1": [point], "2": []})), "")
        bad = {"id": "p1", "connections": 8, "knobs": {"PORT": "1"}}
        self.assertIn("env sets it too", self.errors(lambda d: d.update(sweep={"1": [bad], "2": []})))

    def test_winner_point_and_validation(self):
        d = fake()
        point = {"id": "p1", "connections": 8, "knobs": {"POOL": "8"}}
        d["sweep"]["1"] = [point]
        self.assertIsNone(dm.winner_point(d, 1))
        d["winner"] = {"1": {"point": "p1"}}
        self.assertIs(dm.winner_point(d, 1), point)
        self.assertIsNone(dm.winner_point(d, 2))
        self.assertEqual(dm.validate(d), [])
        d["winner"]["1"]["point"] = "absent"
        self.assertIn("sweep['1']", " | ".join(dm.validate(d)))
        d["winner"]["1"]["point"] = "p1"
        for key in ("score", "saturation"):
            for value in (0, -1, True, "100", None, float("nan"), float("inf")):
                with self.subTest(key=key, value=value):
                    d["winner"]["1"][key] = value
                    self.assertIn(key, " | ".join(dm.validate(d)))
            d["winner"]["1"][key] = 100.5
            self.assertEqual(dm.validate(d), [])

    def test_two_references(self):
        a, b = fake(), fake()
        b["id"] = "other"
        self.assertIn("two or more", " ".join(dm.check_set([a, b])))
        b["reference"] = a["reference"] = False
        self.assertIn("--reference-expect", " ".join(dm.check_set([a, b])))
        self.assertEqual(dm.check_set([a, b], reference_expect="spinup"), [])

    def test_env_merge_and_placeholders(self):
        d = fake()
        env = dm.env(d, 2, "postgres://x/db")
        self.assertEqual(env, {"DATABASE_URL": "postgres://x/db", "PORT": "8080", "GOMAXPROCS": "2", "POOL": "20"})
        point = {"id": "p", "connections": 4, "knobs": {"GOMAXPROCS": "3", "URL": "{database_url}"}}
        env = dm.env(d, 1, "postgres://x/db", point=point, extra={"X": "1"})
        self.assertEqual(env["GOMAXPROCS"], "3")
        self.assertEqual(env["URL"], "postgres://x/db")
        self.assertNotIn("POOL", env)
        self.assertEqual(env["X"], "1")

    def test_no_tracked_runner_file_matches_the_repocheck_pattern(self):
        out = subprocess.run(["git", "ls-files", "-co", "--exclude-standard", "."], cwd=HERE, capture_output=True,
                             text=True, check=False)
        if out.returncode != 0:
            self.skipTest("git is not available")
        for rel in out.stdout.split():
            path = HERE / rel
            if not path.is_file():
                continue
            for i, line in enumerate(path.read_text(errors="replace").splitlines(), 1):
                self.assertIsNone(REPOCHECK.search(line), f"{rel}:{i}: {line}")

    def test_fill_does_not_change_the_input(self):
        body = json.loads((APPS / "apps" / "fakeapp" / "fwbench.json").read_text())
        before = copy.deepcopy(body)
        dm.fill(body)
        self.assertEqual(body, before)


class DescriptorFilesTest(unittest.TestCase):
    def test_bad_json(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "apps" / "broken"
            path.mkdir(parents=True)
            (path / "fwbench.json").write_text("{")
            with self.assertRaises(dm.DescriptorError) as ctx:
                dm.load("broken", apps_dir=tmp)
            self.assertIn("Try:", str(ctx.exception))


if __name__ == "__main__":
    unittest.main()
