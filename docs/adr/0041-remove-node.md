# ADR 0041: Remove Node: embed mode and bun only

## Status

Accepted on 2026-11-27. This ADR supersedes parts of ADRs 0002, 0008, 0010, 0014, 0023, 0034, 0036, and 0039 (section 14). It is the M3 contract of the run "remove Node". M1 (embed pages for every module) and M2 (bun without Node, ADR 0039 section 12) are merged before M3 starts.

## Context

spinup had two frontend modes and two package managers.
- Node mode ran a SvelteKit server (`adapter-node`) in its own container. Caddy sent `/` to it.
- Embed mode built a static app (`adapter-static`). The Go API binary served it.
- The answers `frontend_mode` (`node`, `embed`) and `package_manager` (`pnpm`, `bun`) chose the arms. Twenty-four pack files and about thirty Go files read them.

ADR 0039 added the embed sign-in layer. M1 gave every module an embed page set. M2 made bun work with no Node binary. The spike of this run measured the facts below (`spike/SUMMARY.md` of the run directory).
- With Node on `PATH`, `bun run` and `bunx` silently start Node. The fix is `--bun` in argv and in `package.json` scripts.
- With no Node on `PATH`, bun adds its own `node` link. Every tool of the app works under bun 1.4.2: `bun install --frozen-lockfile [--offline]`, `svelte-kit sync`, `vite build` with `adapter-static`, `svelte-check`, `vitest`, `g client`, `vite dev`, `spinup build`, and the `Dockerfile.api` web stage on `oven/bun`.
- Playwright Test works under bun with no Node: runner, workers, TypeScript specs, `webServer`, retries, trace, reporters, `show-report`, UI mode, shard, and `merge-reports`.
- A bun build and a Node build of the same app differ in bytes (898216 and 897417). The perf baseline must name one runtime.
- One `auth.test.ts` assertion needed a change, because the `Request` of bun ignores `credentials`. `bun test` is not a replacement for vitest. Bun auto-install must never be used.
- Not measured, because Docker was stopped: the 45 e2e specs under bun, a Linux container run, and the register flow of `smoke.spec.ts`. The M3 gate measures them.

Two owners of code remain after M2: the node arms of the packs and the Go code, and the apps that were made before M2. M3 removes the first and migrates the second.

## Decision

The owner decided these four points on 2026-11-27.
1. Bun runs everything. Embed is the only mode. No Node binary is used at run time, build time, dev time, test time, or CI time. pnpm and corepack go away.
2. The Node sidecar template is a bun sidecar (`--lang bun`, M2). `--lang node` is an error with a `Try:` line.
3. The e2e suite keeps Playwright under bun. If Playwright cannot run in the M3 gate, the main loop asks the owner and shows the measured options first.
4. Existing apps get a codemod and a manual guide. The app `todo` is migrated in this run. The app `jostar` stays with the owner.

The cut is a hard cut. There is no deprecation release, no flag alias, and no behavior-version gate (pre-v1 rule).

## 1. Scope and the exit rule

### 1.1 What M3 removes

- The answers `frontend_mode` and `package_manager`, their questions, flags, and every reader.
- The node arm of every pack and every generator: the SvelteKit server files, `adapter-node`, `Dockerfile.web`, the web container and its Compose, Caddy, environment, and deploy parts, web tracing, `hooks.server.ts`, and `lib/server/*`.
- The pnpm arm of `webtool`, the doctor check `node-version`, the pnpm pins, `images.node`, `actions/setup-node`, `pnpm/action-setup`, the corepack shim `scripts/bin/pnpm`, and Node in `Dockerfile.ci`.
- The node-mode tests, goldens, e2e launcher branch, trace suite, dind web path, and perf node phase.

### 1.2 What M3 adds

- The legacy-lock guard and the removed-flag errors (section 4).
- The doctor checks `bun` (renamed from `pnpm`) and `web-server-files` (new).
- The flag `spinup g resource <name> <fields> --pages-only` (section 8.1).
- The codemods `0007_remove_node` and `0008_remove_node_report` (section 13), the guide `docs/upgrade/remove-node.md` (section 14), and the permanent guards (sections 1.3, 1.4, and 17.7).

### 1.3 The exit rule

After M3, `git ls-files | xargs rg -i 'node|pnpm|corepack|npm|npx'` finds only these hits:
- the yaml "Node API" of `go.yaml.in/yaml/v3`,
- `node_modules`,
- DOM, AST, or tree "node" words,
- history in `CHANGELOG.md` and the old ADRs,
- the migration guide,
- the codemod that detects old apps, and the code and tests that forbid the old stack.

Some names cannot go, so the rule lists them as closed categories (rows G to K). The test `TestNoNodeWords` in `internal/repocheck/exitrule_test.go` runs the search. It holds a table of `{path glob, line regexp, category}` rows. Every hit must match a row. A hit with no row fails the test.

| Cat | Allowed hits |
|---|---|
| A | The yaml "Node API": the type `yaml.Node`, `*yaml.Node`, `yaml.MappingNode`, `yaml.ScalarNode`, `yaml.SequenceNode`, `yaml.DocumentNode`, and the prose "Node API". |
| B | The directory name `node_modules` (bun still creates it). |
| C | The DOM, AST, or tree word "node". In `*.go` files, any line with `node` or `Node` is allowed, except a line that names the removed stack. A line names the removed stack when it matches `(?i)node[ _-]?(mode\|server\|js\|image\|build\|24\|22\|20\|packages\|version\|removed)\|nodejs\|node@\|adapter-node\|setup-node\|sdk-node\|oven-node\|\bnode\b.{0,24}\b(pnpm\|corepack\|npm)`. In other files, only these words: `DOM node`, `tree node`, `AST node`, `text node`, `child node`, `parent node`, `ParentNode`, `ChildNode`, `TreeNode`, `ast.Node`, `html.Node`, and every line of `web/src/lib/components/ui/**` sources. |
| D | History: `CHANGELOG.md`, every file `docs/adr/*.md`, `docs/design/architecture.md`, `docs/design/plan.md`, and the quotes of the CHANGELOG in `docs/site/**`. |
| E | The migration guide `docs/upgrade/remove-node.md`. |
| F | Code and data that detect or forbid the old stack: `internal/migrate/0007_remove_node*.go`, `internal/migrate/0008_remove_node_report*.go`, `internal/migrate/testdata/remove_node/**`, `internal/cli/legacy_guard*.go`, `internal/cli/removed_flags*.go`, the `--lang node` text in `internal/gen/service/`, the stack key and legacy field in `internal/stackversions/` (the field `NodePackages`), `internal/templates/loader_when*.go`, `testdata/script/upgrade_remove_node*.txtar`, `testdata/script/removed_flags.txtar`, `testdata/script/legacy_guard.txtar`, `testdata/corpus/**`, `internal/doctor/quick/webserverfiles*.go`, `internal/testutil/nonode*.go`, `testdata/e2e/web/nonode.sh`, `scripts/ci/nonode/**`, and `internal/repocheck/**`. |
| G | The npm package registry, which bun uses: the template function `npm` (`[[ npm "bun" ]]`), the pin section `npm:` of `stackversions.yaml`, the field `NPM` of `internal/stackversions`, `registry.npmjs.org`, and the words "npm registry". |
| H | The Prometheus `node-exporter` and `node_exporter` of the monitoring pack and `THIRD_PARTY_NOTICES.md`. |
| I | The Node-compatible names that bun implements: the import specifier `node:` (for example `node:path`) and the package `@types/node`. Each allowed line is a row. |
| J | Generated or vendored lines: `*.sum`, `*.lock`, `bun.lock`, `kit/apidocs/assets/**`, the vendored dashboards under `internal/templates/packs/monitoring/**/vendor/**`, `internal/gen/service/templates/*/uv.lock`, `internal/gen/service/templates/*/Cargo.lock`, and lines of `perf/baseline/**` that hold only a number or a hash. |
| K | `kit/**`. The kit is outside M3 (no kit tag is possible). The search skips it. Section 22 lists the comment cleanup. |

Rules A to F are the allow list of the owner. Rows G to K name what the repository cannot drop. Open decision 1 asks the owner about G. Open decision 7 asks about K. The words `pnpm`, `corepack`, and `npx` have no row outside D, E, and F.

### 1.4 The second guard: removed web terms

The words `frontend_mode`, `package_manager`, `Dockerfile.web`, `hooks.server`, `+page.server`, `+layout.server`, `instrumentation.server`, `lib/server`, `PageServerLoad`, `WEB_IMAGE`, `WEB_REPLICAS`, `WEB_CPUS`, and `WEB_MEMORY` do not match the exit rule, but they name the removed arms. The test `TestNoRemovedWebTerms` in the same package searches `git ls-files` (without `kit/**`) for them. It allows hits only in the files of rows D, E, and F. Any other hit fails the test.

## 2. The removal order (green steps)

Every merge in this order builds and passes `make build lint` and the check of its unit. The main loop reverts a merge that breaks. "ML" means a main-loop change (section 20). A lane never edits `packs.digest`, the golden trees, or a shared file.

### 2.0 Rules that keep the tree green

1. After ML1, a pack unit keeps the surviving arm byte for byte. The goldens that stay must not change. A unit runs `make golden` for its packs without `UPDATE`. It lists every tree that differs. Only the comment edits of section 6 may differ. The main loop regenerates those trees in the merge commit.
2. Before ML1, a test must pass with the defaults `node` and `pnpm` and with the defaults `embed` and `bun`. The pin units (M3.1 to M3.4) make this true. A pin is explicit text. In a Go test, a pin is the answers `"frontend_mode": "embed", "package_manager": "bun"` (or `"node"` and `"pnpm"`). In a testscript, a pin is the flags `--frontend-mode embed --package-manager bun`. The unit M3.15 removes every pin.
3. A pin unit never deletes a Go test. A test of node-only behavior gets the node pin. The unit that deletes the node code deletes the test. M3.15 deletes the rest.
4. A testscript that checks only node-only behavior is deleted in M3.4. A testscript that checks shared behavior gets the embed pin.
5. A unit that changes a cobra flag, a stack pin, or the set of pages in `docs/` regenerates the pages that the tests `TestDocsSiteIsCurrent` and `TestLLMSIsCurrent` name (`SPINUP_GOLDEN_UPDATE=1 go test ./internal/cli -run 'TestDocsSiteIsCurrent|TestLLMSIsCurrent'`). The files `docs/site/**` and `docs/llms.txt` are generated files. They are not shared files. The unit that causes the change owns them.
6. A unit that breaks a runnable block in `docs/` fixes only the lines of that block in the same unit, or marks the block `<!-- doctest: skip -->` when it shows app code. `make doctest` stays green after every merge. The docs units M3.19 to M3.21 rewrite the prose.

