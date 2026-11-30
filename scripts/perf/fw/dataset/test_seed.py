import json
import os
import subprocess
import tempfile
import time
import unittest
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
import threading

from fw.dataset import conformance as cf, db as dbm, mapping as mp, seed
from fw.dataset.errors import Failure
from fw.dataset.stubs import MAPPING

BASE = os.environ.get("FW_TEST_PG", "postgres://postgres:postgres@127.0.0.1:55433")


def pg_up():
    try:
        dbm.psql(f"{BASE}/postgres", "SELECT 1", timeout=10)
        return True
    except Failure:
        return False


@unittest.skipUnless(pg_up(), "PostgreSQL on 55433 does not answer")
class SeedTest(unittest.TestCase):
    def setUp(self):
        self.admin = f"{BASE}/postgres"
        self.dbs = []
        self.m = dict(MAPPING, schema="neutral")

    def tearDown(self):
        for d in self.dbs:
            dbm.psql(self.admin, f'DROP DATABASE IF EXISTS "{d}" WITH (FORCE)')

    def newdb(self):
        name = "fwtest_" + uuid.uuid4().hex[:10]
        dbm.psql(self.admin, f'CREATE DATABASE "{name}"')
        self.dbs.append(name)
        return name, f"{BASE}/{name}"

    def seeded(self):
        _, url = self.newdb()
        seed.load_data(url, self.m, list(range(11, 111)))
        return url

    def test_seed_shape(self):
        url = self.seeded()
        out = dbm.psql(url, "SELECT count(*), count(DISTINCT user_id), min(length(body)), max(length(body)), "
                            "min(created_at)::text, count(DISTINCT title) FROM notes")
        self.assertEqual(out.strip().split("|")[:4], ["10000", "100", "200", "200"])
        self.assertEqual(out.strip().split("|")[5], "10000")

    def test_seed_is_deterministic(self):
        a, b = self.seeded(), self.seeded()
        self.assertEqual(seed.table_digest(a, self.m), seed.table_digest(b, self.m))
        # A second run on the same database gives the same content too.
        d = seed.table_digest(a, self.m)
        seed.load_data(a, self.m, list(range(11, 111)))
        self.assertEqual(seed.table_digest(a, self.m), d)

    def test_db_helpers_and_plan(self):
        url = self.seeded()
        db = dbm.PsqlDb(url, self.m)
        self.assertEqual(db.owners(), list(range(11, 111)))
        want = db.expected_all()
        self.assertEqual(len(want), 100)
        self.assertEqual([len(v) for v in want.values()][:3], [50, 50, 50])
        self.assertEqual(want[11][0]["created_at"], "2026-01-01T16:41:00.000000Z")
        self.assertGreater(db.xact_total(), 0)
        self.assertGreaterEqual(db.wal_bytes(), 0)
        self.assertEqual(db.user_id_index_names(), ["notes_user_id_id_idx"])
        nid = db.first_note_id(12)
        old = db.get_title(nid)
        db.set_title(nid, "it's changed")
        self.assertEqual(db.get_title(nid), "it's changed")
        db.set_title(nid, old)
        self.assertEqual(db.get_title(nid), old)
        run = cf.Run(None, db, self.m, ["session=a"], monitor_role="x")
        run.owners = [11]
        run.result["statements"] = [{"sql": "SELECT id, title FROM notes WHERE user_id = $1 ORDER BY id LIMIT $2", "calls": 1, "role": "app"}]
        run.plan()
        self.assertIn("Index", run.result["explain"]["neutral"])

    def test_plan_fails_without_index(self):
        _, url = self.newdb()
        dbm.psql(url, "CREATE TABLE notes (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, user_id bigint, "
                      "title text, body text, created_at timestamptz, updated_at timestamptz)")
        run = cf.Run(None, dbm.PsqlDb(url, self.m), self.m, ["session=a"], monitor_role="x")
        run.owners = [1]
        with self.assertRaises(Failure) as cm:
            run.plan()
        self.assertIn("has no index", str(cm.exception))
        self.assertIn("\nTry: ", str(cm.exception))

    def test_copy_statements_use_file_copy(self):
        seen = []
        real = dbm.psql
        dbm.psql = lambda url, sql, *a, **k: seen.append(sql) or ""
        try:
            seed.create_template("postgres://x/postgres", "app", "bench_seed")
            seed.restore("postgres://x/postgres", "bench_seed", "run_db")
        finally:
            dbm.psql = real
        creates = [q for q in seen if q.startswith("CREATE DATABASE")]
        self.assertEqual(len(creates), 2)
        for q in creates:
            self.assertTrue(q.endswith("STRATEGY file_copy"), q)

    def test_vacuum_runs_before_the_template_copy(self):
        seen = []
        real = dbm.psql
        dbm.psql = lambda url, sql, *a, **k: seen.append((url, sql)) or ""
        try:
            seed.prepare_template("postgres://x/app", "postgres://x/postgres", "app", "bench_seed")
        finally:
            dbm.psql = real
        sqls = [q for _, q in seen]
        vac = [i for i, q in enumerate(sqls) if q.startswith("VACUUM")]
        create = [i for i, q in enumerate(sqls) if q.startswith("CREATE DATABASE")]
        # Pass 1 analyzes. Pass 2 freezes the new rows of pg_statistic. Both come before the template copy.
        self.assertEqual([sqls[i] for i in vac], ["VACUUM (FREEZE, ANALYZE)", "VACUUM (FREEZE)"])
        self.assertEqual(len(create), 1)
        self.assertLess(vac[-1], create[0])
        for i in vac:
            self.assertEqual(seen[i][0], "postgres://x/app")  # the seeded database, not the admin database

    def test_seed_steps_run_in_order(self):
        steps = []
        saved = (seed.sign_up_all, seed.load_data, seed.write_cookie_file, seed.table_digest, seed.subprocess.run, dbm.psql)
        seed.sign_up_all = lambda *a, **k: steps.append("signup") or ([1], ["c=1"])
        seed.load_data = lambda *a, **k: steps.append("load")
        seed.write_cookie_file = lambda *a, **k: steps.append("cookies")
        seed.table_digest = lambda *a, **k: "digest"

        class Done:
            returncode, stderr = 0, ""
        seed.subprocess.run = lambda *a, **k: steps.append("stop") or Done()

        def fake_psql(url, sql, *a, **k):
            steps.append("vacuum" if sql.startswith("VACUUM") else "template" if sql.startswith("CREATE DATABASE") else "other")
            return ""
        dbm.psql = fake_psql
        try:
            code = seed.main(["seed", "--base-url", "http://x", "--mapping", str(Path(__file__).parent / "mappings" / "spinup.json"),
                              "--db-url", "postgres://x/app", "--admin-url", "postgres://x/postgres",
                              "--cookie-file", "c.txt", "--users", "1", "--stop-cmd", "true"])
        finally:
            seed.sign_up_all, seed.load_data, seed.write_cookie_file, seed.table_digest, seed.subprocess.run, dbm.psql = saved
        self.assertEqual(code, 0)
        order = [s for s in steps if s != "other"]
        self.assertEqual(order, ["signup", "load", "cookies", "stop", "vacuum", "vacuum", "template"])

    def test_template_restores_fast(self):
        name, url = self.newdb()
        seed.load_data(url, self.m, list(range(11, 111)))
        t = "fwtest_tpl_" + uuid.uuid4().hex[:8]
        self.dbs.append(t)
        seed.create_template(self.admin, name, t)
        target = "fwtest_rst_" + uuid.uuid4().hex[:8]
        self.dbs.append(target)
        took = seed.restore(self.admin, t, target)
        self.assertLess(took, 5.0)
        self.assertEqual(seed.table_digest(f"{BASE}/{target}", self.m), seed.table_digest(url, self.m))

    def test_sign_up_failure_has_try_line(self):
        srv = _AuthStub(fail_signup=True)
        self.addCleanup(srv.close)
        from fw.dataset.httpc import Client
        with self.assertRaises(Failure) as cm:
            seed.sign_up_all(Client(srv.url), self.m, 3)
        self.assertIn("sign-up of user 1 answered 409", str(cm.exception))
        self.assertIn("\nTry: ", str(cm.exception))

    def test_seed_command_end_to_end(self):
        name, url = self.newdb()
        srv = _AuthStub()
        self.addCleanup(srv.close)
        mfile = Path(tempfile.mkdtemp()) / "m.json"
        mfile.write_text(json.dumps(self.m))
        tpl = "fwtest_tpl_" + uuid.uuid4().hex[:8]
        self.dbs.append(tpl)
        cookie_file = Path(tempfile.mkdtemp()) / "cookies.txt"
        rc = seed.main(["seed", "--base-url", srv.url, "--mapping", str(mfile), "--db-url", url, "--admin-url", self.admin,
                        "--cookie-file", str(cookie_file), "--template", tpl, "--stop-cmd", "true"])
        self.assertEqual(rc, 0)
        lines = [x for x in cookie_file.read_text().split("\n") if x and not x.startswith("#")]
        self.assertEqual(len(lines), 100)
        self.assertEqual(lines[0], "session=c1")
        self.assertEqual(lines[99], "session=c100")
        self.assertEqual(seed.main(["restore", "--admin-url", self.admin, "--template", tpl, "--target", name + "_r"]), 0)
        self.dbs.append(name + "_r")
        self.assertEqual(dbm.psql(f"{BASE}/{name}_r", "SELECT count(*) FROM notes").strip(), "10000")


