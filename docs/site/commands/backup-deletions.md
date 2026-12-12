---
title: spinup backup deletions
parent: spinup backup
grand_parent: CLI reference
---

# spinup backup deletions

Copy the tenant delete list between this machine and the VM

## Use

```text
spinup backup deletions
```

## Flags

| Flag | Default | Description |
| --- | --- | --- |
| `--confirm-env` | `` | type the protected environment name without a terminal |
| `-C, --dir` | `` | run in this project directory |
| `--dry-run` | `false` | show changes without writing |
| `--env` | `` | target environment |
| `--json` | `false` | write JSON output |
| `--no-color` | `false` | turn off color |
| `--non-interactive` | `false` | never prompt |
| `--offline` | `false` | never download template versions |
| `--verbose` | `false` | write extra detail |
| `-y, --yes` | `false` | answer yes to prompts |

## Subcommands

- [`spinup backup deletions pull`](backup-deletions-pull.md) — Merge the VM delete list into the local copy
- [`spinup backup deletions push`](backup-deletions-push.md) — Append missing tenant IDs to the VM delete list

## Examples

```sh
spinup backup deletions pull --env production
spinup backup deletions push --env production
```
