---
title: Accounts and sign-in
parent: Build your app
nav_order: 3
---

# Accounts and sign-in

The `auth` module adds user accounts to your app.
Users can register, sign in, and sign out.
The Go API owns the session. The web app shows the sign-in pages and reads the session from the API in the browser.

To add the module to an app that exists, run [`spinup module add auth`](site/commands/module-add.md).
To start a new app with it, use `--modules`:

```console
$ spinup new todo --module example.com/todo --modules ci,auth --no-git --non-interactive
...
$ cd todo
$ ls web/src/routes
+error.svelte
...
+layout.svelte
...
+page.svelte
...
account
...
login
...
register
$ ls api/db/migrations
00001_init.sql
embed.go
$ ls api/db/kit
00002_create_auth.sql
00005_users_role.sql
00007_users_auth_version.sql
00012_tenants.sql
00018_invitations.sql
00025_operator_entries.sql
00027_tenant_lifecycle.sql
00031_tenants_delete_after_index.sql
embed.go
```

The module needs the web app, so you cannot use it with `--api-only`:

```console
$ spinup new apionly --api-only --module example.com/apionly --modules auth --no-git --non-interactive
Error: module "auth" needs the web frontend, and --api-only leaves it out
  Try: drop --api-only, or remove auth from --modules
[exit 1]
```

To try it, start the development stack and open `/register`:

<!-- doctest: skip -->
```console
$ spinup dev
...
```

Open `http://localhost:5173/register`, create an account, and you land on your first page.

## What users see

| Page | What it does |
| --- | --- |
| `/register` | Creates an account and signs the user in. |
| `/login` | Signs the user in. A failure shows the field errors and keeps the email. |
| `/account` | Shows the email of the signed-in user. Without a user, it goes to `/login`. |

After a sign-in, the user goes to the page they wanted, or to the first resource page.
If the app has no resource page, the user goes to `/`.
A signed-in user who opens `/login` or `/register` goes to the same place.
A signed-in user who opens `/` also goes there when it is not `/`.

Want a different sign-in method, such as Google? Read [Sign in with an identity provider](build/oidc.md).
Want users to reset a lost password? Add the [mail module](mail.md).

## Protect an API route

Wrap a handler with `RequireUser`. Read the user with `auth.UserFrom`:

```go
mux.Handle("GET /api/todos", authn.RequireUser(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFrom(r.Context())
	// Load the todos of user.ID.
})))
```

`RequireUser` answers 401 when nobody is signed in.
To allow only some roles, use `RequireRole`. See [Roles](build/roles.md).

Every route of a resource from `spinup g resource` already requires a signed-in user.
You do not add `RequireUser` to them.

## Protect a web page

Wait for the root load with `await parent()`, then call `requireUser(user, url)` in each protected `load` function.
It returns the signed-in user.
Without a user, it redirects to `/login?redirectTo=<path>`.

<!-- doctest: skip -->
```ts
import { requireUser } from '#lib/auth.js';
import type { PageLoad } from './$types';

export const load: PageLoad = async ({ parent, url }) => {
	const { user } = await parent();
	return { user: requireUser(user, url) };
};
```

A guard controls navigation only.
The Go API checks the session on every call, so protect the data in the Go handler.

The encoded path in `redirectTo` includes the query string.
The login and register pages keep `redirectTo` when the user moves between them.
To guard a page by role, read [Roles](build/roles.md).

### Guard an admin page

Each page under `/admin/` calls `requireOperator(user, url)` in its `load` function.
It checks like `requireUser`. For a user without the operator mark, it shows the 403 error `Only an operator can open this page. Try: ask an operator of this app.`
The pages `/admin/flags` and `/admin/apikeys` use it. Use it in each admin page that you add.

<!-- doctest: skip -->
```ts
import { requireOperator } from '#lib/auth.js';
import type { PageLoad } from './$types';

export const load: PageLoad = async ({ parent, url }) => {
	const { user } = await parent();
	return { user: requireOperator(user, url) };
};
```

The layout shows the admin links in the user menu only to an operator.
The Go API checks the operator mark again on each admin call.

### Read the current user

In a Go handler, call `auth.UserFrom(r.Context())`.
It returns the user with the fields `ID`, `Email`, and `Role`.

In a Svelte page, the user comes from the `load` function above.
The root load in the browser reads the user from `GET /api/session`.
The user is then `data.user`, with the fields `id`, `email`, `role`, `tenant_id`, and `operator`.
`role` is the role of the user in the active tenant. `operator` is true for an operator of the app.
The root load also gives `data.tenant`, the active tenant, and `data.tenants`, the tenants of the user with the role in each one.

