---
title: Browser end-to-end suite
parent: Contributing
nav_order: 8
---

# Browser end-to-end suite

The suite checks that a user of a generated app can register, log in, keep the session across server-side rendering, use a resource, and log out.
It runs in a real browser against a generated app.
It also checks the shell of the web app, the API reference page, the sign-in rate limit, and the escape of user text under the Content Security Policy.

```sh
DATABASE_URL='postgres://postgres:postgres@127.0.0.1:5432/e2e?sslmode=disable' \
  testdata/e2e/web/run.sh
```

This page also covers the [bun run with no Node](#run-the-suite-on-bun-with-no-node), the [service trace check](#service-traces), and the nightly workflows.

## What the suite does

The script `testdata/e2e/web/run.sh` does these steps:

1. Build the `spinup` binary.
2. Generate the app `demo` with `--modules ci,auth`. Use the local kit through `SPINUP_KIT_REPLACE`.
3. Write `.env` with your `DATABASE_URL` and two free ports.
4. Empty the `public` schema of the database. Generate the resource `todo title:string done:bool due:date?`, and run the migrations.
5. Build the API binary and the web app.
6. Start the API and `node build`, and wait for `/healthz` on both.
7. Run the Playwright tests in Chromium, then run the smoke test that the generated app ships. The smoke test also checks that the home page sends a `Content-Security-Policy` header with `script-src`.
8. Stop both servers, also when a step fails.

The tests are in `testdata/e2e/web/tests/` (`auth.spec.ts`, `todos.spec.ts`, `shell.spec.ts`, `apidocs.spec.ts`, `ratelimit.spec.ts`, and `xss.spec.ts`). They use role and label locators.

## The XSS test

`xss.spec.ts` creates a todo with the title `<img src=x onerror="window.__xss=1">` (ADR 0036 section 3).
It checks these conditions on the list view, the read view, and the edit view:

- The page shows the title as literal text, and the page has no `img` element with `src="x"`.
- `window.__xss` is not set, and no dialog opened.
- The browser fired no `securitypolicyviolation` event.
- The `Content-Security-Policy` header of the page has a nonce in `script-src`.

The helper `watchCSP` in `tests/helpers.ts` records the `securitypolicyviolation` events of a page.
Use it in a new test when the test must prove that the policy blocks nothing.

## Run the suite

{: .warning }
Use a database that you can lose. When `psql` is on `PATH`, the script runs `DROP SCHEMA public CASCADE` on `DATABASE_URL` before the migrations.

Set `DATABASE_URL` as in the command at the top of this page.
Without `DATABASE_URL`, the script stops and tells you what to set.
If the database server does not answer within `PGCONNECT_TIMEOUT` seconds (default 10), the script stops at the database step.
The script also needs Go and `python3`.
The default run with pnpm also needs Node 24 and pnpm. The bun run needs bun 1.4.2 or newer.
`make e2e` runs the same script and needs `DATABASE_URL` too.

| Option | Effect |
| --- | --- |
| `--list` | List the tests. Do not start the servers. The list still needs `DATABASE_URL`, because the script migrates the database first. |
| `E2E_FRONTEND_MODE=embed` | Test an embed app: one Go binary serves the pages and the API. The default is `node`. |
| `E2E_FIXTURE=modules` | With `E2E_FRONTEND_MODE=embed`, test the module fixture (`apikeys`, `billing`, `audit`, and `mcp`). |
| `E2E_PACKAGE_MANAGER=bun` | With `E2E_FRONTEND_MODE=embed`, build and test the app with bun and no Node. The default is `pnpm`. |
| `E2E_ONLINE=1` | Install npm packages from the network. The default is the offline pnpm store, or the bun cache for bun. |
| `E2E_INSTALL_BROWSER=1` | Install Chromium. With `E2E_BROWSERS=all`, install Chromium, Firefox, and WebKit. |
| `E2E_KEEP=1` | Keep the work directory and its logs. |
| `E2E_BROWSERS=all` | Run the suite in Chromium, Firefox, and WebKit. The default is Chromium only. Set `E2E_INSTALL_BROWSER=1` to install all three. |
| `PLAYWRIGHT_BROWSERS_PATH` | The browser directory. The default is `~/Library/Caches/ms-playwright` on macOS and `~/.cache/ms-playwright` on Linux. |
| `PGCONNECT_TIMEOUT` | The seconds that `psql` and the migrations wait for the database server. The default is 10. |

Other arguments go to `playwright test`. For example, list the tests, or keep the work directory of one run:

```sh
testdata/e2e/web/run.sh --list
E2E_KEEP=1 DATABASE_URL=... testdata/e2e/web/run.sh
```

If a run fails, read the logs in the work directory that the script prints.

## Run the suite on bun with no Node

The bun run proves that a bun embed app installs, checks, tests, builds, and runs its browser suite with no Node (ADR 0039 section 12.11.4).

<!-- doctest: skip -->
```sh
E2E_PACKAGE_MANAGER=bun E2E_FRONTEND_MODE=embed \
  DATABASE_URL='postgres://postgres:postgres@127.0.0.1:5432/e2e?sslmode=disable' \
  testdata/e2e/web/run.sh
```

`E2E_PACKAGE_MANAGER=bun` needs `E2E_FRONTEND_MODE=embed`, because the Node server of node mode needs Node.
With another mode or another package manager, the script stops before the first build and prints a `Try:` line.
`E2E_FIXTURE=modules` works with bun too.

The script finds bun in this order:

1. The env `SPINUP_BUN`. It can name the bun file, or a directory that holds `bun`.
2. Each `bun` on `PATH`.
3. `$HOME/.spinup-ci/bin/bun`.

The script skips a bun below the `npm.bun` pin of `internal/stackversions/stackversions.yaml`.
If it finds no bun at or above the pin, it stops and prints a `Try:` line.
To put a bun at the pin in `$HOME/.spinup-ci/bin`, run `scripts/ci/install-tools.sh bun`.

The bun run does these steps in place of the pnpm steps:

| Step | Command |
| --- | --- |
| Install | `bun install --frozen-lockfile --offline`. With `E2E_ONLINE=1`, the script removes `--offline`. |
| Check | `bun --bun run check` |
| Unit tests | `bun --bun run test` |
| Build | `PUBLIC_ORIGIN=<origin> bun --bun run build` |
| Browsers | `bunx --bun --no-install playwright install --with-deps <browsers>` (only with `E2E_INSTALL_BROWSER=1`) |
| Suite | `bunx --bun --no-install playwright test --config e2e/playwright.config.ts` |

The other steps stay the same: the CLI build, `spinup new` with `--package-manager bun`, the generators, the migrations, the bundle check, and the API binary with the build tag `embedweb`.
`--bun` makes bun the runtime of each tool, so a Node on `PATH` cannot take its place.

An offline install reads the bun cache: `BUN_INSTALL_CACHE_DIR`, else `~/.bun/install/cache`.
The cache must hold every package of `web/bun.lock`.
To fill a cache once, run `bun install` with the network in a directory that holds the lockfile.
To keep a shared cache unchanged, point `BUN_INSTALL_CACHE_DIR` at a private copy.
[Testing with bun](testing-bun.md) shows how the Go tests copy a cache.

### The proof of no Node

`testdata/e2e/web/nonode.sh` holds the filter. `run.sh` sources it and calls `nonode_enter` before the CLI build:

- A new `bin/` directory comes first on `PATH`. It holds links to `bun` and `bunx`.
- `bin/` also holds a spy for each blocked name: `node`, `nodejs`, `npm`, `npx`, `corepack`, `pnpm`, `pnpx`, `yarn`, and `yarnpkg`.
- A spy appends its call to `spy.log` and exits with code 127.
- A shadow directory replaces each `PATH` directory that holds a blocked name.
- The shadow links every other executable of that directory, so `go`, `git`, and `psql` stay.
- The other `PATH` directories stay as they are.

The bun branch does not add Node 24 or `scripts/bin` (pnpm) to `PATH`.
At the end of the run, `nonode_check` fails when `spy.log` has content, and it prints the calls.
When a step fails, the exit trap also runs `nonode_check`, so the report shows a Node call that came before the failure.
Each check prints the path of `spy.log`.
The work directory stays after a failed run, so you can read the log.

The filter does not block the network, because the script can need it (`E2E_ONLINE=1` and `E2E_INSTALL_BROWSER=1`).
`--offline` keeps the install on the cache.

Bun reports 0-based columns in test locations. Do not parse columns from bun or Playwright output.

## Service traces

Run the script to check trace propagation in the Rust and Python templates.

```sh
bash testdata/e2e/services-trace/run.sh
```

The script requires Docker, Go, curl, and Python 3.
The image builds require network access for the pinned images and packages.
The script does not require `DATABASE_URL`.

The script generates an app and both services, then builds their images.
It starts the pinned `grafana/otel-lgtm` image and both services on a private Docker network.
It sends `POST /v1/sum` to each service with the same sampled `traceparent` header.
It reads the trace from Tempo and checks both service spans against the supplied parent ID.
The output shows the trace ID and each parent link.

The script removes its containers, network, and service images when it exits.
Set `E2E_KEEP=1` to keep the work directory and logs after a successful run.
Failed runs always keep the work directory and logs.
Set `SERVICES_TRACE_LOG_DIR` to choose a separate log directory.
The logs include the Tempo response and the expected trace and parent IDs.

The Node template has no trace code, so this script does not cover it.
See [Sidecar services](../services.md#limits-gpus-and-monitoring) for the telemetry of the templates.

## Workflows

- `.github/workflows/nightly.yml` runs `make e2e` every night, with a PostgreSQL service.
- Its `e2e-bun` job runs `make e2e` with `E2E_PACKAGE_MANAGER=bun` and `E2E_FRONTEND_MODE=embed` in Chromium, Firefox, and WebKit. It installs bun with `oven-sh/setup-bun` and installs no Node. The Node of the runner image stays hidden behind the spy.
- Its `services-trace` job runs the service trace script and uploads the logs when it fails.
- `.github/workflows/canary-sveltekit.yml` runs every week. It bumps `@sveltejs/kit`, `svelte`, `vite`, `bits-ui`, and the shadcn-svelte components to the latest versions. It runs `pnpm check` and `pnpm build`. If a step fails, it opens an issue.

## See also

- [Docker-in-Docker deploy suite](dind.md)
- [Monitoring stack boot test](monitoring-boot.md)
- [Sidecar services](../services.md)
- [Contributing](index.md)
