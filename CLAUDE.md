# spinup

spinup is a Buffalo-style CLI. It creates and operates a full stack: a Go API, a SvelteKit web app, PostgreSQL, a Docker Compose deploy to a VM, and OpenTelemetry monitoring with Grafana LGTM. Generated apps must stay easy to upgrade for years.

- CLI module: `github.com/stopyellingatme/spinup` (repository root)
- Runtime library ("kit"): `github.com/stopyellingatme/spinup/kit` (directory `kit/`, its own `go.mod`)
- Plugin SDK: `github.com/stopyellingatme/spinup/plugin-sdk` (directory `plugin-sdk/`, its own `go.mod`, ADR 0014 §1)
- `go.work` is committed. It joins the root module, `kit/`, and `plugin-sdk/`.

Read these before you change anything:
- `docs/design/plan.md`: the approved plan, the milestone unit graphs, and the critic resolutions. The critic resolutions override `architecture.md`.
- `docs/design/architecture.md`: the full design (command tree, layouts, lock format, upgrade algorithm).
- `docs/adr/`: decisions made after the design.

## Rust rewrite (stopped)

The Rust rewrite stopped after R2 (ADR `docs/adr/0022-go-and-sidecar-services.md`). Go stays the language of the CLI, the kit, the plugin SDK, and the generated API. The Go freeze is over. The branches `rust` and `bench` stay as a reference. Do not delete them.

## Corrections to architecture.md (Step 0 verification, 2026-10-13)

