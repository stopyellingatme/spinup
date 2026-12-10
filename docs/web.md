---
title: The web app
parent: Build your app
nav_order: 1
---

# The web app

`spinup new` creates a SvelteKit 3 app in `web/`, unless you pass `--api-only`.
The app has a sidebar, a form component, toasts, and a typed client for your Go API.
You change the app like any SvelteKit app.

The web app has one layout.
SvelteKit builds it with `adapter-static` into static files, and the Go binary serves them with the API.
You ship one binary and one container, and the browser uses one origin.
Bun runs every JavaScript tool: it installs the packages, builds, and runs the tests.
spinup needs no Node binary at run time, build time, dev time, or test time.

```console
$ spinup new todo --module example.com/todo --no-git --non-interactive
...
$ cd todo
$ spinup g page about
Created 1, updated 0 files
...
```

<!-- doctest: skip -->
```console
$ spinup dev
App      http://localhost:5173
API      http://localhost:8080
Mailpit  http://localhost:8025
```

`spinup dev` runs the Vite dev server with `bun --bun vite dev`, and the dev server proxies `/api` to the Go API.
Open `http://localhost:5173`. Edit a file in `web/src` and the browser reloads.
If a port is busy, `spinup dev` picks a free port and prints it.

## What is where

You work in four places:

| Path | What you do there |
| --- | --- |
| `web/src/routes/` | Add pages. A folder is a URL. |
| `web/src/lib/components/app/` | Change the sidebar, the top bar, and the form field. |
| `web/src/lib/api/` | Call the Go API with types. |
| `web/src/app.css` | Change the theme colors. |

Files in `web/src/lib/components/ui/` come from shadcn-svelte.
Add a component with `spinup g component <name>`. This command needs the network.

Most files are `scaffold` files.
You own them, and `spinup upgrade` merges your changes with new template versions.
A few are `managed` (spinup owns them) or `seed` (spinup writes them once).
The [project layout page](get-started/project-layout.md) explains the three classes.

Do not edit these files. `spinup upgrade` writes them again.

