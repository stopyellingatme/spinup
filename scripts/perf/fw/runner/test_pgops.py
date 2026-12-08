"""Tests of the PostgreSQL steps (design section 4.2)."""

import unittest

from fw.harness.fwlib import HarnessError
from fw.runner import pgops


class Recorder:
    """A docker fake that records the psql calls and answers from a list."""

    def __init__(self, answers=None):
        self.calls = []
        self.answers = list(answers or [])

    def __call__(self, *args, check=True, timeout=120, input=None, env=None, cwd=None):
        self.calls.append(list(args))
        out = self.answers.pop(0) if self.answers else ""
        return type("R", (), {"stdout": out, "returncode": 0, "stderr": ""})()

    def sql(self):
        return [(c[c.index("-U") + 1], c[c.index("-d") + 1], c[-1]) for c in self.calls if "psql" in c]


class PgOpsTest(unittest.TestCase):
    def test_setup_sql(self):
        d = Recorder()
        pgops.PgOps(d).setup()
        sql = d.sql()
        self.assertEqual(sql[0], ("postgres", "postgres", "CREATE ROLE fwmonitor LOGIN PASSWORD 'fwmonitor'"))
        self.assertIn("pg_read_all_stats, pg_read_all_data, pg_write_all_data", sql[1][2])
        for db in ("template1", "postgres"):
            mine = [s for _, d_, s in sql if d_ == db and "EXTENSION" in s]
            self.assertEqual(len(mine), 2, db)
        self.assertTrue(all(c[:2] == ["exec", "fwbench-pg"] for c in d.calls))
        self.assertTrue(all("ON_ERROR_STOP=1" in c for c in d.calls))

    def test_prewarm_covers_the_tables_and_their_indexes(self):
        d = Recorder(["7\n"])
        self.assertEqual(pgops.PgOps(d).prewarm("run_db", ["notes", "users"]), 7)
        sql = d.sql()[0][2]
        self.assertIn("pg_prewarm(c.oid)", sql)
        self.assertIn("ARRAY['notes','users']::text[]", sql)
        self.assertIn("indexrelid FROM pg_index", sql)
        self.assertEqual(pgops.PgOps(Recorder()).prewarm("run_db", []), 0)
        with self.assertRaises(HarnessError):
            pgops.text_array(["users; DROP TABLE x"])
        with self.assertRaises(HarnessError):
            pgops.url("bad-name")

    def test_settings_record(self):
        d = Recorder(["fsync|off\njit|off\nshared_buffers|16384\n"])
        rec = pgops.PgOps(d).settings()
        self.assertEqual(rec["fsync"], "off")
        self.assertEqual(rec["shared_buffers"], "16384")
        self.assertIsNone(rec["wal_level"])
        self.assertEqual(list(rec), list(pgops.SETTINGS))
        self.assertEqual(pgops.parse_settings("a|b\nno bar\n c | d \n"), {"a": "b", "c": "d"})

    def test_before_and_after_count_the_runner_xacts(self):
        stmts = ('[{"query": "SELECT 1", "calls": 10, "rows": 10, "role": "app"},'
                 ' {"query": "SELECT 2", "calls": 3, "rows": 0, "role": "fwmonitor"}]')
        d = Recorder(["", "100\n", "5000\n", "ticks", stmts, "160\n", "9000.0\n"])
        ops = pgops.PgOps(d)
        before = ops.before("run_db", parse_ticks=lambda text: {"1": 5} if text == "ticks" else {})
        self.assertEqual(before["xacts"], 100)
        self.assertEqual(before["wal_bytes"], 5000)
        self.assertEqual(before["backend_ticks"], {"1": 5})
        rec, runner = ops.after("run_db", "fwmonitor", "app")
        self.assertEqual(runner, 3)  # the x0 read, the WAL read, and the statement read
        self.assertEqual(rec["xacts"], 160)
        self.assertEqual(rec["wal_bytes"], 9000)
        users = {u for u, _, _ in d.sql()}
        self.assertEqual(users, {"fwmonitor"})  # app_statements leaves the monitor reads out

    def test_active_clients(self):
        self.assertEqual(pgops.PgOps(Recorder(["2\n"])).active_clients(), 2)
        self.assertEqual(pgops.PgOps(Recorder([""])).active_clients(), 0)


if __name__ == "__main__":
    unittest.main()
