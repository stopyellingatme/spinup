---
title: spinup db dump
parent: spinup db
grand_parent: CLI reference
---

# spinup db dump

Dump the development or explicit database (default .spinup/dumps/app.dump)

## Use

```text
spinup db dump [file] [flags]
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
# Dump the development database to the default file
spinup db dump

# Dump to a named file
spinup db dump backup.sql

# Dump an explicit database with local PostgreSQL tools
spinup db dump copy.dump --database-url "$SOURCE_DATABASE_URL" --non-interactive
```