### Send the user to a safe path

`safeRedirect(target, home)` returns `target` when it is a local path such as `/todos` or `/todos?page=2`.
It returns `home` for an empty, malformed, or unsafe target.
Unsafe targets include `https://evil.com`, `//evil.com`, backslashes, and control characters.
Use it whenever you redirect to a path that came from a URL.

```console
$ grep -rh 'safeRedirect(url.searchParams' web/src
...
$ cat web/src/lib/nav.gen.ts
// Code generated by spinup. DO NOT EDIT.
export type NavItem = { href: string; label: string };
export const nav: NavItem[] = [];
export const home: string = '/';
```

The value `home` comes from `web/src/lib/nav.gen.ts`.
It is the first resource page, or `/` when the app has none.

## Choose who can register

The API reads the variable `AUTH_REGISTRATION`.

| Value | Who can register | Example |
| --- | --- | --- |
| `open` | Anyone. The account gets `default_role`. This is the default. | `AUTH_REGISTRATION=open` |
| `first-user` | Only the first person, while the `users` table is empty. That account gets `admin_role`. | `AUTH_REGISTRATION=first-user` |
| `closed` | Nobody. You create accounts with the `user` command. | `AUTH_REGISTRATION=closed` |

{: .warning }
For an app with a public URL, use `first-user` or `closed`. In `first-user` mode, a stranger can take the first slot of a public, empty site. Create the first administrator before you publish the site.

For a deployed app, add the variable to the `environment` of the `api` service in `deploy/compose.yml`:

```yaml
services:
  api:
    environment:
      AUTH_REGISTRATION: first-user
```

{: .note }
`AUTH_REGISTRATION` is not a secret, so it still needs a Compose setting.
After the edit, run `spinup eject deploy/compose.yml` before deployment. You then maintain that file yourself.
Compose rejects a second `api` service in `deploy/compose.override.yml`.

For an app secret, run `spinup secrets set NAME --env <env>`.
Declare its field in the app config struct.
Then deploy.
The `api` and `worker` containers read `/run/secrets/NAME` through `config.Load`.
See [Secrets](deploy/secrets.md).

### Secure a public site

1. Set `AUTH_REGISTRATION=first-user` and deploy.
2. Open `/register` and create your own account. It gets `admin_role`.
3. From now on, registration answers 403. Add other people with `user create`.

Other facts about registration:

- A refused registration answers 403 with the text `Registration is closed. Try: ask an administrator to create your account.`
- A database lock makes the `first-user` rule safe. Two requests at the same time cannot both become the first administrator.
- OIDC follows the mode. In `first-user` mode, OIDC creates an account only while `users` is empty. A known identity can always sign in.
- A value that is not valid stops the API at startup. The error names the variable and the valid values.
- The register request never reads a role from the body.

## Create accounts and change roles

The app binary has the command `user`.
An operator uses it to create accounts and to change roles.
It is the only way to change a role.
The command never prompts. If a flag is missing, it fails and names the flag.

<!-- doctest: skip -->
```console
$ cd api
$ printf '%s' 'correct horse battery' | go run ./cmd/api user create --email ada@example.com --role manager --password-stdin
created ada@example.com	manager
```

