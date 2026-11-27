#!/usr/bin/env bash
# Browser smoke test of a generated app with the auth module.
# It builds the CLI, generates an app, starts the API (and in node mode the web app), and runs Playwright.
# Usage: run.sh [--list] [extra playwright arguments]
# Set E2E_FRONTEND_MODE=node (the default) or embed (ADR 0039 section 10.6).
#   node:  the modules ci and auth, the todo resource, the Go API and the Node server on two ports.
#   embed: the modules ci, auth, flags, and live, the todo resource with --live, and one Go binary
#          (build tag embedweb) that serves the pages and the API on one port.
# Set E2E_FIXTURE=modules (only with E2E_FRONTEND_MODE=embed) for the module fixture (ADR 0039
#   section 11.13): the modules ci, auth, jobs, apikeys, billing, audit, and mcp, the todo resource
#   with --audit, the specs of tests/modules, and the budget file perf/budgets-embed-modules.json.
#   The default (empty) is the main fixture of the mode.
# Set E2E_PACKAGE_MANAGER=pnpm (the default) or bun (ADR 0039 section 12.11.4). bun needs
#   E2E_FRONTEND_MODE=embed. The bun branch runs with no Node: nonode.sh hides node, npm, npx,
#   corepack, pnpm, and yarn on PATH, puts a spy node first, and fails the run when the spy was called.
# Set E2E_ONLINE=1 to install packages from the network (CI). The default is the offline store
#   (pnpm) or the bun cache (bun, BUN_INSTALL_CACHE_DIR or ~/.bun/install/cache).
# Set E2E_INSTALL_BROWSER=1 to install the requested Playwright browsers (needs the network).
# Set E2E_KEEP=1 to keep the work directory.
# PLAYWRIGHT_BROWSERS_PATH defaults to the browser cache of Playwright for the host system.
# PGCONNECT_TIMEOUT defaults to 10 seconds, so a database server that does not answer stops the run.
# Needs: DATABASE_URL (a disposable database; run.sh empties its public schema when psql exists), Go, and python3.
#   pnpm needs Node 24 and pnpm. bun needs bun 1.4.2 or newer (SPINUP_BUN, PATH, or ~/.spinup-ci/bin).
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo="$(cd "$here/../../.." && pwd)"

mode="${E2E_FRONTEND_MODE:-node}"
case "$mode" in
  node | embed) ;;
  *)
    echo "run.sh: E2E_FRONTEND_MODE=$mode is not known: the launcher supports node and embed." >&2
    echo "  Try: E2E_FRONTEND_MODE=node $0, or E2E_FRONTEND_MODE=embed $0" >&2
    exit 1
    ;;
esac
export E2E_FRONTEND_MODE="$mode"

fixture="${E2E_FIXTURE:-}"
case "$fixture" in
  '') ;;
  modules)
    if [[ "$mode" != embed ]]; then
      echo "run.sh: E2E_FIXTURE=modules needs embed mode, but E2E_FRONTEND_MODE is $mode." >&2
      echo "  Try: E2E_FRONTEND_MODE=embed E2E_FIXTURE=modules $0" >&2
      exit 1
    fi
    ;;
  *)
    echo "run.sh: E2E_FIXTURE=$fixture is not known: the launcher supports an empty value and modules." >&2
    echo "  Try: unset E2E_FIXTURE, or E2E_FRONTEND_MODE=embed E2E_FIXTURE=modules $0" >&2
    exit 1
    ;;
esac
export E2E_FIXTURE="$fixture"

pm="${E2E_PACKAGE_MANAGER:-pnpm}"
case "$pm" in
  pnpm) ;;
  bun)
    # The Node server of node mode needs Node, so only an embed app runs with bun alone.
    if [[ "$mode" != embed ]]; then
      echo "run.sh: E2E_PACKAGE_MANAGER=bun needs embed mode, but E2E_FRONTEND_MODE is $mode." >&2
      echo "  Try: E2E_PACKAGE_MANAGER=bun E2E_FRONTEND_MODE=embed $0" >&2
      exit 1
    fi
    ;;
  *)
    echo "run.sh: E2E_PACKAGE_MANAGER=$pm is not known: the launcher supports pnpm and bun." >&2
    echo "  Try: E2E_PACKAGE_MANAGER=pnpm $0, or E2E_PACKAGE_MANAGER=bun E2E_FRONTEND_MODE=embed $0" >&2
    exit 1
    ;;
