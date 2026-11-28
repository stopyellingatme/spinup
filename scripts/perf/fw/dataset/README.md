# Dataset and conformance of the framework benchmark

Issue #85 of the epic #79. Every framework gets the same data and the same neutral contract.
Run each command from `scripts/perf`. The code uses the Python standard library and `psql`.

## Files

| File | Use |
|---|---|
| `schema.sql` | The neutral `notes` table and the index on `(user_id, id)`. |
| `seed.sql` | The deterministic seed: 100 users, 100 notes for each user, a 200 character body, fixed timestamps. |
| `contract.json` | The W2 contract as a JSON schema. It is for readers. |
| `contract.py` | The hand-written checker of the same rules. |
| `conformance.py` | The conformance checker. |
| `seed.py` | The seed driver and the template database tools. |
| `mappings/<framework>.json` | The mapping of one framework. |

## The W2 contract

The list route answers `200` with a JSON object that has the key `items`. The array has exactly 50
objects with exactly the fields `id`, `title`, `body`, `created_at`, and `updated_at`. The timestamps are
RFC 3339 strings in any offset form. The checker compares them as instants. The items are the first 50
notes of the cookie owner in `id` order. Other top-level keys, such as `total`, are allowed.
The size rule limits them: the body stays within 10 percent of the reference body (`--reference-expect`).
The `Content-Type` is `application/json`. A request without a cookie answers `401`.

## How a framework author supplies a mapping

Copy `mappings/spinup.json` and change these keys.

- `framework`: the name of the framework.
- `schema`: use `neutral` when the seed driver makes the table with `schema.sql`. Use `framework` when the
  framework makes its own table with a migration.
- `protocol`: `prepared` or `simple`. This is the query protocol of the database driver. The result file records it.
- `table` and `columns`: the names of the table and of the columns `user`, `title`, `body`, `created`, `updated`. The key column is `id`.
- `cookie_name`, `healthz_path`, `list_path`: the session cookie name and the two routes.
- `email_pattern` and `password`: user `n` gets the email `email_pattern.format(n=n)`. All users share one password.
- `signup` and `signin`: the method, the path, a JSON body with `{email}` and `{password}`, and the `ok_status` list.
  `signin` also has `user_id_path`, the dotted path of the user id in the answer.
- `app_role`: the database role of the app, or `null`. With `null`, the checker counts every role
  except the monitor role.
- `seed_env`: the environment that the app needs for the seed. For example, the rate limit must be off.

## How a framework author supplies a seed command

1. Start the app and PostgreSQL with a new empty database, the fixed secret keys that the measured container shares, and the `seed_env` of the mapping.
2. Run the seed command. It signs up and signs in 100 users with the same password, loads the notes, writes the cookie file, stops the app, runs `VACUUM (FREEZE, ANALYZE)` and then `VACUUM (FREEZE)`, and copies the database to the template `bench_seed`.
   The vacuum comes before the copy. It sets the hint bits and the all-visible flags, so the first read of a page after a restore writes no WAL.
   PostgreSQL 18 has data checksums on by default. A hint bit on a page then writes a full page image of 8 KB.
   The second pass is needed: the first pass ends with `ANALYZE`, which adds new rows to `pg_statistic`, and the first plan reads them and sets their hint bits.

```
python3 -m fw.dataset.seed seed --base-url http://127.0.0.1:8080 --mapping spinup \
  --db-url postgres://postgres:postgres@127.0.0.1:5432/app --admin-url postgres://postgres:postgres@127.0.0.1:5432/postgres \
  --cookie-file cookies.txt --stop-cmd "docker stop fwbench-app"
```

The session runner (`runner/fwbench.py`) splits this step in two. It runs `seed` with `--no-template`, so the seed stops after the cookie file. The runner then stops the app itself and runs `template`.
The `template` command runs the two vacuum passes (`VACUUM (FREEZE, ANALYZE)`, then `VACUUM (FREEZE)`) on the seed database, copies it to the template, and prints the digest of the data.

```
python3 -m fw.dataset.seed seed --no-template --base-url http://fwbench-app:8080 --mapping spinup \
  --db-url postgres://postgres:postgres@fwbench-pg:5432/seed_spinup --admin-url postgres://postgres:postgres@fwbench-pg:5432/postgres \
  --cookie-file /fwdata/spinup/cookies.txt
python3 -m fw.dataset.seed template --admin-url postgres://postgres:postgres@fwbench-pg:5432/postgres \
  --source seed_spinup --template bench_seed_spinup --mapping spinup
```