The page [App binary commands](reference/app-commands.md#user) lists every action and the flag `--reason`.
It also shows how to run the command in the `api` container of a deployed app.
These rules apply to the command:

- The command checks `--role` against the declared roles. An unknown role fails with the list of declared roles and a `Try:` line.
- `user set-role` fails when the change removes the last account with `admin_role`. Give the role to another account first.
- `user list` prints one line for each membership of each account. It marks an empty role with `(default)`, and it marks a role that the app no longer declares with `(undeclared)`.
- `user backfill` refuses to run when `default_role` equals `admin_role`. Run `user set-role` for each account instead.

A role change applies to the next request with the same cookie.
The user does not sign in again.
For the rules about roles, read [Roles](build/roles.md).

## The API routes

| Route | Body | Success | Errors |
| --- | --- | --- | --- |
| `POST /api/auth/register` | `{"email","password"}` | 201 `{"user":{"id","email","role"}}` and the session cookie | 403 (registration is closed), 409 (email taken), 422, 429 (rate limit), 503 (busy) |
| `POST /api/auth/login` | `{"email","password"}` | 200 `{"user":{"id","email","role"}}` and a new session cookie | 401, 422, 429 (lockout or rate limit), 503 (busy) |
| `POST /api/auth/logout` | none | 204, and the cookie is cleared | |
| `GET /api/session` | none | 200 `{"user":{"id","email","role"}}` | 401 |

- Errors are problem details (`application/problem+json`).
- A 422 problem has an `errors` list with the fields `email` and `password`.
- The register and login routes accept only `application/json` bodies, up to 16 KiB.
- The auth responses have `Cache-Control: no-store`.
- A password has 12 to 512 characters. The API removes the spaces around an email and changes it to lower case.

Try the API with `curl` while the API runs on port 8080:

<!-- doctest: skip -->
```console
$ curl -c jar -H 'Content-Type: application/json' -d '{"email":"ada@example.com","password":"correct horse battery"}' http://localhost:8080/api/auth/register
{"user":{"id":1,"email":"ada@example.com","role":"staff"}}
$ curl -b jar http://localhost:8080/api/session
{"user":{"id":1,"email":"ada@example.com","role":"staff"}}
```

## How the web app talks to the API

The pages post JSON to `/api/auth/*` from the browser.
The browser and the API share one origin, so the session cookie is a first-party cookie.
The API sets and clears the cookie. The web app never reads it.
`web/src/lib/session.svelte.ts` reads `GET /api/session` and keeps the user in memory.
A sign-in, a sign-out, or a password reset in one tab makes the other tabs read the session again.
See [The web app](web.md#the-browser-session).

The API checks the `Origin` of each write request.
To call the routes with `curl`, send the header `Origin` with the public origin of the app.

Run the tests of the web helpers in `web/`:

<!-- doctest: skip -->
```console
$ bun --bun run test
```

## Files the module adds

| Path | Class | Purpose |
| --- | --- | --- |
| `api/db/kit/00002_create_auth.sql` | seed | The tables `users`, `sessions`, and `login_attempts`. |
| `api/db/kit/00005_users_role.sql` | seed | The `role` column of `users`. |
| `api/db/kit/00007_users_auth_version.sql` | seed | The `auth_version` column of `users` and the `user_id` column of `sessions`. See [Sign-in security](build/auth-security.md#sessions). |
| `api/cmd/api/main.go` | scaffold | Your API main file. The module adds the auth middleware, the routes, and the `user` command. |
| `api/internal/roles/roles.gen.go` | managed | The role set of the app. See [Roles](build/roles.md). |
| `web/src/lib/auth.ts` | managed | The page guards `requireUser`, `requireRole`, `requireOperator`, and `requireGuest`, the tenant switch `switchTenant`, and the redirect check. |
| `web/src/lib/session.svelte.ts`, `session-watch.ts`, `sign-out.ts` | managed | The browser session, the watch across tabs, and the sign-out. |
| `web/src/lib/auth.test.ts`, `session-watch.test.ts`, `sign-out.test.ts` | managed | The vitest tests of the helpers. |
| `web/src/routes/login/` | scaffold | The sign-in page. It posts JSON to the API. |
| `web/src/routes/register/` | scaffold | The registration page. It posts JSON to the API. |
| `web/src/routes/account/` | scaffold | The account page. |

The API main file wires in the module with these lines:

```console
$ grep authn api/cmd/api/main.go
	authn, err := auth.New(pool,
	tenantRoutes, err := teamRoutes(authn)
		app.WithMiddleware(authn.Middleware()),
		app.WithRoutes(authn.Routes),
		app.WithCommand("user", auth.UserCommand(authn)),
			tenantAdmin.AdminRoutes(tenantMux, authn)
		app.WithShutdown(authn.Close),
```

A `managed` file is replaced on upgrade. A `scaffold` file is yours, and upgrade merges changes into it. A `seed` file is written once.

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| Every form post answers 403 | The API and the web build have different `PUBLIC_ORIGIN` values. | Set the same `PUBLIC_ORIGIN` for both. |
| Login answers 500 after an upgrade | The `role` column does not exist yet. | Run `spinup db migrate up`. |
| The sign-in answers 429 | The lockout or the rate limit applies. | Read [Sign-in security](build/auth-security.md). |
| A new account cannot register | `AUTH_REGISTRATION` is `closed`, or `first-user` and an account exists. | Create the account with `user create`. |

## See also

- [Roles](build/roles.md) to limit routes and pages by role
- [Sign-in security](build/auth-security.md) for sessions, passwords, lockout, and rate limits
- [Sign in with an identity provider](build/oidc.md)
- [Audit trail](audit.md) to record sign-ins and role changes
- [Mail](mail.md) for password reset
- [spinup module](site/commands/module.md) to add the module
