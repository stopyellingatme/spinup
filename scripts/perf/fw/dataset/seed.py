#!/usr/bin/env python3
"""The seed driver of the framework benchmark (issue #85).

    python3 -m fw.dataset.seed seed --base-url http://127.0.0.1:8080 --mapping spinup \\
        --db-url postgres://.../app --admin-url postgres://.../postgres \\
        --cookie-file cookies.txt --stop-cmd "docker stop fwbench-app"
    python3 -m fw.dataset.seed restore --admin-url postgres://.../postgres --target app
    python3 -m fw.dataset.seed template --admin-url postgres://.../postgres --source app \\
        --template bench_seed --mapping spinup

`seed` signs up and signs in 100 users with the HTTP API of the framework, fills the notes table with
seed.sql, writes the cookie file, stops the app (the --stop-cmd), runs two vacuum passes (VACUUM (FREEZE,
ANALYZE), then VACUUM (FREEZE)), and copies the database to the template bench_seed. The vacuum sets the
hint bits and the visibility map before the copy, so the first read of a page after a restore writes no WAL.
With --no-template, `seed` stops after the cookie file: the caller stops the app and runs `template`.
`template` runs the same two vacuum passes on the source, copies it to the template, and prints the digest.
`restore` makes a new database from the template. Run the commands from scripts/perf.
The app must run with a new empty database and the fixed secret keys that the measured container shares.
"""

import argparse
import re
import shlex
import subprocess
import sys
import time
from pathlib import Path

if __package__ in (None, ""):
    sys.path.insert(0, str(Path(__file__).resolve().parents[2]))

from fw.dataset import db as dbm, mapping as mp
from fw.dataset.errors import Failure
from fw.dataset.httpc import Client, sign

HERE = Path(__file__).resolve().parent
_NAME = re.compile(r"^[A-Za-z_][A-Za-z0-9_]*$")


def _name(n):
    if not _NAME.match(n):
        raise Failure(f"the database name {n!r} is not a plain identifier", "use letters, digits, and underscores")
    return n


def sign_up_all(client, m, users):
    """Signs up and signs in each user in order. Returns (user ids, cookies). Fails on any problem."""
    ids, cookies = [], []
    for n in range(1, users + 1):
        _, _, st, body = sign(client, m, "signup", n)
        if st not in m["signup"]["ok_status"]:
            raise Failure(f"sign-up of user {n} answered {st}: {body[:160]!r}",
                          "start the app with a new empty database and with the rate limit off, then run the seed again")
        uid, cookie, st, body = sign(client, m, "signin", n)
        if uid is None or not cookie:
            raise Failure(f"sign-in of user {n} answered {st} with no user id or no {m['cookie_name']} cookie: {body[:160]!r}",
                          "check the signin request and user_id_path of the mapping")
        if ids and int(uid) <= ids[-1]:
            raise Failure(f"user {n} has the id {uid}, after the id {ids[-1]}", "start the app with a new empty database")
        ids.append(int(uid))
        cookies.append(cookie)
    return ids, cookies


def write_cookie_file(path, cookies):
    Path(path).write_text("# one Cookie header value for each user, in user order\n" + "\n".join(cookies) + "\n",
                          encoding="utf-8")


def load_data(db_url, m, ids, per_user=100):
    """Applies schema.sql (neutral schema only) and seed.sql."""
    if m["schema"] == "neutral":
        dbm.psql(db_url, None, file=str(HERE / "schema.sql"))
    c = m["columns"]
    dbm.psql(db_url, None, file=str(HERE / "seed.sql"), variables={
        "tbl": m["table"], "c_user": c["user"], "c_title": c["title"], "c_body": c["body"],
        "c_created": c["created"], "c_updated": c["updated"], "ids": ",".join(map(str, ids)), "per_user": per_user})


def table_digest(db_url, m):
    """A digest of the table content, to compare two seed runs."""
    c = m["columns"]
    return dbm.psql(db_url, f"SELECT md5(string_agg(concat_ws('|', id, {c['user']}, {c['title']}, {c['body']}, "
                            f"{c['created']}, {c['updated']}), E'\\n' ORDER BY id)) FROM {m['table']}").strip()


def vacuum_freeze(db_url):
    """Freezes and analyzes the seeded database, in two passes. A read of the template then writes no WAL.

    The first pass freezes the tables and writes the planner statistics. The new rows of pg_statistic have
    no hint bits yet, and the first read of them writes a full page image (data checksums are on). The second
    pass freezes these rows too. Measured on the Next app: 3 pages of pg_statistic after the first pass, 0 after the second.
    """
    dbm.psql(db_url, "VACUUM (FREEZE, ANALYZE)")
    dbm.psql(db_url, "VACUUM (FREEZE)")


