---
title: spinup backup deletions pull
nav_exclude: true
---

# spinup backup deletions pull

Merge the VM delete list into the local copy

## Use

```text
spinup backup deletions pull [flags]
```

## Flags

| Flag | Default | Description |
| --- | --- | --- |
| `--confirm-env` | `` | type the protected environment name without a terminal |
| `-C, --dir` | `` | run in this project directory |
| `--dry-run` | `false` | show changes without writing |
| `--env` | `` | target environment |
| `--file` | `` | local copy (default ~/.config/spinup/deletions/<app>-<env>.jsonl) |
| `--json` | `false` | write JSON output |
| `--no-color` | `false` | turn off color |
| `--non-interactive` | `false` | never prompt |
| `--offline` | `false` | never download template versions |
| `--verbose` | `false` | write extra detail |
| `-y, --yes` | `false` | answer yes to prompts |

## Examples

```sh
spinup backup deletions pull --env production
spinup backup deletions pull --env production --file ./deletions.jsonl
```