| Step | Merge | State after the merge |
|---|---|---|
| S0 | M3.0 | The api, base, and deploy packs read "has web" from `api_client`. The `webdist` files render from the web pack. No byte changes. The defaults are still `node` and `pnpm`. |
| S1 | M3.1, M3.2, M3.3, M3.4 | Every test and testscript has a pin. |
| S2 | ML1 | The defaults flip to `embed` and `bun`. The goldens are regenerated. A new app is an embed bun app. |
| S3 | M3.5, then ML2 | The web pack has no node arm. The shared web fragments lose the node and pnpm arms. |
| S4 | M3.6, M3.7, M3.8 | The module packs and the api, deploy, ci, base, monitoring, and other packs have no node arm. A new app has no web container. |
| S5 | M3.9, M3.10 | The generators and the module code have no node arm. The flag `--pages-only` exists. |
| S6 | M3.11, M3.12 | `webtool`, `devloop`, `build`, the doctor, `deploy`, `provision`, `maintain`, and `backup` have no node, pnpm, or web-container code. |
| S7 | M3.13 | The repository CI and `Dockerfile.ci` use bun only. |
| S8 | M3.14 with ML3 | The pins, `compat.json`, and the docsite lose `node`. |
| S9 | M3.15 with ML4 | The two questions and all readers are gone. The CLI answers the removed flags with an error. The legacy guard is live. |
| S10 | M3.16 | The kit codemods have the right `Since` window. |
| S11 | M3.17, then ML6 | The codemods 0007 and 0008 exist. An old node app can upgrade. |
| S12 | M3.18, then ML9 and ML8 | The harness has the no-node guard. The scripts, the Makefile, and the perf baseline are bun only. |
| S13 | M3.19, M3.20, M3.21 | The docs and the guide. |
| S14 | M3.22 | The exit-rule tests pass. |
| S15 | M3.23 (main loop) | The dogfood migration of `todo`. |

The unit graph (a dependency means "merged before"). At most 2 lanes run at once, so the main loop picks the order inside a group.

| Unit | Depends on | May run in parallel with (disjoint files) |
|---|---|---|
| M3.0 | ML0 | none |
| M3.1, M3.2, M3.3, M3.4 | M3.0 | each other |
| M3.5 | M3.1 to M3.4, ML1 | none |
| M3.6, M3.7 | M3.5, ML2 | each other |
| M3.8 | M3.6, M3.7 | M3.9, M3.10 |
| M3.9, M3.10 | M3.7, ML2 | each other, and M3.8 |
| M3.11 | M3.8, M3.9, M3.10 | M3.12, M3.13 |
| M3.12 | M3.8 | M3.11, M3.13 |
| M3.13 | M3.8 | M3.11, M3.12 |
| M3.14 | M3.8, M3.10, M3.11, M3.12, M3.13 (and ML3 in the merge) | none |
| M3.15 | M3.5 to M3.14 (and ML4 in the merge) | none |
| M3.16 to M3.22 | the unit before (a chain), M3.18 then ML9 and ML8 before M3.19 | none |
| M3.23 | M3.22, and ML10 and ML12 | none (main loop) |

Generated files (`docs/site/**`, `docs/llms.txt`) can differ in two parallel lanes. If a merge conflicts in a generated file, the main loop discards both sides and runs the regeneration command of rule 5.

### 2.1 How the "when" evaluator behaves

`internal/templates/loader_when.go` keeps its rules. An unknown answer key is an error. M3.15 changes only the `Try:` line of this error for the two keys `frontend_mode` and `package_manager`. The first line stays `unknown answer key "<key>"`. The new last line is `Try: delete the condition, because ADR 0041 removed this answer (see docs/upgrade/remove-node.md)`. The existing error already ends in a `Try:` line. The unit replaces that line for these two keys only.

| Step | A pack that reads `frontend_mode` in a `when` |
|---|---|
| S0 to S8 | Works. The question exists and has a default. |
| S9 and later | A pack in the repository never reads it. A plugin pack that reads it fails with the error above. |
| Old template archives | Work. An old archive declares the question itself and reads it itself. |

### 2.2 How old archives, plugin packs, and existing locks behave

- **Old archives.** `spinup upgrade` renders OLD from the locked archive with the lock answers. It renders NEW from the new templates with the answers that the Before codemod returns. OLD keeps `frontend_mode=node`. NEW has no such key. The 3-way merge compares output paths, so the removed key does not matter.
- **Old stack files.** `stackversions.Parse` uses `KnownFields(true)`. Old archives carry `node_packages`. M3.14 keeps the field `NodePackages` (`yaml:"node_packages"`) as a legacy field. Nothing reads it and nothing validates it. A test parses an old yaml fixture (`internal/stackversions/testdata/legacy_node_packages.yaml`). The maps `Images`, `NPM`, and `Actions` accept the old keys `node`, `pnpm`, `setup-node`, and `pnpm/action-setup`.
- **Lock answers.** `render.ValidateAnswers` keeps unknown keys. A lock that holds `frontend_mode` and `package_manager` loads on a new binary. The codemod 0007 drops both keys from the answers of the upgrade, so the new lock has neither.
- **Lock entries.** A lock entry has no pack field. The `Template` field is informational. Moving a file from one pack to another changes no lock entry.
- **Plugin packs.** After S9 the two keys are absent from the answers that go to a plugin. A plugin template that reads `.frontend_mode` fails with `map has no entry for key "frontend_mode"`. This is a break. The CHANGELOG and `docs/plugins*.md` name it (section 19).
- **Corpus locks.** `testdata/corpus/locks/v1.json` and `v2.json` keep the key `stack_versions.node`. `internal/upgrade/plan_lock.go` drops unknown stack keys. The corpus stays unchanged.

## 3. The state of a new app after M3

A new app (`spinup new todo --module auth,ci,deploy,secrets`, M3 binary):

- `spinup.lock` answers hold `app_name`, `api_client`, `shadcn_registry`, `modules`, and the other answers of the packs. They hold no `frontend_mode` and no `package_manager`. The lock `stack_versions` holds no `node` and no `pnpm`.
- The lock file list holds no `web/pnpm-lock.yaml`, `deploy/Dockerfile.web`, `web/src/hooks.server.ts`, `web/src/lib/server/*`, or `web/src/instrumentation.server.ts`. It holds `web/bun.lock` (seed), `api/internal/webdist/{embed.go,stub.go,.gitignore}` (managed, pack `web`), and the embed sources of M1.
- `[[services]]` language values are `go`, `python`, `rust`, and `bun`. The reserved service name `web` stays reserved (open decision 4). `DefaultDevPorts` keeps 3000.
- `web/package.json` has `bun --bun` scripts and `engines.bun`. It has no `packageManager` field, no `adapter-node`, and no `@opentelemetry/*` packages.
- `deploy/compose.yml` has the services `api`, `postgres`, and the optional ones. It has no `web` service and no `WEB_*` variable. `deploy/environments/*.toml` have no `replicas.web` and no `[resources.web]`.
- `deploy/Caddyfile` sends `/api/mcp` and `/api/live/*` with `flush_interval -1`, and every other path to `api 8080`.
- An app made with `--api-only` has no web pack, so it holds neither key and no `api_client`. The code of `internal/gen/newapp/newapp.go` that forced `frontend_mode=node` for an API-only app is gone (M3.15).

`api_client` is the one key that means "this app has a web app". The web pack always declares it with a default. An API-only app has no `api_client`. The key `shadcn_registry` has the same meaning today. M3.0 moves its readers to `api_client`.

## 4. Removed surfaces and their answers

All errors say what failed and why, and end with a `Try:` line (project rule).

| Surface | Answer |
|---|---|
| `spinup new --frontend-mode <v>` and `spinup module add ... --frontend-mode <v>` | `cannot use --frontend-mode: spinup supports only the embed mode, where the Go binary serves the web app\nTry: remove --frontend-mode, or read docs/upgrade/remove-node.md` |
| `--package-manager <v>` (same commands) | `cannot use --package-manager: spinup uses bun for the web app\nTry: remove --package-manager, or read docs/upgrade/remove-node.md` |
| `spinup g service <name> --lang node` | `cannot generate service: --lang node is no longer supported\nTry: spinup g service <name> --lang bun, and read docs/upgrade/remove-node.md` (M3.10 adds the guide to the M2 text) |
| Any command in an app whose lock holds `frontend_mode=node` or `package_manager=pnpm` and a `web` pack | `cannot run <command>: this app uses Node mode or pnpm, which spinup no longer supports\nTry: run spinup upgrade, then follow docs/upgrade/remove-node.md` |

`spinup new` has no `--answers` flag, so no answers-file error exists.

### 4.1 The removed-flag mapping

The flags come from the questions, so they vanish with the questions (ML4). Cobra then answers `unknown flag: --frontend-mode`. The file `internal/cli/removed_flags.go` (new) holds `removedFlagError(err error) error`. It matches the texts `unknown flag: --frontend-mode` and `unknown flag: --package-manager`, and it returns the errors above. For any other error it returns nil. `internal/cli/root.go` already calls `root.SetFlagErrorFunc` in `Execute`. M3.15 composes with it: take the current function with `root.FlagErrorFunc()`, then set a new function that returns `removedFlagError(err)` when it is not nil and calls the previous function otherwise. `SetFlagErrorFunc` is inherited by every subcommand.

### 4.2 The legacy-lock guard

