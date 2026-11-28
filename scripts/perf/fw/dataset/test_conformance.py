import os
import tempfile
import unittest
from pathlib import Path

from fw.dataset import conformance as cf
from fw.dataset.httpc import Client
from fw.dataset.stubs import BAD_PLAN, FakeDb, MAPPING, Stub, make_notes


class ConformanceTest(unittest.TestCase):
    def run_stub(self, mode="good", plan=None, mutate=None):
        db = FakeDb(make_notes(3), **({"plan": plan} if plan else {}))
        if mutate:
            mutate(db)
        stub = Stub(db, mode)
        self.addCleanup(stub.close)
        tmp = tempfile.mkdtemp()
        run = cf.Run(Client(stub.url), db, MAPPING, stub.cookies(), requests=30, monitor_role="monitor",
                     settle=0, sleep=lambda s: None)
        self.expect_file = Path(tmp) / "expect.txt"
        code = cf.execute(run, str(self.expect_file), str(Path(tmp) / "result.json"))
        return code, run.result

    def fails(self, mode, want, **kw):
        code, res = self.run_stub(mode, **kw)
        self.assertEqual(code, 1, f"mode {mode} must fail")
        self.assertFalse(res["passed"])
        self.assertIn(want, res["error"])
        self.assertIn("\nTry: ", res["error"])
        return res

    def test_good_stub_passes(self):
        code, res = self.run_stub("good")
        self.assertEqual(code, 0, res.get("error"))
        self.assertEqual(res["statements_per_request"], 2.0)
        self.assertEqual(res["label"], "read only")
        self.assertEqual(res["protocol"], "prepared")
        self.assertEqual([s["calls"] for s in res["statements"]], [30, 30])
        self.assertIn("Index Scan", res["explain"]["neutral"])
        lines = [ln for ln in self.expect_file.read_text().split("\n") if ln and not ln.startswith("#")]
        self.assertEqual(len(lines), 3)
        status, length, crc = lines[0].split(" ")
        self.assertEqual((status, len(crc)), ("200", 8))
        self.assertGreater(int(length), 1000)

    def test_w1_body_over_64_bytes(self):
        self.fails("w1_big", "W1 body has 65 bytes")

    def test_w1_set_cookie(self):
        self.fails("w1_cookie", "W1 answered with a Set-Cookie header")

    def test_w2_content_type(self):
        self.fails("w2_text", "text/plain")
        self.fails("w2_no_type", "Content-Type 'none'")

    def test_rows_per_request(self):
        code, res = self.run_stub("good")
        self.assertEqual(code, 0, res.get("error"))
        self.assertEqual(res["rows_per_request"], 50.0)
        self.assertEqual({s["rows"] for s in res["statements"]}, {750})

    def test_no_accept_encoding_header(self):
        db = FakeDb(make_notes(3))
        stub = Stub(db, "good")
        self.addCleanup(stub.close)
        c = Client(stub.url)
        self.addCleanup(c.close)
        c.request("GET", "/healthz")
        c.request("GET", "/api/notes?limit=50", cookie="session=c1")
        self.assertEqual(stub.accept_encodings, [None, None])

    def run_reference(self, lengths):
        db = FakeDb(make_notes(3))
        stub = Stub(db, "good")
        self.addCleanup(stub.close)
        run = cf.Run(Client(stub.url), db, MAPPING, stub.cookies(), requests=30, monitor_role="monitor",
                     settle=0, sleep=lambda s: None, reference_lengths=lengths)
        return cf.execute(run), run.result

    def test_size_within_10_percent_of_the_reference(self):
        code, res = self.run_stub("good")
        self.assertEqual(code, 0)
        real = [int(ln.split()[1]) for ln in self.expect_file.read_text().split("\n") if ln and not ln.startswith("#")]
        code, res = self.run_reference([n + n // 20 for n in real])
        self.assertEqual(code, 0, res.get("error"))
        code, res = self.run_reference([n * 2 for n in real])
        self.assertEqual(code, 1)
        self.assertIn("The limit is 10 percent", res["error"])
        self.assertIn("\nTry: ", res["error"])

    def test_instants_in_another_offset_pass(self):
        code, res = self.run_stub("other_offset")
        self.assertEqual(code, 0, res.get("error"))

    def test_missing_field(self):
        self.fails("missing_field", "misses the field body")

    def test_51st_row(self):
        self.fails("extra_row", "51 items")

    def test_extra_field(self):
        self.fails("extra_field", "extra field user_id")

    def test_wrong_user(self):
        self.fails("wrong_user", "not the notes of this user")

    def test_cached_response(self):
        self.fails("cached", "The response is cached")

    def test_extra_query_loop(self):
        res = self.fails("extra_query_loop", "statements for each request, the limit is 6")
        self.assertEqual(res["statements_per_request"], 12.0)

    def test_no_cookie_must_be_401(self):
        self.fails("no_401", "without a cookie answered 200")

    def test_health_route_with_database_call(self):
        self.fails("w1_db", "W1 made 30 database calls")

    def test_plan_without_index_scan(self):
        self.fails("good", "no index scan", plan=BAD_PLAN)

    def test_missing_index(self):
        self.fails("good", "has no index", mutate=lambda db: setattr(db, "index_names", []))

    def test_write_on_each_request_is_labelled(self):
        code, res = self.run_stub("writes")
        self.assertEqual(code, 0)
        self.assertEqual(res["label"], "writes on each request")

    def run_wal(self, mode, background=300, seconds=10, burst=0):
        """Runs the stub with a background WAL of `background` bytes for each second, also during the requests."""
        db = FakeDb(make_notes(3))
        stub = Stub(db, mode)
        self.addCleanup(stub.close)
        sleeps, ticks = [], iter([0.0, float(seconds), 0.0, float(seconds)])
        calls = []

        def sleep(s):
            sleeps.append(s)
            db.wal += background * s

        def clock():
            t = next(ticks)
            calls.append(t)
            if t:  # the end of the request loop: the background WAL of the loop
                db.wal += background * t
            if t and len(calls) == 2:  # the end of the first window: one burst of background WAL
                db.wal += burst
            return t

        run = cf.Run(Client(stub.url), db, MAPPING, stub.cookies(), requests=30, monitor_role="monitor",
                     settle=1, sleep=sleep, clock=clock)
        code = cf.execute(run)
        return code, run.result, sleeps

    def test_idle_wal_is_subtracted(self):
        # The raw value is 3,300 bytes for 30 requests: 110 for each request, over the threshold of 100.
        code, res, _ = self.run_wal("good")
        self.assertEqual(code, 0, res.get("error"))
        self.assertEqual((res["wal_bytes_window_raw"], res["wal_bytes_window_idle"], res["wal_bytes_window_net"]),
                         (3300, 3300, 0))
        self.assertEqual(res["wal_bytes_windows"], [3300, 3300])
        self.assertEqual(res["wal_bytes_per_request_raw"], 110.0)
        self.assertEqual(res["wal_bytes_per_request_idle"], 110.0)
        self.assertEqual(res["wal_bytes_per_request"], 0.0)
        self.assertEqual(res["label"], "read only")
        self.assertFalse(res["writes_each_request"])

    def test_idle_window_has_the_length_of_the_request_window(self):
        code, res, sleeps = self.run_wal("good")
        self.assertEqual(code, 0, res.get("error"))
        # The request window pauses once before and once after. The idle window pauses in the same way
        # and waits for the measured length of the request loop between the two pauses.
        self.assertEqual(sleeps, [1, 1, 1, 1, 1, 10.0, 1])
        self.assertEqual(res["wal_window_seconds"], 10.0)

    def test_writes_stay_labelled_after_the_subtraction(self):
        code, res, _ = self.run_wal("writes")
        self.assertEqual(code, 0, res.get("error"))
        self.assertEqual(res["wal_bytes_window_raw"], 3300 + 4000 * 30)
        self.assertEqual(res["wal_bytes_window_net"], 4000 * 30)
        self.assertEqual(res["wal_bytes_per_request"], 4000.0)
        self.assertEqual(res["label"], "writes on each request")
        self.assertTrue(res["writes_each_request"])

    def test_one_burst_of_background_wal_does_not_set_the_label(self):
        # Autovacuum of a template database writes 300 KB once. It falls in the first window only.
        code, res, _ = self.run_wal("good", burst=300_000)
        self.assertEqual(code, 0, res.get("error"))
        self.assertEqual(res["wal_bytes_windows"], [3300 + 300_000, 3300])
        self.assertEqual(res["wal_bytes_window_raw"], 3300)
        self.assertEqual(res["wal_bytes_window_net"], 0)
        self.assertEqual(res["label"], "read only")
        # The same burst in the second window gives the same result: the lower window counts.
        code, res, _ = self.run_wal("writes", burst=300_000)
        self.assertEqual(res["label"], "writes on each request")

    def test_idle_wal_above_raw_gives_net_zero(self):
        db = FakeDb(make_notes(3))
        stub = Stub(db, "good")
        self.addCleanup(stub.close)
        run = cf.Run(Client(stub.url), db, MAPPING, stub.cookies(), requests=30, monitor_role="monitor",
                     settle=0, sleep=lambda s: setattr(db, "wal", db.wal + 50), clock=iter([0.0, 1.0, 0.0, 1.0]).__next__)
        # The first sleep before the window and the last sleep add the same amount, so the net value is not negative.
        self.assertEqual(cf.execute(run), 0, run.result.get("error"))
        self.assertGreaterEqual(run.result["wal_bytes_window_net"], 0)
        self.assertEqual(run.result["label"], "read only")

    def test_app_role_equals_monitor_role_fails(self):
        db = FakeDb(make_notes(3))
        stub = Stub(db, "good")
        self.addCleanup(stub.close)
        real = db.statements
        db.statements = lambda: [x for x in real() if x["role"] != "monitor"]
        run = cf.Run(Client(stub.url), db, MAPPING, stub.cookies(), requests=30, monitor_role="app",
                     settle=0, sleep=lambda s: None)
        self.assertEqual(cf.execute(run), 1)
        self.assertIn("0 list queries", run.result["error"])
        self.assertIn("\nTry: ", run.result["error"])

    def test_wrong_statement_settings_fail(self):
        def bad(db):
            db.settings["pg_stat_statements.track"] = "top"
        self.fails("good", "pg_stat_statements.track is 'top'", mutate=bad)

    def test_main_needs_a_separate_monitor_role(self):
        with self.assertRaises(SystemExit):
            cf.main(["--base-url", "http://x", "--db-url", "postgres://x", "--cookie-file", "c",
                     "--mapping", "spinup", "--result", "r", "--expect-file", "e"])

    def test_monitor_role_and_stat_queries_are_not_counted(self):
        code, res = self.run_stub("good")
        sqls = [s["sql"] for s in res["statements"]]
        self.assertFalse(any("pg_stat" in s or s == "SELECT 1" for s in sqls))

    def test_app_statements_equals_the_method_of_the_run(self):
        stmts = [{"query": "SELECT * FROM notes WHERE user_id = $1 LIMIT $2", "calls": 5, "role": "app"},
                 {"query": "SELECT pg_stat_statements_reset()", "calls": 1, "role": "postgres"},
                 {"query": "SELECT 1", "calls": 2, "role": "monitor"},
                 {"query": "SELECT token FROM sessions", "calls": 5, "role": "other"}]
        for app_role in (None, "app"):
            m = dict(MAPPING, app_role=app_role)
            run = cf.Run(None, None, m, ["c"], monitor_role="monitor")
            self.assertEqual(cf.app_statements(stmts, "monitor", app_role), run.app_calls(stmts))
        self.assertEqual(len(cf.app_statements(stmts, "monitor", None)), 2)
        self.assertEqual(len(cf.app_statements(stmts, "monitor", "app")), 1)

    def test_the_db_constants_are_the_reads_of_psqldb(self):
        from fw.dataset import db as dbm
        seen = []
        real = dbm.psql
        dbm.psql = lambda url, sql, *a, **k: seen.append(sql) or ("[]" if sql == dbm.STATEMENTS_SQL else "7\n")
        try:
            d = dbm.PsqlDb("postgres://x/run_db", MAPPING)
            self.assertEqual(d.statements(), [])
            self.assertEqual(d.xact_total(), 7)
            self.assertEqual(d.wal_bytes(), 7)
        finally:
            dbm.psql = real
        self.assertEqual(seen, [dbm.STATEMENTS_SQL, dbm.XACTS_SQL, dbm.WAL_SQL])


if __name__ == "__main__":
    unittest.main()