class SeedSplitTest(unittest.TestCase):
    """The runner additions: seed --no-template and the template command (stubbed psql, no server)."""

    def setUp(self):
        self.seen = []
        real = dbm.psql

        def fake(url, sql, *a, **k):
            self.seen.append((url, sql if sql is not None else k.get("file")))
            return "d41d8cd98f00b204e9800998ecf8427e\n" if sql and sql.startswith("SELECT md5") else ""

        dbm.psql = fake
        self.addCleanup(setattr, dbm, "psql", real)
        self.tmp = Path(tempfile.mkdtemp())
        self.mfile = self.tmp / "m.json"
        self.mfile.write_text(json.dumps(dict(MAPPING, schema="neutral")))

    def test_no_template_skips_the_stop_command_and_the_template(self):
        srv = _AuthStub()
        self.addCleanup(srv.close)
        calls = []
        real = seed.create_template
        seed.create_template = lambda *a: calls.append(a)
        self.addCleanup(setattr, seed, "create_template", real)
        flag = self.tmp / "stopped"
        rc = seed.main(["seed", "--no-template", "--base-url", srv.url, "--mapping", str(self.mfile),
                        "--db-url", "postgres://x/seed_a", "--admin-url", "postgres://x/postgres",
                        "--cookie-file", str(self.tmp / "c.txt"), "--users", "3", "--stop-cmd", f"touch {flag}"])
        self.assertEqual(rc, 0)
        self.assertEqual(calls, [])
        self.assertFalse(flag.exists())
        self.assertEqual(len((self.tmp / "c.txt").read_text().split("\n")), 5)  # header, 3 cookies, end
        self.assertFalse(any("CREATE DATABASE" in str(q) for _, q in self.seen))

    def test_template_freezes_then_copies_then_prints_the_digest(self):
        import contextlib
        import io
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            rc = seed.main(["template", "--admin-url", "postgres://p:p@h:5432/postgres?sslmode=disable",
                            "--source", "seed_a", "--template", "bench_seed_a", "--mapping", str(self.mfile)])
        self.assertEqual(rc, 0)
        sqls = [q for _, q in self.seen]
        vac = sqls.index("VACUUM (FREEZE, ANALYZE)")
        vac2 = sqls.index("VACUUM (FREEZE)")
        create = next(i for i, q in enumerate(sqls) if q.startswith("CREATE DATABASE"))
        digest = next(i for i, q in enumerate(sqls) if q.startswith("SELECT md5"))
        self.assertLess(vac, vac2)
        self.assertLess(vac2, create)
        self.assertEqual(self.seen[vac2][0], "postgres://p:p@h:5432/seed_a?sslmode=disable")
        self.assertLess(create, digest)
        self.assertEqual(self.seen[vac][0], "postgres://p:p@h:5432/seed_a?sslmode=disable")
        self.assertEqual(self.seen[digest][0], "postgres://p:p@h:5432/bench_seed_a?sslmode=disable")
        self.assertIn('CREATE DATABASE "bench_seed_a" TEMPLATE "seed_a" STRATEGY file_copy', sqls)
        self.assertIn("digest d41d8cd98f00b204e9800998ecf8427e", out.getvalue())

    def test_db_url_refuses_a_bad_name(self):
        with self.assertRaises(Failure):
            seed.db_url("postgres://x/postgres", "a; DROP")