- File: `internal/cli/legacy_guard.go` (new). Function: `legacyGuard(cmd *cobra.Command, app *App) error`. `internal/cli/root.go` calls it in `PersistentPreRunE`, after `printPinNotice`.
- It skips the commands that `printPinNotice` skips (`new`, `upgrade`, `self-update`, `version`, `doctor`, `docs`, `completion`, `help`), every subcommand of `upgrade`, `module list`, and the hidden shell completion commands `__complete` and `__completeNoDesc`.
- It loads the lock with `manifest.Load` from the project root (the same root lookup as `printPinNotice`). With no lock it returns nil.
- It returns the error of section 4 when `migrate.LegacyNodeLock` is true: the lock packs contain `web` and `answers["frontend_mode"] == "node"` or `answers["package_manager"] == "pnpm"`. A web lock from `0.1.0-alpha.0` up to (not including) `0.1.0-alpha.302` has no such answers. A missing answer then counts as `node` or `pnpm`, the only values before alpha.302. 0007 uses the same rule. An API-only lock that holds `frontend_mode=node` is not guarded, because it has no web pack. An app with `embed` and `bun`, a lock at or after `RemoveNodeSince`, and a dev or test version below `0.1.0-alpha.0` are not guarded.
- The doctor is not guarded. After S9 it shows the check `web-server-files` for a node app.

## 5. The web pack (`internal/templates/packs/web`)

### 5.1 Ruling: embed sources stay under `embed/`

The embed sources `packs/web/embed/**` (and the `embed/` directories of `api`, `apikeys`, `auth`, `billing`, `flags`, `live`) do not move to `files/`. M3 deletes the `when` lines of their rows, so they are unconditional. A move changes no byte of any rendered file. The old-archive guard in `internal/modules/select.go` names the marker sources `embed/routes/login/+page.ts`, `embed/routes/settings/api-keys/+page.ts`, and `embed/routes/settings/billing/+page.ts`. They stay valid. The rename `embed/` to `files/` is a follow-up (section 22).

### 5.2 Files (unit M3.5)

M3.5 lists the real tree with `git ls-files internal/templates/packs/web`. It removes every file that has a `when` on `frontend_mode == 'node'` or a node-only path.

| Path (under `internal/templates/packs/web/`) | Action |
|---|---|
| `files/web/src/hooks.server.ts*`, `files/web/src/instrumentation.server.ts*`, `files/web/src/lib/server/**`, `files/web/src/routes/+layout.server.ts*`, `files/web/src/routes/healthz/+server.ts*`, every `+page.server.ts*` | delete |
| `files/web/svelte.config.js.tmpl` | keep. Make the `adapter-static` arm unconditional. |
| `files/web/vite.config.js.tmpl`, `+layout.svelte`, `+layout.ts`, `+page.ts` (node variants) | delete the node source. The embed source takes the path. |
| `files/.github/workflows/e2e.yml.tmpl` | one arm: setup-bun, `bun --bun run test:e2e`. |
| `files/web/e2e/smoke.spec.ts.tmpl`, `fragments/agents-rows.md.tmpl` | one arm (embed, bun). |
| `pack.toml`, `pack.d/embed.toml`, `embed-session.toml`, `shell.toml`, `ci.toml`, `e2e.toml`, `variants.toml` | remove every `when` that names `frontend_mode`. Delete the rows of deleted sources. |
| `pack.d/tracing.toml` | delete (web tracing, ADR 0010 section 4). |
| `pack.d/webdist.toml`, `embed/webdist/**` | created by M3.0. |
| `pack.d/modes.toml`, `pack.d/deps.toml`, `pack.d/shadcn.toml`, `files/web/package.json.tmpl`, `files/web/pnpm-lock.yaml`, `files/web/bun.lock`, `files/web/pnpm-workspace.yaml`, `files/web/src/lib/components/ui/**` | shared (ML2 and ML4) |

M3.5 also owns the test files of `internal/templates/` that are not named by section 17.2 for another unit.

### 5.3 The shared web fragments (ML2 and ML4)

ML2 (after M3.5): `web/package.json.tmpl` keeps only the embed bun arm. `pack.d/deps.toml` loses the rows for `web/pnpm-lock.yaml` and `web/pnpm-workspace.yaml`. The row for `web/bun.lock` loses its `when`. `pack.d/shadcn.toml` loses its pnpm commands. `git rm` deletes `web/pnpm-lock.yaml` and `web/pnpm-workspace.yaml` in the pack. The rendered `web/package.json` must not change one byte for the default answers, so `web/bun.lock` stays as it is. If the bytes change, the main loop regenerates `bun.lock` with the pinned bun (`bun install --lockfile-only`, network).

ML4 (with M3.15): `modes.toml` loses the questions `frontend_mode` and `package_manager` and keeps `api_client`. The twin in `api/pack.d/embed.toml` goes in the same commit (`render.Questions` demands equal twins).

## 6. The module packs

For each pack: remove the node arm, make the rows unconditional, delete the node-only sources, and delete `when` lines that read `frontend_mode` or `package_manager`. Keep the surviving arm byte for byte (section 2.0). The known readers come from `rg --hidden frontend_mode internal/templates/packs`.

| Pack | Files and edits (under `internal/templates/packs/<pack>/`) | Unit |
|---|---|---|
| auth | `pack.toml`, `pack.d/embed.toml`, `pack.d/reset.toml` (the reset link in the URL fragment is the only form), `files/api/cmd/api/reset.go.tmpl` (one arm), `fragments/agents-rows.md.tmpl`. Delete the node sources: `+page.server.ts*`, `+layout.server.ts*`, `hooks.server.ts*`, `lib/server/**`, and node `+page.svelte*` where an embed twin has the same output path. | M3.6 |
| flags | `pack.toml`, `pack.d/embed.toml`. Delete the node admin pages and the server flag helper. | M3.6 |
| live | `pack.toml`, `pack.d/embed.toml`. Delete the node live helper and proxy sources. | M3.6 |
| apikeys | `pack.toml`, `pack.d/embed.toml`. Delete the node `settings/api-keys` and `admin/apikeys` server pages. | M3.7 |
| billing | `pack.toml`, `pack.d/embed.toml`. Delete the node `settings/billing` server pages. | M3.7 |
| mcp | `pack.toml` (the `when` on `frontend_mode`). | M3.7 |
| audit | Delete the node `+page.server.ts*` of the History route. Keep the embed pages. | M3.7 |
| mail | Check `rg frontend_mode`. If no hit, make no change. | M3.7 |
| ci | `files/.github/workflows/ci.yml.tmpl` and `upgrade-check.yml.tmpl`: only the `oven-sh/setup-bun` arm and `bun --bun run ...`. No `setup-node`, `pnpm/action-setup`, or corepack. | M3.8 |
| deploy | `Caddyfile.tmpl` (no `$web`), `compose.yml.tmpl` (no `$web` service, no `WEB_*` text, no `web-${SPINUP_COLOR}` alias), `environments/{production,staging}.toml.tmpl` (no `$web`, `replicas.web`, `[resources.web]`; `smoke_urls` tests `api_client`), `Dockerfile.web.tmpl` (delete), the rows of `pack.toml`. | M3.8 |
| monitoring | Comments only. Rewrite lines that name web or Node. No dashboard change. The golden tree may change (comment text). | M3.8 |
| base | `files/AGENTS.md.tmpl`: the text names bun and `bun --bun run`. | M3.8 |
| api | `files/deploy/Dockerfile.api.tmpl` (the bun web stage when `api_client` is set, no node branch), `files/api/cmd/api/main.go.tmpl` (SPA wiring when `api_client` is set), `pack.d/embed.toml` (keep the `[[questions]]` block until ML4). | M3.8 |
| secrets, tofu, jobs, backups | Run `rg -i 'node\|pnpm\|frontend_mode' internal/templates/packs/{secrets,tofu,jobs,backups}` and fix every hit. | M3.8 |

### 6.1 Ruling: "has web" in api, base, and deploy templates

A template that must know whether the app has a web app tests `index . "api_client"`. In a Go template, `index` on a missing key returns nil, which is false. The function `and` stops at the first false argument (Go 1.18 and later), so `and (index . "api_client") (eq (index . "frontend_mode") "embed")` is safe for an API-only app. M3.0 puts this in place.

## 7. The api pack and `webdist` (unit M3.0)

### 7.1 The flip hazard

The api pack declares a twin of the question `frontend_mode` with the default `node`, and three rows (`webdist`) and two templates read it. If ML1 flipped the default first, an API-only app would get SPA wiring and `webdist` files. M3.0 closes this before the flip.

### 7.2 The move

1. The three rows of `api/pack.d/embed.toml` (`api/internal/webdist/embed.go`, `stub.go`, `.gitignore`) move to the new `web/pack.d/webdist.toml` with `when = "frontend_mode == 'embed'"`. The sources move with `git mv internal/templates/packs/api/embed internal/templates/packs/web/embed/webdist`. The output paths do not change. M3.5 removes the `when` of these rows (section 5.2), because the web pack is the only reader after the flip.
2. `api/files/api/cmd/api/main.go.tmpl` (lines 44 and 221) and `api/files/deploy/Dockerfile.api.tmpl` read `and (index . "api_client") (eq (index . "frontend_mode") "embed")`. In `Dockerfile.api.tmpl`, the first line becomes a variable `$spa` with this test. `$bunEmbed` is `and $spa (eq (index . "package_manager") "bun")`.
3. `base/files/AGENTS.md.tmpl` line 59: `[[ with index . "package_manager" ]]` becomes `[[ if index . "api_client" ]]`. The command text inside uses `[[ index . "package_manager" ]]`.
4. The deploy templates `compose.yml.tmpl`, `Caddyfile.tmpl`, `environments/staging.toml.tmpl`, and `environments/production.toml.tmpl` read `api_client` where they read `shadcn_registry`.
5. The rendered bytes of every golden tree stay the same.

## 8. The Go generators

