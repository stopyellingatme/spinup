<script lang="ts">
	import { invalidate } from '$app/navigation';
	import CopyIcon from '@lucide/svelte/icons/copy';
	import LoaderCircleIcon from '@lucide/svelte/icons/loader-circle';
	import { onDestroy } from 'svelte';
	import { toast } from 'svelte-sonner';
	import {
		APIKEYS_DEP,
		createKey,
		pendingKey,
		rawCreateInput,
		revokeKey,
		type ApiKeyErrors,
		type TenantKey
	} from '#lib/apikeys.js';
	import { session } from '#lib/session.svelte.js';
	import PageHeader from '#lib/components/app/page-header.svelte';
	import * as AlertDialog from '#lib/components/ui/alert-dialog/index.js';
	import { Badge } from '#lib/components/ui/badge/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import * as Card from '#lib/components/ui/card/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import * as Table from '#lib/components/ui/table/index.js';
	import { createSchema, revokeSchema } from './schema';
	import type { PageProps } from './$types';

	let { data }: PageProps = $props();

	// The Go binary serves this page and the API on one origin. The Go API checks the Origin header
	// of an MCP call against PUBLIC_ORIGIN of the deploy.
	const mcpEndpoint = `${location.origin}/api/mcp`;
	const cursorConfig = JSON.stringify(
		{ mcpServers: { '<app>': { url: mcpEndpoint, headers: { Authorization: 'Bearer <key>' } } } },
		null,
		2
	);

	const overview = $derived(data.overview);
	const plan = $derived(overview.plan);
	const used = $derived(Math.min(overview.today, plan.per_day));
	const percent = $derived(plan.per_day > 0 ? Math.round((used / plan.per_day) * 100) : 0);

	// Dates show in UTC, so every browser shows the same text.
	function when(value: string | null): string {
		if (!value) return 'never';
		const iso = new Date(value).toISOString();
		return `${iso.slice(0, 10)} ${iso.slice(11, 16)} UTC`;
	}
	function expires(value: string | null): string {
		return value ? when(value) : 'does not expire';
	}

	// The usage table: the newest day first. A key that is revoked has no name any more.
	const names = $derived(new Map(overview.keys.map((k) => [k.id, k.name])));
	const usage = $derived(
		overview.usage
			.map((u) => ({ ...u, name: names.get(u.key_id) ?? 'revoked key' }))
			.sort((a, b) => b.day.localeCompare(a.day) || a.name.localeCompare(b.name) || a.key_id - b.key_id)
	);

	// The one-time token of the last create. It lives in this component only: never in the load
	// data, the page state, the address, a storage, a toast, or a log. The page clears it when the
	// component goes away, when the browser hides the page, when the session changes, and when a
	// new create starts.
	let created: { name: string; token: string } | null = $state(null);
	onDestroy(() => {
		created = null;
	});
	$effect(() => {
		// A sign-out or another identity advances the generation. The token belongs to the old session.
		void session.generation;
		created = null;
	});

	async function copy() {
		const token = created?.token;
		if (!token) return;
		try {
			await navigator.clipboard.writeText(token);
			toast.success('Key copied.');
		} catch {
			toast.error('The browser blocked the copy. Select the key and copy it by hand.');
		}
	}

	// The forms that wait for the API. A form clears its entry on every outcome.
	let pending: Record<string, true> = $state({});
	const creating = $derived(pending[pendingKey('create')] === true);

	// The create form. The values stay in component state, so a failed create keeps them.
	let name = $state('');
	let scope = $state('read');
	let days = $state('');
	// An empty role gives the key your role. The list holds only your role and the roles below it.
	let role = $state('');
	let createErrors: Record<string, string> = $state({});
	let createMessage: string | undefined = $state();
	const createInputs = ['name', 'scope', 'expires_in_days', 'role'];

	// failure shows the field errors of the API at their inputs. Any other problem shows above the form.
	function failure(errors: ApiKeyErrors) {
		const fields = Object.fromEntries(Object.entries(errors.fields).filter(([field]) => createInputs.includes(field)));
		createErrors = fields;
		createMessage =
			Object.keys(fields).length === 0 ? (errors.form ?? Object.values(errors.fields).join(' ')) : undefined;
	}

	async function create(event: SubmitEvent) {
		event.preventDefault();
		const id = pendingKey('create');
		if (pending[id]) return;
		created = null;
		const parsed = createSchema.safeParse(rawCreateInput(name, scope, days, role));
		if (!parsed.success) {
			const fields: Record<string, string> = {};
			for (const issue of parsed.error.issues) fields[String(issue.path[0])] ??= issue.message;
			createErrors = fields;
			createMessage = undefined;
			return;
		}
		const started = session.generation;
		pending[id] = true;
		try {
			const result = await createKey(fetch, parsed.data);
			// A sign-out or a departure started during the call: the answer belongs to the old session.
			if (started !== session.generation) return;
			if (!result.ok) {
				failure(result.errors);
				return;
			}
			createErrors = {};
			createMessage = undefined;
			name = '';
			scope = 'read';
			days = '';
			role = '';
			created = { name: result.data.key.name, token: result.data.token };
			await invalidate(APIKEYS_DEP);
		} finally {
			delete pending[id];
		}
	}

	// The key that the revoke dialog asks about. It stays set while the dialog closes.
	let target = $state<TenantKey | null>(null);
	let confirming = $state(false);
	let revokeError: string | undefined = $state();
	const revoking = $derived(target !== null && pending[pendingKey('revoke', target.id)] === true);

	function confirmRevoke(key: TenantKey) {
		target = key;
		confirming = true;
	}

	async function revoke(event: SubmitEvent) {
		event.preventDefault();
		if (!target) return;
		const parsed = revokeSchema.safeParse({ id: target.id });
		if (!parsed.success) {
			revokeError = 'The key to revoke is not valid. Try: reload the page.';
			confirming = false;
			return;
		}
		const id = pendingKey('revoke', parsed.data.id);
		if (pending[id]) return;
		const started = session.generation;
		pending[id] = true;
		try {
			const result = await revokeKey(fetch, parsed.data.id);
			if (started !== session.generation) return;
			if (!result.ok) {
				revokeError = result.errors.form ?? Object.values(result.errors.fields).join(' ');
				return;
			}
			revokeError = undefined;
			await invalidate(APIKEYS_DEP);
			toast.success('Key revoked.');
		} finally {
			delete pending[id];
			confirming = false;
		}
	}
