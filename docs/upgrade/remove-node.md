---
title: Remove Node
parent: Upgrade
nav_order: 1
---

# Remove Node

spinup no longer uses Node.js or pnpm.
The web app is a static SvelteKit app (`adapter-static`), and the Go API binary serves it.
bun is the only JavaScript tool. It installs, builds, and tests the web app.
The `web` container, the answers `frontend_mode` and `package_manager`, and the flags `--frontend-mode` and `--package-manager` are gone.

Read this page if your app has a `web/` directory and its `spinup.lock` names a template version below `0.1.0-alpha.1207`.
An app without a web app (`--api-only`) only loses the two answers. It needs no manual step.

## How you know that your app must move

A new CLI stops most commands in an old app with this error:

```text
Error: cannot run spinup dev: this app uses Node mode or pnpm, which spinup no longer supports
  Try: run spinup upgrade, then follow docs/upgrade/remove-node.md
```

The commands `spinup upgrade`, `spinup doctor`, `spinup version`, `spinup self-update`, and `spinup docs` still run.
The removed flags fail with a `Try:` line:

```console
$ spinup new x --frontend-mode node
Error: cannot use --frontend-mode: spinup supports only the embed mode, where the Go binary serves the web app
  Try: remove --frontend-mode, or read docs/upgrade/remove-node.md
[exit 2]
```

## The version window

The codemods `0007_remove_node` and `0008_remove_node_report` run when an upgrade crosses the template version `0.1.0-alpha.1207` (`migrate.RemoveNodeSince`).
They run when the lock version is below `0.1.0-alpha.1207` and the target version is at or above it.
A web app with a lock below `0.1.0-alpha.302` has no answers in its lock. The codemods treat it as a Node and pnpm app.

The same upgrade also runs the kit codemods that an old app has not had:
- `0002_validation_known_fields` for a lock below `0.1.0-alpha.625`.
- `0003_kit_migrations` and `0004_kit_testkit` for a lock below `0.1.0-alpha.663`.

You do not run them by hand. The plan lists each codemod that runs.

## Before you start

1. Commit your work. The upgrade needs a clean Git tree.
2. Install bun `1.4.2` or later. `spinup doctor` fails the check `bun` for an older bun, because an older bun can write an incomplete build.
3. You do not need Node.js or pnpm. The upgrade and every later command use bun.
4. Finish or abort an old upgrade. If one is still open, the new upgrade stops with `cannot start upgrade: an upgrade is in progress, use --continue or --abort`.

<!-- doctest: skip -->
```console
$ git status --short
$ bun --version
1.4.2
$ spinup upgrade --abort --yes
```

Run `spinup upgrade --abort --yes` only when an old upgrade is open. It removes the old upgrade worktree and its branch.
If you want to keep the commits of the old upgrade, make a branch from them first.

## Step 1: upgrade and merge

Preview the upgrade, then apply it.

<!-- doctest: skip -->
```console
$ spinup self-update
$ spinup upgrade --plan
...
Migration 0007_remove_node: spinup.lock: drop the answer frontend_mode
Migration 0007_remove_node: spinup.lock: drop the answer package_manager
Migration 0007_remove_node: web/pnpm-lock.yaml: delete the seed web/pnpm-lock.yaml (bun writes web/bun.lock)
...
$ spinup upgrade --yes
...
Next: git merge spinup/upgrade-<version>
$ git merge spinup/upgrade-<version>
```

The upgrade does its work on the branch `spinup/upgrade-<version>` in the worktree `.spinup/upgrade/<version>`.
Your main checkout does not change until you merge.

These are the changes of the upgrade:
- `0007_remove_node` drops the answers `frontend_mode` and `package_manager` from `spinup.lock`.
- `0007_remove_node` deletes `web/pnpm-lock.yaml`. The new template adds `web/bun.lock`.
- The engine deletes each pack file of the old server that you did not edit. Examples are `web/src/hooks.server.ts`, `web/src/lib/server/auth.ts`, `web/src/routes/healthz/+server.ts`, `web/pnpm-workspace.yaml`, and `deploy/Dockerfile.web`.
- The engine adds the browser files: `web/src/lib/auth.ts`, `session.svelte.ts`, `session-watch.ts`, `sign-out.ts`, and a `+page.ts` for each pack page.
- `0008_remove_node_report` moves each remaining server file to `web/node-removed/`. These are the files that you edited, the files that you wrote, and the server pages that a generator wrote.
- The dependency step runs `bun install --lockfile-only` in `web/`.
- The upgrade runs `sqlc generate` in `api/` and commits `spinup upgrade: sqlc generate` when the output changed.