| Package (`internal/gen/`) | Change | Unit |
|---|---|---|
| `resource` | `pages.go:142`, `live.go:155`, `nav.go:29`, `history_pages.go:28` read the mode. Remove the reads. Delete the node page emitters (`pages_server.go`, the node functions of `pages_svelte.go`, `pages_fields.go` if node-only, the node arms of `history_pages.go`, `nav.go`, `live.go`). Add `--pages-only`. Delete the node tests and testdata. | M3.9 |
| `page` | `page.go:114` reads the mode. One arm. | M3.9 |
| `destroy` | `destroy.go:70` reads the mode. Remove the node file list. | M3.9 |
| `audit` | Delete the node History pages. One arm. | M3.9 |
| `component`, `client`, `run`, and the tests of `newapp` | `rg -i 'node\|pnpm'`. Remove the pnpm and Node text and every test that expects a pnpm argv. They use `webtool` only. | M3.10 |
| `service` | Delete the node service remains. Keep and extend the error of section 4. | M3.10 |
| `billing` | `BillingNextStepsFor(mode)` becomes `BillingNextSteps()`. | M3.10 |
| `newapp` | Delete `frontend_mode` and `package_manager` from the answers that `Generate` builds. Delete the API-only forcing (`newapp.go:128-129,146-147`) and the error text that names `--frontend-mode node`. | M3.15 |

### 8.1 The flag `--pages-only`

`spinup g resource <name> <fields...> --pages-only [--force]` writes only the pages of the resource and the nav entry. It writes no SQL, no handler, no OpenAPI file, and no test. It takes the same field arguments and the same flags `--role`, `--live`, `--audit`, and `--owned` as a full run, so the pages match.

How it works in `internal/gen/resource/resource.go`: `build()` runs `ParseSpec`, `hasAuth`, config, roles, `planOwnerRefs`, `configureAudit`, `PlanModel`, `planAPI`, history, the registered parts (the part `pages` among them), `PlanNav`, `addLive`, and `addMCP`. With `--pages-only`, `build()` keeps `ParseSpec` and the flag handling, runs only the part `pages`, and runs `PlanNav`. The type `ExistingSpec` has no fields, so it cannot supply the spec. The spec comes from the arguments.

Rules:
- A generator-owned page is overwritten only with `--force` (the rule of a full run).
- If the pack `web` is absent: `cannot generate pages: this app has no web app\nTry: remove --pages-only`.
- If `--api-only` is also set: `cannot use --pages-only with --api-only\nTry: remove one of the flags`.
- The nav step adds no duplicate entry.
- Docs: a flag row in `docs/commands/generate-resource.md` (two-sided with `TestEveryCommandIsDocumented`) and the regenerated page of `docs/site/commands/`.

## 9. The Go runtime

| Area | Change | Unit |
|---|---|---|
| `internal/webtool/webtool.go` | M3.11 merges after M3.9 and M3.10, which delete every test that expects a pnpm argv in `internal/gen` and `internal/ci`. `Tool` is bun only. The real API is `For(answers)`, `FromLock(lock)`, `RefreshLock()`, and `RefreshLockWith(offline bool)`. `For` and `FromLock` return the bun tool and ignore their argument. The signature stays, so the eight caller packages need no edit (a follow-up removes the argument). Delete the pnpm arms and the read of `package_manager`. `RefreshLock()` stays if a caller uses it. `ClientDir` returns `build/`. | M3.11 |
| `internal/devloop` | `run.go` runs `vite dev` as the process `web` in every mode. Keep it and `ports.Web`. Delete every mode read, the node phase, and the node and pnpm argv. The command comes from `tool.Run("dev", "--port", ...)`, which is `bun --bun vite dev`. Delete the node test cases. | M3.11 |
| `internal/build` | `local.go:93` `embedsWeb` is true when the web pack exists. `image.go`: delete the target `web` and the `Dockerfile.web` build. | M3.11 |
| `internal/doctor` | Section 10. | M3.11 |
| `internal/deploy` | `switch.go` `ColorServices(web bool, ...)` loses the parameter. `flow_preflight.go:163-164` loses the `Dockerfile.web` stat. `rollback.go:161` becomes the guard of section 15.2. | M3.12 |
| `internal/provision/preflight.go` | Delete `hasWebImage`. | M3.12 |
| `internal/maintain/pg/upgrade.go:225-231`, `internal/pgupgrade/recovery.go:71-74` | Delete the `web` service when `modules.WebEnabled`. This fixes a latent embed bug (the compose has no `web`). | M3.12 |
| `internal/backup/restore.go:276-325` | Delete `hasWeb`. | M3.12 |
| `internal/modules/select.go:62` | Delete the mode read. Keep the old-archive guard. | M3.10 |
| `internal/upgrade/module.go:124` | Delete the mode read. | M3.10 |
| `internal/ci` | Delete the legacy `node` arm of `ci test-service`, `ci services`, and the use of `node_packages` and `images.node`. The `bun` entry stays. | M3.10 |
| `internal/render` | The template function `npm` stays (row G). | none |

Callers of `webtool`: `migrate/0001`, `upgrade/deps.go`, `gen/{component,client,page,newapp}`, `doctor/{quick,clientdrift}`, `build/local`, `devloop`, and `internal/templates/agent_rows_test.go:414`.

## 10. Doctor checks

| Check ID | Change | Unit |
|---|---|---|
| `node-version` | Deleted. Remove its section and anchor from `docs/reference/doctor-checks.md`. | M3.11 |
| `pnpm` | Renamed `bun`. The existing M2 code (commit 481d74b) already runs `bun --version` for a bun app and fails below the floor `npm.bun` of the stack pins (ADR 0039 section 12.4.2). The floor stays a failure, not a warning. Delete the pnpm arm and the `packageManager` pin check. The name `pnpm` is gone. Anchor `#bun`. | M3.11 |
| `web-server-files` | New. Severity error (`doctor.Fail`). It runs when the app has a web pack. It fails when any of these exists under `web/`: `src/hooks.server.{ts,js}`, `src/instrumentation.server.{ts,js}`, `src/lib/server/`, a `+page.server.*`, `+layout.server.*`, or `+server.*` under `src/routes/`, or the directory `node-removed/`. The message lists each path. It says that `adapter-static` cannot run a `+server.*` file. It ends with `Try: follow docs/upgrade/remove-node.md`. | M3.11 |
| `web-bundle` | One layout (`webtool.ClientDir` is `build/`). | M3.11 |
| `client-drift`, `openapi-drift`, `sqlc-drift`, the module `*-wired` and `*-drift` checks | No new behavior. | none |

The check IDs are public. The rename is a breaking change. The CHANGELOG says so.

## 11. compat, stackversions, docsite

| Item | Change | Unit |
|---|---|---|
| `internal/docsite/doc.go` | `Compatibility.Node` (`json:"node"`) becomes `Compatibility.Bun` (`json:"bun"`), set from `stack.NPM["bun"]`. Line 55 reads `stack.Images["node"]` today. The text line `- Node:` becomes `- Bun:`. `docs/site/compat.md` and `docs/site/stack.md` regenerate. | M3.14 |
| `internal/stackversions` Go | Keep `NodePackages` as an ignored legacy field (section 2.2). Remove every other use of the deleted pins from loaders, validators, and tests. | M3.14 |
| `scripts/release/templates/main.go` | No node hit. It marshals the docsite struct. No change. | none |
| `stackversions.yaml` | ML3 deletes the entries of section 20. | ML3 |
| `plugin-sdk` | No code change. The docs say that the two answers are gone. | M3.20 |

No consumer in the repository reads the `compat.json` key `node`. M3.14 checks this with `rg '"node"' internal scripts` and reports any consumer.

## 12. The CLI flags and questions

- Deleted flags: `--frontend-mode` and `--package-manager` of `spinup new` and `spinup module add`. Deleted questions: `frontend_mode` and `package_manager` (ML4). `spinup new` still asks `api_client` and `shadcn_registry`.
- Docs: `docs/commands/new.md` and `docs/commands/module.md` lose the flag rows in the same unit as the code (M3.15), because `TestEveryCommandIsDocumented` is two-sided. M3.15 regenerates `docs/site/commands/new.md` and `module-add.md`.

## 13. The upgrade path of an existing app

### 13.1 The version window

`migrate.Pending(from, to, ...)` selects a codemod when `from < Since <= to`. `spinup new` always renders the embedded catalog. The test helper `mkversion <version> [overlay]` writes a synthetic template version that copies the current packs plus the overlay. The pattern of `testdata/script/upgrade_kit_migrations.txtar` is:
1. Make the app with the dev binary and `SPINUP_TEMPLATES_DIR`.
2. Rewrite the lock (`legacy.go`) to look like an old app.
3. Run `spinup upgrade --to <version>` with `mkversion` versions around `Since`.

The harness sets two environment variables from the Go constant `migrate.RemoveNodeSince`: `REMOVE_NODE_SINCE` (the constant) and `REMOVE_NODE_BEFORE` (the same version with the number minus 1). M3.17 adds them to `internal/testutil/scripttest`.

`RemoveNodeSince` is `"0.1.0-alpha.1300"` as a placeholder. ML6 sets it to the number of commits of the integration branch plus 1 (`git rev-list --count HEAD`, then add 1). It must be above the last version that was built before M3 and at or below the version that carries M3.

### 13.2 The codemods

Two codemods register in `internal/migrate/` (`Register(...)` in `init()`).

**`0007_remove_node`** (file `0007_remove_node.go`, `RemoveNodeID = "0007_remove_node"`, `Since: RemoveNodeSince`, Stage `Before`). In this order:
1. It reads `c.Answers` and decides the kind: `node` (web pack and `frontend_mode == "node"`), `pnpm-embed` (web pack, embed, `package_manager == "pnpm"`), `bun-embed` (web pack, embed, bun), or `api-only` (no web pack in `c.Lock`).
2. It drops the keys `frontend_mode` and `package_manager` from `c.Answers` for every kind. OLD still renders with the lock answers.
3. For `node` and `pnpm-embed`: it deletes `web/pnpm-lock.yaml` if present. It is a seed. The engine never removes a seed, so the codemod does. The engine rebuilds the lock file list from the render, so the lock entry goes with the file. A test in `internal/upgrade` proves this. `web/pnpm-workspace.yaml` is a managed file, so 0007 does not touch it. The engine deletes a pristine copy and orphans an edited one. 0008 moves the edited copy to `web/node-removed/pnpm-workspace.yaml`, drops the orphan from the lock, and prints a manual step for `overrides` and `allowBuilds`.
4. For `api-only`: it drops the keys and stops.
5. It prints one line per action: `Migration 0007_remove_node: <desc>`. `Plan` returns the same list as `Change` values for `upgrade --plan`.

