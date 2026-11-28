---
title: Testing with bun
parent: Contributing
nav_order: 20
---

# Testing with bun

A generated web app must install, check, test, and build with no Node on `PATH`.
This page tells you how to write a test that needs bun, and how to prove that the test called no Node.
The contracts are section 12.11 of [ADR 0039](../adr/0039-embed-auth-spa.md) and section 17.7 of [ADR 0041](../adr/0041-remove-node.md).

```sh
go test -race -run 'Bun|NoNode|WarmCache' ./internal/testutil/...
```

## Find bun

The tests need a bun at or above the floor.
The floor is the `npm.bun` pin of `internal/stackversions/stackversions.yaml`.
Older versions of bun have no `bun install --offline`.

The helper `testutil.FindBun` looks for bun in this order:

1. The env `SPINUP_BUN`. It can name the bun file, or a directory that holds `bun`.
2. Each `bun` on `PATH`.
3. `$HOME/.spinup-ci/bin/bun`.

The helper skips a bun below the floor and tries the next one.
To put a bun at the floor in `$HOME/.spinup-ci/bin`, run this command:

```sh
scripts/ci/install-tools.sh bun
```

## Write a Go test that needs bun

Start the test with `testutil.RequireBun`.
If no bun is found, the test skips.
If the env `CI` is set, the test fails instead.
On Windows the test always skips.

```go
func TestSomethingWithBun(t *testing.T) {
	bun := testutil.RequireBun(t)
	cache := testutil.WarmCache(t, filepath.Join(app, "web", "bun.lock"), filepath.Join(t.TempDir(), "bun-cache"))
	n := testutil.NoNodeEnv(t, bun, append(os.Environ(), "BUN_INSTALL_CACHE_DIR="+cache))
	// Run each command with Env: n.Env and ReplaceEnv: true through internal/exec.
	n.AssertNoNodeCalls(t)
}
```

`WarmCache` copies the packages of a `bun.lock` file into a new cache directory.
It also copies the `*.npm` manifest files of these packages.
The source is `BUN_INSTALL_CACHE_DIR` of the test process, else `~/.bun/install/cache`.
The helper never writes to the source cache.
If a package is missing, the helper fails and names the package.
Then run `bun install` once with the network in a directory that holds the lockfile.

## Prove no Node

`NoNodeEnv` builds the environment of a run with no Node:

- A new `bin/` directory comes first on `PATH`. It holds links to `bun` and `bunx`.
- `bin/` also holds a spy for each blocked name: `node`, `nodejs`, `npm`, `npx`, `corepack`, `pnpm`, `pnpx`, `yarn`, and `yarnpkg`.
- A spy appends its call to `spy.log` and exits with code 127.
- A shadow directory replaces each `PATH` directory that holds a blocked name.
- The shadow links every other executable of that directory, so `go`, `gofmt`, and `git` stay.
- `HTTPS_PROXY` and `HTTP_PROXY` point at `http://127.0.0.1:9`, so bun cannot reach the network.

At the end of the test, `AssertNoNodeCalls` fails when the spy log is not empty.
Do not block the network with a bogus registry URL.
A bogus registry makes bun miss the warm cache.

## Write a script that needs bun

The testscript harness has one condition and three commands for bun:

| Name | What it does |
| --- | --- |
| `[bun]` | A condition. It is true when a bun at or above the floor exists. With `CI` set, a missing bun is an error. |
| `bunwarm <lockfile>` | Copies the cache of the lockfile to `$WORK/bun-cache`, selects it, and blocks the network. |
| `nonode` | Puts the spy and the shadow `PATH` in place for the rest of the script. |
| `nonode-check` | Fails when the spy log has content. `! nonode-check` fails when the log is empty. |

The harness finds bun once, in the test process.
A script has `HOME=$WORK`, so a lookup in the script would not find `$HOME/.spinup-ci/bin`.

Use this order in a script:

```text
[!bun] skip 'no bun at or above the floor'
bunwarm web/bun.lock
nonode
cd web
exec bun install --frozen-lockfile --offline
exec bun --bun run check
nonode-check
```

The script `internal/testutil/scripttest/testdata/nonode.txtar` is the proof of the harness.
It also shows that a call of `node` reaches the spy and makes `! nonode-check` pass.

```sh
go test -race -run TestNoNodeScript ./internal/testutil/scripttest/
```

## Tests that spawned Node

The rule: a test that needs a JavaScript tool runs it under bun with the no-node environment.
These tests spawned Node before. Section 12.9 of [ADR 0039](../adr/0039-embed-auth-spa.md) lists the fixes.

| Test | What it does now |
| --- | --- |
| `TestPageSchemaRoundTrip` in `internal/gen/resource` | Installs zod offline with a minimal `bun.lock`, then runs `bun --no-install test.ts`. It ends with `AssertNoNodeCalls`. |
| `TestEmbedWebCheckBun` in `internal/templates` | Renders an app. Then it runs `bun install --frozen-lockfile --offline`, `bun --bun run check`, and `bun --bun run test`. It ends with `AssertNoNodeCalls`. |
| The `postAuth` case of `web/src/lib/auth.test.ts` (embed pack) | Asserts the `credentials` of the fetch init. The bun `Request` ignores that init field. |

`TestEmbedWebCheckBun` runs only when you set `SPINUP_WEB_CHECK=1`.
`SPINUP_WEB_CHECK_MODULES` selects the module packs. The default is `ci,auth`.

```sh
SPINUP_WEB_CHECK=1 SPINUP_WEB_CHECK_MODULES=ci,auth go test -race -run TestEmbedWebCheckBun ./internal/templates/
```

## Scripts

A script that runs a web app uses this order: `[!bun] skip`, `bunwarm`, `nonode`, the commands, and `nonode-check`.
Section 12.11.3 of [ADR 0039](../adr/0039-embed-auth-spa.md) gives the rule.

Two scripts prove that the CLI path of a web app calls no Node:

| Script | What it does |
| --- | --- |
| `testdata/script/embed_bun_nonode.txtar` | The fast proof. It runs `spinup new`, `g resource`, `g page`, `g client`, `g component --dry-run`, `build --dry-run`, and `doctor --quick`. Then it runs `bun --bun run check` and `bun --bun run test` in `web/`. |
| `testdata/script/app_gate_bun.txtar` | The app gate. It runs a real `spinup build`, and then it checks for `api/bin/api` and `api/internal/webdist/dist/index.html`. It runs no Docker. |

The fast script is part of `make script`:

```sh
make script RUN='embed_bun_nonode'
```

The app gate script runs only when you set `SPINUP_APP_GATE=1`:

<!-- doctest: skip -->
```sh
SPINUP_APP_GATE=1 make script RUN='app_gate_bun'
```

Every other script that runs a web tool uses the same order.
The permanent guard `testutil.NoNodeGuard` also covers every Go package that runs tools.
It puts a spy for `node`, `npm`, `npx`, `corepack`, and `pnpm` first on `PATH`, and it fails the package when a spy is called.
The Makefile target `test` also puts `scripts/ci/nonode` first on `PATH`. A spy writes each call to a log, and the target fails when the log is not empty.

## See also

- [Script test isolation](script-test-isolation.md)
- [Browser end-to-end suite](e2e.md)
- [Contributing](index.md)
