package repocheck

import "regexp"

// removedStack is the exclusion of row C in Go files (ADR 0041 section 1.3). A Go line that
// matches it names the removed stack, so the tree-word row does not cover it. The contract
// pattern is extended with a quoted "node" (a command name such as exec.Command("node")).
const removedStack = `(?i)node[ _-]?(mode|server|js|image|build|24|22|20|packages|version|removed)|nodejs|node@|adapter-node|setup-node|sdk-node|oven-node|\bnode\b.{0,24}\b(pnpm|corepack|npm)` +
	"|[\"'`]node[\"'` ]"

// webTerms is removedWebTerms as a row pattern: rows that allow the second guard in the
// tests and pages that forbid the old web arm use it.
const webTerms = `frontend_mode|package_manager|Dockerfile\.web|hooks\.server|\+page\.server|\+layout\.server|instrumentation\.server|lib/server|PageServerLoad|WEB_IMAGE|WEB_REPLICAS|WEB_CPUS|WEB_MEMORY`

// noCall is the exclusion of the rows for tests that forbid the old stack. A test may list the
// old names, but a line that runs a program is not covered.
const noCall = `exec\.Command|exec\.LookPath|spexec\.|\bLookPath\(`

// ruleProse matches the prose that states the rule of ADR 0041 ("spinup needs no Node", "the
// removal of Node.js", "before the Node removal"). Only the rows of the files in
// ruleProseFiles use it.
const ruleProse = `(?i)` +
	"\\bno (`|the )?(node|npm)(\\.js)?`?( binary)?\\b" +
	`|\b(removal of|away from|removes|hide|without) node(\.js)?\b` +
	`|\b(before|after) the node removal\b` +
	`|\b(old|a|an|the|no) node (app|service|call|binary|fallback|process)\b` +
	`|\bnode (calls?|binary|fallback|of the runner image)\b` +
	`|\b(spawned|start|starts|starting) (a )?node\b` +
	`|\ba node on ` + "`?PATH`?" +
	`|\bnode (tool|tools)\b` +
	`|\bwith node\b` +
	`|^#{2,3} Prove no Node$`

// ruleProseFiles are the files whose prose states the rule. Each file gets one row.
var ruleProseFiles = []string{
	"CONTRIBUTING.md",
	"README.md",
	"docs/ci.md",
	"docs/commands/backup-restore.md",
	"docs/commands/ci.md",
	"docs/commands/deploy.md",
	"docs/commands/doctor.md",
	"docs/commands/generate-service.md",
	"docs/commands/maintenance-pg.md",
	"docs/commands/rollback.md",
	"docs/contributing/ci.md",
	"docs/contributing/e2e.md",
	"docs/contributing/index.md",
	"docs/contributing/script-test-isolation.md",
	"docs/contributing/testing-bun.md",
	"docs/contributing/upgrade-matrix.md",
	"docs/deploy.md",
	"docs/get-started/install.md",
	"docs/llms.txt",
	"docs/policy/support.md",
	"docs/upgrading.md",
	"docs/web.md",
	"internal/gen/service/templates/bun/Dockerfile.tmpl",
	"scripts/ci/install-tools.sh",
	"testdata/e2e/web/run.sh",
	"testdata/golden/**/Dockerfile*",
	"testdata/script/*.txtar",
}

// ml12 is a temporary row for one hit that only the main loop can fix (a shared file, a
// golden tree, or the old perf baseline). The main loop deletes the row when it fixes the line.
func ml12(path, fragment string) row {
	return row{cat: "ML12", path: path, line: regexp.QuoteMeta(fragment)}
}

// allowRows is the allow table of the exit rule (ADR 0041 section 1.3).
var allowRows = buildRows()

