<script lang="ts">
	import { invalidate } from '$app/navigation';
	import LoaderCircleIcon from '@lucide/svelte/icons/loader-circle';
	import { toast } from 'svelte-sonner';
	import {
		ADMIN_APIKEYS_DEP,
		adminRevokeKey,
		pendingKey,
		setPlan,
		type ApiKey,
		type ApiKeyErrors
	} from '#lib/apikeys.js';
	import { session } from '#lib/session.svelte.js';
	import PageHeader from '#lib/components/app/page-header.svelte';
	import * as AlertDialog from '#lib/components/ui/alert-dialog/index.js';
	import { Badge } from '#lib/components/ui/badge/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import * as Card from '#lib/components/ui/card/index.js';
	import * as Table from '#lib/components/ui/table/index.js';
	import { planSchema, revokeSchema } from './schema';
	import type { PageProps } from './$types';

	let { data }: PageProps = $props();

	const admin = $derived(data.admin);
	const limits = $derived(new Map(admin.plans.map((p) => [p.name, p])));

	// Dates show in UTC, so every browser shows the same text.
	function when(value: string | null): string {
		if (!value) return 'never';
		const iso = new Date(value).toISOString();
		return `${iso.slice(0, 10)} ${iso.slice(11, 16)} UTC`;
	}

	// The forms that wait for the API. A form clears its entry on every outcome.
	let pending: Record<string, true> = $state({});

	// The plan form. A plan belongs to a tenant (ADR 0043 section 9.6). The values stay in component
	// state, so a save keeps them. The select gives the tenant id as text.
	let tenant = $state('');
	let chosen: string | undefined = $state();
	const plan = $derived(chosen ?? admin.default_plan);
	let planErrors: Record<string, string> = $state({});
	let planMessage: string | undefined = $state();
	const planInputs = ['tenant_id', 'plan'];
	const saving = $derived(pending[pendingKey('plan', tenant)] === true);

	// failure shows the field errors of the API at their inputs. Any other problem shows above the form.
	function failure(errors: ApiKeyErrors) {
		const fields = Object.fromEntries(Object.entries(errors.fields).filter(([field]) => planInputs.includes(field)));
		planErrors = fields;
		planMessage =
			Object.keys(fields).length === 0 ? (errors.form ?? Object.values(errors.fields).join(' ')) : undefined;
	}

	async function save(event: SubmitEvent) {
		event.preventDefault();
		const parsed = planSchema.safeParse({ tenant_id: Number(tenant), plan });
		if (!parsed.success) {
			const fields: Record<string, string> = {};
			for (const issue of parsed.error.issues) fields[String(issue.path[0])] ??= issue.message;
			planErrors = fields;
			planMessage = undefined;
			return;
		}
		// Two quick writes for one tenant wait for each other: the second one does not start.
		const id = pendingKey('plan', parsed.data.tenant_id);
		if (pending[id]) return;
		const started = session.generation;
		pending[id] = true;
		try {
			const result = await setPlan(fetch, parsed.data.tenant_id, parsed.data.plan);
			// A sign-out or a departure started during the call: the answer belongs to the old session.
			if (started !== session.generation) return;
			if (!result.ok) {
				failure(result.errors);
				return;
			}
			planErrors = {};
			planMessage = undefined;
			await invalidate(ADMIN_APIKEYS_DEP);
			toast.success('Plan saved.');
		} finally {
			delete pending[id];
		}
	}

	// The key that the revoke dialog asks about. It stays set while the dialog closes.
	let target = $state<{ key: ApiKey; tenant: string } | null>(null);
	let confirming = $state(false);
	let revokeError: string | undefined = $state();
	const revoking = $derived(target !== null && pending[pendingKey('adminRevoke', target.key.id)] === true);

	function confirmRevoke(key: ApiKey, tenant: string) {
		target = { key, tenant };
		confirming = true;
	}

	async function revoke(event: SubmitEvent) {
		event.preventDefault();
		if (!target) return;
		const parsed = revokeSchema.safeParse({ id: target.key.id });
		if (!parsed.success) {
			revokeError = 'The key to revoke is not valid. Try: reload the page.';
			confirming = false;
			return;
		}
		const id = pendingKey('adminRevoke', parsed.data.id);
		if (pending[id]) return;
		const started = session.generation;
		pending[id] = true;
		try {
			const result = await adminRevokeKey(fetch, parsed.data.id);
			if (started !== session.generation) return;
			if (!result.ok) {
				revokeError = result.errors.form ?? Object.values(result.errors.fields).join(' ');
				return;
			}
			revokeError = undefined;
			await invalidate(ADMIN_APIKEYS_DEP);
			toast.success('Key revoked.');
		} finally {
			delete pending[id];
			confirming = false;
		}
	}
</script>

<svelte:head>
	<title>API plans</title>
</svelte:head>

<PageHeader
	title="API plans"
	description="Change the plan of a tenant, and revoke keys. A plan applies to all keys of the tenant."
/>