`internal/stackversions/stackversions.yaml` is the only source for versions. It overrides the pins in `architecture.md` §3. These corrections matter most:
- Prompts use `charm.land/huh/v2`, and the TUI uses `charm.land/bubbletea/v2`. Do not use the `github.com/charmbracelet/...` paths.
- YAML editing uses `go.yaml.in/yaml/v3` (Node API). `gopkg.in/yaml.v3` is archived.
- TypeScript is 6.x. TypeScript 7 breaks the SvelteKit 3 peer ranges.
- The dev monitoring image is `grafana/otel-lgtm`, not `grafana/docker-otel-lgtm`.
- MinIO is archived. Tests use SeaweedFS for S3.
- cAdvisor is `ghcr.io/google/cadvisor`.
- The SvelteKit rules are in `docs/adr/0002-sveltekit-version.md`. The backup backend decision is in `docs/adr/0004-backup-backend.md`.
- The M1 contracts (`db migrate` through the app binary, the API lockfiles, the doc-test format) are in `docs/adr/0005-m1-contracts.md`.
- The M2 contracts (upgrade engine types, lock schema 2, template versions and archives, the upgrade worktree) are in `docs/adr/0006-m2-contracts.md`.
- The M3 contracts (generators, post-steps, the OpenAPI and sqlc layout, migrations, jobs) are in `docs/adr/0007-m3-contracts.md`.
- The M4 contracts (the web layout, session and auth API, client generation, the dev loop) are in `docs/adr/0008-m4-contracts.md`. ADR 0041 replaces its package manager and its web server.
- The M5 contracts (ssh access, the VM layout, the deploy lock and journal, hooks, image transport, secrets, production Compose, the test VM) are in `docs/adr/0009-m5-contracts.md`.
- The M6 contracts (telemetry configuration, the monitoring pack and profiles, monitor commands, web tracing) are in `docs/adr/0010-m6-contracts.md`.
- The M7 contracts (backup configuration, backends, in-place restore, backup metrics, the schedule, maintenance, the remote doctor, test storage) are in `docs/adr/0011-m7-contracts.md`.
- The M8 contracts (release assets, versions and signing, installing spinup, generated workflows, `spinup ci`) are in `docs/adr/0012-m8-contracts.md`.
- The M9 contracts (modules, mail and password reset, OIDC, pack plugins) are in `docs/adr/0013-m9-contracts.md`.
- The M10 contracts (tier-2 plugins and the plugin SDK, embed mode, bun and heyapi, OpenTofu, self-update, WAL-G, in-place pg_upgrade, the docs site) are in `docs/adr/0014-m10-contracts.md`.
- The M12 contracts (resource ownership, the API reference, navigation and home, the sign-in flow, resource pages with superforms) are in `docs/adr/0015-m12-contracts.md`. The vendored Scalar bundle `kit/apidocs/assets/` is a shared file (main loop only).
- The auth rate limit contract (endpoints, classes, client addresses, trusted proxies, the 429 answer) is in `docs/adr/0016-auth-rate-limit.md`.
- The DigitalOcean deploy contract (commands, the browser sign-in and token store, the API client, resources and tags, host key pins, provisioning steps, sslip.io, secret generation) is in `docs/adr/0017-digitalocean-deploy.md`.
- The changes from the first live DigitalOcean test (the public repository and the kit pin, the local kit build context, the kit replace on upgrade, `--confirm-env`, the fake API rules, the live test script) are in `docs/adr/0018-live-test-learnings.md`.
- The sidecar services contract (`[[services]]` in `spinup.toml`, `services/<name>/`, the generated Compose files, build and deploy, the Go client, the service templates, plugin service templates, the jobs worker in dev and deploy) is in `docs/adr/0022-go-and-sidecar-services.md`. The contract package `internal/services` is a shared file (main loop only).
- The services follow-ups (public routes and the session check, OTel in the templates, the JavaScript service template (now `--lang bun`, ADR 0041), `spinup ci services` and `ci test-service`, the upkeep of the sidecar pins) are in `docs/adr/0023-services-follow-ups.md`.
- The roles guard (the `[auth]` table of `spinup.toml`, the generated `api/internal/roles/roles.gen.go`, `auth.Roles` and `RequireRole` in the kit, registration modes, the operator `user` command, `--role` in the generators, the `roles-drift` doctor check, out-of-order migrations) is in `docs/adr/0024-roles.md`. `internal/project/project.go` and `internal/project/roles.go` are shared files (main loop only).
- The audit trail (the `audit` module, the table `audit_events` and its triggers, `kit/audit` with `Bind`, `InTx`, `Record`, `List`, and `Prune`, the auth events and actor context, `spinup g audit`, the History endpoint and page, the operator `audit` command, the `audit-wired` doctor check) is in `docs/adr/0025-audit-trail.md`. The audit migration `internal/templates/packs/audit/files/api/db/kit/00006_audit_events.sql` is a shared file (main loop only).
- The PDF report sidecar (`spinup g service <name> --lang python --kind pdf`, the `templates/python-pdf` overlay, WeasyPrint with a blocking URL fetcher and a child process for each render, the `memory` and `tmp_size` keys of `[[services]]`, `httpx.WriteAttachment`, and `pdf.Serve`) is in `docs/adr/0026-pdf-report-sidecar.md`. The lockfiles `internal/gen/service/templates/python-pdf/pyproject.toml` and `uv.lock` are shared files (main loop only).
- JSON v2 and the Go 1.27 minimum (strict request decoding in `httpx.DecodeJSON`, `httpx.CheckJSONBody` and `BodyRules` for generated write routes, v1 kept for responses and persisted JSON) are in `docs/adr/0027-json-v2.md`.
- The kit migration space (pack migrations in `api/db/kit/` with the table `spinup_kit_version`, `db.WithKitMigrations`, the one-time `adopt` step, codemods `0003_kit_migrations` and `0004_kit_testkit`, kit numbers owned by spinup) is in `docs/adr/0028-kit-migration-space.md`.
- Feature flags (the `[flags.<key>]` tables of `spinup.toml`, `spinup g flags`, `kit/x/flags` with the precedence and the sticky bucket, the `flags` module, the store and its refresh, `GET /api/flags` and the admin routes, `/admin/flags`, the doctor checks `flags-drift` and `flags-wired`) are in `docs/adr/0029-feature-flags.md`.
- API keys (the `[apikeys]` table of `spinup.toml` with plans, `spinup g apikeys`, `auth.WithBearer` in the kit, `kit/x/apikeys` with the store, the quotas for each minute and each day, the usage counters, the `/api/me/keys` and admin routes, `/settings/api-keys` and `/admin/apikeys`, the operator `apikeys` command, the doctor checks `apikeys-drift` and `apikeys-wired`) are in `docs/adr/0030-api-keys.md`.
- The MCP server (the `mcp` module, the go-sdk pin, `kit/x/mcp` with `Tool` and the stateless `POST /api/mcp`, the Origin and API key checks, the scope and role filter, `apikeys.WithRPCPath`, the RFC 9728 metadata, `spinup g mcp tool` and `g resource --mcp`, the `mcp-wired` doctor check) is in `docs/adr/0031-mcp-server.md`.
- The billing module (the `[billing]` table of `spinup.toml` with ranked plans, Stripe-hosted Checkout and the Customer Portal, the thin client `kit/x/billing/stripe` pinned to `2026-10-28.endive` and its fake `stripefake`, `kit/x/billing` with the webhook, the sync job, feature gates, and API key usage metering, `apikeys.WithSessionOnly` and `SetPlanForUser`, `spinup g billing`, the doctor checks `billing-drift` and `billing-wired`) is in `docs/adr/0032-billing.md`. `internal/project/billing.go` is a shared file (main loop only).
- Live data (the `live` module, `app.WithDrain`, `kit/x/live` with `Publish`, `Hub`, `Stream`, `Snapshot`, the kit migration `00011_live.sql` with `live_feeds` and `live_outbox`, the wire format with the cursor `<epoch>-<seq>`, the web helper `web/src/lib/live.svelte.ts`, `spinup g live` and `g resource --live`, the doctor check `live-wired`) is in `docs/adr/0033-live.md`. The live migration `internal/templates/packs/live/files/api/db/kit/00011_live.sql` is a shared file (main loop only).
- Web performance and the performance gate (precompressed files, `ETag`, and script hashes in `app.WithSPA`, `httpx.AcceptsEncoding`, the default `Cache-Control` and `httpx.PublicCache`, the doctor check `web-bundle`, the perf suites `web` and `dev`, the metric classes, the committed baseline in `perf/baseline/`, `make perf-gate` with the allocation budgets) are in `docs/adr/0034-web-performance.md`.
- The stricter quality gates (the doctor checks `openapi-drift` and `sqlc-drift`, `client-drift` as a failure, the client diff step in generated CI, the CSP of the web app, the XSS e2e test and `TestNoRawHTML`, the all-modules script, `TestDocsLint` and `TestDocsFacts`, the fuzz targets of `kit/httpx`) are in `docs/adr/0036-quality-gates.md`.
- Agent guidance in generated apps (the files `AGENTS.md`, `AGENTS.project.md`, `CLAUDE.md`, and `.claude/skills/spinup/SKILL.md`, the question `agent_guidance`, the template functions `fragments` and `docurl`, the rows in `fragments/agents-rows.md.tmpl` of each pack, the codemod `0005_agent_guidance`, `docs/llms.txt` and `docsite.LLMS`, the pin notice and `compat.CheckPin`, the doctor check `cli-version`) is in `docs/adr/0035-agent-guidance.md`.
- The Solid 2 investigation (no switch now: the spike results on the branch `spike/solid2`, the readiness gates, the hard-cutover design, the seams `webtool.BuildDir` and `ClientDir`, `bundle.py --assets`, the pattern table of `TestNoRawHTML`, and `app.WithSPAOptions`) is in `docs/adr/0038-solid2-investigation.md`. The web pack stays on SvelteKit 3. Do not delete the branch `spike/solid2`.
- Embed mode with sign-in (one Go binary serves an SPA: the browser session layer `web/src/lib/session.svelte.ts`, `session-watch.ts`, and `sign-out.ts`, the guards of `web/src/lib/auth.ts`, the embed pages of the packs `auth`, `flags`, and `live`, the resource and page generators with a universal load, the reset link in the URL fragment with `auth.WithResetFragment`) is in `docs/adr/0039-embed-auth-spa.md`. Section 10 holds the contracts, and section 10.10 holds the rulings of the build. Section 11 holds stage 4: the embed pages of `apikeys`, `billing`, `audit`, and `mcp`. Embed mode refuses no module. Section 12 holds the contract of bun as the only JavaScript tool (the `--bun` runtime rule of `internal/webtool`, the `oven-bun` and `setup-bun` pins, `bun_packages`, the bun service template). Since ADR 0041 this layout is the only web layout. Do not delete the branch `spike/embed-auth`.
- Open source terms (MIT and one root `LICENSE`, the generated code statement in `README.md`, `THIRD_PARTY_NOTICES.md`, contribution terms, the three rulesets in `.github/rulesets/` with the six required checks, `scripts/github/apply-rulesets.sh`, the repository settings, workflow hardening, `TestRulesetsMatchWorkflows` and `TestDocsRootFiles`) are in `docs/adr/0040-open-source.md`. The jobs `lint`, `actionlint`, `test`, `windows`, `upgrade`, and `test-macos` of `ci.yml` must keep their names.
- The removal of Node.js (one web layout: a static SvelteKit SPA that the Go binary serves, bun as the only JavaScript tool, the removed flags and answers with their errors, the legacy-lock guard, the codemods `0007_remove_node` and `0008_remove_node_report` with `migrate.RemoveNodeSince`, the directory `web/node-removed/` and the doctor check `web-server-files`, the upgrade step `sqlc`, the rollback limit across the cut, the guide `docs/upgrade/remove-node.md`, the exit rule tests of `internal/repocheck`, and the spies of `internal/testutil` and `scripts/ci/nonode`) is in `docs/adr/0041-remove-node.md`. Do not add a call of a removed tool: `make test` fails on it.
- The framework comparison (epic #79: the one-core and two-core benchmark contract, the workloads W1 to W4, the frameworks and their tiers, `--cpuset-cpus` as the limit, the open-loop load generator with cookie and expect files, the harness `scripts/perf/fw/harness/` and the dataset tools `scripts/perf/fw/dataset/`, the fairness rules, the reporting rules) is in `docs/adr/0042-framework-comparison.md`. The framework apps live in the separate public repository `stopyellingatme/spinup-framework-bench`, not in this repository.
- Tenancy (the tables `tenants`, `memberships`, and `invitations` of the kit migrations 00012 to 00018, one active tenant in each session, membership roles and the `operator` flag, explicit `tenant_id` in SQL with composite foreign keys and no row-level security, the resource list `spinup.resources.toml` and `spinup g tenancy`, the tenant scope of the audit trail, flags, API keys, MCP, live data, and billing, the teams pages and the `teams` answer, the doctor checks `tenant-filter` and `tenant-schema`, the codemods `0009_tenancy` and `0010_tenancy_report` with `migrate.TenancySince`, the guide `docs/upgrade/tenancy.md`) is in `docs/adr/0043-tenancy.md`. Section 15 holds the upgrade path. Section 17 holds the amendments to the ADRs 0015, 0024, 0025, and 0029 to 0033.
- Signed webhooks (public vendor routes with `app.WithPublicRoute` and `app.PublicMaxBody`, the `webhooks` module, `kit/x/webhooks` with `Source`, `Binding`, the resolver, and the handlers, the kit migration `00019_webhook_events.sql`, the jobs `webhooks_process` and `webhooks_prune`, the external origin `WEBHOOK_ORIGIN`, the app command `webhooks`, `/admin/webhooks`, the doctor check `webhooks-wired`, the install path of a new pack into an app that exists) are in `docs/adr/0044-signed-webhooks.md`.
- The outbound HTTP client (`kit/httpc` with one send for each call, the timeout, the response size limit, tracing, `APIBase` and the `_API_BASE` rule, `Backoff`, `RetryAfter`, and `Retry`) is in `docs/adr/0045-outbound-http-client.md`.
- The voice provider (`kit/x/voice` with `Provider`, `AgentSpec`, `AgentRef`, and the neutral call events, the adapter `kit/x/voice/retell`, the fake `retellfake` with its provenance list, `kit/x/devfakes`, the file `api/cmd/fakes/main.go` and the process `fakes` of `spinup dev`) is in `docs/adr/0046-voice-provider.md`.
- Tenant jobs and custom navigation (`jobs.TenantArgs`, `RegisterTenant`, `FanOutTx`, `PeriodicTenants`, the job kind `jobs_tenant_fanout`, the marker `spinup:nav` in a page, `g page --nav`, `spinup g nav`) are in `docs/adr/0047-tenant-jobs-and-navigation.md`.
- Encryption at rest (`kit/crypt` with `Keyring`, `Context`, `Seal`, `Open`, and `Reseal`, the variable `DATA_KEYS` with key IDs, the format `sc1.<key id>.<data>`, the dev key, the rotator `Columns`, the app command `crypt status` and `crypt rotate`) is in `docs/adr/0048-encryption-at-rest.md`.
- Connected accounts and the voice tool call (the `connect` module, `kit/x/connect` with `Provider`, `Generic`, and the service, the kit migration `00020_connect.sql`, the state and the callback, the refresh under a row lock, `needs_reconnect`, the removal with the account lock, the revocation scope, and the share rule, the variables `CONNECT_<NAME>_*`, the fake `oauthfake`, `devfakes.Fact` and `CheckFacts`, the page `/settings/connections`, the doctor check `connect-wired`, and in Part 2 `voice.ToolSpec`, `ToolCaller`, `ToolHandler`, and the public route `POST /api/voice/tools/{name}`) are in `docs/adr/0049-connected-accounts-and-voice-tools.md`. Part 2 adds to ADR 0046.
- Texts (the `sms` module, `kit/x/sms` with `Send`, the key rule, and `Final`, the consent ledger with `OptIn`, `OptOut`, and the keyword rows, the numbers of a tenant, the storage policy `SMS_VENDOR_STORAGE`, the Twilio adapter and `twiliofake`, `smstest`, the kit migration `00021_sms.sql`, the app command `sms`, `webhooks.PublicURL` and `webhooks.DecodeForm`, the doctor check `sms-wired`) are in `docs/adr/0050-texts.md`.
- The calendar schedule (`jobs.Calendar` with `Hourly`, `Daily`, `Weekly`, and `In`, `CalendarJob`, `CalendarTenants` with `TenantZoneSource`, one job for each occurrence through the unique key of River with a period of one minute, no selective `river:"unique"` tag on the arguments, the tenant check before each insert, `CatchUpLimit` of 23 hours, the three River retention times as a contract of `kit/jobs`, the fan-out kind `jobs_calendar_fanout`, `WithClock` and `Worker.InsertDue`) is in `docs/adr/0051-calendar-schedule.md`.
- The billing extensions (the keys `setup_price` and `meters` of `[billing]`, the one-time item in Checkout with one open session for each tenant and `ExpireCheckoutSession`, `RecordUsage` and `RecordUsageTx` with a key, the kit migration `00023_billing_usage.sql` with four tables and no audit trigger, the usage pass for meters of the app with send-time stamps, use that is billable only with a live subscription, the hooks `OnEvent`, `OnInvoicePaid`, `OnPaymentFailed`, and `OnSetupPaidTwice` with the job `billing.deliver_event` and its sweep, the scaffold file `api/internal/billing/hooks.go`, the tiers, invoices, `Advance`, and `FailPayments` of `stripefake` with its provenance list) are in `docs/adr/0052-billing-extensions.md`.
- The language model client (the `llm` module, `kit/x/llm` with `Part`, `Data`, `Request`, `Provider`, `DataRule`, and `RenderData`, the service with `Complete`, at most 3 tries, a reservation before each try under a lock of the tenant, the charge for a try whose answer is lost, the tables `llm_usage` and `llm_reservations` in the kit migration `00024_llm_usage.sql`, the daily token limit of a tenant, the adapter `kit/x/llm/anthropic` with one try and no default model, the fake `kit/x/llm/llmfake`, the variables `LLM_*`, what never reaches a log) is in `docs/adr/0053-language-model-client.md`.
- Phone numbers, the flow recipe, and one number for calls and texts (`sms.NumberProvider`, `PurchaseGuard`, `BuyNumber` with an order key that buys at most one time, the claim tag, the table `sms_number_orders` in the kit migration `00022_sms_number_orders.sql` with no cascade, the settle by a read and the job `sms.settle_orders`, the state `unknown` and the operator command `sms numbers fail`, a purchase only at the vendor in production or at a loopback host outside it, `SMS_MAX_NUMBERS`, `ReleaseTenantNumbers`, the docs page `docs/build/multi-step-flows.md`, the hand-over with `sms.CallRouter`, `Service.RouteCalls`, and `Service.BeforeRelease`, `ImportNumber` and `ForgetNumber` of `voice.Provider`, the variables `TWILIO_TRUNK_SID` and `RETELL_SIP_*`) are in `docs/adr/0054-phone-numbers-and-flow-recipe.md`. It amends ADR 0050 and ADR 0046 (its section 1.6).
- Operator entry (the tenant list for an operator, the entry in the session, read-only by default and a typed reason for a write, the refused writes, the operator guard, the audit events, API keys and MCP during an entry) is in `docs/adr/0055-operator-entry.md`.
- The tenant lifecycle and retention (the tenant states, the mark and the cancel, the removal and its cleanup hooks, the River rows of a tenant, the audit data of a removed tenant, the delete list for backups and its replay, the export, the retention engine `kit/x/retention`, the test helpers `AssertTenantRows` and `AssertTenantRemoved`) is in `docs/adr/0056-tenant-lifecycle-and-retention.md`.
- The public route limit and the queue metric (the shared limiter for public routes and webhooks, the client buckets and the in-flight limit, the queue gauges and the alerts `JobsQueueStalled` and `JobsQueueMetricsMissing`) are in `docs/adr/0057-public-route-limit-and-queue-metric.md`.
- Production configuration without a Compose eject (the table `[env]` of `spinup.toml`, the rules for a name and a value, the secret guards, how the variables of ADRs 0044 to 0054 reach production, the doctor check `deploy-env`) is in `docs/adr/0058-production-config-without-eject.md`.
- The M9 app gaps (connection revoke before the tenant cascade, tenant mail with a durable submission key and the codemod `0011_tenant_mail_worker`, dump and restore of an explicit database, the offline deploy preview `deploy --dry-run --offline`, the maximum age of logical backups and the doctor check `remote-backup-retention`) are in `docs/adr/0059-app-gaps-m9.md`.

## Commands

The Makefile is the check contract. Run nothing else to prove a unit works.

| Command | What it does |
|---|---|
| `make build` | `go build ./...` in every module |
| `make test` | `go test -race`. `PKGS=./internal/x/...` narrows the root module. |
| `make lint` | `golangci-lint run` in every module (offline) |
| `make golden` | golden-tree tests (`TestGolden*`). `PACK=<name>` narrows, `UPDATE=1` rewrites. |
| `make script` | testscript files in `testdata/script/`. `RUN=<glob>` narrows. |
| `make app-gate` | generates apps and builds and tests them (Docker and network: milestone gate only) |
| `make doctest` | runs the code blocks in `docs/` |
| `make vuln` | `govulncheck` (network: milestone gate only) |
| `make tools-check` | checks the toolchain versions |
| `make e2e`, `make dind` | end-to-end suites (from M4 and M5) |

Check forms that the plan uses:
- `T <pkgs>` means `go test -race <pkgs>`.
- `S <name>` means `make script RUN=<name>`.
- `G <pack>` means `make golden PACK=<pack>`.
- Every unit check also implies `make build lint`.

Test contracts:
- `TestGolden*` tests read the environment variables `SPINUP_GOLDEN_PACK` (narrow to one pack) and `SPINUP_GOLDEN_UPDATE` (`1` rewrites the golden files).
- `internal/testutil/scripttest` has `TestScripts`. It builds the `spinup` binary and runs `testdata/script/*.txtar`. It reads `SPINUP_SCRIPT_RUN` (a glob) and skips `app_gate_*` scripts unless `SPINUP_APP_GATE=1`.
  Scripts can use `[env:NAME]` (true when `NAME` is set), `$SPINUP_REPO` (the repository root), and `mkversion <version> [overlay-dir]` (writes a synthetic template version under `$WORK/templates` for `SPINUP_TEMPLATES_DIR`; see the harness doc comment). Scripts can also use `migration <VAR> <name>`. It sets `VAR` to the path `api/db/migrations/<number>_<name>.sql` of the one app migration with that name, under the current directory. It fails when no file or more than one file matches. A new kit migration moves the number of each app migration, so a script names an app migration by its name only (ADR 0043 section 3.9). Git commits work: the harness sets a git identity. With `DATABASE_URL` set, each script gets its own new database (created with `psql`, dropped at the end). bun uses a shared install cache through `BUN_INSTALL_CACHE_DIR`, so offline installs work, and `DOCKER_CONFIG` points at the real `~/.docker`, so the docker CLI finds its context. Each script runs with the spies of `internal/testutil` first on `PATH`, and it gets `REMOVE_NODE_SINCE` and `REMOVE_NODE_BEFORE` (the version of `migrate.RemoveNodeSince` and the version before it) for upgrade tests across the removal. Each script also gets `TENANCY_SINCE` and `TENANCY_BEFORE` (the version of `migrate.TenancySince` and the version before it) for upgrade tests across the tenancy move (ADR 0043 section 15.1).
- `internal/doctest` has `TestDocs`.

## Toolchain

| Tool | Version | Note |
|---|---|---|
| Go | 1.27.5 | `/opt/homebrew/bin/go`. `GOTOOLCHAIN=local` always. Modules declare `go 1.27.0` (ADR 0027). |
| bun | 1.4.2 | `$HOME/.spinup-ci/bin/bun`, installed by `scripts/ci/install-tools.sh bun`. The Makefile puts it on `PATH`. It is the only JavaScript tool (ADR 0041). Run package scripts with `bun --bun run <script>`. Offline installs: `bun install --frozen-lockfile`. |
| golangci-lint | 2.14.0 | config: `.golangci.yml` |
| goreleaser, actionlint, syft, cosign, promtool, sops, age, docker | see `scripts/tools-check.sh` | |

## Lane environment (orchestrate lanes)

- Lanes run with `GOTOOLCHAIN=local GOFLAGS=-mod=readonly GOPROXY=off`. The module cache already holds every dependency of the milestone.
- If you need a module or a JavaScript package that is not in `go.mod` or the lockfile, stop. Report `blocked: <module>`. Do not add dependencies. Do not run `go get`, `go mod tidy`, or `bun add`.
- Checks marked † in the plan need Docker, Postgres, browsers, or network access. In a lane, run only their static part. The main loop runs the full check at the milestone gate.
- When a check needs Postgres, use `DATABASE_URL` from the environment. Never start your own database.

## Shared files (main loop only)

Only the main loop writes these files. A unit never edits them:
- `go.mod`, `go.sum`, `go.work`, `go.work.sum`, `kit/go.mod`, `kit/go.sum`, `plugin-sdk/go.mod`, and every `deps_m*.go` file
- template-pack lockfiles (`go.sum`, `tools.sum`, `bun.lock` under `internal/templates/packs/`), plus `go.mod.tmpl`, `tools.mod.tmpl`, and `pack.d/deps.toml` in the `api` pack
- `internal/stackversions/stackversions.yaml`
- `Makefile`, `scripts/tools-check.sh`, `scripts/bump-stack.sh`
- `cmd/spinup/wire_gen.go`
- `CLAUDE.md`, `docs/design/plan.md`
- the M2 contract files: `internal/templates/source.go`, `internal/merge/contract.go`, `internal/upgrade/contract.go`, `internal/migrate/contract.go` (see `docs/adr/0006-m2-contracts.md`)
- the M3 contract file `internal/gen/contract.go` (see `docs/adr/0007-m3-contracts.md`)
- the M7 contract files `internal/backup/registry.go` and `internal/maintain/window.go` (see `docs/adr/0011-m7-contracts.md`)
- the M9 contract file `internal/plugin/contract.go` (see `docs/adr/0013-m9-contracts.md`)
- the project contract files `internal/project/project.go` and `internal/project/roles.go` (see `docs/adr/0024-roles.md`)
- the services contract file `internal/services/services.go`, and the service template lockfiles `internal/gen/service/templates/rust/Cargo.toml`, `Cargo.lock`, `templates/python/pyproject.toml`, `uv.lock`, `templates/bun/package.json`, and `bun.lock` (see `docs/adr/0022-go-and-sidecar-services.md` and `docs/adr/0023-services-follow-ups.md`)
- the PDF service template lockfiles `internal/gen/service/templates/python-pdf/pyproject.toml` and `uv.lock` (see `docs/adr/0026-pdf-report-sidecar.md`)
- the audit migration `internal/templates/packs/audit/files/api/db/kit/00006_audit_events.sql` (see `docs/adr/0025-audit-trail.md`)
- the live migration `internal/templates/packs/live/files/api/db/kit/00011_live.sql` (see `docs/adr/0033-live.md`)
- the web pack fragments `pack.d/deps.toml`, `pack.d/modes.toml`, and `pack.d/shadcn.toml` with their sources (`web/package.json.tmpl`, `web/bun.lock`, `web/src/lib/components/ui/**`), and the monitoring pack fragment `pack.d/vendor.toml` with the vendored dashboards

The pre-seed commit creates stub files (`doc.go`, or a stub `main.go`) for the packages of a milestone. A stub belongs to the unit whose file set contains it. That unit replaces the stub.

## Rules for code

- **Registration.** Commands, doctor checks, generators, resource parts, upgrade flags, and deploy hooks register themselves with `Register(...)` in `init()`. No unit edits a central list. Packages outside `internal/cli` reach the binary through the blank imports in `cmd/spinup/wire_gen.go`.
- **Layering.** `internal/cli` holds only cobra wiring, not logic. Generators return a `vfs.Plan` and never write to disk. Only the apply step writes. Every subprocess call goes through `internal/exec`. `merge`, `vfs`, and `render` never import `cli`.
- **File classes.** Every template file is `managed`, `scaffold`, or `seed`, and its `pack.toml` (or a `pack.d/*.toml` fragment) declares the class. If you are not sure, use `managed` with an extension point.
- **Errors.** Every user-facing error says what failed and why, and ends with a `Try:` line. Every prompt has a flag. With no TTY, the CLI never prompts. It fails and names the missing flag.
- **Determinism.** A render is a pure function of the template version, the answers, the plugin set, and the stack versions. Do not use the clock, random values, or map iteration order in rendered output.
- **Pack changes.** `TestPacksDigest` guards `internal/templates/packs.digest`. If you change a template pack, run `SPINUP_GOLDEN_UPDATE=1 go test ./internal/templates -run PacksDigest`. Then replace `REVIEW` with the ID of the codemod that migrates existing apps, or with `none` when existing apps need no codemod (a new file, or a change the 3-way merge handles). See `docs/contributing/upgrade-matrix.md`.
- **Docs.** Each command or feature unit adds its own page under `docs/` with runnable code blocks. `make doctest` runs them.
- **No CGO.** No custom DSL, no ORM, no telemetry from the CLI.

## Orchestrate lanes: commit discipline

Before you return:
1. Commit your work in your worktree. Start the commit message with `orch: `.
2. Leave no uncommitted changes.
3. Report your branch, the commit sha, the files you touched, the checks you ran with their results, and anything you did not do.

Write only inside your unit's declared file set, plus `_test.go` files in your own directories and the `testdata` paths that your row names.
