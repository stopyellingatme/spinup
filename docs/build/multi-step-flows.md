---
title: A flow with steps
parent: Build your app
nav_order: 29
---

# A flow with steps

A flow with steps is a task that a person finishes in order, such as the setup of a new workspace.
This page shows one way to build it, with a table, some handlers, and one web route.
The recipe adds no kit code, no generator, and no template. Each part exists already.

The example is a setup flow with three steps: `profile`, `number`, and `done`.
The step `number` buys a phone number, so it spends money. It must run one time.

## The rule

The server knows the step, and the browser only shows it.
So a person can close the tab, sign out, or use a second device, and the flow stays on the same step.

## The table

The flow has one row for each tenant.
The tenant is the primary key, a `CHECK` list holds the steps, and typed columns hold the values of the finished steps.
Create the app and the migration:

```console
$ spinup new todo --module example.com/todo --modules ci,auth,jobs,webhooks,sms --no-git --non-interactive
...
$ cd todo
$ spinup g migration tenant_setup
Created 1, updated 0 files
...
```

The [`spinup g migration`](../commands/generate-resource.md#add-an-empty-migration) command writes an empty goose file.
Open it in `api/db/migrations/` and write the table:

```sql
-- +goose Up
CREATE TABLE tenant_setup (
    tenant_id bigint PRIMARY KEY REFERENCES tenants (id) ON DELETE CASCADE,
    step text NOT NULL DEFAULT 'profile' CHECK (step IN ('profile', 'number', 'done')),
    display_name text,
    number_attempt integer NOT NULL DEFAULT 1,
    number_order_id bigint,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE tenant_setup;
```

`number_attempt` is the counter of the purchase key.
`number_order_id` is the order that the step `number` made.
Every statement of this page names the tenant: `WHERE tenant_id = $1`, or `tenant_id` in the column list of an insert.

The table has no `id` column, so it has no unique key on `(tenant_id, id)`.
Run `spinup g tenancy`. The command gives the table the scope `manual`.
Keep that scope and write the reason `one row for each tenant`. [`spinup doctor`](../commands/doctor.md) then shows a warning for this table and no failure.

## The API

The flow needs one read route and one write route for each step.
A write route does three things in order:

1. It validates the input.
2. It does the work of the step.
3. It moves the step with `UPDATE ... WHERE tenant_id = $1 AND step = $2`, in the transaction of the work.

If the update changes no row, the route answers 409, and the page loads the state again.

Put the routes in `api/internal/handlers/setup.go`.
The first part holds the types, the registration, and the read route:

```go
package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"example.com/todo/api/internal/roles"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/httpx"
	kitsms "github.com/stopyellingatme/spinup/kit/x/sms"
)

// Setup holds the routes of the setup flow.
type Setup struct {
	DB    *pgxpool.Pool
	Texts *kitsms.Service
}

// SetupState is the answer of each route. The browser only shows it.
type SetupState struct {
	Step        string `json:"step"`
	DisplayName string `json:"display_name"`
	Attempt     int    `json:"number_attempt"`
	Number      string `json:"number"`
	OrderStatus string `json:"order_status"` // empty, or the status of the order
	CanWrite    bool   `json:"can_write"`    // true for the admin role of the tenant
}

// Register adds the routes. Only the admin role of the tenant can write a step.
func (s *Setup) Register(mux *http.ServeMux, authn *auth.Auth) {
	mux.Handle("GET /api/setup", authn.RequireUser(http.HandlerFunc(s.get)))
	admin := authn.RequireRole(roles.Set.Admin)
	mux.Handle("POST /api/setup/profile", admin(http.HandlerFunc(s.saveProfile)))
	mux.Handle("POST /api/setup/number", admin(http.HandlerFunc(s.buyNumber)))
	mux.Handle("POST /api/setup/number/retry", admin(http.HandlerFunc(s.retryNumber)))
}

func (s *Setup) get(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFrom(r.Context())
	if err := s.advance(r.Context(), user.TenantID); err != nil {
		httpx.WriteProblem(w, r, httpx.ProblemFrom(err))
		return
	}
	s.answer(w, r, user.TenantID)
}
```

The write route of the step `profile` follows:

```go
func (s *Setup) saveProfile(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFrom(r.Context())
	var in struct {
		DisplayName string `json:"display_name"`
	}
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteProblem(w, r, httpx.ProblemFrom(err))
		return
	}
	if in.DisplayName == "" || len(in.DisplayName) > 100 {
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusUnprocessableEntity, Detail: "The display name needs 1 to 100 characters."})
		return
	}
	// The work of the step and the move of the step are one transaction.
	tx, err := s.DB.Begin(r.Context())
	if err != nil {
		httpx.WriteProblem(w, r, httpx.ProblemFrom(err))
		return
	}
	defer tx.Rollback(r.Context())
	tag, err := tx.Exec(r.Context(),
		`UPDATE tenant_setup SET display_name = $3, step = 'number', updated_at = now()
		 WHERE tenant_id = $1 AND step = $2`, user.TenantID, "profile", in.DisplayName)
	if err == nil && tag.RowsAffected() == 0 {
		s.conflict(w, r)
		return
	}
	if err == nil {
		err = tx.Commit(r.Context())
	}
	if err != nil {
		httpx.WriteProblem(w, r, httpx.ProblemFrom(err))
		return
	}
	s.answer(w, r, user.TenantID)
}

// conflict answers 409. The page loads the state again.
func (s *Setup) conflict(w http.ResponseWriter, r *http.Request) {
	httpx.WriteProblem(w, r, httpx.Problem{
		Status: http.StatusConflict,
		Detail: "This step is not the current step of the setup. Try: reload the page.",
	})
}
```

The first read of a new tenant makes its row, in `advance`. The insert has `ON CONFLICT DO NOTHING`, so a second read is safe.

Add the service to the routes. Add two fields to `Deps` in `api/internal/routes/routes.go`, and set them where `api/cmd/api/main.go` builds `routes.Deps`:

```go
type Deps struct {
	DB    *pgxpool.Pool
	Auth  *auth.Auth    // the auth value of main.go
	Texts *kitsms.Service // the service smsSvc of main.go
}
```

Then register the routes in `Register`:

```go
(&handlers.Setup{DB: d.DB, Texts: d.Texts}).Register(mux, d.Auth)
```

## Why the compare matters

The condition `step = $2` in the update is the whole protection.
Without it, a request would write its values in any state of the row.
With it, the database lets only one request move the row from `profile` to `number`.

- Two tabs send the same step. The first one wins. The second one gets 409.
- A person double clicks the button. The second request gets 409.
- A person uses the browser "back" button and sends step 1 again. The row is on step 2, so the request gets 409.

No request can skip a step, and no request can do a step twice.
The check runs in the database, so it also holds for two API processes.

## A step with a side effect

The step `number` buys a number at the vendor, and the vendor charges for it.
Use `BuyNumber` of the [texts module](texts.md#buy-a-number-for-a-tenant) with this key:

```text
setup:<tenant ID>:number:<counter>
```

The counter is the column `number_attempt` of the row.
Only the button "Choose another number" raises it.
So a request that runs again sends the same key, and the kit sends no second purchase.
A key that made an order is used up. See [Where the key comes from](texts.md#where-the-key-comes-from).

The write route reads the counter, calls `BuyNumber`, and stores the order ID in the row.
When the order is `bought`, `advance` moves the step to `done`:

```go
func (s *Setup) buyNumber(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, _ := auth.UserFrom(ctx)
	var in struct {
		Number string `json:"number"`
	}
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteProblem(w, r, httpx.ProblemFrom(err))
		return
	}
	var step string
	var attempt int
	err := s.DB.QueryRow(ctx, `SELECT step, number_attempt FROM tenant_setup WHERE tenant_id = $1`, user.TenantID).Scan(&step, &attempt)
	if err != nil {
		httpx.WriteProblem(w, r, httpx.ProblemFrom(err))
		return
	}
	if step != "number" {
		s.conflict(w, r)
		return
	}
	// The key is made of rows that exist before the call. A second request sends the same key.
	key := fmt.Sprintf("setup:%d:number:%d", user.TenantID, attempt)
	order, err := s.Texts.BuyNumber(ctx, user.TenantID, in.Number, key)
	if err != nil {
		httpx.WriteProblem(w, r, httpx.ProblemFrom(err))
		return
	}
	// Store the order for each status. The compare on the attempt keeps a late request out.
	tag, err := s.DB.Exec(ctx,
		`UPDATE tenant_setup SET number_order_id = $3, updated_at = now()
		 WHERE tenant_id = $1 AND step = 'number' AND number_attempt = $2`, user.TenantID, attempt, order.ID)
	if err == nil && tag.RowsAffected() == 0 {
		s.conflict(w, r)
		return
	}
	if err == nil {
		err = s.advance(ctx, user.TenantID)
	}
	if err != nil {
		httpx.WriteProblem(w, r, httpx.ProblemFrom(err))
		return
	}
	s.answer(w, r, user.TenantID)
}

// retryNumber raises the counter. Only a failed order allows it. An unknown order never does.
func (s *Setup) retryNumber(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, _ := auth.UserFrom(ctx)
	state, order, err := s.read(ctx, user.TenantID)
	if err != nil {
		httpx.WriteProblem(w, r, httpx.ProblemFrom(err))
		return
	}
	if state.Step != "number" || order == nil || order.Status != kitsms.OrderFailed {
		s.conflict(w, r)
		return
	}
	tag, err := s.DB.Exec(ctx,
		`UPDATE tenant_setup SET number_attempt = number_attempt + 1, number_order_id = NULL, updated_at = now()
		 WHERE tenant_id = $1 AND step = 'number' AND number_attempt = $2`, user.TenantID, state.Attempt)
	if err == nil && tag.RowsAffected() == 0 {
		s.conflict(w, r)
		return
	}
	if err != nil {
		httpx.WriteProblem(w, r, httpx.ProblemFrom(err))
		return
	}
	s.answer(w, r, user.TenantID)
}
```

In dev, the fake of the vendor buys a fiction number, so you can try each state with no cost. See [Dev with the fiction numbers](texts.md#dev-with-the-fiction-numbers).

The page shows each status of the order in a different way:

| Status | What the page shows | What the server allows |
| --- | --- | --- |
| `bought` | The step `done`, with the number. | Nothing more. |
| `failed` | "The number was not bought" and the button "Choose another number". | The route `number/retry` raises the counter. |
| `unknown` | "We are checking your number order". The page reads the order again. | No second purchase. |

`started` has the same text as `unknown`, because the vendor request can still run.

For `unknown`, the page has no button that buys another number.
The order can stay `unknown` until an operator closes it with `sms numbers fail`, so a second purchase can pay for a second number while the first one exists.
The route `number/retry` refuses each order that is not `failed`, so a changed page cannot buy again.
A worker of the kit settles the order every 15 minutes. When the vendor has the number, the order becomes `bought` and the next read moves the step.

The last part of the file reads the row, and it reads the order again for the page:

```go
// advance reads the order again. When the order is bought, it moves the step one time.
func (s *Setup) advance(ctx context.Context, tenantID int64) error {
	// The first read makes the row of a new tenant.
	_, err := s.DB.Exec(ctx, `INSERT INTO tenant_setup (tenant_id) VALUES ($1) ON CONFLICT (tenant_id) DO NOTHING`, tenantID)
	if err != nil {
		return err
	}
	state, order, err := s.read(ctx, tenantID)
	if err != nil || state.Step != "number" || order == nil || order.Status != kitsms.OrderBought {
		return err
	}
	_, err = s.DB.Exec(ctx,
		`UPDATE tenant_setup SET step = 'done', updated_at = now()
		 WHERE tenant_id = $1 AND step = 'number' AND number_order_id = $2`, tenantID, order.ID)
	return err
}

// read returns the row and its order. The order is nil when the row has none.
func (s *Setup) read(ctx context.Context, tenantID int64) (SetupState, *kitsms.NumberOrder, error) {
	var state SetupState
	var orderID *int64
	err := s.DB.QueryRow(ctx,
		`SELECT step, coalesce(display_name, ''), number_attempt, number_order_id FROM tenant_setup WHERE tenant_id = $1`,
		tenantID).Scan(&state.Step, &state.DisplayName, &state.Attempt, &orderID)
	if errors.Is(err, pgx.ErrNoRows) {
		return state, nil, errors.New("setup: the tenant has no setup row")
	}
	if err != nil || orderID == nil {
		return state, nil, err
	}
	orders, err := s.Texts.NumberOrders(ctx, s.DB, tenantID)
	if err != nil {
		return state, nil, err
	}
	for _, o := range orders {
		if o.ID == *orderID {
			state.Number, state.OrderStatus = o.Number, string(o.Status)
			return state, &o, nil
		}
	}
	return state, nil, nil
}

func (s *Setup) answer(w http.ResponseWriter, r *http.Request, tenantID int64) {
	state, _, err := s.read(r.Context(), tenantID)
	if err != nil {
		httpx.WriteProblem(w, r, httpx.ProblemFrom(err))
		return
	}
	user, _ := auth.UserFrom(r.Context())
	state.CanWrite = user.HasRole(roles.Set.Admin)
	_ = httpx.WriteJSON(w, http.StatusOK, state)
}
```

{: .warning }
A release of a bought number cannot be undone. The vendor can give the number to another customer.
If your flow lets a person give a number back, ask the person before the call of `ReleaseNumber`.

## The web page

The web app uses the embed layout.
The flow has one route with a universal `load` in `+page.ts`, and one component for each step.
The load reads the state from the API, so it runs in the browser.

Add the route with [`spinup g page`](../commands/generate-page.md):

```console
$ spinup g page 'setup/[step]' --server
Created 2, updated 0 files
...
```

The step in the address is only a label.
Replace the generated files, and add the helper `web/src/lib/setup.ts`:

```ts
// The browser helpers of the setup flow. The Go API holds the step. These helpers only read it.
import { error } from '@sveltejs/kit';
import { observedFetch } from '#lib/session-watch.js';

/** The dependency key of the setup state. Invalidate it after a write. */
export const SETUP_DEP = 'app:setup';

export interface SetupState {
	step: 'profile' | 'number' | 'done';
	display_name: string;
	number_attempt: number;
	number: string;
	order_status: '' | 'started' | 'bought' | 'failed' | 'unknown' | 'releasing' | 'released';
	can_write: boolean;
}

/** readSetup reads the step and the saved values. A failed read shows a page error. */
export async function readSetup(fetch: typeof globalThis.fetch): Promise<SetupState> {
	const res = await observedFetch(fetch)('/api/setup').catch(() => undefined);
	if (!res) error(503, 'The server did not answer. Try: check the connection and reload the page.');
	if (!res.ok) error(res.status, 'The setup cannot be read. Try: reload the page.');
	return (await res.json()) as SetupState;
}

/** post sends one write. It returns undefined when the request did not complete. */
export function post(path: string, body?: unknown): Promise<Response | undefined> {
	return observedFetch(fetch)(path, {
		method: 'POST',
		headers: { 'content-type': 'application/json' },
		body: JSON.stringify(body ?? {})
	}).catch(() => undefined);
}
```

The load of `web/src/routes/setup/[step]/+page.ts` reads the state and corrects the address:

```ts
import { redirect } from '@sveltejs/kit';
import { requireUser } from '#lib/auth.js';
import { readSetup, SETUP_DEP } from '#lib/setup.js';
import type { PageLoad } from './$types';

// One route and one universal load. The step in the address is only a label. The server decides.
export const load: PageLoad = async ({ fetch, parent, params, url, depends }) => {
	depends(SETUP_DEP);
	const { user } = await parent();
	requireUser(user, url);
	const setup = await readSetup(fetch);
	if (params.step !== setup.step) redirect(303, `/setup/${setup.step}`);
	return { setup, title: 'Setup' };
};
```

The page `+page.svelte` chooses the component of the step:

```svelte
<script lang="ts">
	import PageHeader from '#lib/components/app/page-header.svelte';
	import Done from './steps/done.svelte';
	import NumberStep from './steps/number.svelte';
	import Profile from './steps/profile.svelte';
	import type { PageProps } from './$types';

	let { data }: PageProps = $props();
</script>

<svelte:head>
	<title>{data.title}</title>
</svelte:head>

<PageHeader title={data.title} />
{#if !data.setup.can_write && data.setup.step !== 'done'}
	<p data-testid="setup-wait">Setup is not complete. Ask an admin of this workspace to finish it.</p>
{:else if data.setup.step === 'profile'}
	<Profile setup={data.setup} />
{:else if data.setup.step === 'number'}
	<NumberStep setup={data.setup} />
{:else}
	<Done setup={data.setup} />
{/if}
```

The form of the step `profile` uses the superforms pattern of the [resource pages](../commands/generate-resource.md).
It runs in the browser with `SPA: true`, and it checks the values with a zod schema.
The Go API checks them again.

```svelte
<script lang="ts">
	import { invalidate } from '$app/navigation';
	import { untrack } from 'svelte';
	import { defaults, setMessage, superForm } from 'sveltekit-superforms';
	import { zod4 } from 'sveltekit-superforms/adapters';
	import { z } from 'zod';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import { Label } from '#lib/components/ui/label/index.js';
	import { post, SETUP_DEP, type SetupState } from '#lib/setup.js';

	let { setup }: { setup: SetupState } = $props();

	const adapter = zod4(
		z.object({ display_name: z.string().trim().min(1, 'Enter a name.').max(100, 'Use at most 100 characters.') })
	);
	// The form starts with the value that the server saved. A value that was not submitted is not saved.
	const form = superForm(defaults({ display_name: untrack(() => setup.display_name) }, adapter), {
		SPA: true,
		id: 'setup-profile',
		validators: adapter,
		resetForm: false,
		async onUpdate({ form }) {
			if (!form.valid) return;
			const res = await post('/api/setup/profile', form.data);
			if (res && !res.ok && res.status !== 409) {
				setMessage(form, 'The name was not saved. Try: check the name and send it again.', { status: 500 });
				return;
			}
			if (!res) {
				setMessage(form, 'The server did not answer. Try: send it again.', { status: 503 });
				return;
			}
			// After a 409 the load reads the state again and shows the step of the server.
			await invalidate(SETUP_DEP);
		}
	});
	const { form: values, message, enhance, submitting } = form;
</script>

<form method="POST" class="grid max-w-sm gap-4" use:enhance>
	{#if $message}<p role="alert" class="text-destructive text-sm">{$message}</p>{/if}
	<div class="grid gap-2">
		<Label for="display_name">Workspace name</Label>
		<Input id="display_name" name="display_name" required maxlength={100} bind:value={$values.display_name} />
	</div>
	<Button type="submit" disabled={$submitting}>Save</Button>
</form>
```

The components of the steps `number` and `done` are in `web/src/routes/setup/[step]/steps/`.
The component `number.svelte` holds the states of the order:

```svelte
<script lang="ts">
	import { invalidate } from '$app/navigation';
	import { post, SETUP_DEP, type SetupState } from '#lib/setup.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import { Label } from '#lib/components/ui/label/index.js';

	let { setup }: { setup: SetupState } = $props();
	let number = $state('');
	let problem = $state('');
	const checking = $derived(setup.order_status === 'started' || setup.order_status === 'unknown');

	// While the order is open, read it again. The read never buys a number.
	$effect(() => {
		if (!checking) return;
		const timer = setInterval(() => invalidate(SETUP_DEP), 5000);
		return () => clearInterval(timer);
	});

	async function send(path: string, body?: unknown) {
		const res = await post(path, body);
		problem = res ? (res.ok || res.status === 409 ? '' : 'The request failed. Try: send it again.') : 'The server did not answer. Try: send it again.';
		await invalidate(SETUP_DEP);
	}
</script>

<p>Workspace: <strong data-testid="setup-name">{setup.display_name}</strong></p>
{#if problem}<p role="alert" class="text-destructive text-sm">{problem}</p>{/if}

{#if checking}
	<!-- No button here: a second purchase for an order that is not settled is not possible. -->
	<p data-testid="setup-checking">We are checking your number order. This page updates by itself.</p>
{:else if setup.order_status === 'failed'}
	<p>The number was not bought. No money was spent.</p>
	<Button onclick={() => send('/api/setup/number/retry')}>Choose another number</Button>
{:else}
	<form class="grid max-w-sm gap-4" onsubmit={(e) => { e.preventDefault(); send('/api/setup/number', { number }); }}>
		<div class="grid gap-2">
			<Label for="number">Number to buy</Label>
			<Input id="number" bind:value={number} placeholder="+12015550123" required />
		</div>
		<Button type="submit">Buy this number</Button>
	</form>
{/if}
```

```svelte
<script lang="ts">
	import { home } from '#lib/nav.gen.js';
	import type { SetupState } from '#lib/setup.js';

	let { setup }: { setup: SetupState } = $props();
</script>

<p data-testid="setup-done">Setup is complete for {setup.display_name}. Your number is {setup.number}.</p>
<a href={home} class="underline">Open the app</a>
```

Replace the sample number `+12015550123` with the result of a search that your page offers.
The Go service has `SearchNumbers` for this.

## The guard

The pages of the signed-in area must not open before the setup is done.
Move them into a route group, for example `web/src/routes/(app)/`.
The group changes no address.
Leave `login`, `register`, and `setup` outside the group.

The layout `load` of the group uses the guards of `web/src/lib/auth.ts`.
It waits for the root load, requires a user, reads the step, and sends a tenant whose flow is not `done` to the flow route:

```ts
import { redirect } from '@sveltejs/kit';
import { requireUser } from '#lib/auth.js';
import { readSetup, SETUP_DEP } from '#lib/setup.js';
import type { LayoutLoad } from './$types';

// Each page of the signed-in area waits for the root load, then asks the Go API for the step.
// A tenant whose setup is not done goes to the setup route. The Go API checks each call again.
export const load: LayoutLoad = async ({ fetch, parent, url, depends }) => {
	depends(SETUP_DEP);
	const { user } = await parent();
	requireUser(user, url);
	const setup = await readSetup(fetch);
	if (setup.step !== 'done') redirect(303, `/setup/${setup.step}`);
	return { setup };
};
```

A direct address of a later step, such as `/setup/done`, shows the step of the server.
The load of the setup route sends the browser to the address of that step.
The browser guard controls navigation only. The Go API checks each call.

## Resume after a sign-out

The page keeps the state of the flow in no browser store.
It uses no `localStorage`, no `sessionStorage`, and no Svelte store.
After a new sign-in, the `load` reads the row. The person is on the same step with the saved values.

A person loses the values that they did not submit.
A name that the person typed in step 1 and did not save is gone after a sign-out.
A number that the person typed in step 2 and did not submit is gone too.
The saved name, the step, the order, and the counter stay, because they are in the database.

## Roles

Only the admin role of the tenant can write a step.
The routes use `RequireRole` with the admin role of the app, and the answer has `can_write`.
A member sees the text "Setup is not complete" and no form.
The `done` step has no write, so every member can see it.
See [Roles](roles.md) for the role names.

## Test the flow in a browser

This test needs a browser and a running app.
It signs up, submits step 1, signs out, signs in, and expects step 2 with the saved value of step 1.
Then it opens the address of step 3 and expects step 2.
Put it in `web/e2e/setup.spec.ts`:

```ts
import { expect, test } from '@playwright/test';

test('a person leaves the setup and comes back to the same step', async ({ page }) => {
	const email = `setup-${Date.now()}@example.com`;
	const password = 'correct horse battery staple';
	const banner = page.getByRole('banner');
	const main = page.getByRole('main');

	// Sign up. The new tenant has not finished the setup, so the guard shows step 1.
	await page.goto('/register');
	await main.getByLabel('Email', { exact: true }).fill(email);
	await main.getByLabel('Password', { exact: true }).fill(password);
	await main.getByRole('button', { name: 'Create account', exact: true }).click();
	await expect(page).toHaveURL(/\/setup\/profile$/);

	// Submit step 1.
	await main.getByLabel('Workspace name').fill('Example Workspace');
	await main.getByRole('button', { name: 'Save', exact: true }).click();
	await expect(page).toHaveURL(/\/setup\/number$/);

	// Sign out and sign in again.
	await banner.getByRole('button', { name: email }).click();
	await page.getByRole('menuitem', { name: 'Sign out', exact: true }).click();
	await expect(page).toHaveURL(/\/login$/);
	await main.getByLabel('Email', { exact: true }).fill(email);
	await main.getByLabel('Password', { exact: true }).fill(password);
	await main.getByRole('button', { name: 'Sign in', exact: true }).click();

	// The person is on step 2, with the value that step 1 saved.
	await expect(page).toHaveURL(/\/setup\/number$/);
	await expect(page.getByTestId('setup-name')).toHaveText('Example Workspace');

	// The address of step 3 shows step 2: the server knows the step.
	await page.goto('/setup/done');
	await expect(page).toHaveURL(/\/setup\/number$/);
	await expect(page.getByTestId('setup-name')).toHaveText('Example Workspace');
});
```

Start the app with `spinup dev`, then run the test from the directory `web`:

<!-- doctest: skip -->
```console
$ bun --bun run test:e2e
...
```

## Test the 409 answer in Go

This test needs PostgreSQL. It sends step 1 two times and expects 409 the second time.
It also checks that the other tenant is not changed.
Put it in `api/internal/handlers/setup_test.go`:

```go
package handlers

import (
	"net/http"
	"strings"
	"testing"

	kitmigrations "example.com/todo/api/db/kit"
	"example.com/todo/api/db/migrations"
	"example.com/todo/api/internal/roles"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

func TestSetupProfileStepRunsOnce(t *testing.T) {
	t.Parallel()
	pool := testkit.DBWithMigrations(t, migrations.FS, testkit.WithKitMigrations(kitmigrations.FS))
	fixture := authtest.TwoTenants(t, pool, roles.Set)
	for _, tenantID := range []int64{fixture.TenantA, fixture.TenantB} {
		if _, err := pool.Exec(t.Context(), `INSERT INTO tenant_setup (tenant_id) VALUES ($1)`, tenantID); err != nil {
			t.Fatal(err)
		}
	}
	setup := &Setup{DB: pool}
	save := authtest.AsUser(http.HandlerFunc(setup.saveProfile), fixture.AdminA)

	first := testkit.Do(t, save, http.MethodPost, "/api/setup/profile", strings.NewReader(`{"display_name": "First"}`))
	if first.Code != http.StatusOK {
		t.Fatalf("first save: status %d, want 200\n%s", first.Code, first.Body)
	}
	// The same step again, as from a second tab or a double click: the step moved, so it is a conflict.
	second := testkit.Do(t, save, http.MethodPost, "/api/setup/profile", strings.NewReader(`{"display_name": "Second"}`))
	if second.Code != http.StatusConflict {
		t.Fatalf("second save: status %d, want 409\n%s", second.Code, second.Body)
	}

	var step, name string
	err := pool.QueryRow(t.Context(),
		`SELECT step, display_name FROM tenant_setup WHERE tenant_id = $1`, fixture.TenantA).Scan(&step, &name)
	if err != nil {
		t.Fatal(err)
	}
	if step != "number" || name != "First" {
		t.Fatalf("tenant A: step %q and name %q, want number and First", step, name)
	}
	// The other tenant is not touched.
	err = pool.QueryRow(t.Context(), `SELECT step FROM tenant_setup WHERE tenant_id = $1`, fixture.TenantB).Scan(&step)
	if err != nil || step != "profile" {
		t.Fatalf("tenant B: step %q and error %v, want profile", step, err)
	}
}
```

Run it with `DATABASE_URL` set:

<!-- doctest: skip -->
```console
$ cd api && go test ./internal/handlers/ -run TestSetupProfileStepRunsOnce
ok  	example.com/todo/api/internal/handlers
```

## What the recipe does not cover

- A flow for a person with no account. The recipe keys the row on the tenant, so the person must sign in first.
- A flow with branches. The recipe has one line of steps. A branch needs a graph of steps and more rules for the compare.
- A step that waits for a webhook. The vendor tells the app later, so the step needs a handler for the event. Read [Signed webhooks](webhooks.md).

## See also

- [Texts](texts.md) for `BuyNumber`, the states of an order, and the release of a number.
- [Signed webhooks](webhooks.md) for a step that waits for an event.
- [Teams](teams.md) for the tenant, the members, and the tenant switch.
- [Roles](roles.md) for the role of a member.
- [Background jobs](jobs.md) for work that runs after the response.
- [ADR 0054](https://github.com/stopyellingatme/spinup/blob/main/docs/adr/0054-phone-numbers-and-flow-recipe.md) for the decisions behind this recipe.
