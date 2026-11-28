"""Test helpers: a stub database and stub HTTP servers with deliberate faults. Used by the tests only."""

import json
import threading
import zlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from fw.dataset.errors import Failure

MAPPING = {
    "framework": "stub", "schema": "framework", "protocol": "prepared", "table": "notes",
    "columns": {"user": "user_id", "title": "title", "body": "body", "created": "created_at", "updated": "updated_at"},
    "cookie_name": "session", "healthz_path": "/healthz", "list_path": "/api/notes?limit=50",
    "email_pattern": "user{n:03d}@bench.example", "password": "pw-bench-1",
    "signup": {"method": "POST", "path": "/up", "body": {"email": "{email}", "password": "{password}"}, "ok_status": [201]},
    "signin": {"method": "POST", "path": "/in", "body": {"email": "{email}", "password": "{password}"},
               "ok_status": [200], "user_id_path": "user.id"},
}

GOOD_PLAN = ("Limit  (cost=0.28..9.0 rows=50 width=100)\n"
             "  ->  Index Scan using notes_user_id_id_idx on notes  (cost=0.28..17.0 rows=100 width=100)\n"
             "        Index Cond: (user_id = 1)\n")
BAD_PLAN = ("Limit  (cost=0.0..9.0 rows=50 width=100)\n  ->  Sort\n        ->  Seq Scan on notes\n")


def make_notes(users=3, per_user=100):
    """{user id: list of rows}. User ids start at 11."""
    out = {}
    for u in range(users):
        uid = 11 + u
        out[uid] = [{"id": u * per_user + g, "title": f"user {u + 1} note {g}", "body": "x" * 200,
                     "created_at": f"2026-01-01T00:{g % 60:02d}:00.000000Z",
                     "updated_at": f"2026-01-01T00:{g % 60:02d}:00.000000Z"} for g in range(1, per_user + 1)]
    return out


class FakeDb:
    """The Db interface in memory. `per_request` is the statement count that the stub server adds."""

    def __init__(self, notes, plan=GOOD_PLAN):
        self.notes, self.plan = notes, plan
        self.calls = []  # (query, role)
        self.xacts = 0
        self.wal = 0
        self.settings = {"pg_stat_statements.track": "all", "pg_stat_statements.track_utility": "on"}
        self.index_names = ["notes_user_id_id_idx"]

    def current_role(self):
        return "monitor"

    def setting(self, name):
        return self.settings.get(name, "")

    def reset_statements(self):
        self.calls = []

    def record(self, query, role="app", times=1):
        self.calls.extend([(query, role)] * times)

    def statements(self):
        counts = {}
        for q, r in self.calls:
            counts[(q, r)] = counts.get((q, r), 0) + 1
        return ([{"query": q, "calls": c, "role": r, "rows": c * 25} for (q, r), c in counts.items()]
                + [{"query": "SELECT * FROM pg_stat_statements", "calls": 99, "role": "app"},
                   {"query": "SELECT 1", "calls": 99, "role": "monitor"}])

    def xact_total(self):
        return self.xacts

    def wal_bytes(self):
        return self.wal

    def expected_all(self):
        return {u: rows[:50] for u, rows in self.notes.items()}

    def first_note_id(self, uid):
        return self.notes[uid][0]["id"]

    def get_title(self, nid):
        return self._row(nid)["title"]

    def set_title(self, nid, title):
        self._row(nid)["title"] = title

    def _row(self, nid):
        for rows in self.notes.values():
            for r in rows:
                if r["id"] == nid:
                    return r

    def user_id_index_names(self):
        return self.index_names

    def explain(self, sql, generic=False):
        return self.plan

    def neutral_list_sql(self, uid):
        return "SELECT id FROM notes"


class Stub:
    """An HTTP stub with a `mode` that breaks one rule. Cookie `session=cN` belongs to user 10+N."""

    def __init__(self, db, mode="good", requests_per_call=2):
        self.db, self.mode, self.k = db, mode, requests_per_call
        self.cache = {}
        self.accept_encodings = []  # the Accept-Encoding header of each GET, or None
        stub = self

        class H(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, *a):
                pass

            def send(self, status, body=b"", headers=()):
                self.send_response(status)
                self.send_header("Content-Length", str(len(body)))
                for k, v in headers:
                    self.send_header(k, v)
                self.end_headers()
                self.wfile.write(body)

            def do_GET(self):
                stub.get(self)

            def do_POST(self):
                n = int(self.headers.get("Content-Length") or 0)
                body = json.loads(self.rfile.read(n) or b"{}")
                stub.post(self, body)

        self.srv = ThreadingHTTPServer(("127.0.0.1", 0), H)
        self.url = f"http://127.0.0.1:{self.srv.server_address[1]}"
        self.t = threading.Thread(target=self.srv.serve_forever, daemon=True)
        self.t.start()

    def close(self):
        self.srv.shutdown()
        self.srv.server_close()

    def cookies(self, n=3):
        return [f"session=c{i + 1}" for i in range(n)]

    def post(self, h, body):
        if h.path == "/up":
            return h.send(201, b"{}")
        n = int(body["email"][4:7])
        return h.send(200, json.dumps({"user": {"id": 10 + n}}).encode(), [("Set-Cookie", f"session=c{n}; Path=/; HttpOnly")])

    def get(self, h):
        self.accept_encodings.append(h.headers.get("Accept-Encoding"))
        if h.path == "/healthz":
            if self.mode == "w1_db":
                self.db.record("SELECT 1")
            if self.mode == "w1_big":
                return h.send(200, b"x" * 65)
            if self.mode == "w1_cookie":
                return h.send(200, b"ok", [("Set-Cookie", "session=anon; Path=/")])
            return h.send(200, b"ok")
        cookie = h.headers.get("Cookie")
        if not cookie and self.mode != "no_401":
            return h.send(401, b"{}")
        uid = 10 + int(cookie[-1]) if cookie else 11
        if self.mode == "wrong_user" and uid == 12:
            uid = 11
        if self.mode == "cached" and uid in self.cache:
            return h.send(200, self.cache[uid])
        rows = [dict(r) for r in self.db.notes[uid][:50]]
        if self.mode == "missing_field":
            del rows[3]["body"]
        if self.mode == "extra_field":
            rows[0]["user_id"] = uid
        body = {"items": rows, "total": 100}
        if self.mode == "extra_row":
            body["items"] = [dict(r) for r in self.db.notes[uid][:51]]
        if self.mode == "other_offset":  # same instants in another form
            for r in rows:
                r["created_at"] = r["created_at"].replace("T00:", "T02:").replace("Z", "+02:00")
        data = json.dumps(body).encode()
        self.cache[uid] = data
        self.db.record("SELECT session FROM sessions WHERE token = $1")
        self.db.record("SELECT id, title FROM notes WHERE user_id = $1 ORDER BY id LIMIT $2")
        if self.mode == "extra_query_loop":
            self.db.record("SELECT owner FROM users WHERE id = $1", times=10)
        if self.mode == "writes":
            self.db.wal += 4000
        self.db.xacts += 1
        if self.mode == "w2_text":
            return h.send(200, data, [("Content-Type", "text/plain")])
        if self.mode == "w2_no_type":
            return h.send(200, data)
        return h.send(200, data, [("Content-Type", "application/json; charset=utf-8")])