It does not edit `deploy/environments/*.toml`. A Before edit of a pristine managed file makes it an edited file and causes false merge conflicts. `DeleteTOML` cannot delete tables either. The 3-way merge changes `deploy/compose.yml`, `deploy/Caddyfile`, `web/package.json`, and a pristine environment file. A user who edited an environment file keeps `replicas.web` and `[resources.web]`. The deploy loader ignores them (M3.12 tests this) and 0008 reports them. `deploy/Dockerfile.web` is a pristine managed file of OLD and absent from NEW, so the engine deletes it. An edited one is orphaned and 0008 moves it. `spinup.toml` never held a web-mode key, so the codemod does not read it.

It is idempotent. `bun.lock` comes from the engine: the new template ships it as a seed. The deps step `internal/upgrade/deps.go` (`webDeps`) runs `webtool.RefreshLockWith(offline)` whenever `web/package.json` exists. A script that runs the upgrade needs `[bun]` or a stub `bun` on `PATH`.

**`0008_remove_node_report`** (file `0008_remove_node_report.go`, `Since: RemoveNodeSince`, Stage `After`). It runs after the engine merges files. It never fails the upgrade. It follows the "Manual step:" convention of `0003_kit_migrations`.
1. It collects candidates: `web/src/hooks.server.{ts,js}`, `web/src/instrumentation.server.{ts,js}`, `web/src/lib/server/**`, `web/src/routes/**/+page.server.*`, `+layout.server.*`, `+server.*`, and `deploy/Dockerfile.web`. The NEW render has none of them, so a candidate is a user file or an orphan.
2. It moves each candidate with `os.Root` to `web/node-removed/<path relative to web/>` (and `deploy/Dockerfile.web` to `web/node-removed/deploy/Dockerfile.web`). It never deletes content. Git shows a rename.
3. For a route directory that the lock marks as generator-owned (`gen/resource` or `gen/page`), it compares each moved file with the hash of its lock entry. If each file is unchanged, it prints `Manual step: regenerate the pages of <route>: spinup g resource <name> <fields> --pages-only --force` for a `gen/resource` route, or `Manual step: regenerate the pages of <route>: spinup g page ... --force` for a `gen/page` route. It takes `<name>` from the route directory. It does not guess the fields. If a file changed or has no lock entry, it prints the line of item 4 for each such file, and `Manual step: do not regenerate the pages of <route> with --force. A regenerate replaces your changes with the default pages.` (issue #71).
4. For each other moved file, it prints `Manual step: port web/node-removed/<path> to a +page.ts load or a client call (see docs/upgrade/remove-node.md, "<pattern>")`. The pattern name is `load` (`export const load`), `actions` (`export const actions`), `hooks` (`hooks.server`), `endpoint` (`+server`), or `server-only module` (`lib/server/`).
5. It prints `Manual step: delete web/node-removed/ when the app works. The doctor check web-server-files reports it until then.`
6. If `web/package.json` still names `@sveltejs/adapter-node`, `@opentelemetry/sdk-node`, `pnpm`, or `packageManager`, it prints `Manual step: remove <name> from web/package.json`.
7. If an environment file still has `replicas.web` or `[resources.web]`, it prints `Manual step: remove web from <file> (the web container is gone)`. It reads the file with the TOML reader and does not write.
8. It is idempotent. After the move it finds no candidate and prints nothing.

No migration uses a regex to edit TypeScript or Svelte (ADR 0006 section 5). They only move whole files.

### 13.3 What the codemods do not do

They do not rewrite `+page.server.ts` into `+page.ts`. They do not edit `package.json` (the merge does). They do not run bun (the engine does). They do not touch the running deploy.

### 13.4 Other codemods

| Codemod | Change |
|---|---|
| `0001_web_svmigrate` | Runs `sv migrate` through `webtool`. It runs `bunx --bun sv migrate` because `webtool` is bun only. A test that expects pnpm changes. Owner: M3.11 (no test may expect a pnpm argv when `webtool` loses the pnpm arm). |
| `0002`, `0003`, `0004` | The `Since` values are wrong. M3.16 re-times them (section 13.5). |
| `0005`, `0006` | Unchanged (`Since` alpha.783 and alpha.904). |
| `docs/contributing/upgrade-matrix.md` | Add rows: `node + pnpm -> embed + bun` (0007 and 0008), `embed + pnpm -> embed + bun`, `embed + bun -> embed + bun` (only keys dropped), `api-only -> api-only`. Update the text that says "the default is node". Owner: M3.17. |

The matrix test cannot select 0007 or 0008, because `matrixSource` holds only the dev version and 0.0.1. M3 adds no corpus app `0.0.0-node` and no matrix row. The scripts of section 13.7 are the upgrade tests.

### 13.5 Re-time the kit codemods (unit M3.16)

The codemods 0002, 0003, and 0004 have `Since` `0.1.0-alpha.419`, but they shipped at the commit counts 625 (0002) and 663 (0003 and 0004). The app `todo` is at alpha.435 with `applied_migrations: []`. It skips all three, and the upgrade then creates both auth migrations, which fails with `relation "users" already exists`. M3.16 sets `Since` to the real counts. The app `jostar` is at alpha.967 and is not affected. The tests that use alpha.418 and alpha.419 move to the values just below and at the new `Since`. The three codemods must be idempotent on an already migrated tree. M3.16 proves this with tests.

### 13.6 `migratetest`

`migratetest.Run` uses an empty `Lock` and `Answers`. M3.17 adds the options `WithAnswers(map[string]any)` and `WithLock(*manifest.Lock)` in `internal/migrate/migratetest/migratetest.go`. Existing calls do not change.

### 13.7 Tests of the codemods (unit M3.17)

- `internal/migrate/0007_remove_node_test.go`: table tests for the four kinds, idempotence, and the lock-entry rule.
- `internal/migrate/0008_remove_node_report_test.go`: a tree with each candidate. It checks the moves, the printed lines, and the second run.
- `testdata/script/upgrade_remove_node.txtar`: `mkversion $REMOVE_NODE_BEFORE` and `mkversion $REMOVE_NODE_SINCE`, `spinup new` with `SPINUP_TEMPLATES_DIR`, a `legacy.go` that rewrites the lock (`template_version` to `$REMOVE_NODE_BEFORE`, the answers `frontend_mode: node` and `package_manager: pnpm`, a `web/pnpm-lock.yaml` seed entry, a tracked and edited `web/src/hooks.server.ts`, an untracked `web/src/routes/todos/+page.server.ts`), a stub `bun` on `PATH`, then `spinup upgrade --yes --no-verify --offline --to $REMOVE_NODE_SINCE`. It asserts the answers, the deleted `pnpm-lock.yaml`, `web/node-removed/`, the `Manual step:` lines, and `spinup doctor` reporting `web-server-files` in the upgrade worktree.
- `testdata/script/upgrade_remove_node_bun.txtar`: the same with the real bun (`[!bun] skip`, `bunwarm`). It asserts that `web/bun.lock` exists.

## 14. The manual guide

File `docs/upgrade/remove-node.md` (new; front matter `title: Remove Node`, `parent: Upgrade`). Unit M3.21 writes it. Every error of section 4 names it. Its blocks are runnable or marked `<!-- doctest: skip -->`.

Structure:
1. What changed and why (four lines). Who must read the page.
2. Before you start: a clean Git tree, a branch, bun at or above the floor, no Node needed.
3. Step 1. `spinup upgrade --plan`, then `spinup upgrade --yes`. The result lands on the branch `spinup/upgrade-<version>`. Merge it with `git merge`.
4. Step 2. Read the `Manual step:` lines. Resolve `package.json` conflicts: keep your dependencies, take the new `scripts` and `engines`, delete the packages of the removed list.
5. Step 3. Regenerate generator-owned pages with `--pages-only --force`, or port by hand (section 14.1).
6. Step 4. Port hand-written files from `web/node-removed/`.
7. Step 5. Run the checks: `spinup doctor`, `spinup build`, `bun --bun run check`, `bun --bun run test`, `bun --bun run test:e2e`, `spinup dev`.
8. Step 6. The deploy (section 15).
9. The check list. Common errors.

### 14.1 The patterns (before and after code)

The guide shows the real code from `todo` (`/Users/king/Documents/code/todo/web/src/routes/`) as "before" and the generator output (`internal/gen/resource/pages_embed_load.go`, `internal/templates/packs/auth/embed/routes/**`) as "after". M3.21 copies the code from these files. It does not invent code.

| Pattern | Before (node) | After (embed) |
|---|---|---|
| Load function | `+page.server.ts`: `export const load: PageServerLoad = async ({ fetch, locals, url }) => { requireUser(locals, url); ... }` | `+page.ts`: `export const load: PageLoad = async ({ fetch, parent, url, depends }) => { depends(RESOURCE_DEP); const { user } = await parent(); requireUser(user, url); ... }` (`#lib/auth.js`, `#lib/session-watch.js`). No `baseUrl`. |
| Redirect | `redirect(303, ...)` in the server load | The same call in `+page.ts`. |
| Form actions with superforms | `export const actions` with `superValidate` and `fail(400, ...)` | A client `superForm` with `SPA: true` and `onUpdate` that calls `api.POST`, then `invalidate(RESOURCE_DEP)`. Source: `pages_embed_svelte.go`. |
| Toggle and delete actions | actions that read `request.formData()` | Buttons with `onclick` that call `api.PUT` or `api.DELETE`, then `invalidate(RESOURCE_DEP)`. |
| Guards | `requireUser(locals, url)` from `#lib/server/auth.js` | `requireUser(user, url)` or `requireRole(user, url, [...])` from `#lib/auth.js`. `requireGuest(user, url)` for login and register. |
| Cookies | `cookies.get('session')` in the server | None. The browser holds the cookie. `web/src/lib/session.svelte.ts` reads `/api/me`. Sign-out is `sign-out.ts`. |
| Env use | `$env/dynamic/private`, `process.env`, `__PUBLIC_ORIGIN__` | `import.meta.env.VITE_*` or `$env/static/public`. The API origin is the page origin. |
| Reset flow | route `reset/[token]` (the token is in the path) | The page `reset/confirm` reads the token from the URL fragment (`/reset/confirm#token=...`, `auth.WithResetFragment`). Reset links that were sent before the cut stop working. The user requests a new link. |
| Flags | `locals.flags` from the server hook | `GET /api/flags` through `web/src/lib/flags.svelte.ts`. |
| Live | server proxy of `/api/live` | `web/src/lib/live.svelte.ts` talks to the API. |
| API keys, Billing, History | `+page.server.ts` with actions | `+page.ts` plus client calls (`embed/routes/settings/api-keys/**`, `settings/billing/**`, the audit pack). |
| Server-only module | `src/lib/server/*.ts` | Move the logic to the Go API. A browser cannot hold a secret. |
| Endpoint | `+server.ts` (for example `healthz`) | The API serves `/healthz`. Delete the file. |

## 15. Deploy changes

### 15.1 What changes on the VM

- The `web` container goes away. `spinup deploy` builds and ships one `api` image that holds the SPA. The first deploy after the upgrade starts only `api`, `postgres`, and the optional services in the new color. The old color keeps `web-<color>` until the next switch removes it.
- Caddy sends `/api/mcp` and `/api/live/*` (flush off) and the default path to `api 8080`. `deploy/Caddyfile` is a managed file, so the upgrade brings the routes.
- The environment files lose `WEB_*` variables, `replicas.web`, and `[resources.web]` (the merge, or the manual step of 0008).
- `smoke_urls = ["/"]` keeps working. The API serves the SPA at `/`.
- The `OTEL_SERVICE_NAME` `<app>-web` goes away. The dashboards never had a web panel.

### 15.2 Ruling: rollback across the cut

A rollback to a release whose snapshot holds a `web` image fails. The old `api` binary of that release does not serve the SPA, and the new Caddyfile has no route to `web`.
- The guard is in the `select` step of `internal/deploy/rollback.go` (the step that picks the release and reads its snapshot), before `step("configure")`. It replaces the code near line 161 that detects `web` from the snapshot images.
- Error: `cannot roll back to release <id>: it has a web container, and this app no longer runs one\nTry: deploy the previous source with the old spinup binary, or deploy a new release with spinup deploy`.
- A rollback between two releases that were made after the cut works as before.
- Test: `TestRollbackRefusesWebRelease` in `internal/deploy/rollback_test.go`.

### 15.3 The check list of the guide

`spinup doctor` has no error. `spinup build` succeeds. `bun --bun run check`, `bun --bun run test`, and `bun --bun run test:e2e` pass. `spinup deploy --env staging --dry-run` shows only `api`, `postgres`, and the optional services. The site answers `/`, `/healthz`, and `/api/me`.

## 16. The dogfood migration of `todo` (unit M3.23, main loop)

Facts, checked on 2026-11-27:
- `/Users/king/Documents/code/todo` is at template alpha.435 with `applied_migrations: []`. It holds `frontend_mode: node` in its lock answers. It is on branch `main`, clean, with the legacy layout (`api/db/migrations/00002_create_auth.sql`, no `api/db/kit`).
- The cache `~/.cache/spinup/dev-templates` holds alpha.435 and alpha.877. The upgrade needs only the OLD archive of the lock version.
- `make build` gives a `0.0.0-dev` binary, which fails with a downgrade error. `make install` needs a clean, committed HEAD. It builds `bin/spinup` as `0.1.0-alpha.<count>` and copies the packs to the dev templates directory (`SPINUP_TEMPLATES_DIR` reads it).
- The upgrade needs `--yes`. The result lands on the branch `spinup/upgrade-<version>` in `.spinup/upgrade/<version>`. The user then runs `git merge spinup/upgrade-<version>`.

Rules: it runs on a new branch `spinup/remove-node` that starts from `main`. The branch is never pushed. The `main` branch of `todo` is never changed. The app `jostar` is not touched. Use `SPINUP_KIT_REPLACE=<integration worktree>/kit` as the dogfood setup does.

Steps are in the unit file. The expected manual steps: the files `hooks.server.ts`, `instrumentation.server.ts`, `lib/server/auth.ts` and its test, `+layout.server.ts`, the home `+page.server.ts`, `healthz/+server.ts`, the pages of `login`, `register`, `account`, `logout`, and the four `todos` server pages. The result is evidence for the guide. If a step of the guide is wrong, the main loop fixes `docs/upgrade/remove-node.md` before the gate passes.

## 17. Tests and harnesses

### 17.1 Testscripts (`testdata/script/`)

About 85 scripts use `spinup new`. 24 use the removed names. M3.4 handles them with the pin rules of section 2.0.

| Script | Action (M3.4 unless noted) |
|---|---|
| `pnpm_cache_isolated.txtar` | Delete. |
| `web_variants.txtar` | Rewrite: the matrix over `api_client` only, embed bun apps. |
| `embed.txtar` | Rewrite: one embed bun app. The node assertions go. |
| `new_web`, `gen_page`, `gen_audit`, `embed_resource`, `embed_page`, `embed_auth_modules`, `module_add`, `flags_module_add`, `mcp_module_add`, `billing_module_add`, `apikeys_module_add`, `live_module_add`, `live_module`, `audit_module` | Pin embed and bun. Replace pnpm commands with `bun --bun` forms. Add `[!bun] skip`, `bunwarm`, and `nonode` where a web tool runs. Delete lines that assert node-only files. |
| `generate_service_public`, `bump_services`, `app_gate_services` | `--lang bun` replaces `--lang node` and pnpm. A call with `--lang node` stays only as a negative check. M3.14 owns the `stdout` lines of `bump_services.txtar` that name the node packages. |
| `app_gate_web.txtar` (it runs pnpm today) | Rewrite for one embed bun app (`bun install --frozen-lockfile`, `bun --bun run check`, `bun --bun run build`). |
| `app_gate_all`, `app_gate_apikeys`, `app_gate_billing`, `app_gate_flags`, `app_gate_live`, `app_gate_mcp` | Pin embed and bun. They stay `SPINUP_APP_GATE=1`. |
| `embed_bun_nonode.txtar` | Keep (M2). |
| `removed_flags.txtar`, `legacy_guard.txtar` | New (M3.15). |
| `upgrade_remove_node.txtar`, `upgrade_remove_node_bun.txtar` | New (M3.17). |
| `upgrade_kit_migrations.txtar` | M3.16 changes the versions. |
| Other scripts that make a web app with the defaults | Found with `rg -l 'spinup new' testdata/script`. Pin them. |

M3.15 removes every pin flag from the scripts.

### 17.2 Go tests

About 38 test files hold `frontend_mode` or `package_manager`. The pin units split them by directory. Each later unit deletes the tests of the node code it deletes.

| Unit | Test directories |
|---|---|
| M3.1 | `internal/templates` (all `*_test.go` except `golden_console_test.go`), `internal/render`, `internal/plugin/**`, `internal/docsite`, `internal/modules`, `internal/cli` |
| M3.2 | `internal/gen/**`, `internal/ci`, `internal/webtool`, `internal/devloop`, `internal/build` |
| M3.3 | `internal/deploy`, `internal/provision`, `internal/maintain/**`, `internal/pgupgrade`, `internal/backup`, `internal/doctor/**`, `internal/upgrade`, `internal/migrate/**` |

Tests in `internal/templates` belong to the pack units after ML1:
- M3.5: `agent_rows_test.go`, `bun_nonode_test.go`, `embed_session_test.go`, `embed_shell_test.go`, `embed_webcheck_test.go`, `embed_webcheck_bun_test.go`, `golden_bun_embed_test.go`, `golden_web_embed_modules_test.go`, `golden_web_embed_test.go`, `golden_web_test.go`, `golden_web_variants_test.go`, `hooks_security_test.go` (delete), `web_node_performance_test.go` (delete), `web_shell_test.go`, `raw_html_test.go`, `loader_test.go`, `loader_when_lock_test.go`.
- M3.6: `embed_auth_test.go`, `embed_flags_live_test.go`, `golden_auth_test.go`, `golden_flags_test.go`, `golden_live_test.go`, `golden_oidc_test.go`, `golden_web_embed_auth_test.go`.
- M3.7: `embed_apikeys_test.go`, `embed_billing_test.go`, `golden_apikeys_test.go`, `golden_audit_test.go`, `golden_billing_test.go`, `golden_mail_test.go`, `golden_mcp_test.go`.
- M3.8: `docker_build_cache_test.go`, `embed_caddy_test.go`, `golden_agents_test.go`, `golden_api_openapi_test.go`, `golden_api_test.go`, `golden_backups_test.go`, `golden_base_test.go`, `golden_ci_test.go`, `golden_console_test.go`, `golden_deploy_test.go`, `golden_jobs_test.go`, `golden_monitoring_test.go`, `golden_secrets_test.go`, `golden_tofu_test.go`, `air_config_test.go`, `observability_test.go`, `kit_numbers_test.go`.
- M3.0 adds `web_presence_test.go`.

Other deletions: `internal/testutil/scripttest/pnpmcache_test.go` (M3.18). `golden_ci_test.go` `TestCIWorkflowRegressions` is inverted in M3.8: it requires `setup-bun` and forbids `setup-node`. `TestPageSchemaRoundTrip` already runs under bun (M2).

### 17.3 Golden trees

The main loop owns every tree. A unit report is authoritative about names.

| Tree | Action | When |
|---|---|---|
| `web`, `live`, `mcp`, `billing`, `apikeys`, `audit`, `auth`, `flags`, `mail`, `deploy`, `ci`, `agents`, `gen-resource`, `gen-resource-auth`, `gen-resource-live`, `gen-resource-audit`, `gen-audit`, `web-embed-modules` | Regenerate (default content becomes embed bun). | ML1 |
| `web-embed` (twin of `web`), `web-variants/node-*` (4 trees), `web-variants/embed-pnpm-*` (2 trees) | Delete. | After M3.5 |
| `web-embed-auth` | Keep. Its content does not change. The test loses its explicit answers in M3.15. | none |
| `web-variants/embed-bun-*`, `bun-embed` | Keep. | none |
| `gen-audit-embed`, `gen-resource-audit-embed` (twins) | Delete. | After M3.9 |
| `console/*` | Regenerate if the test fails. `console/prior/Dockerfile.api.tmpl` is a hand copy (`UPDATE=1` does not write it). The main loop edits it at ML1 and after M3.8 (section 20). | ML1, M3.8 |
| `deploy`, `monitoring` | May change by comment text at M3.8. Regenerate. | M3.8 |
| `_sample`, `api`, `api-openapi`, `backups`, `base`, `jobs`, `secrets`, `tofu`, `gen-resource-owned-ref`, `gen-resource-role`, `gen-resource-shared`, `service-bun`, `service-python`, `service-rust` | Keep. | none |

### 17.4 e2e, dind, app gates (unit M3.18)

- `testdata/e2e/web/run.sh`: one mode. It always uses bun and always sources `nonode.sh`. It has no `E2E_FRONTEND_MODE` and no `E2E_PACKAGE_MANAGER`. It uses the Go binary as the server. It picks `perf/budgets-embed.json` or `perf/budgets.json` in lines 237 to 239. After ML8 renames the file, only `perf/budgets.json` remains. `playwright.config.ts` and `tests/` keep only the embed project. The unit checks `testdata/e2e/trace/` and `testdata/e2e/services-trace/` and deletes the node-only ones. The trace of a bun sidecar stays.
- `testdata/dind/`: delete the web path in `run.sh`, `dofake`, `dr`, `fixtures`, and `vm` (the `web` image build, the `web` health check, and the `WEB_*` env).
- App gates: the scripts of section 17.1 under `make app-gate`.

### 17.5 Perf (ML8)

- Delete `perf/budgets.json` (node budgets). Rename `perf/budgets-embed.json` to `perf/budgets.json`.
- `scripts/perf/suite_web.py` (node phase, `NodeServer`), `suite_dev.py`, `bundle.py`, `test_bundle.py`: remove the node phase and name the runtime `bun`.
- `perf/baseline/apple-m1-max.{json,md}`: the main loop measures a new baseline with the pinned bun. M3.20 rewrites the README perf rows from the new baseline. `make perf-gate` compares with it.

### 17.6 Docs tests

- `TestDocsFacts` and `TestDocsLint` read `docs/**`, `README.md`, and the doctor-check anchors. The anchors `#node-version` and `#pnpm` go, and `#bun` and `#web-server-files` exist (M3.11).
- `TestEveryCommandIsDocumented`: two-sided on flag tables.
- `TestDocsSiteIsCurrent` and `TestLLMSIsCurrent`: rule 5 of section 2.0.
- `internal/doctest` `TestDocs` runs the blocks of `docs/` (`make doctest`). A subtest has the page path as its name. `-run 'TestDocs/docs/commands/<page>'` narrows it. `doctest_test.go` lines 147 to 155 drop `COREPACK_HOME` and the pnpm home (M3.18).
- `make doctest` stays green after every merge (rule 6 of section 2.0).

### 17.7 The permanent no-node guard (unit M3.18, ML9)

A test path that runs `node`, `npm`, `npx`, `corepack`, or `pnpm` fails.
- `internal/testutil/nonode.go` (M2 holds `NoNodeEnv`): M3.18 adds `NoNodeGuard(m *testing.M) int`. It builds a temp directory with spy executables `node`, `npm`, `npx`, `corepack`, and `pnpm` (shell scripts that append their argv to a log file and exit 127), puts the directory first on `PATH`, runs `m.Run()`, and returns 1 with the log text if the log is not empty.
- `internal/testutil/scripttest`: every script gets the shadow `PATH` and the final spy check. The M2 commands `nonode` and `nonode-check` stay.
- Packages with `TestMain` that run tools call `NoNodeGuard`: `internal/testutil/scripttest`, `internal/doctest`, `internal/upgrade`, `internal/webtool`, `internal/devloop`, `internal/build`.
- ML9 adds `scripts/ci/nonode/` (spies) and puts it on `PATH` in the Makefile `test` target.
- The Linux container gate (section 20.2) runs the whole suite in an image with no Node.

## 18. CI of this repository and generated workflows

- `.github/workflows/ci.yml` keeps the jobs `lint`, `actionlint`, `test`, `windows`, `upgrade`, and `test-macos` (ADR 0040). It has no node hit today. It uses the action `.github/actions/prepare-tests`. (M3.13)
- `.github/actions/prepare-tests/action.yml` has 15 node hits: `actions/setup-node`, the pnpm and corepack caches, and the default `warm: go node bun`. The default becomes `go bun`. The target `bun` of `scripts/ci/warm-cache.sh` already exists. (M3.13)
- `.github/workflows/nightly.yml`: the job `e2e-bun` becomes `e2e`. The node e2e job goes. `canary-sveltekit.yml`, `canary-pins.yml`, `bump.yml`: remove pnpm and Node. (M3.13)
- `.github/rulesets/*.json` keep the six required check names. `TestRulesetsMatchWorkflows` must pass. (M3.13)
- `Dockerfile.ci`: `FROM` the `oven-bun-slim` image of `stackversions.yaml` (the ref and digest are read from the yaml), with Go copied from the golang stage. No `node:24`, no corepack. (M3.13)
- Generated workflows are pack templates (M3.5, M3.8): `ci.yml`, `e2e.yml`, and `upgrade-check.yml` use setup-bun only.
- Release assets: `compat.json` (`bun` replaces `node`) and `stack-versions.json`.

## 19. Docs

| Directory or file | Action | Unit |
|---|---|---|
| `docs/upgrade/remove-node.md` | New. | M3.21 |
| `docs/upgrading.md` (title Upgrade) | Link to the guide. The directory `docs/upgrade/` does not exist today. | M3.21 |
| `docs/web.md`, `docs/embed.md`, `docs/web-variants.md` | Rewrite `web.md`. Merge `embed.md` into it. Delete `embed.md` and `web-variants.md`. Fix every link. | M3.20 |
| `docs/commands/new.md`, `module.md` | Remove the flag rows and the node text. | M3.15 |
| `docs/commands/generate-resource.md`, `generate-page.md`, `generate-audit.md` | Rewrite. Add `--pages-only`. | M3.9 |
| `docs/commands/ci.md`, `generate-service.md`, `generate-component.md`, `generate-client.md` | Rewrite. | M3.10 |
| `docs/commands/build.md`, `dev.md`, `doctor.md`, `docs/reference/doctor-checks.md` | Rewrite. Doctor anchors. | M3.11 |
| `docs/commands/deploy.md`, `rollback.md`, `provision.md`, `docs/deploy.md` | Remove the web container text. Rollback limit. | M3.12 |
| the other `docs/commands/*.md`, `docs/reference/*` (not `doctor-checks.md`), `docs/index.md` ("Go and Docker") | Remove node text. | M3.19 |
| `docs/build/*`, `docs/deploy*.md`, `docs/ci.md`, `docs/testing.md`, `docs/auth.md`, `docs/contributing/script-test-isolation.md`, `docs/plugins*.md`, `README.md`, `CHANGELOG.md` | Rewrite. The plugin pages say that the two answers are gone. | M3.20 |
| `docs/site/**`, `docs/llms.txt` | Generated (rule 5 of section 2.0). | the unit that causes the change |
| `docs/adr/0041-remove-node.md` | New. Copy of this contract. | ML0 |
| `docs/adr/0002`, `0008`, `0010`, `0014`, `0023`, `0034`, `0036`, `0039` | One status line each (section 23). | M3.19 |
| `docs/design/architecture.md` | Header note: "Superseded in part by ADR 0041." | M3.19 |
| `docs/design/plan.md`, `CLAUDE.md` | Main loop (ML10). | ML10 |

About 559 lines in 88 files name Node or pnpm today. About 20 runnable blocks break.

### 19.1 The CHANGELOG entry

Unreleased, "Breaking": Node mode and pnpm are removed. List: the answers and flags, the doctor check `node-version` and the rename `pnpm` to `bun`, the web container, the `compat.json` key `node` to `bun`, the plugin answers, old reset links, the rollback limit, and the pointer to `docs/upgrade/remove-node.md`.

## 20. The M3 gate and the main loop

### 20.1 Main loop changes (exact, in order)

| ID | Change | When |
|---|---|---|
| ML0 | Commit this file as `docs/adr/0041-remove-node.md` (status `Accepted`). | Before M3.0. |
| ML-digest | After a merge that changes a pack, run `SPINUP_GOLDEN_UPDATE=1 go test ./internal/templates -run PacksDigest`. Replace `REVIEW` with `none` in the merge commit. | Each pack merge: M3.0, M3.5 to M3.8. |
| ML1 | In `internal/templates/packs/web/pack.d/modes.toml` set `default = "embed"` for `frontend_mode` and `default = "bun"` for `package_manager`. In `internal/templates/packs/api/pack.d/embed.toml` set `default = "embed"` for the twin. Hand-edit `testdata/golden/console/prior/Dockerfile.api.tmpl`: copy `internal/templates/packs/api/files/deploy/Dockerfile.api.tmpl`, then delete the two blocks `[[- if has "console" .modules ]] ... [[- end ]]` (the console build and the console copy). Run `SPINUP_GOLDEN_UPDATE=1 make golden`. Refresh the digest (`none`). Verify the diff of the trees names only the trees of section 17.3. | After M3.1 to M3.4. |
| ML-del-1 | Delete the trees `web-embed`, `web-variants/node-*`, and `web-variants/embed-pnpm-*`. | After M3.5. |
| ML2 | The edits of section 5.3. Refresh goldens and digest. The default trees must not change. | After M3.5. |
| ML-console | Copy the new `Dockerfile.api.tmpl` to `testdata/golden/console/prior/Dockerfile.api.tmpl` and delete the two console blocks again (as in ML1). Regenerate `deploy`, `monitoring`, and `console` trees if they differ. | In the merge of M3.8. |
| ML-del-2 | Delete the trees `gen-audit-embed` and `gen-resource-audit-embed`. | After M3.9. |
| ML3 | In `internal/stackversions/stackversions.yaml` delete: `images.node`, the whole `node_packages` block, the npm pins `pnpm`, `@sveltejs/adapter-node`, `@opentelemetry/api`, `@opentelemetry/sdk-node`, `@opentelemetry/exporter-trace-otlp-http`, `@opentelemetry/api-logs`, `@opentelemetry/exporter-logs-otlp-http`, `@opentelemetry/instrumentation-undici`, `@opentelemetry/auto-instrumentations-node`, and `import-in-the-middle`, and the action pins `actions/setup-node` and `pnpm/action-setup`. Keep `node-exporter`. Delete an entry only when `rg` finds no reader. In `scripts/bump-services.sh` delete line 111 (`report_packages node_packages node ...`) and the word `node` in the list of line 113. Refresh the digest. | In the merge of M3.14. |
| ML4 | Delete the `[[questions]]` blocks `frontend_mode` and `package_manager` from `web/pack.d/modes.toml` and the block of `frontend_mode` from `api/pack.d/embed.toml`. Refresh goldens, if the answers list changes them, and the digest. | In the merge of M3.15. |
| ML6 | Set `RemoveNodeSince` in `internal/migrate/0007_remove_node.go` to `0.1.0-alpha.<count + 1>`. Set the packs digest rows of the changed packs to `0007_remove_node`. | After M3.17. |
| ML9 | `Makefile`: remove `node@24` and the pnpm comment from `PATH`, add `scripts/ci/nonode` to `PATH` in the `test` target. `scripts/tools-check.sh`: remove the `node` line (line 29) and the pnpm and corepack lines. `scripts/ci/warm-cache.sh`: remove the target `node`, the pnpm functions, and the `SPINUP_PNPM_*` lines. `scripts/ci/windows-excluded.txt`: rewrite the comments. `scripts/bump-stack.sh`: replace the pnpm lock section (lines 176 to 194) with the bun lock (`bun install --lockfile-only`). Delete `scripts/bin/pnpm`. Create `scripts/ci/nonode/` (spies). | After M3.18. |
| ML8 | The edits of section 17.5. Measure and commit `perf/baseline/*`. | After ML9. |
| ML10 | `CLAUDE.md`: remove the node text, add ADR 0041. `docs/design/plan.md`: the M3 row. | After M3.22. |
| ML12 | Fix the leftover hits of M3.22 that are in shared files. | After M3.22. |

### 20.2 The gate (the exact command list)

All of the M2 gate that still applies, then:
1. `make build lint`
2. `make test`
3. `make golden`
4. `make script`
5. `make doctest`
6. `go test -race ./internal/repocheck`
7. `rg -i 'node|pnpm|corepack|npm|npx' $(git ls-files ':!kit')` has only the hits of section 1.3 (step 6 proves it).
8. `make app-gate` (Docker and network): apps with bun embed and the module sets, and the services gate with `--lang bun`.
9. `make e2e` on Linux in a container with no Node. The image holds Go, bun 1.4.2, the Playwright browsers, and Postgres. The run passes all 45 specs and the generated `smoke.spec.ts` register flow.
10. `make dind`
11. `make vuln`, `make tools-check`
12. `go test -race ./internal/migrate ./internal/upgrade` and the scripts `make script RUN='upgrade_remove_node*'` (with and without real bun).
13. `make perf-gate`
14. The dogfood migration (section 16) completes on its branch, and the check list of section 15.3 passes for `todo`.
15. `actionlint .github/workflows/*.yml`

## 21. Open decisions

1. **The word `npm` (row G).** The template function `npm`, the pin section `npm:`, and the field `NPM` name the npm registry. A rename breaks every plugin template that calls `npm`. Recommendation: keep them and allow them.
2. **Perf baseline runtime.** Recommendation: baseline with bun 1.4.2 only, and drop the Node numbers from the README.
3. **Reset links in old emails.** The Node reset route is `reset/[token]` (a path token). The embed pack has only `reset/confirm`. Links that were sent before the cut break. Recommendation: no pack change. The guide says to request a new link.
4. **`DefaultDevPorts` has 3000 and the service name `web` is reserved** (both in `internal/services/services.go`, shared). Recommendation: keep both. The port is harmless. The reserved name stops a user service from taking the old name.
5. **Rollback across the cut.** Recommendation: the error of section 15.2. The alternative keeps the web container code for one release.
6. **`web/node-removed/`.** Recommendation: the codemod moves files there. The alternative leaves them in place and breaks the build.
7. **Kit comments (row K).** `kit/**` names Node in comments. A comment change needs no kit tag, but the owner said to leave the kit. Recommendation: do it as a follow-up with the next kit change.
8. **Playwright under bun.** If the 45 specs fail in the gate, the main loop stops and asks the owner with the measured options.

## 22. Follow-ups after M3

- Dead node text in the kit (comments only): `kit/app/spa_index.go`, `kit/auth/auth.go`, `kit/auth/clientip.go`, `kit/auth/ratelimit.go:658` (the `ADDRESS_HEADER` hint), `kit/auth/reset.go` (the path-form default), and `kit/apidocs/assets/README.md`.
- Rename the pack directories `embed/` to `files/`.
- Remove the argument of `webtool.For` and `webtool.FromLock`, and then the argument at each caller.
- Remove the old-archive guard in `internal/modules/select.go` after the first release that follows M3.
- A `spinup g component` plan that lists `Creates []string` (M2.17).
- Run `bun test` for the generated unit tests when it matches vitest.

## 23. The status line of each old ADR

Each line goes at the top of the Status section of the old ADR. The rest of the old text does not change.

| ADR | Status line to add |
|---|---|
| 0002 (SvelteKit version) | `Superseded in part by ADR 0041: SvelteKit runs with adapter-static only. The adapter-node rules no longer apply.` |
| 0008 (M4 contracts) | `Superseded in part by ADR 0041: pnpm, corepack, the node web server, and the session cookie hooks are removed. The embed layout stays.` |
| 0010 (M6 contracts) | `Superseded in part by ADR 0041: web tracing (section 4) is removed with the node server.` |
| 0014 (M10 contracts) | `Superseded in part by ADR 0041: embed mode and bun are the only mode (sections on embed and bun).` |
| 0023 (services follow-ups) | `Superseded in part by ADR 0041: the Node service template is the bun template (--lang bun).` |
| 0034 (web performance) | `Superseded in part by ADR 0041: the web server perf phase is removed. The baseline is measured with bun.` |
| 0036 (quality gates) | `Superseded in part by ADR 0041: the CSP of node mode is removed. Embed mode has the only CSP.` |
| 0039 (embed auth SPA) | `Superseded in part by ADR 0041: embed is the only mode. Section 14 (the migration) is replaced by sections 13 and 14 of ADR 0041.` |

## 24. Owners of the sections

| Section | Unit |
|---|---|
| 1.3, 1.4, 17.7 (the exit-rule tests) | M3.22 (17.7 guard: M3.18) |
| 2, 20, 21, 22 | main loop |
| 2.0 (pins) | M3.1, M3.2, M3.3, M3.4, M3.15 |
| 3 | M3.5, M3.8, M3.15 (checks) |
| 4, 12 | M3.15 (the `--lang node` text: M3.10) |
| 5 | M3.5, ML2, ML4 |
| 6 (auth, flags, live) | M3.6 |
| 6 (apikeys, billing, mcp, audit, mail) | M3.7 |
| 6 (ci, deploy, monitoring, base, api, others) | M3.8 |
| 6.1, 7 | M3.0 |
| 8 (resource, page, destroy, audit), 8.1 | M3.9 |
| 8 (component, client, service, billing), 9 (modules, upgrade module, ci) | M3.10 |
| 8 (newapp) | M3.15 |
| 9 (webtool, devloop, build), 10 | M3.11 |
| 9 (deploy, provision, maintain, backup), 15 | M3.12 |
| 11 | M3.14, ML3 |
| 13.1, 13.2, 13.4, 13.6, 13.7 | M3.17 |
| 13.5 | M3.16 |
| 14 | M3.21 |
| 16 | M3.23 |
| 17.1 | M3.4 (and each unit that the table names) |
| 17.2 | M3.1 to M3.3, and each pack or code unit |
| 17.4 | M3.18 |
| 17.5 | ML8 |
| 18 | M3.13 |
| 19 | M3.9 to M3.12, M3.15, M3.19 to M3.21, ML0, ML10 |

## 25. Rejected review findings

The design does not adopt these proposals. Each has a reason.

| Proposal | Reason |
|---|---|
| Drop `node_packages` from the `stackversions` struct. | `Parse` uses `KnownFields(true)` and old template archives carry `node_packages`. A struct without the field rejects every old archive. The field stays as an ignored legacy field. |
| Add a corpus app `0.0.0-node` and matrix rows for 0007 and 0008. | `matrixSource` holds only the dev version and 0.0.1, so the matrix cannot select 0007 or 0008. The scripts `upgrade_remove_node*.txtar` test the upgrade. |
| Make 0007 edit the environment TOML files. | A Before edit of a pristine managed file makes it an edited file and causes false merge conflicts. `DeleteTOML` cannot delete tables. The merge changes the files, and 0008 reports leftovers. |
| Add an answers-file error for `spinup new`. | `spinup new` has no `--answers` flag. The error would be dead code. |
| Change the signature of `webtool.For` now. | Eight caller packages belong to units that run in parallel. The change would break disjoint file sets. It is a follow-up. |
| Make the reset route accept both forms again. | It needs a pack change and a kit change, and the kit does not change in M3. Old links expire, and the guide says to request a new one. |
| Remove the reserved service name `web` and `DefaultDevPorts` 3000. | `internal/services/services.go` is a shared file. Both are harmless. |
| Warn (not fail) below the bun floor. | ADR 0039 section 12.4.2 and commit 481d74b make the floor a failure. The contract follows the code. |
| Rewrite the kit comments that name Node in M3. | The owner said not to change the kit. The cleanup is a follow-up. |
| Gate every pack unit with a re-render of old archives. | The merge compares output paths, so a source path change has no effect on an upgrade. The scripts of section 13.7 cover the upgrade. |