`0008_remove_node_report` never deletes content. Git shows each move as a rename.
If a target path exists, the codemod adds the suffix `.1`, `.2`, and so on.

### The root page

The upgrade writes a new `web/src/routes/+page.ts` with the default redirect:

```ts
export const load: PageLoad = async ({ parent }) => {
	const { user } = await parent();
	requireVerified();
	if (user && home !== '/') redirect(303, home);
};
```

If your old `+page.server.ts` had its own redirect, the upgrade does not copy it. The upgrade moves the old file to `web/node-removed/src/routes/+page.server.ts`, and Step 2 lists a `port` line for it with the pattern "load".
Compare the new `web/src/routes/+page.ts` with the moved file. Then move your redirect to the new file.

## Step 2: read the manual steps

`0008_remove_node_report` prints one `Manual step:` line for each task that it cannot do.
The lines look like this:

```text
Manual step: regenerate the pages of web/src/routes/todos: spinup g resource todos <fields> --pages-only --force
Manual step: delete web/node-removed/ when the app works. The doctor check web-server-files reports it until then.
```

| Line | What to do |
| --- | --- |
| `regenerate the pages of <route>: spinup g resource <name> <fields> --pages-only --force` or `regenerate the pages of <route>: spinup g page ... --force` | Each moved server file of the route still matches the lock. Regenerate the pages. See [Step 3](#step-3-regenerate-the-generated-pages). |
| `do not regenerate the pages of <route> with --force. A regenerate replaces your changes with the default pages.` | You changed a server file of the route, or the lock has no entry for it. The codemod also prints a `port` line for each such file. Port the file by hand. |
| `port web/node-removed/<path> to a +page.ts load or a client call (see docs/upgrade/remove-node.md, "<pattern>")` | Port the file by hand. The pattern names a section of [Step 4](#step-4-port-your-own-server-files). |
| `move your changes of web/node-removed/deploy/Dockerfile.web to deploy/Dockerfile.api (see docs/upgrade/remove-node.md, "deploy")` | See [deploy](#deploy). |
| `move the overrides of web/node-removed/pnpm-workspace.yaml to the overrides key of web/package.json. bun reads trustedDependencies in web/package.json in place of allowBuilds.` | Copy each `overrides` entry to `"overrides"` in `web/package.json`. Put each package of `allowBuilds` that must run its build script in `"trustedDependencies"`. |
| `delete web/node-removed/ when the app works. The doctor check web-server-files reports it until then.` | Delete the directory after Step 5. |
| `remove <name> from web/package.json` | Delete the entry. The names are `@sveltejs/adapter-node`, `@opentelemetry/sdk-node`, `pnpm`, and `packageManager`. |
| `remove web from <file> (the web container is gone)` | Delete `web` from `[replicas]` and the table `[resources.web]` in that environment file. |
| A line that ends with `by hand (<error>)` | The codemod could not read or move a file. Move the file to `web/node-removed/` yourself, then follow the other lines. |

### Conflicts in web/package.json

If you edited `web/package.json`, the merge can conflict. Resolve the conflict in the upgrade worktree:
- Keep your own dependencies.
- Take the new `scripts` and the new `engines` (`"bun": ">=1.4.2"`). Each new script starts with `bun --bun`.
- Delete `packageManager`, `@sveltejs/adapter-node`, and the server packages of OpenTelemetry (`@opentelemetry/sdk-node`, `@opentelemetry/exporter-trace-otlp-http`, `@opentelemetry/instrumentation-undici`, `@opentelemetry/api`, and `import-in-the-middle`).

The upgrade does not refresh `web/bun.lock` when `web/package.json` has a conflict.
After you resolve the conflict, run `bun install` in `web/` of the upgrade worktree. It writes the lockfile for your dependencies.

Then run `spinup upgrade --continue --yes` from the main checkout.

## Step 3: regenerate the generated pages

A generator wrote the server pages of a resource. Regenerate them for the browser.
Pass the name and the fields that you used when you first generated the resource. The generator accepts the singular or the plural name.

<!-- doctest: skip -->
```console
$ spinup g resource todo title:string done:bool 'due:date?' --pages-only --force
Created 5, updated 4 files
```

Always pass `--pages-only`. Without it, the generator also writes the API files and the migration again.
In the app `todo`, a run without `--pages-only` changed the applied migration `00003_create_todos.sql`.

For a page from `spinup g page`, run `spinup g page` again with `--force`.
Then compare the new pages with the old files in `web/node-removed/`.
Move your own changes to the new `+page.ts` and `+page.svelte` files.

## Step 4: port your own server files

The browser runs every load now. A browser cannot hold a secret and cannot read the session cookie.
The Go API checks each call. Use the patterns below.

| Pattern | Before (server) | After (browser) |
| --- | --- | --- |
| Load function | `+page.server.ts`: `export const load: PageServerLoad = async ({ fetch, locals, url }) => { requireUser(locals, url); ... }` | `+page.ts`: `export const load: PageLoad = async ({ fetch, parent, url, depends }) => { depends(RESOURCE_DEP); const { user } = await parent(); requireUser(user, url); ... }`. No `baseUrl`. |
| Redirect | `redirect(303, ...)` in the server load | The same call in `+page.ts`. |
| Form actions with superforms | `export const actions` with `superValidate` and `fail(400, ...)` | A client `superForm` with `SPA: true` and an `onUpdate` that calls `api.POST`. |
| Toggle and delete actions | Actions that read `request.formData()` | A form with `onsubmit` that calls `api.PUT` or `api.DELETE`, then `invalidate(RESOURCE_DEP)`. |
| Guards | `requireUser(locals, url)` from `#lib/server/auth.js` | `requireUser(user, url)`, `requireRole(user, url, ...roles)`, or `requireGuest(user, url)` from `#lib/auth.js`. |
| Cookies | `cookies` in a server action, and `forwardSessionCookie` | None. The browser holds the cookie. `loadSession` reads `GET /api/session`. `signOut` of `#lib/sign-out.js` ends the session. |
| Env use | `$app/env/private`, `process.env`, and `__PUBLIC_ORIGIN__` | `import.meta.env.VITE_*` or `$env/static/public`. The API origin is the page origin. |
| Reset flow | The route `reset/[token]`, with the token in the path | The page `reset/confirm` reads the token from the URL fragment (`/reset/confirm#<token>`). |
| Flags | `locals.flags` from the server hook | The root load reads `GET /api/flags`. Pages read `data.flags`. |
| Live | `web/src/lib/live.svelte.ts` of the old pack | The new `web/src/lib/live.svelte.ts` opens the streams of `/api/live/*` on the page origin. |
| API keys, billing, history | `+page.server.ts` files with actions | `+page.ts` files and client calls. The upgrade writes them. |
| Server-only module | `src/lib/server/*.ts` | Move the logic to the Go API. |
| Endpoint | `+server.ts`, for example `healthz` | The Go API serves the route. Delete the file. |

The code below comes from the app `todo`. It moved from template `0.1.0-alpha.435` to the bun layout.
"Before" is the old file. "After" is the output of `spinup g resource` and of the `auth` pack.

### load

Before, `web/src/routes/todos/[id]/+page.server.ts`:

```ts
export const load: PageServerLoad = async ({ fetch, params, locals, url }) => {
	requireUser(locals, url);
	const path = { id: id(params.id) };
	if (path.id === 0) error(404, notFound);
	const { data, error: problem, response } = await api.GET('/api/todos/{id}', {
		fetch,
		baseUrl: __PUBLIC_ORIGIN__,
		params: { path }
	});
	if (response.status === 404) error(404, notFound);
	if (!data) error(response.status, problemMessage(problem, response.status));
	return { item: data };
};
```

After, `web/src/routes/todos/[id]/+page.ts`:

```ts
import { requireUser } from '#lib/auth.js';
import { RESOURCE_DEP, getItem } from '../form';
import type { PageLoad } from './$types';

export const load: PageLoad = async ({ fetch, params, parent, url, depends }) => {
	depends(RESOURCE_DEP);
	const { user } = await parent();
	requireUser(user, url);
	return { item: await getItem(fetch, params.id) };
};
```

The root load reads the session, so a page gets the user from `parent()`.
Wrap `fetch` with `observedFetch` of `#lib/session-watch.js`. Then a 401 of the API starts a new session read.
A redirect works the same in `+page.ts`. The list page still calls `redirect(303, last.pathname + last.search)` for a page past the end.

A layout load moves the same way. The old `web/src/routes/+layout.server.ts` returned `locals.user`.
The new `web/src/routes/+layout.ts` sets `export const ssr = false` and returns the result of `readSession(fetch)`.

### Layout data

The old `+layout.server.ts` returned `locals.user`, the flags, and the billing summary. The new root `+layout.ts` returns the same data.
It has these keys: `user`, `flags` (module `flags`), `billing` (module `billing`), and `sessionError`.
A `+page.ts` reads them with `await parent()`. A `+page.svelte` reads them from `data`, because page data includes the layout data.

```ts
export const load: PageLoad = async ({ parent, url }) => {
	const { user, billing } = await parent();
	requireUser(user, url);
	return { plan: billing?.plan ?? null };
};
```

`billing` is `null` when nobody is signed in or when the billing read failed.

### actions

A form action runs in the browser now. superforms has an SPA mode for this.

Before, `web/src/routes/todos/new/+page.server.ts`:

```ts
export const actions: Actions = {
	default: async ({ request, fetch, locals, url }) => {
		requireUser(locals, url);
		const form = await superValidate(request, zod4(schema));
		if (!form.valid) return fail(400, { form });
		const { data, error: problem, response } = await api.POST('/api/todos', {
			fetch,
			baseUrl: __PUBLIC_ORIGIN__,
			body: toBody(form.data)
		});
		if (!data) return failure(form, problem, response.status);
		redirect(303, `/todos/${data.id}?created=1`);
	}
};
```

After, the script of `web/src/routes/todos/new/+page.svelte` (shortened):

```ts
const adapter = zod4(schema);
const form = superForm(defaults(adapter), {
	SPA: true,
	id: 'todos-new',
	validators: adapter,
	resetForm: false,
	async onUpdate({ form, cancel }) {
		if (!form.valid) return;
		const result = await api
			.POST('/api/todos', { fetch: observedFetch(fetch), body: toBody(form.data) })
			.catch((err: unknown) => {
				console.error('todos: the create failed:', err);
				return undefined;
			});
		// ...
		const { data, error: problem, response } = result;
		if (!data) {
			applyFailure(form, problem, response.status);
			return;
		}
		toast.success('Todo created.');
		await goto(`/todos/${data.id}`);
	}
});
```

The new `web/src/routes/todos/new/+page.ts` only runs the guard:

```ts
export const load: PageLoad = async ({ parent, url }) => {
	const { user } = await parent();
	requireUser(user, url);
};
```

A named action, such as `toggle` or `delete`, becomes a function of the page.
Before, `web/src/routes/todos/+page.server.ts`:

```ts
delete: async ({ request, fetch, locals, url }) => {
	requireUser(locals, url);
	const form = await request.formData();
	const path = { id: id(form.get('id')) };
	if (path.id === 0) return fail(400, { message: 'The request has no todo id.' });
	const { error: problem, response } = await api.DELETE('/api/todos/{id}', {
		fetch,
		baseUrl: __PUBLIC_ORIGIN__,
		params: { path }
	});
	// ...
}
```

After, the script of `web/src/routes/todos/+page.svelte`, with `<form method="POST" onsubmit={remove}>`:

```ts
async function remove(event: SubmitEvent) {
	event.preventDefault();
	if (!target || deleting) return;
	deleting = true;
	try {
		const { error: problem, response } = await api.DELETE('/api/todos/{id}', {
			fetch: apiFetch,
			params: { path: { id: target.id } }
		});
		// A todo that is already gone is not an error.
		if (!response.ok && response.status !== 404) {
			toast.error(problemMessage(problem, response.status));
			return;
		}
		toast.success('Todo deleted.');
		await invalidate(RESOURCE_DEP);
	} catch (err) {
		console.error('todos: the delete failed:', err);
		toast.error(unreachable);
	} finally {
		deleting = false;
		confirming = false;
	}
}
```

The sign-in pages follow the same rule. The old `login/+page.server.ts` called `postAuth(fetch, cookies, '/api/auth/login', { email, password })`.
The new page calls `postAuth(fetch, path, body)` of `#lib/auth.js` from the browser. It has no `cookies` argument. The Go API sets the cookie.
The old `logout/+page.server.ts` is gone. Call `signOut()` of `#lib/sign-out.js`.

### hooks

`web/src/hooks.server.ts` and `web/src/instrumentation.server.ts` have no place in a static app.
The old `handle` hook read the session with `GET /api/session` and set `locals.user`. The root load does this now.
The old hook set `X-Frame-Options` and `Content-Security-Policy`. The Go binary now sets the `Content-Security-Policy` of the web app, with `frame-ancestors 'none'`.
The old `handleFetch` sent server fetches to `API_URL`. The browser calls the API on the page origin, so you need no rewrite.
Move other code of your hooks to the Go API, or to the root `+layout.ts`.

### endpoint

A `+server.ts` file needs a server. Move the route to the Go API.
The old `web/src/routes/healthz/+server.ts` answered `{"status":"ok"}`. The Go API serves `/healthz`, so delete the file.

### server-only module

A file under `web/src/lib/server/` runs only on a server. A browser cannot hold a secret.
Move the logic to the Go API. Call the API from the page with the typed client.
The old `web/src/lib/server/auth.ts` is replaced by `web/src/lib/auth.ts`: `requireUser`, `requireRole`, `requireGuest`, `safeRedirect`, and `postAuth`.

### Environment variables

The browser cannot read `process.env` or private variables. Use `import.meta.env.VITE_*` or `$env/static/public` for public values.
Leave out the API origin. The page calls `/api/...` on its own origin.

### Reset links

The reset link is `/reset/confirm#<token>` now. The token is in the URL fragment, so the browser never sends it to a server.
Reset links that the app sent before the upgrade stop working. A user with an old link must request a new link.

### A page without a form

A read-only page needs no `form.ts` helper with `applyFailure`. Write one shared helper that unwraps the answer of the typed client.
If the request does not complete, the helper throws a 503 error. If the API answers with a problem, it throws an error with the status of the answer.

```ts
// web/src/routes/things/things.ts
import { error } from '@sveltejs/kit';
import type { components } from '#lib/api/schema';

type Problem = components['schemas']['Problem'];
type Result<T> = { data?: T; error?: unknown; response: Response };

export const THINGS_DEP = 'app:things';

export async function unwrap<T>(call: Promise<Result<T>>): Promise<T> {
	const result = await call.catch((err: unknown): never => {
		console.error('things: the read failed:', err);
		error(503, 'The server did not answer. Check the connection and try again.');
	});
	if (result.data !== undefined) return result.data;
	const problem = result.error as Problem | undefined;
	error(result.response.status, problem?.detail ?? problem?.title ?? `The API returned status ${result.response.status}.`);
}
```

The load calls the helper:

```ts
// web/src/routes/things/+page.ts
import { requireUser } from '#lib/auth.js';
import { api } from '#lib/api/client.js';
import { observedFetch } from '#lib/session-watch.js';
import { THINGS_DEP, unwrap } from './things';
import type { PageLoad } from './$types';

export const load: PageLoad = async ({ fetch, parent, url, depends }) => {
	depends(THINGS_DEP);
	const { user } = await parent();
	requireUser(user, url);
	return { things: await unwrap(api.GET('/api/things', { fetch: observedFetch(fetch) })) };
};
```

The `catch` handles a transport failure (the network is down or the server is gone). Without it, the page shows a raw `TypeError` and not an error page.

### Typed client or raw fetch

Use the typed client `api` of `#lib/api/client.js` for an endpoint that is in `openapi/bundle.gen.yaml`. It checks the path, the body, and the answer at build time.
The client has no `baseUrl`. It works with `fetch: observedFetch(fetch)` and with the `fetch` of a load.

Use a raw `fetch` with a result type when you need control that the client does not give.
The helpers `apikeys.ts` and `billing.ts` do this. They map each failure to one result, `{ ok: true, data }` or `{ ok: false, status, errors }`, so a page never handles an exception.
Wrap the `fetch` in these helpers with `observedFetch` too.

### A select with a bound state

A server form sent the first option of a `<select>`. In the browser, `bind:value` on `$state('')` shows no option and sends an empty value.
Keep the choice as `undefined` and derive the default from the first option:

```svelte
<script lang="ts">
	const options = [
		{ value: 'read', label: 'read' },
		{ value: 'write', label: 'write' }
	];
	let choice: string | undefined = $state();
	const scope = $derived(choice ?? options[0].value);
</script>

<select name="scope" value={scope} onchange={(event) => (choice = event.currentTarget.value)}>
	{#each options as option (option.value)}
		<option value={option.value}>{option.label}</option>
	{/each}
</select>
```

Send `scope`, not `choice`. The select shows the first option, and the request carries its value.

### A nullable state in a template closure

`svelte-check` reports an error for `copy(created.secret)` in an `onclick` when `created` is `$state<Created | null>(null)`.
TypeScript does not keep the narrowing of `{#if created}` inside a closure. Copy the value in `{@const}`:

```svelte
{#if created}
	{@const secret = created.secret}
	<button type="button" onclick={() => copy(secret)}>Copy</button>
{/if}
```

### Test a load

A `+page.ts` load is a plain function. Call it with a fake event. Mock `observedFetch` and the typed client, and give `parent` the layout data.

```ts
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { load } from './+page';

const mocks = vi.hoisted(() => ({ get: vi.fn() }));
vi.mock('#lib/session-watch.js', () => ({ observedFetch: (fetch: typeof globalThis.fetch) => fetch }));
vi.mock('#lib/api/client.js', () => ({ api: { GET: mocks.get } }));

type Event = Parameters<typeof load>[0];
const ada = { id: 1, email: 'ada@example.com', role: 'staff' };

function event(user: typeof ada | null): Event {
	return {
		fetch: vi.fn(),
		parent: async () => ({ user }),
		url: new URL('http://localhost/things'),
		depends: vi.fn()
	} as unknown as Event;
}

describe('things load', () => {
	beforeEach(() => mocks.get.mockReset());

	it('returns the things of a signed-in user', async () => {
		mocks.get.mockResolvedValue({ data: [{ id: 1 }], response: new Response() });
		await expect(load(event(ada))).resolves.toEqual({ things: [{ id: 1 }] });
	});

	it('sends a signed-out visitor to sign-in', async () => {
		await expect(load(event(null))).rejects.toMatchObject({ status: 303 });
		expect(mocks.get).not.toHaveBeenCalled();
	});
});
```

`requireUser` throws the redirect, so the test uses `rejects`. Put the test next to the load, in `web/src/routes/things/`.

## Step 5: run the checks

Run these commands after the merge.

<!-- doctest: skip -->
```console
$ cd web
$ bun install --frozen-lockfile
$ cd ..
$ spinup g client
$ cd web
$ bun --bun run check
$ bun --bun run test
$ cd ..
$ spinup build
```

`bun install --frozen-lockfile` can run on top of the old `node_modules`.
The test run, `bun --bun run check`, and the TypeScript configuration all skip `web/node-removed/`. A test file in that directory does not run.
An app from an older template can lack this rule. If `bun --bun run test` runs a file of `web/node-removed/`, the 3-way merge of `web/vite.config.js` is not finished. Take the `exclude` list of the new template.

Migrate each database once. The first run moves the rows of the module migrations to their own version table.

<!-- doctest: skip -->
```console
$ cd api
$ go run ./cmd/api migrate up
adopted  kit 00002_create_auth.sql
...
```

Run the browser tests as `.github/workflows/e2e.yml` runs them. Set `DATABASE_URL`, `PUBLIC_ORIGIN`, and `API_URL` to your values.

<!-- doctest: skip -->
```console
$ cd web
$ bun --bun run build
$ cd ../api
$ PORT=8080 go run -tags embedweb ./cmd/api &
$ cd ../web
$ bun --bun run test:e2e
```

Run the dev loop and open the pages:

<!-- doctest: skip -->
```console
$ spinup dev
```

In `spinup dev`, the Vite server sends only `/api` to the Go API.
So `/healthz` on the web port answers 404. Ask the API port for `/healthz`.
Vite listens on `localhost`. On macOS this can be IPv6 only, so use `localhost` and not `127.0.0.1`.

`spinup dev` starts while `web/node-removed/` exists. The quick check `web-server-files` gives only a warning for it.
A server file under `web/src` still stops `spinup dev` and `spinup build`.

When the app works, delete the old files and run the doctor:

<!-- doctest: skip -->
```console
$ git rm -r web/node-removed
$ spinup doctor
...
ok	web-server-files	web/ has no server files
```

The full `spinup doctor` fails the check `web-server-files` until `web/node-removed/` is gone. See [web-server-files](../reference/doctor-checks.md#web-server-files).

## Step 6: deploy

This step was not tested on a live VM. The deploy tests of the spinup repository cover it. The app `todo` had no staging VM for the test.

### What changes on the VM

- The `web` container goes away. `spinup deploy` builds one `api` image that holds the web app.
- `deploy/compose.yml` has the services `api` and `migrate`. `deploy/compose.edge.yml` has `caddy` and `postgres`. No file has a `web` service.
- Caddy sends every path to the API. `deploy/Caddyfile` is a managed file, so the upgrade brings the new routes.
- An environment file that you did not edit loses `web` in `[replicas]` and the table `[resources.web]`. For an edited file, `0008_remove_node_report` prints a manual step. The deploy ignores the old keys.
- `smoke_urls = ["/"]` keeps working. The Go binary answers `/`.

Preview the deploy first:

<!-- doctest: skip -->
```console
$ spinup deploy --env staging --dry-run
```

The dry run needs a VM that it can reach over SSH, and a clean tree or `--allow-dirty`.

### deploy

If you edited `deploy/Dockerfile.web`, the upgrade moved it to `web/node-removed/deploy/Dockerfile.web`.
Move your changes to `deploy/Dockerfile.api`. Its stage `web-build` runs bun on the image `oven/bun` and copies `web/build` into the API binary.
Then delete the moved file.

### Rollback across the move

`spinup rollback` cannot go back to a release from before the move. That release has a `web` container.
Its API binary does not serve the web app, and the new Caddyfile has no route to `web`.
The rollback stops with this error:

```text
cannot roll back to release <id>: it has a web container, and this app no longer runs one
Try: deploy the previous source with the old spinup binary, or deploy a new release with spinup deploy
```

A rollback between two releases from after the move works as before.
The major PostgreSQL upgrade (`pg-major-upgrade`), the in-place PostgreSQL upgrade, and the in-place backup restore also stop while the live release has a `web` container.
Their `Try:` line is `run spinup deploy first`.
The minor PostgreSQL upgrade (`pg-minor-upgrade`) still runs, because it restarts only the database.

## Check list

- `spinup doctor` reports no failure.
- `spinup build` succeeds.
- `bun --bun run check`, `bun --bun run test`, and `bun --bun run test:e2e` pass in `web/`.
- `spinup deploy --env staging --dry-run` shows only `api`, `postgres`, and your optional services.
- The site answers `/` and `/healthz`. `/api/session` answers 401 when nobody is signed in.

## Common errors

| Symptom | Cause | Fix |
| --- | --- | --- |
| `cannot run ...: this app uses Node mode or pnpm` | The lock still has the old answers. | Run `spinup upgrade`. |
| `cannot start upgrade: an upgrade is in progress` | An old upgrade is still open. | Run `spinup upgrade --continue`, or `spinup upgrade --abort --yes`. |
| `spinup doctor` fails `bun` | bun is older than `1.4.2`. | Install bun `1.4.2` or later. |
| `Cannot build the web app` with a list of server files | A server file is still under `web/src`. | Port it (Step 4), or move it to `web/node-removed/`. |
| `Cannot build the web app` with `wrote no web/build/index.html` | The bun is too old, or the build failed. | Run `spinup doctor`, then `spinup build` again. |
| `spinup doctor` fails `web-server-files` for `web/node-removed` | The old files are still there. | Delete `web/node-removed/` when the app works. |
| `/healthz` answers 404 in `spinup dev` | Vite sends only `/api` to the API. | Ask the API port. |
| `cannot roll back to release <id>: it has a web container` | The target release is from before the move. | Deploy a new release. |
| An old reset link does not work | The link format changed. | Request a new reset link. |

## See also

- [Upgrade](../upgrading.md) for the upgrade steps of every release.
- [The web app](../web.md) for the layout after the move.
- [Doctor checks](../reference/doctor-checks.md) for `bun` and `web-server-files`.