class _AuthStub:
    def __init__(self, fail_signup=False):
        self.fail = fail_signup

        class H(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(s, *a):
                pass

            def do_POST(s):
                n = int(s.headers.get("Content-Length") or 0)
                body = json.loads(s.rfile.read(n))
                k = int(body["email"][4:7])
                hdr = []
                if s.path == "/up":
                    status, out = (409, b"{}") if self.fail else (201, b"{}")
                else:
                    status, out = 200, json.dumps({"user": {"id": 10 + k}}).encode()
                    hdr = [("Set-Cookie", f"session=c{k}; Path=/")]
                s.send_response(status)
                s.send_header("Content-Length", str(len(out)))
                for a, b in hdr:
                    s.send_header(a, b)
                s.end_headers()
                s.wfile.write(out)

        self.srv = ThreadingHTTPServer(("127.0.0.1", 0), H)
        self.url = f"http://127.0.0.1:{self.srv.server_address[1]}"
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()

    def close(self):
        self.srv.shutdown()
        self.srv.server_close()


class MappingTest(unittest.TestCase):
    def test_spinup_mapping_loads(self):
        m = mp.load("spinup")
        self.assertEqual(m["cookie_name"], "session")
        self.assertEqual(mp.email(m, 7), "user007@bench.example")

    def test_bad_mapping_has_try_line(self):
        with self.assertRaises(Failure) as cm:
            mp.validate({"framework": "x"})
        self.assertIn("\nTry: ", str(cm.exception))


if __name__ == "__main__":
    unittest.main()