def prepare_template(db_url, admin_url, source, template):
    """The last two seed steps, in this order: the vacuum on the seeded database, then the template copy."""
    vacuum_freeze(db_url)
    create_template(admin_url, source, template)


def create_template(admin_url, source, template):
    """Copies the database `source` to the template database. No other session may use `source`."""
    source, template = _name(source), _name(template)
    dbm.psql(admin_url, f"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '{source}' AND pid <> pg_backend_pid()")
    dbm.psql(admin_url, f'DROP DATABASE IF EXISTS "{template}"')
    dbm.psql(admin_url, f'CREATE DATABASE "{template}" TEMPLATE "{source}" STRATEGY file_copy')


def db_url(admin_url, name):
    """The URL of the database `name` on the server of `admin_url`. The query string stays."""
    base, _, query = admin_url.partition("?")
    return base.rsplit("/", 1)[0] + "/" + _name(name) + ("?" + query if query else "")


def make_template(admin_url, source, template, m):
    """Freezes the source, copies it to the template, and returns the digest of the template.

    The two vacuum passes of vacuum_freeze set the hint bits and the visibility map before the copy.
    Without them, the first reads after a restore can write WAL (data checksums, design risk R9).
    """
    vacuum_freeze(db_url(admin_url, source))
    create_template(admin_url, source, template)
    return table_digest(db_url(admin_url, template), m)


def restore(admin_url, template, target):
    """Makes the database `target` from the template. Returns the seconds that it took."""
    template, target = _name(template), _name(target)
    t0 = time.monotonic()
    dbm.psql(admin_url, f'DROP DATABASE IF EXISTS "{target}" WITH (FORCE)')
    dbm.psql(admin_url, f'CREATE DATABASE "{target}" TEMPLATE "{template}" STRATEGY file_copy')
    return time.monotonic() - t0


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    sub = ap.add_subparsers(dest="cmd", required=True)
    s = sub.add_parser("seed")
    s.add_argument("--base-url", required=True)
    s.add_argument("--mapping", required=True)
    s.add_argument("--db-url", required=True, help="the database of the app")
    s.add_argument("--admin-url", required=True, help="a URL of the postgres database, to make the template")
    s.add_argument("--cookie-file", required=True)
    s.add_argument("--users", type=int, default=100)
    s.add_argument("--per-user", type=int, default=100)
    s.add_argument("--template", default="bench_seed")
    s.add_argument("--stop-cmd", help="the command that stops the app (no shell). Without it, stop the app yourself first")
    s.add_argument("--no-template", action="store_true",
                   help="stop after the cookie file. The caller stops the app and runs the template command")
    t = sub.add_parser("template")
    t.add_argument("--admin-url", required=True, help="a URL of the postgres database")
    t.add_argument("--source", required=True, help="the seeded database. No session may use it")
    t.add_argument("--template", default="bench_seed")
    t.add_argument("--mapping", required=True)
    r = sub.add_parser("restore")
    r.add_argument("--admin-url", required=True)
    r.add_argument("--template", default="bench_seed")
    r.add_argument("--target", required=True)
    a = ap.parse_args(argv)
    try:
        if a.cmd == "restore":
            print(f"restored {a.target} from {a.template} in {restore(a.admin_url, a.template, a.target):.2f} s")
            return 0
        m = mp.load(a.mapping)
        if a.cmd == "template":
            digest = make_template(a.admin_url, a.source, a.template, m)
            print(f"template {a.template} from {a.source}, digest {digest}")
            return 0
        ids, cookies = sign_up_all(Client(a.base_url), m, a.users)
        load_data(a.db_url, m, ids, a.per_user)
        write_cookie_file(a.cookie_file, cookies)
        if a.no_template:
            print(f"seeded {a.users} users, {a.users * a.per_user} notes, digest {table_digest(a.db_url, m)}")
            return 0
        if a.stop_cmd:
            r = subprocess.run(shlex.split(a.stop_cmd), capture_output=True, text=True, stdin=subprocess.DEVNULL)
            if r.returncode:
                raise Failure(f"the stop command failed: {r.stderr.strip()[:200]}", "stop the app and run the template step again")
        name = a.db_url.rsplit("/", 1)[-1].split("?")[0]
        prepare_template(a.db_url, a.admin_url, name, a.template)
        print(f"seeded {a.users} users, {a.users * a.per_user} notes, digest {table_digest(a.admin_url.rsplit('/', 1)[0] + '/' + a.template, m)}")
        return 0
    except Failure as e:
        print(f"FAIL: {e}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