esac
export E2E_PACKAGE_MANAGER="$pm"

if [[ -z "${DATABASE_URL:-}" ]]; then
  echo "run.sh: DATABASE_URL is not set." >&2
  echo "  Try: DATABASE_URL=postgres://user:pass@127.0.0.1:5432/e2e?sslmode=disable $0" >&2
  exit 1
fi

export GOTOOLCHAIN="${GOTOOLCHAIN:-local}"
# The bun branch adds no Node and no pnpm to PATH. nonode_enter (below) hides the ones that exist.
if [[ "$pm" == pnpm ]]; then
  export PATH="$repo/scripts/bin:/opt/homebrew/opt/node@24/bin:$PATH"
fi
# A known browser directory: the default of Playwright for the host system.
if [[ -z "${PLAYWRIGHT_BROWSERS_PATH:-}" ]]; then
  if [[ "$(uname -s)" == Darwin ]]; then
    export PLAYWRIGHT_BROWSERS_PATH="$HOME/Library/Caches/ms-playwright"
  else
    export PLAYWRIGHT_BROWSERS_PATH="$HOME/.cache/ms-playwright"
  fi
fi
# psql and the migrations read this, so a server that accepts the connection and never answers
# stops the run at the database step.
export PGCONNECT_TIMEOUT="${PGCONNECT_TIMEOUT:-10}"

work="$(mktemp -d "${TMPDIR:-/tmp}/spinup-e2e.XXXXXX")"
pids=()
# nonode_done is set when the bun branch has run its final nonode_check.
nonode_done=""
cleanup() {
  local status=$?
  for pid in ${pids[@]+"${pids[@]}"}; do
    kill "$pid" 2>/dev/null || true
  done
  for pid in ${pids[@]+"${pids[@]}"}; do
    wait "$pid" 2>/dev/null || true
  done
  # A failed bun run also checks the spy log, so the report shows a Node call that came first.
  if [[ "$pm" == bun && -n "${NONODE_LOG:-}" && -z "$nonode_done" ]] && declare -F nonode_check >/dev/null; then
    nonode_check || status=1
  fi
  if [[ $status -ne 0 ]]; then
    echo "run.sh: failed. Logs are in $work/logs" >&2
  elif [[ -z "${E2E_KEEP:-}" ]]; then
    rm -rf "$work"
  fi
  exit "$status"
}
trap cleanup EXIT
mkdir -p "$work/logs"

# fail prints what failed and a Try: line, then stops the launcher.
fail() {
  echo "run.sh: $1" >&2
  echo "  Try: $2" >&2
  exit 1
}

# run_logged <log name> <what> <command...> runs the command with its output in logs/<log name>.log.
# When the command fails, the launcher stops with an error that names the step and the log.
run_logged() {
  local name=$1 what=$2
  shift 2
  "$@" >"$work/logs/$name.log" 2>&1 || fail "$what failed (mode $mode)." "read $work/logs/$name.log"
}

# free_port prints a free loopback port. It never gives 55432 (another project's Postgres) or a
# port that an argument names, so two calls give two distinct ports.
free_port() {
  python3 -I -c '
import socket, sys
taken = {55432} | {int(a) for a in sys.argv[1:]}
for _ in range(100):
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
    s.close()
    if port not in taken:
        print(port)
        sys.exit(0)
sys.exit(1)' "$@" || fail "no free loopback port was found." "stop some local servers and run the launcher again"
}

# finish_nonode runs the final no-node check of the bun branch. A call of a spy fails the run.
finish_nonode() {
  [[ "$pm" == bun ]] || return 0
  nonode_done=1
  nonode_check || exit 1
}

wait_for() {
  local url=$1 name=$2
  for _ in $(seq 1 120); do
    if curl -fsS -o /dev/null "$url"; then return 0; fi
    sleep 0.5
  done
  echo "run.sh: $name did not answer at $url within 60 seconds." >&2
  echo "  Try: read the logs in $work/logs" >&2
  return 1
}

if [[ "$pm" == bun ]]; then
  # Before the first build, so the CLI build, spinup new, and every generator run with no Node.
  echo "==> hide Node from PATH (bun)"
  # shellcheck source=testdata/e2e/web/nonode.sh
  source "$here/nonode.sh"
  nonode_enter "$work/nonode"
fi

