#!/usr/bin/env python3
"""The conformance checker of the framework benchmark (issue #85).

It checks W1, W2 (for each cookie), W2 without a cookie, W3, the statements for each request, the
list plan, the transactions for each request, and the WAL bytes. It writes a JSON result and the
expect file for the load generator.

    python3 -m fw.dataset.conformance --base-url http://127.0.0.1:8080 --db-url postgres://... \\
        --cookie-file cookies.txt --mapping spinup --result result.json --expect-file expect.txt

Run it from scripts/perf. It stops at the first failed check, writes the result with the failure, and
exits with 1.
"""

import argparse
import json
import re
import sys
import time
import zlib
from pathlib import Path

if __package__ in (None, ""):
    sys.path.insert(0, str(Path(__file__).resolve().parents[2]))

from fw.dataset import contract, db as dbm, mapping as mp
from fw.dataset.errors import Failure
from fw.dataset.httpc import Client, sign

MAX_STATEMENTS = 6
W1_MAX_BODY = 64  # bytes
SIZE_TOLERANCE = 0.10  # W2 body size against the reference expect file
SETTLE_SECONDS = 11  # an idle backend publishes its pg_stat_database counters up to 10 s late (runner STATS_SETTLE_S)
WAL_WRITE_BYTES = 100  # more WAL than this for each request means a write on each request
CHECKER_XACTS = 4  # psql sessions of the checker between the two reads: x0, WAL, reset, statements
_SELF = re.compile(r"pg_stat_|pg_stat_statements", re.I)


def read_cookies(path):
    """Reads the cookie file: one Cookie header value for each line, `#` and empty lines ignored."""
    try:
        text = Path(path).read_text(encoding="utf-8")
    except OSError as e:
        raise Failure(f"cannot read the cookie file {path}: {e.strerror}", "run seed.py first") from None
    lines = [ln for ln in text.split("\n") if ln.strip() and not ln.startswith("#")]
    if not lines:
        raise Failure(f"the cookie file {path} has no cookie", "run seed.py first")
    return lines


def read_expect_lengths(path):
    """The body length of each line of an expect file."""
    try:
        text = Path(path).read_text(encoding="utf-8")
    except OSError as e:
        raise Failure(f"cannot read the reference expect file {path}: {e.strerror}",
                      "pass the expect file of the spinup run") from None
    out = []
    for ln in text.split("\n"):
        if ln.strip() and not ln.startswith("#"):
            parts = ln.split()
            if len(parts) != 3 or not parts[1].isdigit():
                raise Failure(f"the reference expect file has a bad line {ln!r}", "write each line as: status length crc32")
            out.append(int(parts[1]))
    return out


def header(headers, name):
    """The values of the response headers with this name, in order."""
    return [v for k, v in headers if k.lower() == name.lower()]


def app_statements(stmts, monitor_role, app_role):
    """The statements of the app: the monitor role and the statistics queries are out.

    With an `app_role`, only the statements of that role count.
    """
    out = []
    for s in stmts:
        if s["role"] == monitor_role or _SELF.search(s["query"]):
            continue
        if app_role and s["role"] != app_role:
            continue
        out.append(s)
    return out


def expect_line(status, body):
    return f"{status} {len(body)} {zlib.crc32(body) & 0xFFFFFFFF:08x}"


