<script lang="ts">
	import { changeEntry } from '#lib/operator-entry.js';
	import { leaveSession } from '#lib/session.svelte.js';
	import { announceSessionChange } from '#lib/session-watch.js';
	import PageHeader from '#lib/components/app/page-header.svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import * as Table from '#lib/components/ui/table/index.js';
	import type { TenantRow } from './+page.js';
	import type { PageProps } from './$types';

	let { data }: PageProps = $props();
	let selected: TenantRow | null = $state(null);
	let reason = $state('');
	let minutes = $state(30);
	let pending = $state(false);
	let message = $state('');

	async function enter() {
		if (!selected || pending) return;
		pending = true;
		message = '';
		const result = await changeEntry(globalThis.fetch, `/api/admin/tenants/${selected.id}/enter`, 'POST', { reason, minutes });
		if (result.ok) {
			announceSessionChange();
			leaveSession('/');
			return;
		}
		message = result.message;
		pending = false;
	}
</script>

<svelte:head><title>Tenants</title></svelte:head>

<PageHeader title="Tenants" description="Find a tenant by its ID, name prefix, or exact member email." />
<form method="GET" class="my-6 flex flex-wrap items-end gap-3">
	<label for="tenant-search" class="flex min-w-48 flex-1 flex-col gap-1">Search
		<Input id="tenant-search" name="q" value={data.query.q ?? ''} maxlength={100} />
	</label>
	<label for="tenant-state" class="flex flex-col gap-1">State
		<select id="tenant-state" name="state" value={data.query.state ?? ''} class="border-input bg-background h-9 rounded-md border px-3">
			<option value="">All states</option><option value="active">Active</option>
			<option value="marked">Marked</option><option value="removing">Removing</option>
		</select>
	</label>
	<Button type="submit">Search</Button>
</form>

{#if selected}
	<section aria-label="Enter tenant" class="bg-muted mb-6 rounded-md border p-4">
		<h2 class="font-semibold">Enter {selected.name}</h2>
		<p class="mb-3 text-sm">The entry starts in read mode. Each view goes to the audit trail.</p>
		<form class="flex flex-wrap items-end gap-3" onsubmit={(event) => { event.preventDefault(); void enter(); }}>
			<label for="entry-reason" class="flex min-w-48 flex-1 flex-col gap-1">Reason
				<Input id="entry-reason" bind:value={reason} required minlength={10} maxlength={500} disabled={pending} />
			</label>
			<label for="entry-minutes" class="flex flex-col gap-1">Minutes
				<Input id="entry-minutes" type="number" min={5} max={60} bind:value={minutes} required disabled={pending} />
			</label>
			<Button type="submit" disabled={pending}>Enter</Button>
			<Button variant="outline" disabled={pending} onclick={() => selected = null}>Cancel</Button>
		</form>
		{#if message}<p role="alert" class="text-destructive mt-3 whitespace-pre-line">{message}</p>{/if}
	</section>
{/if}

{#if data.list.tenants.length === 0}
	<p role="status" class="text-muted-foreground py-8">No tenants match these filters.</p>
{:else}
	<Table.Root>
		<Table.Header><Table.Row>
			<Table.Head>Name</Table.Head><Table.Head>State</Table.Head><Table.Head>Members</Table.Head>
			<Table.Head>Plan</Table.Head><Table.Head>Created</Table.Head><Table.Head>Action</Table.Head>
		</Table.Row></Table.Header>
		<Table.Body>
			{#each data.list.tenants as tenant (tenant.id)}
				<Table.Row>
					<Table.Cell>{tenant.name} <span class="text-muted-foreground">#{tenant.id}</span></Table.Cell>
					<Table.Cell>{tenant.state}</Table.Cell><Table.Cell>{tenant.members}</Table.Cell>
					<Table.Cell>{tenant.plan ?? '—'}</Table.Cell><Table.Cell>{new Date(tenant.created_at).toLocaleString()}</Table.Cell>
					<Table.Cell>
						{#if data.list.entry && (tenant.state === 'active' || tenant.state === 'marked')}
							<Button variant="outline" size="sm" disabled={pending} onclick={() => { selected = tenant; reason = ''; message = ''; }}>Enter</Button>
						{/if}
					</Table.Cell>
				</Table.Row>
			{/each}
		</Table.Body>
	</Table.Root>
{/if}
{#if data.next}<Button href={data.next} variant="outline" class="mt-4">Next page</Button>{/if}