func buildRows() []row {
	rows := []row{
		// A: the yaml "Node API" of go.yaml.in/yaml/v3.
		{cat: "A", line: `\*?yaml\.(Node|MappingNode|ScalarNode|SequenceNode|DocumentNode|AliasNode)\b`},
		{cat: "A", line: `Node API`},

		// B: the directory name node_modules.
		{cat: "B", line: `node_modules`},

		// C: the DOM, AST, or tree word "node". In Go files, every line that does not name the
		// removed stack. Elsewhere, the words of the contract, plus the DOM name addedNodes,
		// the file system word inode, and the Grafana panel option nodeGraph.
		{cat: "C", path: "**/*.go", line: `(?i)node`, not: removedStack},
		{cat: "C", line: `\b(DOM|tree|AST|text|child|parent) nodes?\b|\b(ParentNode|ChildNode|TreeNode|addedNodes|nodeGraph)\b|\b(ast|html)\.Node\b|\binodes?\b`},
		{cat: "C", path: "internal/templates/packs/web/files/web/src/lib/components/ui/**", line: `.*`, optional: true},

		// D: history. The critique of the design is history too.
		{cat: "D", path: "CHANGELOG.md", line: `.*`},
		{cat: "D", path: "docs/adr/*.md", line: `.*`},
		{cat: "D", path: "docs/design/architecture.md", line: `.*`},
		{cat: "D", path: "docs/design/plan.md", line: `.*`},
		{cat: "D", path: "docs/design/critique.md", line: `.*`},

		// E: the migration guide, and its summary in the generated docs/llms.txt.
		{cat: "E", path: "docs/upgrade/remove-node.md", line: `.*`},
		{cat: "E", path: "docs/llms.txt", line: `remove-node\.md\): spinup no longer uses Node\.js or pnpm\.`},

		// F: code and data that detect or forbid the old stack (the contract list).
		{cat: "F", path: "internal/migrate/0007_remove_node*.go", line: `.*`},
		{cat: "F", path: "internal/migrate/0008_remove_node_report*.go", line: `.*`},
		{cat: "F", path: "internal/migrate/testdata/remove_node/**", line: `.*`},
		{cat: "F", path: "internal/cli/legacy_guard*.go", line: `.*`},
		{cat: "F", path: "internal/cli/removed_flags*.go", line: `.*`},
		{cat: "F", line: `--lang node\b`},
		{cat: "F", path: "internal/stackversions/**", line: `NodePackages|yaml:"node_packages"`},
		{cat: "F", path: "internal/templates/loader_when*.go", line: `.*`},
		{cat: "F", path: "testdata/script/upgrade_remove_node*.txtar", line: `.*`},
		{cat: "F", path: "testdata/script/removed_flags.txtar", line: `.*`},
		{cat: "F", path: "testdata/script/legacy_guard.txtar", line: `.*`},
		{cat: "F", path: "testdata/corpus/**", line: `.*`, optional: true},
		{cat: "F", path: "internal/doctor/quick/webserverfiles*.go", line: `.*`},
		{cat: "F", path: "internal/testutil/nonode*.go", line: `.*`},
		{cat: "F", path: "testdata/e2e/web/nonode.sh", line: `.*`},
		{cat: "F", path: "scripts/ci/nonode/**", line: `.*`},
		{cat: "F", path: "internal/repocheck/**", line: `.*`},

		// F: the deliberate hits that the build added. The tests that prove that node output is
		// gone or refused list the old names. They never run them (noCall).
		{cat: "F", path: "internal/templates/*_test.go", line: `.*`, not: noCall},
		{cat: "F", path: "internal/ci/services_test.go", line: `.*`, not: noCall},
		{cat: "F", path: "internal/ci/install_tools_test.go", line: `.*`, not: noCall},
		{cat: "F", path: "internal/upgrade/remove_node*_test.go", line: `.*`, not: noCall},
		{cat: "F", path: "internal/testutil/bun*.go", line: `.*`, not: noCall},
		{cat: "F", path: "internal/testutil/scripttest/testdata/nonode.txtar", line: `.*`},
		{cat: "F", path: "internal/stackversions/testdata/legacy_node_packages.yaml", line: `.*`},
		{cat: "F", path: "internal/stackversions/stackversions_test.go", line: `legacy_node_packages\.yaml|"@hono/node-server": "(2\.1\.11)?"`},
		{cat: "F", path: "internal/gen/service/*.go", line: `lang == "node"|"--lang", "node"`},
		{cat: "F", path: "internal/docsite/doc_test.go", line: "strings\\.Contains\\(string\\(data\\), `\"node\":`\\)"},
		{cat: "F", path: "docs/contributing/testing-bun.md", line: "a call of `node` reaches the spy"},
		// The page of the upgrade matrix describes what the codemod 0007 deletes.
		{cat: "F", path: "docs/contributing/upgrade-matrix.md", line: `For a Node app and a pnpm app|web/pnpm-(lock|workspace)\.yaml|^\| (Node mode|embed) with pnpm \||the pnpm seeds`},
		{cat: "F", path: "internal/upgrade/run_plan.go", line: `addPlanNodeServerPaths|the Node server files`},
		// A testscript asserts that an old name is absent.
		{cat: "F", path: "testdata/script/*.txtar", line: `^\s*! (exec grep|grep|stdout|stderr|exists)\b.*`},
		// The bun images link node to bun. The generated Dockerfiles delete the link.
		{cat: "F", line: `/usr/local/bun-node-fallback-bin/node\b`},
		{cat: "F", line: `The image links node to bun\. Remove the link and its PATH entry\.`},
		// The spy list of the guard: node, npm, npx, corepack, and pnpm.
		{cat: "F", line: "\\bnode`?, (`?nodejs`?, )?`?npm`?, `?npx`?, `?corepack`?, (and )?`?pnpm`?(, `pnpx`)?"},
		// The Makefile target test puts the spies first on PATH (ADR 0041 section 17.7).
		{cat: "F", path: "Makefile", line: `SPINUP_NONODE_LOG|scripts/ci/nonode|a test called a Node tool`},
		// The openssl flag -nodes is not Node.js.
		{cat: "F", path: "testdata/dind/dr/run.sh", line: `openssl req .* -nodes `},
		// The tests that prove that a removed web term is absent (the second guard).
		{cat: "F", path: "internal/build/embed_test.go", line: webTerms},
		{cat: "F", path: "internal/build/image_test.go", line: webTerms},
		{cat: "F", path: "internal/gen/newapp/newapp_test.go", line: webTerms},
		{cat: "F", path: "internal/modules/flags_test.go", line: webTerms},
		{cat: "F", path: "internal/modules/select_test.go", line: webTerms},
		{cat: "F", path: "internal/upgrade/module_test.go", line: webTerms},
		// The pages that tell a user what the removal changed (the second guard).
		{cat: "F", path: "docs/contributing/upgrade-matrix.md", line: webTerms},
		{cat: "F", path: "docs/plugins.md", line: webTerms},
		{cat: "F", path: "docs/plugins-exec.md", line: webTerms},
		{cat: "F", path: "docs/reference/doctor-checks.md", line: webTerms},
		{cat: "F", path: "internal/templates/packs/web/pack.d/modes.toml", line: `ADR 0041 removed the answers frontend_mode and package_manager\.`},

		// F: the names of the removal itself. They work in every file.
		{cat: "F", line: `\b000[78]_remove_node(_report)?\b|\b(RemoveNode|REMOVE_NODE_)(Since|Before|SINCE|BEFORE)\b|\bLegacyNodeLock\b`},
		{cat: "F", line: `(?i)\w*nonode[\w-]*`},
		{cat: "F", line: `\bno-node\b`},
		{cat: "F", line: `\bnode-removed\b`},
		{cat: "F", line: `upgrade/remove-node\.md|0041-remove-node\.md|#a-release-from-before-the-node-removal|\[Remove Node\]`},
		{cat: "F", line: `\bTestRemoveNode\w*|\bRemoveNode\b|\bupgrade_remove_node\w*`},

		// G: the npm package registry, which bun uses.
		{cat: "G", line: `\[\[-? ?npm "`},
		{cat: "G", line: `\bnpm\.bun\b`},
		{cat: "G", line: `registry\.npmjs\.org|www\.npmjs\.com`},
		{cat: "G", line: `(?i)\bnpm (registry|packages?|inputs|names?|minors?|pins?|version|manifests?)\b|\bnames of npm\b|\brule of npm\b|\bthe npm\s*$`},
		{cat: "G", path: "**/*.go", line: `\bNPM(Version)?\b|\bnpmMajor\b`},
		{cat: "G", path: "internal/stackversions/stackversions.yaml", line: `^npm:`},
		{cat: "G", path: "internal/stackversions/*.go", line: `"npm"|\bNPM package\b`},
		{cat: "G", path: "internal/render/*.go", line: `"npm"|\bnpm (lookup|nil|%q)|\bFunction npm\b`},
		{cat: "G", path: "internal/gen/service/templates_test.go", line: `\[\]string\{"npm", "corepack"\}.*`},
		{cat: "G", path: "**/renovate.json*", line: `\bnpm\b`},
		{cat: "G", path: ".github/workflows/bump.yml", line: `Go and npm updates|yaml:"npm"|"npm"|pins\.NPM|\bNPM\b`},
		{cat: "G", path: "THIRD_PARTY_NOTICES.md", line: "The file is the npm `dist/browser/standalone\\.js`"},
		{cat: "G", line: `\*\.npm\b`},
		{cat: "G", path: "scripts/perf/*.py", line: `"npm:"|npm_pin|(\\n|")npm:\\n`},
		{cat: "G", path: "scripts/bump-services.sh", line: `BUMP_SERVICES_NPM_API`},
		{cat: "G", path: "testdata/script/bump_services.txtar", line: `BUMP_SERVICES_NPM_API=https://fixtures\.invalid/npm|https://fixtures\.invalid/npm/\*`},

		// H: the Prometheus node exporter, its metrics, and its scrape job "node".
		{cat: "H", line: `(?i)node[-_ ]exporter`},
		{cat: "H", path: "**/monitoring/**", line: `\bnode_[a-z_]+\b|"job" = "node"|\$node\b`},
		{cat: "H", path: "docs/contributing/monitoring-boot.md", line: "`tempo`, `node`, `cadvisor`"},
		{cat: "H", path: "testdata/e2e/monitoring/run.sh", line: `jobs\+=\(tempo node cadvisor`},

		// I: the Node-compatible names that bun implements.
		{cat: "I", line: `["']node:[a-z_/]+["']`},
		{cat: "I", line: `@types/node`},

		// J: generated or vendored lines.
		{cat: "J", path: "**/*.sum", line: `.*`},
		{cat: "J", path: "**/*.lock", line: `.*`},
		{cat: "J", path: "internal/templates/packs/monitoring/**/vendor/**", line: `.*`},
		{cat: "J", path: "testdata/golden/monitoring/**/vendor/**", line: `.*`},
	}
	for _, f := range ruleProseFiles {
		rows = append(rows, row{cat: "F", path: f, line: ruleProse})
	}
	return append(rows, ml12Rows...)
}