class Run:
    """One conformance run. `db` is a PsqlDb or a stub with the same methods."""

    def __init__(self, client, db, m, cookies, requests=1000, monitor_role=None, settle=SETTLE_SECONDS, sleep=time.sleep,
                 reference_lengths=None, clock=time.monotonic):
        self.c, self.db, self.m, self.cookies = client, db, m, cookies
        self.reference = reference_lengths  # body lengths of the reference expect file, or None
        self.n = requests
        self.monitor = monitor_role
        self.settle, self.sleep, self.clock = settle, sleep, clock
        self.result = {"framework": m["framework"], "protocol": m["protocol"], "users": len(cookies),
                       "requests": requests, "checks": [], "passed": False}
        self.expect = []

    def ok(self, name, detail=""):
        self.result["checks"].append({"name": name, "ok": True, "detail": detail})

    def get(self, path, cookie=None):
        return self.c.request("GET", path, cookie=cookie)

    def app_calls(self, stmts):
        """The statements of the app: the monitor role and the statistics queries are out."""
        return app_statements(stmts, self.monitor, self.m.get("app_role"))

    def list_statements(self, stmts):
        """The statements that read the list: a SELECT on the table with LIMIT."""
        t = self.m["table"]
        return [s for s in stmts if dbm.normalise_sql(s["query"]).upper().startswith("SELECT")
                and re.search(rf"\b{t}\b", s["query"], re.I) and re.search(r"\blimit\b", s["query"], re.I)]

    def settings(self):
        """The pg_stat_statements settings that the counts need."""
        for name, want in (("pg_stat_statements.track", "all"), ("pg_stat_statements.track_utility", "on")):
            got = self.db.setting(name)
            if got != want:
                raise Failure(f"{name} is {got!r}, the counts need {want!r}",
                              f"start PostgreSQL with -c shared_preload_libraries=pg_stat_statements "
                              f"-c pg_stat_statements.track=all -c pg_stat_statements.track_utility=on")
        self.ok("pg_stat_statements settings", "track=all, track_utility=on")

    # W1 ---------------------------------------------------------------------------------------
    def w1(self):
        self.db.reset_statements()
        for _ in range(self.n):
            st, body, headers = self.get(self.m["healthz_path"])
            if st != 200:
                raise Failure(f"W1 GET {self.m['healthz_path']} answered {st}, the contract needs 200",
                              "serve the health route without authentication")
            if len(body) > W1_MAX_BODY:
                raise Failure(f"W1 body has {len(body)} bytes, the contract needs at most {W1_MAX_BODY}",
                              "answer the health route with a short body, for example ok")
            if header(headers, "Set-Cookie"):
                raise Failure("W1 answered with a Set-Cookie header, the contract needs none",
                              "turn off the session middleware for the health route")
        calls = sum(s["calls"] for s in self.app_calls(self.db.statements()))
        if calls:
            raise Failure(f"W1 made {calls} database calls in {self.n} requests, the contract needs 0",
                          "answer the health route without a database call")
        self.ok("W1", f"{self.n} requests, 0 database calls")

    # W2 ---------------------------------------------------------------------------------------
    def w2_nocookie(self):
        st, _, _ = self.get(self.m["list_path"])
        if st != 401:
            raise Failure(f"W2 without a cookie answered {st}, the contract needs 401",
                          "refuse the list route when no session cookie is sent")
        self.ok("W2 without cookie", "401")

    def w2_all(self):
        want = self.db.expected_all()
        owners = sorted(want)
        if len(owners) < len(self.cookies):
            raise Failure(f"the database has {len(owners)} users with notes, the cookie file has {len(self.cookies)} cookies",
                          "run seed.py again")
        self.owners = owners[:len(self.cookies)]
        for i, cookie in enumerate(self.cookies):
            who = f"cookie {i + 1} ({cookie.split('=', 1)[0]}, user id {self.owners[i]})"
            st, body, headers = self.get(self.m["list_path"], cookie)
            if st != 200:
                raise Failure(f"W2 for {who} answered {st}, the contract needs 200",
                              "check that the seed cookie still works with the same secrets")
            types = header(headers, "Content-Type")
            if not types or types[0].split(";", 1)[0].strip().lower() != "application/json":
                raise Failure(f"W2 for {who} has the Content-Type {types[0] if types else 'none'!r}, "
                              "the contract needs application/json",
                              "send the list as JSON with the header Content-Type: application/json")
            contract.check_w2(body, who, want[self.owners[i]])
            self.check_size(i, who, len(body))
            self.expect.append(expect_line(st, body))
        self.ok("W2", f"{len(self.cookies)} cookies match the contract")

    def check_size(self, i, who, length):
        """The W2 body stays within 10 percent of the reference body (section 9.2, item 7)."""
        if self.reference is None:
            return
        if i >= len(self.reference):
            raise Failure(f"the reference expect file has {len(self.reference)} lines, the cookie file has more",
                          "use the expect file of the spinup run for the same cookie count")
        ref = self.reference[i]
        if abs(length - ref) > SIZE_TOLERANCE * ref:
            raise Failure(f"W2 for {who} has a body of {length} bytes, the reference has {ref} bytes. "
                          f"The limit is {int(SIZE_TOLERANCE * 100)} percent",
                          "remove extra fields, whitespace, or a long wrapper from the list answer")

    def cache_probe(self):
        """Changes one title in the database and checks that the next answer shows it."""
        uid, cookie = self.owners[0], self.cookies[0]
        nid = self.db.first_note_id(uid)
        old = self.db.get_title(nid)
        marker = old + " (changed)"
        self.db.set_title(nid, marker)
        try:
            st, body, _ = self.get(self.m["list_path"], cookie)
            seen = any(it.get("id") == nid and it.get("title") == marker for it in _items(body))
        finally:
            self.db.set_title(nid, old)
        if st != 200 or not seen:
            raise Failure("W2 shows the old title after the title changed in the database. The response is cached",
                          "remove the response cache and the query cache of the list route")
        self.ok("no response cache", "a changed title shows in the next answer")

    # W3 ---------------------------------------------------------------------------------------
    def w3(self):
        uid, cookie, st, body = sign(self.c, self.m, "signin", 1)
        if st not in self.m["signin"]["ok_status"]:
            raise Failure(f"W3 sign-in answered {st}, the contract needs 200", "check the signin request of the mapping")
        if not cookie:
            raise Failure(f"W3 sign-in sent no Set-Cookie for {self.m['cookie_name']}", "set the session cookie on sign-in")
        if uid is None:
            raise Failure(f"W3 sign-in body has no user id at {self.m['signin']['user_id_path']}",
                          "return the user id or fix user_id_path in the mapping")
        self.ok("W3", f"200, Set-Cookie, user id {uid}")

    # the window: statements, transactions, WAL -----------------------------------------------
    def idle_window(self, seconds):
        """Measures the WAL of a window without requests. It has the same length and the same checker sessions.

        The WAL position is cluster wide. Autovacuum, a checkpoint, or another database adds WAL to the
        request window too. This value is the part of the request window that the requests did not cause.
        """
        self.sleep(self.settle)
        w0 = self.db.wal_bytes()
        self.db.reset_statements()
        self.sleep(seconds)
        self.sleep(self.settle)
        self.db.statements()
        self.db.xact_total()
        return self.db.wal_bytes() - w0

    def request_window(self):
        """Sends the requests and reads the counters. Returns the counters of one window."""
        self.sleep(self.settle)
        x0, w0 = self.db.xact_total(), self.db.wal_bytes()
        self.db.reset_statements()
        t0 = self.clock()
        for i in range(self.n):
            st, _, _ = self.get(self.m["list_path"], self.cookies[i % len(self.cookies)])
            if st != 200:
                raise Failure(f"W2 answered {st} in request {i + 1} of the window", "read the app log")
        seconds = self.clock() - t0
        self.sleep(self.settle)
        stmts = self.app_calls(self.db.statements())
        x1, w1 = self.db.xact_total(), self.db.wal_bytes()
        return {"x": x1 - x0, "wal": w1 - w0, "stmts": stmts, "seconds": seconds}

    def window(self):
        first = self.request_window()
        # A second window of the same kind. One burst of background WAL (the first autovacuum of the
        # template databases, a checkpoint) falls in one window only, and so do the hint bits of the first
        # read of a page. A write on each request shows in both windows, so the label uses the lower one.
        second = self.request_window()
        stmts, seconds = first["stmts"], first["seconds"]
        idle = self.idle_window(seconds)
        total = sum(s["calls"] for s in stmts)
        spr = total / self.n
        r = self.result
        r["statements_per_request"] = round(spr, 3)
        r["statements"] = sorted(({"sql": dbm.normalise_sql(s["query"]), "calls": s["calls"], "role": s["role"],
                                   "rows": s.get("rows", 0)} for s in stmts), key=lambda s: (-s["calls"], s["sql"]))
        r["rows_per_request"] = round(sum(s.get("rows", 0) for s in stmts) / self.n, 3)
        # The checker commits CHECKER_XACTS psql sessions between the two reads. They are not app work.
        r["xacts_per_request"] = round(max(0, first["x"] - CHECKER_XACTS) / self.n, 3)
        # The label uses the net WAL: the lower request window minus the idle window of the same length.
        r["wal_bytes_windows"] = [first["wal"], second["wal"]]
        raw = min(first["wal"], second["wal"])
        net = max(0, raw - idle)
        r["wal_window_seconds"] = round(seconds, 3)
        r["wal_bytes_window_raw"], r["wal_bytes_window_idle"], r["wal_bytes_window_net"] = raw, idle, net
        r["wal_bytes_per_request_raw"] = round(raw / self.n, 1)
        r["wal_bytes_per_request_idle"] = round(idle / self.n, 1)
        r["wal_bytes_per_request"] = round(net / self.n, 1)  # the net value
        r["writes_each_request"] = r["wal_bytes_per_request"] > WAL_WRITE_BYTES
        r["label"] = "writes on each request" if r["writes_each_request"] else "read only"
        print(f"statements per request: {spr:.3f} (limit {MAX_STATEMENTS}), rows per request: {r['rows_per_request']}, "
              f"transactions per request: {r['xacts_per_request']}, WAL bytes per request: {r['wal_bytes_per_request']} net "
              f"({r['wal_bytes_per_request_raw']} raw, {r['wal_bytes_per_request_idle']} idle) ({r['label']})")
        reads = sum(s["calls"] for s in self.list_statements(stmts))
        r["list_calls"] = reads
        if reads < self.n:
            raise Failure(f"the window shows {reads} list queries (a SELECT on {self.m['table']} with LIMIT) for {self.n} requests, "
                          f"the contract needs at least one for each request. The app role is {self.m.get('app_role')!r} and "
                          f"the monitor role is {self.monitor!r}. The answer can be cached, or the monitor role can be the app role",
                          "remove the response cache, and use a --monitor-role that differs from the role of the app")
        if spr > MAX_STATEMENTS:
            top = "; ".join(f"{s['calls']} x {s['sql'][:70]}" for s in r["statements"][:3])
            raise Failure(f"W2 made {spr:.2f} statements for each request, the limit is {MAX_STATEMENTS}. Top: {top}",
                          "remove the extra queries, for example a query in a loop or a transaction for each read")
        self.ok("statements per request", f"{spr:.3f}")

    # the plan ---------------------------------------------------------------------------------
    def plan(self):
        names = self.db.user_id_index_names()
        if not names:
            raise Failure(f"the table {self.m['table']} has no index on ({self.m['columns']['user']}, id)",
                          "create the index. See schema.sql")
        found = {}
        neutral = self.db.explain(self.db.neutral_list_sql(self.owners[0]))
        found["neutral"] = neutral
        t = self.m["table"]
        framework = None
        for s in sorted(self.result["statements"], key=lambda s: -s["calls"]):
            if self.list_statements([{"query": s["sql"]}]):
                found["framework_sql"] = s["sql"]
                framework = self.db.explain(s["sql"], generic=True)  # a Failure here names the EXPLAIN error
                break
        if framework is None:
            raise Failure(f"the window shows no list query on the table {t}, so the framework plan cannot be checked",
                          "use a --monitor-role that differs from the role of the app")
        if framework is not None:
            found["framework"] = framework
        self.result["explain"] = found
        for label, text in (("neutral", neutral), ("framework", framework)):
            if text is None:
                continue
            m = re.search(r"Index (?:Only )?Scan(?: Backward)? using (\S+) on", text)
            if not m or m.group(1) not in names or not re.search(r"^\s*(->\s*)?Limit\b", text, re.M):
                raise Failure(f"the {label} list plan has no index scan on ({self.m['columns']['user']}, id) with a Limit step:\n{text}",
                              "create the index (user_id, id) and filter by the owner in the query")
        self.ok("plan", "index scan on (user_id, id) with LIMIT 50")