The mapping module has two helpers for the runner. `mapping.email(m, n)` gives the email address of the seed user `n` (the users start at 1). `mapping.render_body(template, values)` fills a sign-in body template. The W3 load uses both to write its body file.
`conformance.app_statements(stmts, monitor_role, app_role)` leaves out the statements of the monitor role and the statistics queries. The runner uses it to count the statements of a window.

Before each repeat, restore a fresh database from the template. The restore uses `STRATEGY file_copy`.

```
python3 -m fw.dataset.seed restore --admin-url postgres://postgres:postgres@127.0.0.1:5432/postgres --target app
```

## The conformance command

Create a separate login role `monitor` with the right to read `pg_stat_statements`, `pg_stat_database`, and the notes table. The app must use another role.
Start the app on the restored database. PostgreSQL must load `pg_stat_statements` with `track=all`
and `track_utility=on`.

```
python3 -m fw.dataset.conformance --base-url http://127.0.0.1:8080 --db-url postgres://monitor:monitor@127.0.0.1:5432/app \
  --monitor-role monitor --cookie-file cookies.txt --mapping spinup --result result.json --expect-file expect.txt \
  --reference-expect spinup-expect.txt
```

The checks run in this order. The first failure stops the run and writes the failure in the result file.

0. Start: `pg_stat_statements.track` must be `all` and `pg_stat_statements.track_utility` must be `on`.
1. W1: 1,000 health requests answer `200` with a body of at most 64 bytes and no `Set-Cookie` header. They make 0 database calls.
2. W2 without a cookie answers `401`.
3. W2 matches the contract for each cookie, with `Content-Type: application/json`. With `--reference-expect FILE`, each body is within 10 percent of the length in the same line of that file. The checker writes `expect.txt` here.
4. No response cache: the checker changes one title in the database, and the next answer must show it.
5. W3: the sign-in answers `200` with `Set-Cookie` and a user id.
6. The window: 1,000 W2 requests. The checker resets `pg_stat_statements` before the window and leaves out the monitor role.
   The monitor role is required (`--monitor-role`). The checker connects as this role, and the app must use another role.
   The window must show at least one list query (a `SELECT` on the table with `LIMIT`) for each request. Zero list queries fail the run.
   Statements for each request must be at most 6. The checker also reads transactions for each request from `pg_stat_database`
   and WAL bytes from `pg_stat_wal`, each after a pause of 1.5 s.
   The WAL label uses the net WAL. The WAL position is cluster wide, so other work can add WAL to a window.
   For example, the first autovacuum of the template databases writes about 300 KB once, in the first minute of a new server.
   The checker therefore sends the 1,000 requests in two windows, one after the other. The raw value is the lower of the two.
   A burst of background WAL falls in one window only. A write on each request shows in both.
   After the two windows, the checker measures an idle window: no requests, the same length, the same pauses, and the same checker sessions.
   The net value is the raw value minus the idle value, and never below 0.
   A framework with more than 100 net WAL bytes for each request has the label `writes on each request`. Other frameworks have the label `read only`.
7. The plan: the list query of the app (it must exist) and the neutral query uses an index scan on `(user_id, id)` with a `Limit` step.

The result file has the checks, the normalised SQL with the call counts and the rows (from `pg_stat_statements`), the rows for each request, the `EXPLAIN` text, the protocol, and the label.
The WAL keys are `wal_window_seconds`, `wal_bytes_windows` (the two request windows), `wal_bytes_window_raw`, `wal_bytes_window_idle`, `wal_bytes_window_net`, and `wal_bytes_per_request_raw`, `_idle`,
and `wal_bytes_per_request` (the net value, the one that the label uses).
The transaction count leaves out the 4 sessions of the checker between the two reads. The error is below one transaction in the window.

## Tests

```
python3 -I -B -m unittest discover -s scripts/perf -p 'test_*.py'
```

The tests use stub servers with deliberate faults. The tests that need PostgreSQL make a new database on
`127.0.0.1:55433` (the variable `FW_TEST_PG` changes the base URL). They skip when the server does not answer.
