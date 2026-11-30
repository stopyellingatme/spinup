"""PostgreSQL steps of the runner through 'docker exec fwbench-pg psql' (issue #86, design section 4.2).

Every call runs as the user postgres inside the PostgreSQL container, so it runs in the PostgreSQL
cpuset and needs no published port. The runner never calls psql during a measured window.
"""

import json
import re

from fw.dataset import conformance as cf
from fw.dataset import db as dbm
from fw.harness.fwlib import PG, HarnessError

ADMIN = "postgres://postgres:postgres@fwbench-pg:5432/postgres?sslmode=disable"
RUN_DB = "run_db"
MONITOR_ROLE = "fwmonitor"
MONDB = f"postgres://{MONITOR_ROLE}:{MONITOR_ROLE}@fwbench-pg:5432/{RUN_DB}?sslmode=disable"

_NAME = re.compile(r"^[A-Za-z_][A-Za-z0-9_]*$")

# The grants of the monitor role (design section 4.2). The cache probe of conformance needs
# pg_write_all_data, and it restores the title it changes.
SETUP_ROLE_SQL = (f"CREATE ROLE {MONITOR_ROLE} LOGIN PASSWORD '{MONITOR_ROLE}'",
                  f"GRANT pg_read_all_stats, pg_read_all_data, pg_write_all_data TO {MONITOR_ROLE}")
# In template1 and postgres: every new database and every template copy inherits these.
SETUP_DB_SQL = ("CREATE EXTENSION IF NOT EXISTS pg_prewarm",
                "CREATE EXTENSION IF NOT EXISTS pg_stat_statements",
                f"GRANT EXECUTE ON FUNCTION pg_stat_statements_reset(oid, oid, bigint, boolean) TO {MONITOR_ROLE}")

SETTINGS = ("fsync", "synchronous_commit", "wal_level", "checkpoint_timeout", "max_wal_size", "autovacuum",
            "autovacuum_naptime", "shared_buffers", "max_connections", "shared_preload_libraries",
            "pg_stat_statements.track", "pg_stat_statements.track_utility", "server_version", "data_checksums",
            "work_mem", "effective_cache_size", "jit")

PREWARM_SQL = ("SELECT count(pg_prewarm(c.oid)) FROM pg_class c WHERE c.relname = ANY({t}) "
               "OR c.oid IN (SELECT indexrelid FROM pg_index WHERE indrelid IN "
               "(SELECT oid FROM pg_class WHERE relname = ANY({t})))")
ACTIVE_SQL = ("SELECT count(*) FROM pg_stat_activity WHERE backend_type = 'client backend' "
              "AND state = 'active' AND pid <> pg_backend_pid()")
TICKS_CMD = "cat /proc/[0-9]*/stat 2>/dev/null; true"


def name(n):
    if not isinstance(n, str) or not _NAME.match(n):
        raise HarnessError(f"the database name {n!r} is not a plain identifier", "a name has letters, digits, and _",
                           "use a framework id that matches ^[a-z][a-z0-9_]*$")
    return n


def url(db):
    return f"postgres://postgres:postgres@fwbench-pg:5432/{name(db)}?sslmode=disable"


def text_array(items):
    """A SQL text array literal of plain identifiers."""
    return "ARRAY[" + ",".join(f"'{name(t)}'" for t in items) + "]::text[]"


def parse_settings(text):
    """Reads 'name|setting' lines (psql -A -t)."""
    out = {}
    for line in text.splitlines():
        key, sep, value = line.partition("|")
        if sep:
            out[key.strip()] = value.strip()
    return out


