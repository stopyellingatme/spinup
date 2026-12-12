---
title: spinup generate page
parent: spinup generate
grand_parent: CLI reference
---

# spinup generate page

Generate a SvelteKit page in web/src/routes

## Use

```text
spinup generate page <route> [flags]
```

## Flags

| Flag | Default | Description |
| --- | --- | --- |
| `--confirm-env` | `` | type the protected environment name without a terminal |
| `--diff` | `false` | show unified diffs without writing |
| `-C, --dir` | `` | run in this project directory |
| `--dry-run` | `false` | show changes without writing |
| `--env` | `` | target environment |
| `--force` | `false` | overwrite files with different content |
| `--json` | `false` | write JSON output |
| `--nav` | `false` | add a sidebar entry and rebuild navigation |
| `--nav-label` | `` | sidebar label, requires --nav |
| `--nav-order` | `100` | sidebar sort value from 0 to 9999, requires --nav |
| `--no-color` | `false` | turn off color |
| `--non-interactive` | `false` | never prompt |
| `--offline` | `false` | never download template versions |
| `--role` | `` | comma-separated roles that can use the page |
| `--server` | `false` | also write +page.ts with a browser load function |
| `--verbose` | `false` | write extra detail |
| `-y, --yes` | `false` | answer yes to prompts |

## Examples

```sh
# Add a page at /about
spinup g page about

# Add a page with a browser load function, for admins only
spinup g page admin/reports --server --role admin
```
