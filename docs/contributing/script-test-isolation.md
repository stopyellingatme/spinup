---
title: Script test isolation
parent: Contributing
nav_order: 12
---

# Script test isolation

Each testscript gets its own `HOME`, so scripts cannot change each other's files or caches.
This page explains how the bun cache works in scripts, and what to record when a script fails under load.

```sh
make script RUN=embed_bun_nonode
```

## HOME and the Go caches

Each script has its own `HOME` under `$WORK`.
This keeps generated files and configuration separate between scripts.
The harness gives Git an identity for commits in temporary repositories.
The harness preserves the real Go caches for offline builds.

## Bun caches

The harness finds bun once, in the test process.
A script has its own `HOME`, so a lookup inside the script would not find `$HOME/.spinup-ci/bin`.
The harness takes the first bun at or above the `npm.bun` pin from `SPINUP_BUN`, `PATH`, and `$HOME/.spinup-ci/bin`.

The script command `bunwarm <lockfile>` prepares the cache:

1. It copies the packages of the lockfile from the real bun cache into `$WORK/bun-cache`.
2. It sets `BUN_INSTALL_CACHE_DIR` to that copy.
3. It blocks the network.

The real cache is `BUN_INSTALL_CACHE_DIR` of the test process, else `~/.bun/install/cache`.
The command never writes to the real cache.
If a package is missing, the command fails and names the package.
Then run `bun install` once with the network in a directory that holds the lockfile.

The install uses `--offline` to keep the run on the copy.
[Testing with bun](testing-bun.md) lists the script commands `nonode` and `nonode-check`.
They prove that a script called no Node.

## Failures under load

Capture the full stderr of bun when a script fails under load.
Record the selected `SPINUP_SCRIPT_RUN` name or glob.
Record the names and number of scripts that ran in parallel.
Include the command, operating system, bun version, and cache overrides.
Preserve the complete failure log before a repeat run replaces it.

Use this template in the issue:

```text
Script:       <SPINUP_SCRIPT_RUN name or glob>
Parallel:     <names and number of scripts that ran together>
Command:      <the exact command>
System:       <operating system, bun version>
Overrides:    <SPINUP_BUN, BUN_INSTALL_CACHE_DIR>
bun stderr:   <the full output>
```

The following commands are manual examples.
The documentation test does not execute this block.

<!-- doctest: skip -->
```console
$ SPINUP_SCRIPT_RUN=embed_bun_nonode go test -race ./internal/testutil/scripttest/...
$ make script RUN=embed_bun_nonode
```

## Backup lock tests

Keep the backup lock tests serial.
Do not add `t.Parallel()` to these tests.
Use `lockScriptTimeout` for each lock script timeout.
This bound allows extra time when the machine has a heavy load.
Do not reduce it to shorten a test run.

## See also

- [Contributing](index.md)
- [Docker-in-Docker deploy suite](dind.md)
- [Browser end-to-end suite](e2e.md)