def _items(body):
    try:
        return json.loads(body).get("items", [])
    except (ValueError, AttributeError):
        return []


def execute(run, expect_file=None, result_file=None):
    """Runs all checks. Writes the files. Returns 0 on pass, 1 on a failure."""
    code = 0
    try:
        run.settings()
        run.w1()
        run.w2_nocookie()
        run.w2_all()
        if expect_file:
            Path(expect_file).write_text("# status length crc32\n" + "\n".join(run.expect) + "\n", encoding="utf-8")
        run.cache_probe()
        run.w3()
        run.window()
        run.plan()
        run.result["passed"] = True
    except Failure as e:
        run.result["checks"].append({"name": "failure", "ok": False, "detail": e.message})
        run.result["error"] = str(e)
        print(f"FAIL: {e}", file=sys.stderr)
        code = 1
    finally:
        run.c.close()
    if result_file:
        Path(result_file).write_text(json.dumps(run.result, indent=2) + "\n", encoding="utf-8")
    if code == 0:
        print("conformance passed")
    return code


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    ap.add_argument("--base-url", required=True)
    ap.add_argument("--db-url", required=True)
    ap.add_argument("--cookie-file", required=True)
    ap.add_argument("--mapping", required=True, help="a framework name or a mapping file path")
    ap.add_argument("--result", required=True)
    ap.add_argument("--expect-file", required=True)
    ap.add_argument("--requests", type=int, default=1000)
    ap.add_argument("--monitor-role", required=True,
                    help="the role of --db-url. The counts leave it out. It must differ from the role of the app")
    ap.add_argument("--reference-expect", help="the expect file of the spinup run. W2 bodies stay within 10 percent of it")
    a = ap.parse_args(argv)
    try:
        m = mp.load(a.mapping)
        cookies = read_cookies(a.cookie_file)
        if a.monitor_role == m.get("app_role"):
            raise Failure(f"the monitor role {a.monitor_role!r} is the app_role of the mapping, so the counts would drop every app statement",
                          "connect the checker as a separate role and pass it as --monitor-role")
        db = dbm.PsqlDb(a.db_url, m)
        role = db.current_role()
        if role != a.monitor_role:
            raise Failure(f"--db-url connects as {role!r}, not as the monitor role {a.monitor_role!r}",
                          "put the monitor role in --db-url")
        ref = read_expect_lengths(a.reference_expect) if a.reference_expect else None
        run = Run(Client(a.base_url), db, m, cookies, a.requests, a.monitor_role, reference_lengths=ref)
    except Failure as e:
        print(f"FAIL: {e}", file=sys.stderr)
        return 1
    return execute(run, a.expect_file, a.result)


if __name__ == "__main__":
    sys.exit(main())
