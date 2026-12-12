---
title: spinup generate
parent: CLI reference
---

# spinup generate

Generate application files

## Use

```text
spinup generate <kind> [args...]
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
| `--no-color` | `false` | turn off color |
| `--non-interactive` | `false` | never prompt |
| `--offline` | `false` | never download template versions |
| `--verbose` | `false` | write extra detail |
| `-y, --yes` | `false` | answer yes to prompts |

## Subcommands

- [`spinup generate alert`](generate-alert.md) — Add a custom Prometheus alert rule
- [`spinup generate apikeys`](generate-apikeys.md) — Generate the app API key configuration
- [`spinup generate audit`](generate-audit.md) — Attach audit triggers and add resource history
- [`spinup generate billing`](generate-billing.md) — Generate the app billing configuration
- [`spinup generate client`](generate-client.md) — Generate TypeScript types from OpenAPI
- [`spinup generate component`](generate-component.md) — Add shadcn-svelte components to the web app (needs the network)
- [`spinup generate dashboard`](generate-dashboard.md) — Add a custom Grafana dashboard
- [`spinup generate flags`](generate-flags.md) — Generate the app flag set
- [`spinup generate handler`](generate-handler.md) — Generate a plain HTTP handler and its test
- [`spinup generate job`](generate-job.md) — Add a background job (River) to api/internal/jobs
- [`spinup generate live`](generate-live.md) — Add a live feed to an existing resource
- [`spinup generate mailer`](generate-mailer.md) — Add a typed mailer and email templates
- [`spinup generate mcp`](generate-mcp.md) — Generate a typed MCP tool
- [`spinup generate migration`](generate-migration.md) — Generate an empty SQL migration
- [`spinup generate model`](generate-model.md) — Generate a table: migration, sqlc queries, and OpenAPI schemas
- [`spinup generate nav`](generate-nav.md) — Rebuild sidebar navigation from resource pages and markers
- [`spinup generate openapi`](generate-openapi.md) — Bundle OpenAPI files and generate Go types
- [`spinup generate page`](generate-page.md) — Generate a SvelteKit page in web/src/routes
- [`spinup generate resource`](generate-resource.md) — Generate a CRUD API resource: migration, queries, OpenAPI, handlers, and tests
- [`spinup generate roles`](generate-roles.md) — Generate the app role set
- [`spinup generate service`](generate-service.md) — Add a sidecar service
- [`spinup generate tenancy`](generate-tenancy.md) — Propose the tenant scope of each app table

## Examples

```sh
# Add a CRUD API and its migration
spinup g resource ticket title:string done:bool

# Add a web page for the resource
spinup g page tickets

# Show the plan without writing files
spinup g resource ticket title:string --dry-run
```
