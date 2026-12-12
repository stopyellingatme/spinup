---
title: spinup db restore
parent: spinup db
grand_parent: CLI reference
---

# spinup db restore

Restore a dump into the development or explicit database

## Use

```text
spinup db restore <file> [flags]
```

## Flags

| Flag | Default | Description |
| --- | --- | --- |
| `--allow-production` | `false` | allow a protected or non-local explicit database target |
| `--confirm-env` | `` | type the protected environment name without a terminal |
| `--database-url` | `` | select an explicit PostgreSQL URL with local client tools |
| `-C, --dir` | `` | run in this project directory |
| `--dry-run` | `false` | show changes without writing |
| `--env` | `` | target environment |
| `--json` | `false` | write JSON output |
| `--no-color` | `false` | turn off color |
| `--non-interactive` | `false` | never prompt |
| `--offline` | `false` | never download template versions |
| `--verbose` | `false` | write extra detail |
| `-y, --yes` | `false` | answer yes to prompts |

## Examples

```sh
# Load a dump into the development database
spinup db restore backup.sql

# Restore into an explicit database with local PostgreSQL tools
spinup db restore copy.dump --database-url "$DESTINATION_DATABASE_URL" --yes --non-interactive
```
