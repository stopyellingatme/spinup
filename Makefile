# spinup Makefile — the check contract for lanes and the milestone gate.
# Only the main loop edits this file (see CLAUDE.md, "Shared files").

SHELL := /bin/bash
.SHELLFLAGS := -eu -o pipefail -c

# Pinned toolchain: never download a Go toolchain during a build.
export GOTOOLCHAIN := local
# $(HOME)/.spinup-ci/bin holds the pinned bun (scripts/ci/install-tools.sh bun).
export PATH := $(HOME)/.spinup-ci/bin:$(PATH)

MODULES := . ./kit ./plugin-sdk
PKGS ?= ./...

.PHONY: help build test lint vuln golden script app-gate doctest e2e dind tools-check bump-stack install perf perf-compare perf-gate perf-baseline perf-fw-tools perf-fw perf-fw-quick perf-fw-baseline loadgen-linux

help: ## List the targets
	@grep -E '^[a-z0-9-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-12s %s\n", $$1, $$2}'

build: ## Build every module
	@for m in $(MODULES); do (cd $$m && go build ./...) || exit 1; done

# scripts/ci/nonode holds spies named node, npm, npx, corepack, and pnpm (ADR 0041).
# A spy exits 127 and writes its call to SPINUP_NONODE_LOG. The target fails when the log is not empty,
# so a call whose failure the caller ignores also fails the run. The target then drops the cached
# test results, because a cached pass would not call the spy again.
test: export PATH := $(CURDIR)/scripts/ci/nonode:$(PATH)
test: ## Unit tests with the race detector (PKGS=./internal/x/... to narrow the root module)
	@log=$$(mktemp); export SPINUP_NONODE_LOG="$$log"; rc=0; \
	go test -race $(PKGS) || rc=1; \
	if [[ $$rc -eq 0 ]]; then (cd kit && go test -race ./...) || rc=1; fi; \
	if [[ $$rc -eq 0 ]]; then (cd plugin-sdk && go test -race ./...) || rc=1; fi; \
	if [[ -s "$$log" ]]; then echo "test: a test called a Node tool:"; sort -u "$$log"; echo "Try: use bun, or remove the call (ADR 0041)"; go clean -testcache; rc=1; fi; \
	rm -f "$$log"; exit $$rc

lint: ## golangci-lint on every module (offline)
	@for m in $(MODULES); do (cd $$m && golangci-lint run ./...) || exit 1; done

vuln: ## govulncheck on every module (needs network; milestone gate only)
	@for m in $(MODULES); do (cd $$m && go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...) || exit 1; done

golden: ## Golden-tree tests. PACK=<name> narrows, UPDATE=1 rewrites
	@SPINUP_GOLDEN_PACK='$(or $(PACK),$(SPINUP_GOLDEN_PACK))' SPINUP_GOLDEN_UPDATE='$(or $(UPDATE),$(SPINUP_GOLDEN_UPDATE))' go test ./... -run 'TestGolden'

script: ## testscript CLI scripts. RUN=<glob> narrows (app_gate_* is skipped here)
	@SPINUP_SCRIPT_RUN='$(or $(RUN),$(SPINUP_SCRIPT_RUN))' go test ./internal/testutil/scripttest -run 'TestScripts' -count=1 -timeout 30m

app-gate: ## Generate apps and build/test them (Docker + network; gate check)
	@SPINUP_SCRIPT_RUN='app_gate_*' SPINUP_APP_GATE=1 go test ./internal/testutil/scripttest -run 'TestScripts' -count=1 -timeout 30m

doctest: ## Run the code blocks in docs/
	@if [[ -d internal/doctest ]]; then go test ./internal/doctest/... -run 'TestDocs' -count=1; else echo "doctest: not implemented until M1.8"; fi

perf: ## Performance loop: SUITES=cli,app,micro,web QUICK=1 OUT=<file> (docs/contributing/performance.md)
	@python3 -I scripts/perf/perf.py run $(if $(SUITES),--suites $(SUITES)) $(if $(QUICK),--quick) $(if $(OUT),--out $(OUT))

perf-compare: ## Compare two perf results: BASE=<json> NEW=<json> THRESHOLD=0.10
	@python3 -I scripts/perf/perf.py compare $(BASE) $(NEW) --threshold $(or $(THRESHOLD),0.10)

