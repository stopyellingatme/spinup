---
title: spinup generate resource
parent: spinup generate
grand_parent: CLI reference
---

# spinup generate resource

Generate a CRUD API resource: migration, queries, OpenAPI, handlers, and tests

## Use

```text
spinup generate resource <name> <field:type>... [flags]
```

## Flags

| Flag | Default | Description |
| --- | --- | --- |
| `--api-only` | `false` | skip the parts that other packs register, such as web pages |
| `--audit` | `false` | enable audit (requires the audit module) |
| `--audit-redact` | `` | additional columns to redact from the trail |
| `--confirm-env` | `` | type the protected environment name without a terminal |
| `--diff` | `false` | show unified diffs without writing |
| `-C, --dir` | `` | run in this project directory |
| `--dry-run` | `false` | show changes without writing |
| `--env` | `` | target environment |
| `--force` | `false` | overwrite files with different content |
| `--history-role` | `` | comma-separated roles that can read history |
| `--json` | `false` | write JSON output |
| `--live` | `false` | publish live changes (requires the live module) |
| `--mcp` | `false` | generate typed MCP tools (requires the mcp module) |
| `--no-audit` | `false` | disable audit for this resource |
| `--no-color` | `false` | turn off color |
| `--no-tests` | `false` | skip the handler test file |
| `--non-interactive` | `false` | never prompt |
| `--offline` | `false` | never download template versions |
| `--pages-only` | `false` | regenerate only the resource pages and navigation |
| `--role` | `` | comma-separated roles that can use the resource (requires auth) |
| `--shared` | `false` | share rows between signed-in users (requires auth) |
| `--verbose` | `false` | write extra detail |
| `-y, --yes` | `false` | answer yes to prompts |

## Examples

```sh
# Add a ticket resource with typed fields
spinup g resource ticket title:string body:text status:enum:open|closed

# Add a resource that all signed-in users share, for staff only
spinup g resource note body:text --shared --role staff

# Add a resource without web pages
spinup g resource invoice total:decimal due:date --api-only
```
