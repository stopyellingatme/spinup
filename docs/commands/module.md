---
title: module — add optional features
parent: Command guides
---

# module — add optional features

A module is an optional feature of your app, such as `auth`, `jobs`, `mail`, or `monitoring`.
`spinup module add` turns one on in an existing app.
It does the work on a new Git branch, so your current files stay as they are.

```console
$ spinup new todo --api-only --module example.com/todo --no-git --non-interactive
...
$ cd todo
$ spinup module list
NAME        STATE  REQUIRES            DESCRIPTION
...
$ spinup module add jobs --dry-run --yes --non-interactive
...
```

To add a module for real, run it without `--dry-run`:

<!-- doctest: skip -->
```console
$ spinup module add monitoring --monitoring-profile lite --yes --non-interactive
...
Next: git merge spinup/module-monitoring
```

## See what is available

`spinup module list` shows every module with its state (`on` or `off`), the modules it requires, and a description.
The state comes from the `modules` list in `spinup.toml`.
Add `--json` for a structured list.

| Module | What it gives you | Read more |
| --- | --- | --- |
| `auth` | Accounts, sessions, and sign-in pages | [Accounts and sign-in](../auth.md) |
| `audit` | A history of who changed which record | [Audit trail](../audit.md) |
| `apikeys` | Bearer API keys for each user, with plans and quotas | [API keys and plans](../build/api-keys.md) |
| `flags` | Feature flags for a feature, a role, a user, or a percentage of users | [Feature flags](../build/flags.md) |
| `webhooks` | Signed vendor webhooks: a public route, an event store, a job for each event, and an operator page | [Signed webhooks](../build/webhooks.md) |
| `connect` | Outside accounts of a team, connected with OAuth, with sealed tokens and a settings page | [Connected accounts](../build/connected-accounts.md) |
| `sms` | Texts of a tenant: a send at most one time, a consent ledger, the replies of a person, and a Twilio adapter | [Texts](../build/texts.md) |
| `llm` | One text from a language model for a tenant, with a use record, a daily token limit, and an Anthropic adapter | [Language models](../build/llm.md) |
| `jobs` | Background jobs with a worker process | [Background jobs](../build/jobs.md) |
| `mail` | Email templates and SMTP delivery | [Mail](../mail.md) |
| `teams` | Team pages: members, roles, invitations, and a tenant switcher | [Teams](../build/teams.md) |
| `secrets` | Encrypted secrets for each environment | [Secrets](../deploy/secrets.md) |
| `monitoring` | Grafana, Prometheus, and Loki next to the app | [Monitoring](../monitoring.md) |
| `backups` | Scheduled PostgreSQL backups (pg_dump, WAL-G, or pgBackRest) | [Backups with pg_dump](../backups-pgdump.md) |
| `tofu` | A Hetzner Cloud VM with OpenTofu | [Hetzner Cloud with OpenTofu](../infra.md) |
| `ci`, `deploy` | GitHub Actions and production Compose (on by default) | [Generated CI](../ci.md) |

`base`, `api`, and `web` are core parts of the app, not modules.
To add several modules, list the names: `spinup module add jobs mail`.
If a module needs another module, the command adds that one too and prints its name.
An API-only app cannot add a module that needs the web app.

## Answer the questions with flags

Each module can ask questions.
In a terminal, `module add` asks the ones you did not answer.
Without a terminal, it uses the default or tells you which flag is missing.
Pass `--non-interactive` to never prompt, and `--yes` to confirm the change.

```console
$ spinup module add mail --dry-run --yes --non-interactive
...
```

| Flag | What it sets | Example |
| --- | --- | --- |
| `--monitoring-profile lite\|full\|none` | The monitoring stack when you add `monitoring` (default `lite`) | `spinup module add monitoring --monitoring-profile full` |
| `--ci-deploy-on-push` | Deploy the default environment on each push to `main`, when you add `ci` | `spinup module add ci --ci-deploy-on-push` |
| `--auth-oidc` | Sign-in with an identity provider, when you add `auth` | `spinup module add auth --auth-oidc` |
| `--db-version <major>` | The PostgreSQL major version, when you add `ci` or `deploy` (default `18`) | `spinup module add deploy --db-version 17` |
| `--agent-guidance` | Only for `spinup new`, which writes the agent files. Every app has the base pack, so `module add` refuses this flag. | `spinup new todo --agent-guidance=false` |

An explicit flag wins over the lock answers and the defaults.
A flag works only for a module that you are adding now.
If you pass a flag for a module that is already on, the command fails with `it does not belong to a new pack`.