class PgOps:
    """The PostgreSQL steps. `docker` is a fwlib.Docker or a fake."""

    def __init__(self, docker):
        self.docker = docker
        self.calls = {}  # database -> psql sessions of the runner (each one commits transactions)

    def psql(self, db, sql, check=True, timeout=300, user="postgres"):
        """One psql session. The image trusts 127.0.0.1 inside the container, so no password is needed."""
        self.calls[db] = self.calls.get(db, 0) + 1
        out = self.docker("exec", PG, "psql", "-h", "127.0.0.1", "-U", user, "-XAtq", "-v", "ON_ERROR_STOP=1",
                          "-d", name(db), "-c", sql, check=check, timeout=timeout)
        return out.stdout

    def setup(self):
        for sql in SETUP_ROLE_SQL:
            self.psql("postgres", sql)
        for db in ("template1", "postgres"):
            for sql in SETUP_DB_SQL:
                self.psql(db, sql)

    def settings(self):
        names = ",".join(f"'{s}'" for s in SETTINGS)
        rows = parse_settings(self.psql("postgres", f"SELECT name, setting FROM pg_settings WHERE name IN ({names}) "
                                                    "ORDER BY name"))
        return {k: rows.get(k) for k in SETTINGS}

    def create_db(self, db):
        self.psql("postgres", f'DROP DATABASE IF EXISTS "{name(db)}" WITH (FORCE)')
        self.psql("postgres", f'CREATE DATABASE "{name(db)}"')

    def drop_db(self, db):
        self.psql("postgres", f'DROP DATABASE IF EXISTS "{name(db)}" WITH (FORCE)')

    def prewarm(self, db, tables):
        """Loads the tables and their indexes into shared buffers. Returns the relation count."""
        if not tables:
            return 0
        out = self.psql(db, PREWARM_SQL.format(t=text_array(tables))).strip()
        return int(out or 0)

    def checkpoint(self):
        self.psql("postgres", "CHECKPOINT")

    def active_clients(self):
        return int(self.psql("postgres", ACTIVE_SQL).strip() or 0)

    def backend_ticks(self, parse):
        """utime + stime of each process in the PostgreSQL container, through `parse`."""
        out = self.docker("exec", PG, "sh", "-c", TICKS_CMD, check=False)
        return parse(out.stdout)

    def before(self, db, parse_ticks):
        """The reads before a window: the statement reset, the transactions, the WAL, and the ticks.

        The reads run as the monitor role, so app_statements leaves them out.
        """
        self.psql(db, "SELECT pg_stat_statements_reset()", user=MONITOR_ROLE)
        self._mark = self.calls.get(db, 0)
        xacts = int(self.psql(db, dbm.XACTS_SQL, user=MONITOR_ROLE).strip())
        wal = int(float(self.psql(db, dbm.WAL_SQL, user=MONITOR_ROLE).strip()))
        return {"app_calls": 0, "app_rows": 0, "xacts": xacts, "wal_bytes": wal,
                "backend_ticks": self.backend_ticks(parse_ticks)}

    def after(self, db, monitor_role, app_role, ticks=None):
        """The reads after a window. `ticks` are the backend ticks read at once after the load.

        Returns (record, runner xacts). The runner xacts are the psql sessions of the runner on `db`
        between the two transaction reads. The window subtracts them, as conformance.py does.
        """
        stmts = json.loads(self.psql(db, dbm.STATEMENTS_SQL, user=MONITOR_ROLE).strip() or "[]")
        app = cf.app_statements(stmts, monitor_role, app_role)
        runner_xacts = self.calls.get(db, 0) - self._mark  # the x0 read, the WAL read, the statement read
        xacts = int(self.psql(db, dbm.XACTS_SQL, user=MONITOR_ROLE).strip())
        wal = int(float(self.psql(db, dbm.WAL_SQL, user=MONITOR_ROLE).strip()))
        rec = {"app_calls": sum(s["calls"] for s in app), "app_rows": sum(s.get("rows", 0) for s in app),
               "xacts": xacts, "wal_bytes": wal, "backend_ticks": ticks if ticks is not None else {}}
        return rec, runner_xacts

    def started_at(self):
        return self.docker("inspect", "--format", "{{.State.StartedAt}}", PG).stdout.strip()