<div class="grid gap-6">
	<Card.Root>
		<Card.Header>
			<Card.Title>Plans</Card.Title>
			<Card.Description>The plans come from [apikeys.plans] in spinup.toml.</Card.Description>
		</Card.Header>
		<Card.Content>
			<Table.Root>
				<Table.Header>
					<Table.Row>
						<Table.Head>Plan</Table.Head>
						<Table.Head class="text-right">Requests a minute</Table.Head>
						<Table.Head class="text-right">Requests a day</Table.Head>
					</Table.Row>
				</Table.Header>
				<Table.Body>
					{#each admin.plans as plan (plan.name)}
						<Table.Row>
							<Table.Cell class="font-medium">
								{plan.name}
								{#if plan.name === admin.default_plan}<Badge variant="secondary">default</Badge>{/if}
							</Table.Cell>
							<Table.Cell class="text-right">{plan.per_minute}</Table.Cell>
							<Table.Cell class="text-right">{plan.per_day}</Table.Cell>
						</Table.Row>
					{/each}
				</Table.Body>
			</Table.Root>
		</Card.Content>
	</Card.Root>

	<Card.Root>
		<Card.Header>
			<Card.Title>Set a plan</Card.Title>
			<Card.Description>Select a tenant. A tenant without a plan has the default plan.</Card.Description>
		</Card.Header>
		<Card.Content>
			<form method="POST" onsubmit={save} class="flex flex-wrap items-start gap-4">
				{#if planMessage}
					<p role="alert" class="text-destructive w-full text-sm">{planMessage}</p>
				{/if}
				<div class="grid gap-2">
					<label for="plan-tenant" class="text-sm font-medium">Tenant</label>
					<select
						id="plan-tenant"
						name="tenant_id"
						required
						class="border-input dark:bg-input/30 h-8 rounded-lg border bg-transparent px-2.5 text-sm"
						bind:value={tenant}
						aria-invalid={planErrors.tenant_id ? true : undefined}
					>
						<option value="">Select a tenant</option>
						{#each admin.accounts as account (account.tenant_id)}
							<option value={String(account.tenant_id)}>{account.name} (#{account.tenant_id})</option>
						{/each}
					</select>
					{#if planErrors.tenant_id}<p class="text-destructive text-sm">{planErrors.tenant_id}</p>{/if}
				</div>
				<div class="grid gap-2">
					<label for="plan-name" class="text-sm font-medium">Plan</label>
					<select
						id="plan-name"
						name="plan"
						class="border-input dark:bg-input/30 h-8 rounded-lg border bg-transparent px-2.5 text-sm"
						onchange={(event) => (chosen = event.currentTarget.value)}
						aria-invalid={planErrors.plan ? true : undefined}
					>
						{#each admin.plans as option (option.name)}
							<option value={option.name} selected={plan === option.name}>
								{option.name}
							</option>
						{/each}
					</select>
					{#if planErrors.plan}<p class="text-destructive text-sm">{planErrors.plan}</p>{/if}
				</div>
				<div class="pt-6">
					<Button type="submit" disabled={saving}>
						{#if saving}<LoaderCircleIcon aria-hidden="true" class="animate-spin" />{/if}
						Save plan
					</Button>
				</div>
			</form>
		</Card.Content>
	</Card.Root>

	<Card.Root>
		<Card.Header>
			<Card.Title>Tenants</Card.Title>
			<Card.Description>Each tenant with its plan and its keys. Use is for today, UTC.</Card.Description>
		</Card.Header>
		<Card.Content class="grid gap-4">
			{#if revokeError}
				<p role="alert" class="text-destructive text-sm">{revokeError}</p>
			{/if}
			{#if admin.accounts.length === 0}
				<p class="text-muted-foreground text-sm">There is no tenant yet.</p>
			{:else}
				<div class="grid gap-4">
					{#each admin.accounts as account (account.tenant_id)}
						{@const limit = limits.get(account.plan)}
						{@const label = `${account.name} (#${account.tenant_id})`}
						<div class="grid gap-2 rounded-lg border p-3">
							<div class="flex flex-wrap items-center gap-x-4 gap-y-1 text-sm">
								<span class="font-medium">{label}</span>
								<span>Plan <Badge variant="secondary">{account.plan}</Badge></span>
								<span>
									Use today {account.today}{#if limit} of {limit.per_day}{/if}
								</span>
							</div>
							{#if account.keys.length === 0}
								<p class="text-muted-foreground text-sm">No keys.</p>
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
												<Table.Head>Last used</Table.Head>
												<Table.Head class="text-right"><span class="sr-only">Actions</span></Table.Head>
											</Table.Row>
										</Table.Header>
										<Table.Body>
											{#each account.keys as key (key.id)}
												<Table.Row>
													<Table.Cell class="font-medium">{key.name}</Table.Cell>
													<Table.Cell>
														<Badge variant={key.scope === 'write' ? 'default' : 'secondary'}>{key.scope}</Badge>
													</Table.Cell>
													<Table.Cell><Badge variant="outline">{key.role}</Badge></Table.Cell>
													<Table.Cell>{key.maker_email ?? 'unknown'}</Table.Cell>
													<Table.Cell><code>{key.display}…</code></Table.Cell>
													<Table.Cell>{when(key.last_used_at)}</Table.Cell>
													<Table.Cell class="text-right">
														<Button
															type="button"
															variant="outline"
															size="sm"
															onclick={() => confirmRevoke(key, label)}
														>
															Revoke<span class="sr-only"> the key {key.name} of {label}</span>
														</Button>
													</Table.Cell>
												</Table.Row>
											{/each}
										</Table.Body>
									</Table.Root>
								</div>
							{/if}
						</div>
					{/each}
				</div>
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
					The key “{target?.key.name}” of {target?.tenant} stops working at once. You cannot undo this.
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