The web app and the Go module are core parts of every app, so they are never "added".
These flags are listed in `module add --help`, but they only work in `spinup new`:
`--api-client`, `--shadcn-registry`, and `--module`.
Every web app can add every web module: `auth`, `flags`, `live`, `apikeys`, `billing`, `audit`, `mcp`, and `teams`.
Each module renders browser pages, and the Go binary serves them.
An old locked template version without these browser pages stops the command with `Try: run spinup upgrade`.
See [The web app](../web.md#modules-with-browser-pages) for the pages of each module.

## Preview the change

`--dry-run` prints the plan and creates no branch.
The plan lists the files to create, merge, and overwrite.

```console
$ spinup module add monitoring --dry-run --yes --non-interactive
Upgrade 0.0.0-dev -> 0.0.0-dev
merge: 1
  spinup.toml (module configuration)
...
create: 17
...
```

## Review and merge the branch

`module add` needs a clean Git repository and Git 2.44 or later.
It renders the template version in `spinup.lock`, even when a newer one exists.
It works in a separate worktree at `.spinup/upgrade/<locked-version>` on the branch `spinup/module-<names>`.
Then it adds the module to `spinup.toml`, keeps your comments, and checks that the app builds.

When it ends, it prints the next step:

<!-- doctest: skip -->
```console
$ git merge spinup/module-monitoring
$ git worktree remove .spinup/upgrade/0.1.0
```

Read the branch first if you want to review the files.
The branch stays after you remove the worktree.

| Flag | What it does | Example |
| --- | --- | --- |
| `--no-verify` | Skip the build and tests in the worktree | `spinup module add jobs --no-verify` |
| `--commit-conflicts` | Commit conflict markers and resolve them later | `spinup module add jobs --commit-conflicts` |
| `--offline` | Never download template versions | `spinup module add jobs --offline` |

## If files conflict

If a file you edited changed in the module, the command exits with code 3 and lists the files.
Fix the markers in the worktree, then continue from the main checkout.
To give up, remove the worktree and branch.

<!-- doctest: skip -->
```console
$ spinup module add --continue --yes
$ spinup module add --abort --yes
```

The steps are the same as for an app upgrade.
Read [upgrade](upgrade.md) for the full flow.

## Add auth to an app

In a web app, `module add auth` writes the browser pages: `/login`, `/register`, `/account`, and the session files.
It writes no SvelteKit server auth files.
The command renders the template version in `spinup.lock`, on a review branch.
If that version has no browser auth pages, it stops before the preview:

```text
cannot add auth to this app: the locked templates lack the browser auth pages
Try: run spinup upgrade, then repeat the module addition
```

Run `spinup upgrade --yes`, then add the module again.
The change also updates the generated API wiring on the review branch, so read that branch before you merge it.
The modules `flags` and `live` require `auth`, so they add `auth` for you, and the same rules apply.
The `flags` module prints `Next:` lines that name the browser root load and the admin link, in place of the server hook.

Adding `auth` does not protect resources that you made before.
Their pages stay public, and their rows and API routes keep the guards that the generator wrote.
Add the guards yourself, and protect the data in the Go handlers.

## Remove a module

There is no `module remove` command.
Module files can hold your own code and data, so remove them by hand.
Delete the files and take the name out of `modules` in `spinup.toml`.

## Add the audit module to an existing app

`audit` needs `auth` and the web app.
Upgrade the app first, then add the module.

<!-- doctest: skip -->
```console
$ spinup upgrade --yes
$ spinup module add audit --yes --non-interactive
```

The command prints `Next:` lines with the exact code to paste into `api/cmd/api/main.go`.
That file belongs to you, so spinup does not edit it.
If the plan warns about duplicate migration versions, fix them before you run the migrations.
Then run `spinup db migrate` and `spinup g audit <resource>` for each table you want to track.
[Audit trail](../audit.md) explains the wiring, the access rules, and the limits.

## Add the flags module to an existing app

`flags` needs `auth` and the web app.
Upgrade the app first, then add the module.

<!-- doctest: skip -->
```console
$ spinup upgrade --yes
$ spinup module add flags --yes --non-interactive
```

The migration goes in `api/db/kit/`, so it does not clash with your own migrations.
The command prints `Next:` lines with the code to paste into `api/cmd/api/main.go` and the web files.
Then run `spinup db migrate up`, declare a flag in `spinup.toml`, and run `spinup g flags`.
[Feature flags](../build/flags.md) shows each edit.

## Add the apikeys module to an existing app

`apikeys` needs `auth` and the web app.
Upgrade the app first, then add the module.

<!-- doctest: skip -->
```console
$ spinup upgrade --yes
$ spinup module add apikeys --yes --non-interactive
```

The migration goes in `api/db/kit/`, so it does not clash with your own migrations.
The command prints `Next:` lines with the code to paste into `api/cmd/api/main.go` and the web files.
Then run `spinup db migrate up`, declare plans in `spinup.toml`, and run `spinup g apikeys`.
[API keys and plans](../build/api-keys.md) shows each edit.

## Add the webhooks module to an existing app

`webhooks` needs `auth` and `jobs`. The command adds them for you when they are off.
Upgrade the app first, so that the locked template version holds the pack.

<!-- doctest: skip -->
```console
$ spinup upgrade --yes
$ spinup module add webhooks --yes --non-interactive
...
Next: git merge spinup/module-webhooks
...
Next: after the merge, check api/cmd/api/main.go and api/cmd/worker/main.go, and add only what is missing. ...
```

The branch holds the kit migration, `api/internal/webhooks/webhooks.go`, and the page `/admin/webhooks`.
It also brings the wiring into `api/cmd/api/main.go` and `api/cmd/worker/main.go`, with the rule of an upgrade:

- If you did not edit the file, spinup writes it again from the template, with the wiring.
- If you edited the file, spinup does a three-way merge. A clean merge adds the wiring next to your edits.
- If the merge cannot join the two sides, the command stops with a conflict. Fix it as in [If files conflict](#if-files-conflict).

After the merge, review the two `main.go` files. Check that each line of the wiring is present one time.
The `Next:` lines of the command show each line. They come at the end of the output, after the `git merge` line.
Add only a line that is missing, for example after a conflict.
Then run `spinup db migrate up` and `spinup doctor`. The check `webhooks-wired` proves the wiring.
[Signed webhooks](../build/webhooks.md#add-webhooks-to-an-existing-app) shows each step.

## Add the connect module to an existing app

`connect` needs `auth`. The command adds it for you when it is off.
Upgrade the app first, so that the locked template version holds the pack.

<!-- doctest: skip -->
```console
$ spinup upgrade --yes
$ spinup module add connect --yes --non-interactive
...
Next: git merge spinup/module-connect
...
Next: after the merge, check api/cmd/api/main.go, and add only what is missing. ...
```

The branch holds the kit migration, `api/internal/connect/connect.go`, and the page `/settings/connections`.
It also brings the wiring into `api/cmd/api/main.go`, with the rule of an upgrade, as for the webhooks module above.
The worker gets no wiring.

After the merge, review `api/cmd/api/main.go`. Check that each line of the wiring is present one time.
Add only a line that is missing, for example after a conflict.
Set `DATA_KEYS` outside dev, then run `spinup db migrate up` and `spinup doctor`. The check `connect-wired` proves the wiring.
[Connected accounts](../build/connected-accounts.md#add-connected-accounts-to-an-existing-app) shows each step.

## Add the sms module to an existing app

`sms` needs `auth`, `jobs`, and `webhooks`. Add the webhooks module first, and merge its branch.
Upgrade the app first, so that the locked template version holds the pack.

<!-- doctest: skip -->
```console
$ spinup upgrade --yes
$ spinup module add sms --yes --non-interactive
...
Next: git merge spinup/module-sms
...
Next: after the merge, check api/cmd/api/main.go and api/cmd/worker/main.go, and add only what is missing. ...
```

The branch holds the kit migration and `api/internal/sms/sms.go`. The module has no page.
It also brings the wiring into both `main.go` files, with the rule of an upgrade, as for the webhooks module above.

After the merge, review both `main.go` files. Check that each line of the wiring is present one time.
Add only a line that is missing, for example after a conflict.
Set `TWILIO_ACCOUNT_SID`, `TWILIO_AUTH_TOKEN`, and `SMS_VENDOR_STORAGE`, then run `spinup db migrate up` and `spinup doctor`. The check `sms-wired` proves the wiring.
[Texts](../build/texts.md#add-texts-to-an-existing-app) shows each step.

## Add the llm module to an existing app

`llm` needs `auth` and `jobs`.
Upgrade the app first, so that the locked template version holds the pack.

<!-- doctest: skip -->
```console
$ spinup upgrade --yes
$ spinup module add llm --yes --non-interactive
...
Next: git merge spinup/module-llm
...
Next: after the merge, check api/cmd/api/main.go and api/cmd/worker/main.go, and add only what is missing. ...
```

The branch holds the kit migration and `api/internal/llm/llm.go`. The module has no page and no doctor check.
It also brings the wiring into both `main.go` files, with the rule of an upgrade, as for the webhooks module above.

After the merge, review both `main.go` files. Check that each line of the wiring is present one time.
Add only a line that is missing, for example after a conflict.
Set `LLM_API_KEY` and `LLM_MODEL`, then run `spinup db migrate up`.
[Language models](../build/llm.md#add-language-models-to-an-existing-app) shows each step.

## Troubleshooting

| Symptom | Cause and fix |
| --- | --- |
| `unknown module` | Check the name in `spinup module list`. |
| `module add` says the Git tree has uncommitted changes | Commit your changes first. |
| `a requested module requires web, but this app is API-only` | An API-only app has no web app. Pick a module without that need. |
| Exit code 3 | A file conflicts. Resolve it, then run `spinup module add --continue --yes`. |
| The locked template is missing offline | Run `spinup cache warm` online, or remove `--offline`. |

## See also

- [upgrade — move an app to a new version](upgrade.md)
- [cache — manage template versions](cache.md)
- [Flag reference: module add](../site/commands/module-add.md), [module list](../site/commands/module-list.md)