</script>

<svelte:window onpagehide={() => (created = null)} />

<svelte:head>
	<title>API keys</title>
</svelte:head>

<PageHeader
	title="API keys"
	description="Use a key to call the API from a program. Send it in the header Authorization: Bearer your-key. A key acts in this tenant with its own role."
/>

<div class="grid gap-6">
	{#if created}
		<Card.Root>
			<Card.Header>
				<Card.Title>Key “{created.name}” is ready</Card.Title>
				<Card.Description>Copy this key now. You cannot see it again.</Card.Description>
			</Card.Header>
			<Card.Content class="flex flex-wrap items-center gap-2">
				<Input
					readonly
					value={created.token}
					aria-label="The new API key"
					data-testid="new-key-token"
					class="max-w-xl font-mono"
					onfocus={(event) => event.currentTarget.select()}
				/>
				<Button type="button" variant="outline" onclick={copy}>
					<CopyIcon aria-hidden="true" />
					Copy
				</Button>
			</Card.Content>
		</Card.Root>
	{/if}

	<Card.Root>
		<Card.Header>
			<Card.Title class="flex flex-wrap items-center gap-2">
				Plan <Badge variant="secondary" data-testid="plan-name">{plan.name}</Badge>
			</Card.Title>
			<Card.Description>
				{plan.per_minute} requests a minute and {plan.per_day} requests a day for all keys of this tenant together.
				Requests from this web app do not count.
			</Card.Description>
		</Card.Header>
		<Card.Content class="grid gap-2">
			<div class="flex items-baseline justify-between text-sm">
				<span class="font-medium">Used today (UTC)</span>
				<span data-testid="used-today">{overview.today} of {plan.per_day}</span>
			</div>
			<div
				class="bg-muted h-2 w-full overflow-hidden rounded-full"
				role="progressbar"
				aria-label="Requests used today"
				aria-valuemin="0"
				aria-valuemax={plan.per_day}
				aria-valuenow={used}
			>
				<div class="bg-primary h-full" style="width: {percent}%"></div>
			</div>
		</Card.Content>
	</Card.Root>

	<Card.Root>
		<Card.Header>
			<Card.Title>Keys</Card.Title>
			<Card.Description>
				{overview.keys.length} of {overview.max_keys} keys of this tenant. A revoked key stops working at once. A key
				keeps working when its maker leaves the tenant, until a member with the admin role revokes it.
			</Card.Description>
		</Card.Header>
		<Card.Content class="grid gap-4">
			{#if revokeError}
				<p role="alert" class="text-destructive text-sm">{revokeError}</p>
			{/if}
			{#if overview.keys.length === 0}
				<p class="text-muted-foreground text-sm">You have no keys. Create one below.</p>
			{:else}
				<div class="overflow-x-auto">
					<Table.Root>
						<Table.Header>
							<Table.Row>
								<Table.Head>Name</Table.Head>
								<Table.Head>Scope</Table.Head>
								<Table.Head>Role</Table.Head>
								<Table.Head>Made by</Table.Head>
								<Table.Head>Key</Table.Head>
								<Table.Head>Created</Table.Head>
								<Table.Head>Last used</Table.Head>
								<Table.Head>Expires</Table.Head>
								<Table.Head class="text-right"><span class="sr-only">Actions</span></Table.Head>
							</Table.Row>
						</Table.Header>
						<Table.Body>
							{#each overview.keys as key (key.id)}
								<Table.Row>
									<Table.Cell class="font-medium">{key.name}</Table.Cell>
									<Table.Cell>
										<Badge variant={key.scope === 'write' ? 'default' : 'secondary'}>{key.scope}</Badge>
									</Table.Cell>
									<Table.Cell><Badge variant="outline">{key.role}</Badge></Table.Cell>
									<Table.Cell>{key.mine ? 'you' : (key.maker_email ?? 'unknown')}</Table.Cell>
									<Table.Cell><code>{key.display}…</code></Table.Cell>
									<Table.Cell>{when(key.created_at)}</Table.Cell>
									<Table.Cell>{when(key.last_used_at)}</Table.Cell>
									<Table.Cell>{expires(key.expires_at)}</Table.Cell>
									<Table.Cell class="text-right">
										<Button type="button" variant="outline" size="sm" onclick={() => confirmRevoke(key)}>
											Revoke<span class="sr-only"> the key {key.name}</span>
										</Button>
									</Table.Cell>
								</Table.Row>
							{/each}
						</Table.Body>
					</Table.Root>
				</div>
			{/if}
		</Card.Content>
	</Card.Root>

	<Card.Root>
		<Card.Header>
			<Card.Title>Create a key</Card.Title>
			<Card.Description>
				A read key can call GET and HEAD. A write key can call all methods. A key acts in this tenant with the role
				that you select: your role or a lower one. The role of a key never changes.
			</Card.Description>
		</Card.Header>
		<Card.Content>
			<form method="POST" onsubmit={create} class="grid max-w-xl gap-4">
				{#if createMessage}
					<p role="alert" class="text-destructive text-sm">{createMessage}</p>
				{/if}
				<div class="grid gap-2">
					<label for="key-name" class="text-sm font-medium">Name</label>
					<Input
						id="key-name"
						name="name"
						required
						maxlength={64}
						bind:value={name}
						aria-invalid={createErrors.name ? true : undefined}
					/>
					{#if createErrors.name}<p class="text-destructive text-sm">{createErrors.name}</p>{/if}
				</div>
				<div class="grid gap-2">
					<label for="key-scope" class="text-sm font-medium">Scope</label>
					<select
						id="key-scope"
						name="scope"
						class="border-input dark:bg-input/30 h-8 rounded-lg border bg-transparent px-2.5 text-sm"
						bind:value={scope}
						aria-invalid={createErrors.scope ? true : undefined}
					>
						<option value="read">read</option>
						<option value="write">write</option>
					</select>
					{#if createErrors.scope}<p class="text-destructive text-sm">{createErrors.scope}</p>{/if}
				</div>
				<div class="grid gap-2">
					<label for="key-role" class="text-sm font-medium">Role</label>
					<select
						id="key-role"
						name="role"
						class="border-input dark:bg-input/30 h-8 rounded-lg border bg-transparent px-2.5 text-sm"
						bind:value={role}
						aria-invalid={createErrors.role ? true : undefined}
					>
						<option value="">My role</option>
						{#each overview.assignable_roles as option (option)}
							<option value={option}>{option}</option>
						{/each}
					</select>
					{#if createErrors.role}<p class="text-destructive text-sm">{createErrors.role}</p>{/if}
				</div>
				<div class="grid gap-2">
					<label for="key-days" class="text-sm font-medium">Expires after (days, optional)</label>
					<Input
						id="key-days"
						name="expires_in_days"
						type="number"
						min="1"
						max="365"
						step="1"
						placeholder="Never"
						value={days}
						oninput={(event) => (days = event.currentTarget.value)}
						aria-invalid={createErrors.expires_in_days ? true : undefined}
					/>
					{#if createErrors.expires_in_days}
						<p class="text-destructive text-sm">{createErrors.expires_in_days}</p>
					{/if}
				</div>
				<div>
					<Button type="submit" disabled={creating}>
						{#if creating}<LoaderCircleIcon aria-hidden="true" class="animate-spin" />{/if}
						Create key
					</Button>
				</div>
			</form>
		</Card.Content>
	</Card.Root>
	<Card.Root>
		<Card.Header>
			<Card.Title>Connect an AI client</Card.Title>
			<Card.Description>Use a key with an AI client. Do not share this key.</Card.Description>
		</Card.Header>
		<Card.Content class="grid gap-4">
			<div class="grid gap-2">
				<p class="text-sm font-medium">Endpoint</p>
				<Input readonly value={mcpEndpoint} aria-label="MCP endpoint" class="font-mono" />
			</div>
			<div class="grid gap-2">
				<p class="text-sm font-medium">Claude Code</p>
				<pre class="bg-muted overflow-x-auto rounded-md p-3 text-sm"><code>claude mcp add --transport http &lt;app&gt; {mcpEndpoint} --header "Authorization: Bearer &lt;key&gt;"</code></pre>
			</div>
			<div class="grid gap-2">
				<p class="text-sm font-medium">Cursor mcp.json</p>
				<pre class="bg-muted overflow-x-auto rounded-md p-3 text-sm"><code>{cursorConfig}</code></pre>
			</div>
		</Card.Content>
	</Card.Root>
	<Card.Root>
		<Card.Header>
			<Card.Title>Use in the last 30 days</Card.Title>
			<Card.Description>The requests of the keys in the list above for each UTC day.</Card.Description>
		</Card.Header>
		<Card.Content>
			{#if usage.length === 0}
				<p class="text-muted-foreground text-sm">No key has made a request yet.</p>
			{:else}
				<Table.Root>
					<Table.Header>
						<Table.Row>
							<Table.Head>Day</Table.Head>
							<Table.Head>Key</Table.Head>
							<Table.Head class="text-right">Requests</Table.Head>
						</Table.Row>
					</Table.Header>
					<Table.Body>
						{#each usage as row (row.day + ':' + row.key_id)}
							<Table.Row>
								<Table.Cell>{row.day}</Table.Cell>
								<Table.Cell>{row.name}</Table.Cell>
								<Table.Cell class="text-right">{row.count}</Table.Cell>
							</Table.Row>
						{/each}
					</Table.Body>
				</Table.Root>
			{/if}
		</Card.Content>
	</Card.Root>
</div>

<AlertDialog.Root bind:open={confirming}>
	<AlertDialog.Content>
		<form method="POST" onsubmit={revoke} class="grid gap-4">
			<AlertDialog.Header>
				<AlertDialog.Title>Revoke this key?</AlertDialog.Title>
				<AlertDialog.Description>
					The key “{target?.name}” stops working at once. You cannot undo this.
				</AlertDialog.Description>
			</AlertDialog.Header>
			<AlertDialog.Footer>
				<AlertDialog.Cancel type="button" disabled={revoking}>Cancel</AlertDialog.Cancel>
				<Button type="submit" variant="destructive" disabled={revoking}>
					{#if revoking}<LoaderCircleIcon aria-hidden="true" class="animate-spin" />{/if}
					Revoke
				</Button>
			</AlertDialog.Footer>
		</form>
	</AlertDialog.Content>
</AlertDialog.Root>