// ml12Rows are the hits that the main loop fixes (ML12). Each row is one line.
var ml12Rows = []row{
	// CLAUDE.md is a shared file.
	ml12("CLAUDE.md", "The M4 contracts (pnpm through corepack,"),
	ml12("CLAUDE.md", "the Node template,"),
	ml12("CLAUDE.md", "the CSP of node mode and embed mode"),
	ml12("CLAUDE.md", "the contract of bun without Node"),
	ml12("CLAUDE.md", "the no-node test harness). Node mode must keep its bytes."),
	ml12("CLAUDE.md", "`pnpm` (scripts/bin) uses the real home through `SPINUP_PNPM_HOME`"),
	ml12("CLAUDE.md", "| Node | 24.x | `/opt/homebrew/opt/node@24/bin`. The Makefile puts it on `PATH`. Do not call a bare `node` in an interactive shell. It is a broken nvm function. |"),
	ml12("CLAUDE.md", "| pnpm | 12.11.2 | `scripts/bin/pnpm` runs it through corepack (no global install). The Makefile puts `scripts/bin` on `PATH`. Use `$REPO/scripts/bin/pnpm` outside make. Offline installs: `pnpm install --frozen-lockfile --offline`. |"),
	ml12("CLAUDE.md", "If you need a module or npm package that is not in `go.mod` or the lockfile, stop. Report `blocked: <module>`. Do not add dependencies. Do not run `go get`, `go mod tidy`, `npm install`, or `pnpm add`."),
	ml12("CLAUDE.md", "`pnpm-lock.yaml` under `internal/templates/packs/`"),
	ml12("CLAUDE.md", "`templates/node/package.json`, and `pnpm-lock.yaml`"),
	ml12("CLAUDE.md", "`web/pnpm-lock.yaml`, `web/bun.lock`, `web/pnpm-workspace.yaml`"),
	// The M3 contract file of the generators is a shared file.
	ml12("internal/gen/contract.go", "// Commands are external generator commands (such as `pnpm dlx shadcn-svelte@<v> add"),
	// The stack pins are a shared file.
	ml12("internal/stackversions/stackversions.yaml", "# Verified on 2026-10-13 with go list, npm view,"),
	// scripts/ is shared: Python names the host name platform.node().
	ml12("scripts/perf/lib.py", `"hostname": platform.node()}`),
	// The README table holds the numbers of the old node baseline. The fix needs the new one.
	ml12("README.md", "The web numbers come from one Node process."),
	// The golden trees follow the pack edits of this unit. The main loop regenerates them.
	ml12("testdata/golden/**/+layout.svelte", "The order matches node mode."),
	ml12("testdata/golden/**/auth.test.ts", "The safeRedirect cases are those of node mode."),
	ml12("testdata/golden/**/auth.test.ts", "expectNoDecision"),
	ml12("testdata/golden/**/client.ts", "(Node's Request needs an absolute one)"),
	// The old perf baseline (ML8 writes the bun baseline).
	ml12("perf/baseline/apple-m1-max.*", "pnpm build (vite build with adapter-node and precompress)"),
	ml12("perf/baseline/apple-m1-max.*", "node --import <instrumentation> build (the start command of Dockerfile.web), NODE_ENV=production"),
	ml12("perf/baseline/apple-m1-max.*", "ps RSS of the Node process"),
	ml12("perf/baseline/apple-m1-max.*", "against one Node process; one new Node server for each sample"),
	ml12("perf/baseline/apple-m1-max.json", `"node": "v24.22.2",`),
}
