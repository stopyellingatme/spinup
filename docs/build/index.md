---
title: Build your app
nav_order: 3
has_children: true
has_toc: false
---

# Build your app

These guides show how to add features to the app that `spinup new` made.
Each page starts with one example that you can copy.
The examples create a new app each time, so they are not steps in the tutorial app.
In your own app, run only the lines that start with `spinup g` or `spinup module add`.

For example, the first command adds a CRUD API, a database table, and four web pages. The second command adds one page:

```console
$ spinup new todo --module example.com/todo --no-git --non-interactive
...
$ cd todo
$ spinup g resource task title:string done:bool --dry-run
...
update web/src/lib/nav.gen.ts (managed)
...
$ spinup g page about --dry-run
create web/src/routes/about/+page.svelte (scaffold)
```

To add a feature that is a module, such as mail, run `spinup module add mail`.

## Start here

| I want to ... | Read |
| --- | --- |
| Add a table with a CRUD API and pages | [generate resource](../commands/generate-resource.md) |
| Change the pages, the sidebar, or the theme | [The web app](../web.md) |
| Run the tests of the API, the web app, and the services | [Test your app](testing.md) |

## Users and access

Read these in order: accounts first, then roles, then the audit trail that records who did what.

| I want to ... | Read |
| --- | --- |
| Let users register and sign in | [Accounts and sign-in](../auth.md) |
| Limit routes to admins or other roles | [Roles](roles.md) |
| Add members to a team and invite people by email | [Teams](teams.md) |
| Change the rate limits and the proxy settings | [Sign-in security](auth-security.md) |
| Sign in with Google, Okta, or another provider | [Sign in with an identity provider](oidc.md) |
| Record who changed what | [Audit trail](../audit.md) |
| Inspect a tenant as an operator | [Operator entry](operator-entry.md) |
| Delete or export the data of a tenant | [Tenant lifecycle](tenant-lifecycle.md) |
| Remove old rows with a schedule | [Retention](retention.md) |

## More features

| I want to ... | Read |
| --- | --- |
| Send email and password reset links | [Mail](../mail.md) |
| Turn a feature on or off without a deploy | [Feature flags](flags.md) |
| Let a program call the API with a key and a quota | [API keys and plans](api-keys.md) |
| Let AI clients call typed tools over MCP | [MCP server](mcp.md) |
| Show changes on open pages with no reload | [Live data](live.md) |
| Sell subscriptions and meter API calls with Stripe | [Billing with Stripe](billing.md) |
| Run work after the response | [Background jobs](jobs.md) |
| Build a setup flow that a person can leave and resume | [A flow with steps](multi-step-flows.md) |
| Add a worker in Rust, Python, or Bun | [Sidecar services](../services.md) |
| Make PDF files | [PDF reports](../pdf-reports.md) |
| Show the API to other developers | [API reference page](../api-docs.md) |
| Build and ship the web app inside the Go binary | [The web app](../web.md) |
| Use the heyapi client | [The API client](../web.md#the-api-client) |
| Add commands or generators from outside | [Plugins](../plugins.md) and [Executable plugins](../plugins-exec.md) |
| Help AI coding agents work in the app | [Agent guidance](agents.md) |
| Call an outside HTTP service | [Outbound HTTP clients](http-clients.md) |
| Receive signed events from a vendor | [Signed webhooks](webhooks.md) |
| Limit routes that need no session | [Public routes](public-routes.md) |
| Send a text to a person with consent | [Texts](texts.md) |
| Get a short text from a language model for a tenant, with a daily token limit | [Language models](llm.md) |
| Connect an outside account of a team with OAuth | [Connected accounts](connected-accounts.md) |
| Keep a secret in a database column | [Encryption at rest](encryption.md) |
| Answer phone calls with a voice agent | [Voice agents](voice.md) |
| Run the app in dev with no vendor account | [Vendor fakes in dev](vendor-fakes.md) |

To deploy the app, read [Deploy](../deploy/index.md). To run it in production, read [Operate](../operate/index.md).