echo "==> build the CLI (mode $mode, $pm)"
run_logged cli-build "go build of the CLI" bash -c "cd '$repo' && go build -o '$work/spinup' ./cmd/spinup"

echo "==> generate the app"
cd "$work"
if [[ "$fixture" == modules ]]; then
  # The module fixture (ADR 0039 section 11.13.1): the browser pages of apikeys and billing, the
  # history page of an audited resource, and the MCP endpoint. It has no flags, no live, and no mail.
  modules=(--modules 'ci,auth,jobs,apikeys,billing,audit,mcp' --frontend-mode embed)
  resource_flags=(--audit)
elif [[ "$mode" == embed ]]; then
  # mail adds the reset pages. The API sends each mail to SMTP_URL on a free loopback port, where
  # reset.spec.ts listens with a small SMTP sink in the Playwright process. No other process starts.
  modules=(--modules 'ci,auth,flags,live,mail' --frontend-mode embed)
  resource_flags=(--live)
else
  modules=(--modules 'ci,auth')
  resource_flags=()
fi
if [[ "$pm" == bun ]]; then
  modules+=(--package-manager bun)
fi
SPINUP_KIT_REPLACE="$repo/kit" run_logged new "spinup new" \
  ./spinup new demo --module example.com/demo "${modules[@]}" --no-git --non-interactive
cd demo

api_port="$(free_port)"
if [[ "$mode" == embed ]]; then
  # One Go binary serves the pages and the API, so all three origins are the same.
  origin="http://127.0.0.1:$api_port"
  # Only the main embed fixture has the mail module. E2E_SMTP_PORT stays empty for the others.
  if [[ -z "$fixture" ]]; then
    smtp_port="$(free_port "$api_port")"
    smtp_url="smtp://127.0.0.1:$smtp_port"
  fi
else
  web_port="$(free_port "$api_port")"
  origin="http://127.0.0.1:$web_port"
fi
api_url="http://127.0.0.1:$api_port"

cat >.env <<ENV
SPINUP_ENV=dev
PORT=$api_port
LOG_LEVEL=info
DATABASE_URL=$DATABASE_URL
PUBLIC_ORIGIN=$origin
ENV

# The test database must be empty, or a table from an earlier run would hide a migration change.
if command -v psql >/dev/null 2>&1; then
  echo "==> reset the test database"
  psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -q -c 'DROP SCHEMA public CASCADE' -c 'CREATE SCHEMA public' \
    >"$work/logs/reset.log" 2>&1 ||
    fail "the reset of the test database failed (mode $mode): the server of DATABASE_URL did not answer within $PGCONNECT_TIMEOUT seconds, or it refused the reset." \
      "check the server with pg_isready -d \"\$DATABASE_URL\", then read $work/logs/reset.log"
fi

if [[ "$fixture" == modules ]]; then
  # The roles, the apikeys plans, and the billing plans of app_gate_billing.txtar (declaration.toml).
  # The key prefix gate is the start of each token that apikeys.spec.ts reads.
  cat >>spinup.toml <<'TOML'

[auth]
roles = ["admin", "member", "pro"]
admin_role = "admin"
default_role = "member"

[apikeys]
prefix = "gate"
default_plan = "free"

[apikeys.plans.free]
per_minute = 60
per_day = 1000

[apikeys.plans.pro]
per_minute = 600
per_day = 100000

[billing]
default_plan = "free"

[[billing.plans]]
name = "free"
features = ["basic"]
apikeys_plan = "free"

[[billing.plans]]
name = "pro"
prices = ["pro_monthly", "pro_metered"]
features = ["basic", "export"]
apikeys_plan = "pro"
role = "pro"
meter = "api_calls"
TOML
  echo "==> generate the roles, the apikeys plans, and the billing plans"
  run_logged roles "spinup g roles" "$work/spinup" g roles
  run_logged apikeys "spinup g apikeys" "$work/spinup" g apikeys
  run_logged billing "spinup g billing" "$work/spinup" g billing
fi

echo "==> generate the todo resource and migrate"
run_logged resource "spinup g resource todo" \
  "$work/spinup" g resource todo title:string done:bool 'due:date?' ${resource_flags[@]+"${resource_flags[@]}"}
run_logged migrate "spinup db migrate up" "$work/spinup" db migrate up

if [[ "$mode" == embed && -z "$fixture" ]]; then
  # A public flag for the flags admin case of todos.spec.ts (the root load reads /api/flags).
  cat >>spinup.toml <<'TOML'

