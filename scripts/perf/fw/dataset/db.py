"""PostgreSQL access through psql. The conformance checker uses the Db interface, so tests can use a stub."""

import json
import re
import subprocess

from fw.dataset.errors import Failure

# The three reads of a window. The conformance checker and the runner of issue #86 share them.
STATEMENTS_SQL = """SELECT coalesce(json_agg(t), '[]') FROM (
            SELECT s.query, s.calls, s.rows, r.rolname AS role FROM pg_stat_statements s
            JOIN pg_roles r ON r.oid = s.userid
            WHERE s.dbid = (SELECT oid FROM pg_database WHERE datname = current_database())) t"""
XACTS_SQL = "SELECT xact_commit + xact_rollback FROM pg_stat_database WHERE datname = current_database()"
WAL_SQL = "SELECT wal_bytes FROM pg_stat_wal"

_TS = """to_char({c} at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')"""


def psql(url, sql, variables=None, file=None, timeout=300):
    """Runs one psql call and returns stdout. SQL is a string or a file path."""
    argv = ["psql", "-X", "-q", "-A", "-t", "-v", "ON_ERROR_STOP=1", "-d", url]
    for k, v in (variables or {}).items():
        argv += ["-v", f"{k}={v}"]
    argv += ["-f", file] if file else ["-c", sql]
    try:
        r = subprocess.run(argv, capture_output=True, text=True, timeout=timeout, stdin=subprocess.DEVNULL)
    except FileNotFoundError:
        raise Failure("psql is not on PATH", "install the PostgreSQL client tools") from None
    except subprocess.TimeoutExpired:
        raise Failure(f"psql did not finish in {timeout} s", "check the database server") from None
    if r.returncode != 0:
        raise Failure(f"psql failed: {r.stderr.strip()[:400]}", "check the database URL and the SQL")
    return r.stdout


def query_json(url, sql):
    """Runs a query that returns one JSON value."""
    out = psql(url, sql).strip()
    return json.loads(out) if out else None


class PsqlDb:
    """The real database. `table` and `cols` come from the mapping and are plain identifiers."""

    def __init__(self, url, m):
        self.url = url
        self.t = m["table"]
        self.c = m["columns"]

    def current_role(self):
        return psql(self.url, "SELECT current_user").strip()

    def setting(self, name):
        return psql(self.url, f"SHOW {name}").strip()

    def reset_statements(self):
        psql(self.url, "SELECT pg_stat_statements_reset()")

    def statements(self):
        return query_json(self.url, STATEMENTS_SQL)

    def xact_total(self):
        return int(psql(self.url, XACTS_SQL).strip())

    def wal_bytes(self):
        return int(float(psql(self.url, WAL_SQL).strip()))

    def expected_all(self):
        """Returns {user id: first 50 rows in id order} for every owner, as the five fields."""
        c, t = self.c, self.t
        sql = f"""SELECT coalesce(json_object_agg(u, rows ORDER BY u), '{{}}') FROM (
          SELECT {c['user']} AS u, json_agg(json_build_object(
              'id', id, 'title', {c['title']}, 'body', {c['body']},
              'created_at', {_TS.format(c=c['created'])}, 'updated_at', {_TS.format(c=c['updated'])}) ORDER BY id) AS rows
          FROM (SELECT *, row_number() OVER (PARTITION BY {c['user']} ORDER BY id) AS rn FROM {t}) s
          WHERE rn <= 50 GROUP BY {c['user']}) x"""
        raw = query_json(self.url, sql)
        return {int(k): v for k, v in raw.items()}

    def owners(self):
        return [int(x) for x in psql(self.url, f"SELECT DISTINCT {self.c['user']} FROM {self.t} ORDER BY 1").split()]

    def first_note_id(self, user_id):
        return int(psql(self.url, f"SELECT min(id) FROM {self.t} WHERE {self.c['user']} = {int(user_id)}").strip())

    def get_title(self, note_id):
        return psql(self.url, f"SELECT {self.c['title']} FROM {self.t} WHERE id = {int(note_id)}").rstrip("\n")

    def set_title(self, note_id, title):
        lit = "'" + title.replace("'", "''") + "'"
        psql(self.url, f"UPDATE {self.t} SET {self.c['title']} = {lit} WHERE id = {int(note_id)}")

    def user_id_index_names(self):
        """Names of the indexes on the table whose columns are exactly (user, id)."""
        return query_json(self.url, f"""SELECT coalesce(json_agg(i.relname), '[]') FROM pg_index x
            JOIN pg_class i ON i.oid = x.indexrelid JOIN pg_class t ON t.oid = x.indrelid
            WHERE t.relname = '{self.t}' AND x.indnatts = 2 AND x.indisvalid
            AND (SELECT array_agg(a.attname::text ORDER BY k.ord) FROM unnest(x.indkey::int2[]) WITH ORDINALITY k(attnum, ord)
                 JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = k.attnum) = ARRAY['{self.c['user']}', 'id']""")

    def explain(self, sql, generic=False):
        opt = "(GENERIC_PLAN)" if generic else ""
        return psql(self.url, f"EXPLAIN {opt} {sql}")

    def neutral_list_sql(self, user_id):
        c = self.c
        return (f"SELECT id, {c['title']}, {c['body']}, {c['created']}, {c['updated']} FROM {self.t} "
                f"WHERE {c['user']} = {int(user_id)} ORDER BY id LIMIT 50")


_ws = re.compile(r"\s+")


def normalise_sql(q):
    """Collapses white space, so that the stored text is stable."""
    return _ws.sub(" ", q).strip()