perf-gate: ## Deterministic perf gate: the allocation budgets of the kit, without the race detector, and the unit tests of scripts/perf (ADR 0034 §8)
	@cd kit && go test -count=1 -run 'Budget$$' ./httpx/... ./app/... ./logx/... ./x/live/...
	@python3 -I -B -m unittest discover -s scripts/perf -p 'test_*.py'

perf-baseline: ## Write perf/baseline/<cpu-slug>.{json,md} from a full result: NEW=<json> (ADR 0034 §7)
	@python3 -I scripts/perf/perf.py baseline $(NEW)

perf-fw-tools: ## Build the setup tools image fwbench-tools:local (needs the network once, ADR 0042 §8.7)
	@python3 -I -B scripts/perf/fw/runner/fwbench.py tools-image

perf-fw: ## Framework benchmark session (ADR 0042): FRAMEWORKS=spinup,spinup_cacheoff APPS=<bench checkout> RATE_A=<json> CEILINGS=<json> OUT=<json>
	@python3 -I -B scripts/perf/fw/runner/fwbench.py run $(if $(FRAMEWORKS),--frameworks $(FRAMEWORKS)) $(if $(APPS),--apps-dir $(APPS)) $(if $(RATE_A),--rate-a $(RATE_A)) $(if $(CEILINGS),--ceilings $(CEILINGS)) $(if $(OUT),--out $(OUT)) $(if $(ALLOW),--allow-container $(ALLOW))

perf-fw-quick: ## Short framework session for tests: spinup at 1 and 2 cores, one repeat, short windows, never a baseline (ADR 0042)
	@python3 -I -B scripts/perf/fw/runner/fwbench.py run --quick --frameworks spinup --cores 1,2 --out $(or $(OUT),perf/results/frameworks/quick.json) $(if $(ALLOW),--allow-container $(ALLOW))
	@python3 -I -B scripts/perf/fw/runner/fwbench.py check $(or $(OUT),perf/results/frameworks/quick.json)

perf-fw-baseline: ## Write perf/baseline/frameworks/<cpu-slug>.{json,md} from a full session: NEW=<json> (ADR 0042 §14.18)
	@python3 -I -B scripts/perf/fw/runner/fwbench.py baseline $(NEW)

loadgen-linux: ## Build the static linux/arm64 load generator: OUT=<path>
	@bash scripts/perf/loadgen/build-linux.sh $(or $(OUT),bin/loadgen-linux-arm64)

e2e: ## Playwright smoke on a generated app with auth (needs DATABASE_URL and the Chromium browser)
	@if [[ -z "$${DATABASE_URL:-}" ]]; then echo "e2e: DATABASE_URL is empty"; echo "Try: export DATABASE_URL=postgres://... (an empty database server you own)"; exit 1; fi
	@bash testdata/e2e/web/run.sh

dind: ## Docker-in-Docker deploy suite: bootstrap, deploy, auto rollback, rollback, lock, secrets
	@bash testdata/dind/run.sh

tools-check: ## Fail when a required tool is missing or has the wrong version
	@scripts/tools-check.sh

bump-stack: ## Regenerate the template-pack lockfiles from stackversions.yaml (main loop only)
	@scripts/bump-stack.sh

GOVULNCHECK_VERSION ?= v1.9.0

# Local alpha builds for the dogfood app. Each commit gets a distinct, ordered template version,
# and its templates are kept, so `spinup upgrade` has a real base for the 3-way merge.
DEV_TEMPLATES ?= $(HOME)/.cache/spinup/dev-templates

install: ## Build bin/spinup as 0.1.0-alpha.<commit count> and keep its templates in DEV_TEMPLATES
	@version=0.1.0-alpha.$$(git rev-list --count HEAD); \
	if [[ -n "$$(git status --porcelain)" ]]; then echo "install: commit your changes first"; echo "Try: git commit, then make install"; exit 1; fi; \
	go build -ldflags "-X github.com/stopyellingatme/spinup/internal/cli.Version=$$version" -o bin/spinup ./cmd/spinup; \
	dest="$(DEV_TEMPLATES)/$$version"; rm -rf "$$dest"; mkdir -p "$$dest"; \
	cp -R internal/templates/packs "$$dest/packs"; cp internal/stackversions/stackversions.yaml "$$dest/"; \
	echo "Installed bin/spinup $$version (templates in $$dest)"; \
	echo "Upgrade an app with: SPINUP_TEMPLATES_DIR=$(DEV_TEMPLATES) bin/spinup upgrade"