| File | What it holds |
| --- | --- |
| `web/vite.config.js` | The Vite and SvelteKit options: `adapter-static`, public origin, Tailwind CSS, the build version, and the `/api` dev proxy |
| `web/tsconfig.json` | The TypeScript settings |
| `web/src/lib/nav.gen.ts` | The sidebar links ([details below](#the-sidebar-and-the-home-page)) |
| `web/playwright.config.ts` | The browser test settings |

{: .note }
SvelteKit 3 has no `svelte.config.js`. The SvelteKit options are in `web/vite.config.js`.

The lockfile `web/bun.lock` and `web/src/lib/api/schema.d.ts` are seed files.
`bun install` and `spinup g client` update them, and an upgrade does not merge them.

## Add a page

Run `spinup g page` with a URL path.
The [guide](commands/generate-page.md) lists the route rules.

```console
$ spinup g page settings/profile --server --dry-run
...
create web/src/routes/settings/profile/+page.svelte (scaffold)
...
```

`--server` adds a file with a `load` function.
The generator writes `+page.ts`, which runs in the browser.
A browser cannot hold a secret, so the load function calls the Go API for data that needs one.

## Add a resource with pages

`spinup g resource` writes the API, the database migration, and four pages: list, detail, new, and edit.
It also adds a link to the sidebar.

```console
$ spinup g resource todo title:string done:bool --dry-run
...
update web/src/lib/nav.gen.ts (managed)
...
create web/src/routes/todos/+page.svelte (scaffold)
...
```

Each resource gets `+page.ts` loads and one `form.ts` file.
The forms run in the browser and call the Go API.

See [generate resource](commands/generate-resource.md) for the field types and the options.

## Call the API from a page

The browser talks to the Go API on its own origin, so the client needs no `fetch` and no base URL.
The request carries the session cookie of the signed-in user.

```ts
import { api } from '#lib/api/client';

export const load = async () => {
	const { data } = await api.GET('/api/todos');
	return { todos: data ?? [] };
};
```

After you change the API, run `spinup g openapi` and then `spinup g client` to update the types.
While `spinup dev` runs, saving a file in `api/openapi/` does both steps for you.
Commit the generated files with the OpenAPI bundle.
A new app already holds generated files, so its checks pass before you run `spinup g client`.

<!-- doctest: skip -->
```console
$ spinup g openapi
$ spinup g client
```

## The API client

You choose the API client when you create the app, with `--api-client`.
The values are `openapi-fetch` (the default) and `heyapi`.
The lock records the answer, so `spinup dev`, `spinup build`, and `spinup upgrade` use the same client.
spinup has no command to switch the client of an existing app.

```console
$ spinup new todo-heyapi --module example.com/todo --api-client heyapi --no-git --non-interactive
...
$ ls todo-heyapi/web/bun.lock
todo-heyapi/web/bun.lock
```

With `openapi-fetch`, `spinup g client` writes `web/src/lib/api/schema.d.ts`.
With `heyapi`, it writes the client in `web/src/lib/api/client/` and the same `schema.d.ts`.
The `api` export in `web/src/lib/api/client.ts` has the same shape for both clients, so resource pages work with either.
For the native heyapi functions, import the generated SDK:

<!-- doctest: skip -->
```ts
import { client } from '#lib/api/client';
import { listTodos } from '#lib/api/client/sdk.gen';

const { data } = await listTodos({ client });
```

The function names come from the `operationId` values in your OpenAPI files.
The full `spinup doctor` also finds a client that is out of date. It compares the generated files with a fresh run and changes nothing.

## The signed-in user

The root load in the browser asks the API who the user is (`GET /api/session`), and the page waits for the answer.
The result is `data.user` in every page, or `null` for a visitor.
`data.user` has the fields `id`, `email`, `role`, `tenant_id`, and `operator`.
`role` is the role in the active tenant. `operator` marks an operator of the app.
`data.tenant` is the active tenant, and `data.tenants` lists the tenants of the user with the role in each one.
Only a 401 means that nobody is signed in.
Any other failure hides the pages and shows a card with a retry button.
Without the `auth` module, the app has no root load, and `data` has no `user`.
See [Accounts and sign-in](auth.md) to add sign-in.

## Guards

A page that needs the user waits for the root load, then calls a guard from `#lib/auth`:

<!-- doctest: skip -->
```ts
import { requireUser } from '#lib/auth.js';
import type { PageLoad } from './$types';

export const load: PageLoad = async ({ parent, url }) => {
	const { user } = await parent();
	return { user: requireUser(user, url) };
};
```

The module `#lib/auth` has `requireUser`, `requireRole`, `requireOperator`, and `requireGuest`.
`requireRole` reads the role of the user in the active tenant.
Each page under `/admin/` uses `requireOperator(user, url)`. It shows a 403 error to a user that is not an operator.
The layout shows the admin links only to an operator.
The Go API is the authority.
It checks the session, the CSRF check, the input, the role, and the owner of each request.
A guard in a page load controls navigation only, so protect the data in the Go handler.
Client validation with zod improves the feedback and does not replace the Go checks.

A browser cannot hold a secret.
Put server logic, API keys of other services, and private checks in the Go API, and call them from the page.

## The browser session

The session layer is in `web/src/lib/session.svelte.ts`, `session-watch.ts`, and `sign-out.ts`.
It works as follows:

- **Several tabs.** A sign-in, a sign-out, a password reset, or a tenant switch in one tab makes the other tabs read the session again. A tab that sees another user, another tenant, or another operator mark replaces its document.
- **Sign-out.** Sign-out stops every live stream of the tab. Then it sends `POST /api/auth/logout`. After a 2xx answer, the page goes to `/login`. If the call fails, the user stays signed in and sees `Sign-out failed.` with the reason.
- **Flags.** The root reads the public flags at the start, after a session refresh, and after a successful save on `/admin/flags`. A page navigation reuses the result. See [Feature flags](build/flags.md).
- **Live data.** The helper `web/src/lib/live.svelte.ts` talks to the API. A resource made with `--live` calls `liveRefresh` with a scoped `invalidate` key, so a patch reloads only the data of that resource. See [Live data](build/live.md).

## Sign-in and the reset link

The pages `/login`, `/register`, and `/account` post JSON to `/api/auth/*`.
With `--auth-oidc`, the login page also shows the provider buttons.
With the `mail` module, the pages `/reset` and `/reset/confirm` work.
The mail link is `<origin>/reset/confirm#<token>`.
The token is in the URL fragment, so a browser does not send it to a server.
No access log, trace, proxy log, or `Referer` header holds it.
The page reads the token once and removes it from the address bar.
See [Mail](mail.md).

## Modules with browser pages

The modules `apikeys`, `billing`, `audit`, `teams`, and `mcp` have browser pages that call the Go API, as the sign-in pages do.

- **API keys.** The module adds `/settings/api-keys` and `/admin/apikeys`. The settings page keeps the one-time token of a new key in component state only, and clears it when you leave the page or the session changes. See [API keys and plans](build/api-keys.md).
- **Billing.** The module adds the public page `/pricing` and the page `/settings/billing`. After Checkout, the billing page syncs the session, keeps the URL after a 5xx or a network failure, and otherwise removes `session_id` from the URL. See [Billing with Stripe](build/billing.md).
- **Audit history.** `spinup g resource --audit` and `spinup g audit` write the page `/<resources>/[id]/history`. `spinup destroy resource` removes it. See [Audit trail](audit.md).
- **Teams.** The module adds the tenant switcher in the user menu, the page `/settings/team`, and the public page `/invite`. See [Teams](build/teams.md).
- **MCP.** The module adds no page. It requires `apikeys`, so the API keys page is its browser surface, with a "Connect an AI client" card. See [MCP server](build/mcp.md).

## What a browser app does differently

Read these facts before you plan a page.

1. **A signed-out document returns 200.** A request for a protected path gets the public shell. JavaScript reads the API, then redirects to `/login`. A deep link to a missing item, and an item of another owner, show a 404 view in the browser.
2. **Forms need JavaScript.** The browser validates the input for fast feedback. The Go API validates again.
3. **A signed-out start prints one console error.** The browser reports the 401 of `GET /api/session`. The Go API keeps that status.
4. **The server renders no page.** The browser renders every page, so the time of first paint depends on the client bundle. The doctor check `web-bundle` measures the bundle (see [Web bundle budget](web-bundle.md)).

## Forms: the field component

`field.svelte` joins a label, a control, a hint, and the error messages.
It sets `id`, `aria-describedby`, and `aria-invalid` for you.
Spread `props` on the control:

```svelte
<script lang="ts">
	import Field from '#lib/components/app/field.svelte';
	import { Input } from '#lib/components/ui/input/index.js';

	let { errors }: { errors?: string[] } = $props();
</script>

<Field label="Title" name="title" {errors} description="A short name.">
	{#snippet children({ props })}
		<Input {...props} required />
	{/snippet}
</Field>
```

The `errors` prop takes a list of messages, such as `$errors.title` from `sveltekit-superforms`.

## Toasts

The layout shows one toaster for the whole app.
Call `toast` from any component:

```ts
import { toast } from 'svelte-sonner';

toast.success('Todo saved');
```

## The sidebar and the home page

The sidebar links come from `web/src/lib/nav.gen.ts`.

```ts
export const nav: NavItem[] = [{ href: '/todos', label: 'Todos' }];
export const home: string = '/todos';
```

`spinup g resource`, `spinup destroy resource`, and `spinup g nav` rebuild this file.
`spinup g page --nav` also rebuilds it.
Do not edit the file because a rebuild replaces your changes.
`home` is the first link, or `/` when the app has no entries.
With the `auth` module, a signed-in user who opens `/` goes to `home`.
A visitor who is not signed in sees no sidebar.

To add a page with a sidebar entry, run:

```console
$ spinup new demo --module example.com/demo --no-git --non-interactive
...
$ cd demo
$ spinup g page calls --nav --nav-label "Call log" --nav-order 20
Created 1, updated 1 files
...
```

For an existing page, add one marker line to its `+page.svelte`:

```svelte
<!-- spinup:nav label="Call log" order=20 -->
```

A bare `<!-- spinup:nav -->` uses the route label and order 100.
The label has 1 to 40 characters without quotes, backslashes, angle brackets, or line breaks.
The order is an integer from 0 to 9999.
Entries sort by order, then by address.
Groups such as `(app)` do not enter the address.
Each page can have one marker, on a line of its own.

After a manual edit or a page removal, rebuild the navigation:

```console
$ spinup g nav
Created 0, updated 0 files
```

Markers cannot enter the root page, a route with parameters, or a route under `admin/`.
Two entries cannot use the same address.
The sidebar shows each entry to each signed-in user.
A role guard on a page still controls access to that page.
See [generate nav](commands/generate-nav.md) for the rebuild command.

The sidebar component, `web/src/lib/components/app/app-sidebar.svelte`, remains a scaffold file.
The owner can edit it to change the shell.

The bottom of the sidebar has an "API docs" link to [the API reference](api-docs.md).
The other shell parts are in `web/src/lib/components/app/`:

| File | What it does |
| --- | --- |
| `top-bar.svelte` | The top bar, the app name, and the menu button for small screens |
| `user-menu.svelte` | The Account and Sign out menu (only with the `auth` module) |
| `page-header.svelte` | A page heading with `title`, an optional `description`, and an `actions` snippet |
| `row-menu.svelte` | The actions menu of a list row |

`+error.svelte` shows the status of an error and a link to the home route.

## Change the look

Edit the theme tokens in `web/src/app.css`.
Change the app name in `web/src/routes/+layout.svelte`. It sets the top bar and the page title.

```css
:root {
	--primary: oklch(0.55 0.2 260);
}
```

The `.dark` block in the same file holds the dark mode colors.

## How requests reach Go

The browser talks to one origin.
Requests to `/api/*` go to the Go API, and all other requests get a static file.
So the session cookie is a first-party cookie and the CSRF checks agree.

| Where | What serves the web files and sends `/api` to Go |
| --- | --- |
| `spinup dev` | The Vite dev server serves the files and proxies `/api` to `API_URL`. |
| Production | The Go binary serves both. Caddy sends every path to the API. |

## Content Security Policy

The Go binary sends a `Content-Security-Policy` header with `index.html` and with every other HTML response (ADR 0036, ADR 0039).
The Vite dev server sends no policy.

| Directive | Value |
| --- | --- |
| `default-src`, `connect-src`, `base-uri`, `form-action` | `'self'` |
| `script-src` | `'self'` and the sha256 hash of each inline script of `index.html` |
| `style-src` | `'self' 'unsafe-inline'` |
| `img-src`, `font-src` | `'self' data:` |
| `object-src` | `'none'` |
| `frame-ancestors` | `'none'` |

`app.WithSPA` hashes each inline script body of `index.html` when it registers the route.
Each hash covers the exact bytes between the script tags.
A script with a `src` attribute adds no hash.
When `index.html` has no inline script, the directive is `script-src 'self'`.
The script directive never permits `'unsafe-inline'`.
A form can post only to the origin of the app.

These changes need an edit of the policy, or of the page:

- A page with its own inline `<script>` is not allowed. Move the script to a module.
- An image, a font, or a `fetch` to another origin needs that origin in `img-src`, `font-src`, or `connect-src`.
- Code that calls `eval` or `new Function` fails. `web/vite.config.js` sets the `jitless` option of zod in the browser, so zod does not try `new Function`.

Do not use `{@html}` with user text. The test `TestNoRawHTML` refuses `{@html` in the templates of spinup.

## Environment variables

Vite reads these variables from the process environment and from `web/.env` files.
The built app has no server environment.

| Variable | When | Default | Use |
| --- | --- | --- | --- |
| `PUBLIC_ORIGIN` | build | `http://localhost:5173` | The public URL of the app |
| `API_URL` | `spinup dev` | `http://localhost:8080` | Where the Vite proxy sends `/api` |

Any variable that starts with `PUBLIC_` goes into the client code.
Do not put a secret in it.

{: .important }
Vite reads `PUBLIC_ORIGIN` at build time. The image build does not set it, so an image holds the default.
In the browser, the API client uses the origin of the page. A change of the public URL needs no new build.

## Commands

Run these in `web/`.

<!-- doctest: skip -->
```console
$ bun install
$ bun --bun run dev
$ bun --bun run check
$ bun --bun run test
$ bun --bun run build
```

With no network, run `bun install --frozen-lockfile --offline`. The Bun cache must already hold each package of `bun.lock`.
For `bun --bun run test` and the browser tests (`bun --bun run test:e2e`), see [Test your app](build/testing.md).

## Build and run

`spinup build` installs the web packages with a frozen lockfile and builds the web app.
It copies the result into `api/internal/webdist/dist/` and builds the Go binary with those files inside.
Use `--dry-run` to see the steps:

```console
$ spinup build --dry-run
...
Copy web/build to api/internal/webdist/dist, replacing old assets
go build -tags embedweb -trimpath -ldflags '-X main.version=dev' -o bin/api ./cmd/api
```

Run the build, then start the binary.
The binary needs a database, so start PostgreSQL first and apply the migrations.

<!-- doctest: skip -->
```console
$ docker compose -f deploy/compose.dev.yml up -d postgres
$ spinup build
$ spinup db migrate
$ SPINUP_ENV=dev ./api/bin/api
```

Open `http://localhost:8080`.
With `SPINUP_ENV` unset or set to `dev`, the binary reads `.env`, as `spinup dev` does.
The `dist/` folder is in `.gitignore`, so do not commit it.
During development, use `spinup dev`.

`spinup build --image` builds the API image, and the Docker build compiles the web app inside it.
If your app uses a local kit replace, spinup passes it to the build as the build context `kit`.
`spinup deploy` uses the same image, so a deploy needs no extra step.
The generated Compose file has no `web` service, and Caddy sends every path to the API.
See [Deploy to your own server](deploy.md).

## How the binary serves files

- A `GET` or `HEAD` request for a file returns the file. An unknown path returns `index.html`, so deep links work.
- Other methods return 405 for web paths.
- The API paths, `/healthz`, metrics, and `/version` never fall back to `index.html`. An unknown path there returns 404 for every method.
- A missing file under `/_app/` returns 404.
- Files under `/_app/immutable/` send `Cache-Control: public, max-age=31536000, immutable`. Other files, including `index.html`, send `Cache-Control: no-cache` for revalidation.

`app.WithSPA` builds a file index once, when it registers the route.
When `Accept-Encoding` permits compression, the handler selects a `.br` sibling first, then a `.gz` sibling, then the plain file.
A coding with `q=0` is refused.
An encoded response sends `Content-Encoding: br` or `Content-Encoding: gzip` and the content type of the original file.
When a file has compressed siblings, every response sends `Vary: Accept-Encoding`, including a plain response.

A compressed sibling has no public URL.
A request for its name follows the rules for a missing file.
An orphan `.br` or `.gz` file has its own public URL when no plain file exists.
The handler opens the selected file for each request and uses `http.ServeContent` with its seekable reader.
If the file has no seekable reader, the handler reads it once for that request.
Range requests for plain files remain available.

Files outside `/_app/immutable/` send a strong `ETag` from the SHA-256 hash of the plain content.
The tag contains the first 32 hexadecimal characters, inside double quotes.
Compressed variants add `.br` or `.gz` inside those quotes.
For example, a tag can be `"0123456789abcdef0123456789abcdef.br"`.
A matching `If-None-Match` returns 304 without a body.
Files under `/_app/immutable/` send no `ETag`.

The managed `web/vite.config.js` sets the version name of the build to a hash of the build inputs.
The inputs are `src/`, `static/`, `package.json`, `bun.lock`, `vite.config.js`, and each `PUBLIC_` value.
So two builds of the same inputs give the same files, the same script hash, and the same `ETag` of `index.html`.
The default of SvelteKit is the build time, which changes these values with each build.

A Go build without the `embedweb` tag contains only a stub.
Use `spinup build` and not `go build` to get the web files.

## Upgrades

`spinup upgrade` merges new template versions into your scaffold files.
When an upgrade moves `@sveltejs/kit` to a new major version, it also runs the official `sv migrate` tool in `web/`.
Review the changes with `git diff` before you commit them.

An app from before the removal of Node.js needs a one-time move to this layout.
Follow the guide [Remove Node](upgrade/remove-node.md).

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| The binary serves no web pages | You built it with `go build` | Run `spinup build` |
| A new page returns 404 after deploy | The image has an old build | Run `spinup build --image`, then deploy again |
| `data.user` is `null` after sign-in | The API did not answer `/api/session` | Check that the API runs and `API_URL` is right |
| The sidebar says to run `spinup g resource` | `nav` is empty | Add a resource, or add a link by hand |
| The browser console says that a script, an image, or a request "violates the following Content Security Policy directive" | The [policy](#content-security-policy) does not allow that source | Move the script to a module, or add the origin to the directive |
| `bun: command not found` | Bun is not installed | Install Bun, then run `spinup doctor` |
| The `api` calls fail to type check after an API change | The client is old | Run `spinup g openapi`, then `spinup g client` |
| `spinup doctor` fails the check `web-server-files` | The app still has a SvelteKit server file | Follow the guide [Remove Node](upgrade/remove-node.md) |

## See also

- [Accounts and sign-in](auth.md)
- [Web bundle budget](web-bundle.md)
- [API reference page](api-docs.md)
- [Deploy to your own server](deploy.md)
- [generate page](commands/generate-page.md)
- [generate client](commands/generate-client.md)
- [build](commands/build.md)