[flags.beta_banner]
description = "The beta banner"
default = false
public = true
owner = "ops@example.com"
expires = "2099-12-31"
TOML
  run_logged flags "spinup g flags" "$work/spinup" g flags
  # A fixture page that prints the public flag of the root load. shell.spec.ts opens it with a
  # client navigation after a flags save, so the case reads the state of the browser.
  mkdir -p web/src/routes/flag-probe
  cat >web/src/routes/flag-probe/+page.svelte <<'SVELTE'
<script lang="ts">
	import { flag } from '#lib/flags.js';
	import type { PageProps } from './$types';

	let { data }: PageProps = $props();
</script>

<h1>Flag probe</h1>
<p data-testid="flag-beta-banner">{flag(data, 'beta_banner') ? 'on' : 'off'}</p>
SVELTE
fi

offline=(--offline)
if [[ -n "${E2E_ONLINE:-}" ]]; then offline=(); fi

# The JavaScript commands of each package manager. bun runs every tool with --bun, so a Node on
# PATH can never take the runtime (ADR 0039 section 12.2).
if [[ "$pm" == bun ]]; then
  js_run=(bun --bun run)
  playwright=(bunx --bun --no-install playwright)
else
  js_run=(pnpm run)
  playwright=(pnpm exec playwright)
fi

if [[ "$mode" == embed ]]; then
  echo "==> install, check, test, and build the web app ($pm)"
  cd web
  run_logged "$pm-install" "$pm install" "$pm" install --frozen-lockfile ${offline[@]+"${offline[@]}"}
  run_logged "$pm-check" "${js_run[*]} check" "${js_run[@]}" check
  run_logged "$pm-test" "${js_run[*]} test" "${js_run[@]}" test
  # PUBLIC_ORIGIN is part of the client build. The adapter copies web/build to api/internal/webdist/dist.
  PUBLIC_ORIGIN="$origin" run_logged "$pm-build" "${js_run[*]} build" "${js_run[@]}" build
  [[ -f ../api/internal/webdist/dist/index.html ]] ||
    fail "the web build did not reach api/internal/webdist/dist." "check the adapter in web/vite.config.js and read $work/logs/$pm-build.log"
  echo "==> build the API with the embedded web app"
  run_logged api-build "go build -tags embedweb of the API" \
    bash -c "cd ../api && go build -tags embedweb -o ../api.bin ./cmd/api"
  # An account with the admin role of the flags module, or of the apikeys module in the module
  # fixture (ADR 0024: the operator user command). Registration gives the default role, so only
  # this command can create the admin.
  admin_email="e2e-admin@example.com"
  if [[ "$fixture" == modules ]]; then
    admin_role="$(sed -n "s/^export const adminRole = '\(.*\)';\$/\1/p" src/lib/apikeys.gen.ts)"
    [[ -n "$admin_role" ]] || fail "web/src/lib/apikeys.gen.ts names no admin role." "run spinup g apikeys in the app and read $work/logs/apikeys.log"
  else
    admin_role="$(sed -n "s/^export const adminRole = '\(.*\)';\$/\1/p" src/lib/flags.gen.ts)"
    [[ -n "$admin_role" ]] || fail "web/src/lib/flags.gen.ts names no admin role." "run spinup g flags in the app and read $work/logs/flags.log"
  fi
  printf '%s' 'correct horse battery staple' |
    (cd .. && SPINUP_ENV=dev DATABASE_URL="$DATABASE_URL" ./api.bin user create --email "$admin_email" \
      --role "$admin_role" --password-stdin) >"$work/logs/admin-user.log" 2>&1 ||
    fail "the creation of the admin account failed." "read $work/logs/admin-user.log"
else
  echo "==> build the API"
  run_logged api-build "go build of the API" bash -c "cd api && go build -o ../api.bin ./cmd/api"

  echo "==> build the web app"
  cd web
  run_logged pnpm-install "pnpm install" pnpm install --frozen-lockfile ${offline[@]+"${offline[@]}"}
  # adapter-node bakes PUBLIC_ORIGIN into the build (ADR 0002 rule 2).
  PUBLIC_ORIGIN="$origin" API_URL="$api_url" run_logged pnpm-build "pnpm build" pnpm build
fi

if [[ -n "${E2E_INSTALL_BROWSER:-}" ]]; then
  browsers=(chromium)
  if [[ "${E2E_BROWSERS:-}" == "all" ]]; then
    browsers=(chromium firefox webkit)
  fi
  echo "==> install ${browsers[*]} in $PLAYWRIGHT_BROWSERS_PATH"
  "${playwright[@]}" install --with-deps "${browsers[@]}"
fi

echo "==> copy the tests"
mkdir -p e2e
cp "$here/playwright.config.ts" e2e/
cp -R "$here/tests" e2e/

if [[ "${1:-}" == "--list" ]]; then
  shift
  # The config selects the specs of the mode and the fixture, so the list needs both variables.
  E2E_FRONTEND_MODE="$mode" E2E_FIXTURE="$fixture" \
    "${playwright[@]}" test --config e2e/playwright.config.ts --list "$@"
  finish_nonode
  exit 0
fi

# The bundle check runs right before the built app is served. Each mode has its own budget file:
# the embed fixture is another app (ADR 0039 section 10.9). The module fixture is a third app
# (ADR 0039 section 11.13.3).
if [[ "$fixture" == modules ]]; then
  budgets="$repo/perf/budgets-embed-modules.json"
elif [[ "$mode" == embed ]]; then
  budgets="$repo/perf/budgets-embed.json"
else
  budgets="$repo/perf/budgets.json"
fi
# A missing budget file is a failure. A run with no limit proves nothing about the bundle.
[[ -f "$budgets" ]] ||
  fail "the budget file ${budgets#"$repo"/} is missing." "restore the file from git, or measure with python3 -I scripts/perf/bundle.py measure web/build and write the two limits"
echo "==> check the client bundle against ${budgets#"$repo"/}"
python3 -I "$repo/scripts/perf/bundle.py" check build "$budgets" ||
  fail "the client bundle is above a budget of ${budgets#"$repo"/}." "make the client code smaller, or change the budget with a reason in the commit"
# The report of a run needs the totals, so print them too.
python3 -I "$repo/scripts/perf/bundle.py" measure build ||
  fail "the measure of the client bundle failed." "run python3 -I scripts/perf/bundle.py measure web/build in the app"

echo "==> start the API on $api_url"
# exec, so the recorded PID is the API itself and cleanup stops it (a subshell PID would leave
# the API running).
# env execs the API in place, so the PID stays the API. Only embed mode sets SMTP_URL.
(cd .. && PORT="$api_port" PUBLIC_ORIGIN="$origin" SPINUP_API_DOCS=true \
  exec env ${smtp_url:+"SMTP_URL=$smtp_url"} ./api.bin >"$work/logs/api.log" 2>&1) &
pids+=($!)
if [[ "$mode" == node ]]; then
  echo "==> start the web app on $origin"
  # ADDRESS_HEADER and XFF_DEPTH are the production values of compose.yml. hooks.server.ts then sends
  # the client address of a browser request to the API (ratelimit.spec.ts sends a public one). A
  # request without the header gets no client address, and the hook warns once.
  PORT="$web_port" HOST=127.0.0.1 PUBLIC_ORIGIN="$origin" API_URL="$api_url" \
    ADDRESS_HEADER=X-Forwarded-For XFF_DEPTH=1 node build >"$work/logs/web.log" 2>&1 &
  pids+=($!)
fi

wait_for "$api_url/healthz" "the API"
if [[ "$mode" == node ]]; then
  wait_for "$origin/healthz" "the web app"
fi

echo "==> run Playwright (mode $mode${fixture:+, fixture $fixture})"
# In node mode a reverse proxy sends /api to the Go API in production. Here the tests call the API
# directly. In embed mode the binary serves /api on the page origin.
E2E_FRONTEND_MODE="$mode" E2E_FIXTURE="$fixture" E2E_BASE_URL="$origin" E2E_API_URL="$api_url" E2E_ADMIN_EMAIL="${admin_email:-}" \
  E2E_SMTP_PORT="${smtp_port:-}" \
  "${playwright[@]}" test --config e2e/playwright.config.ts "$@"

# The generated app's own smoke test (web/playwright.config.ts, web/e2e/smoke.spec.ts), the
# suite that its e2e.yml runs in CI. Its config reads PUBLIC_ORIGIN.
echo "==> run the app's own Playwright smoke test"
PUBLIC_ORIGIN="$origin" "${playwright[@]}" test e2e/smoke.spec.ts

# The proof of the bun branch: no spy was called in the whole run.
finish_nonode
