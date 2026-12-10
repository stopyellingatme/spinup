<script lang="ts">
	import PageHeader from '#lib/components/app/page-header.svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import * as Table from '#lib/components/ui/table/index.js';
	import type { PageProps } from './$types';

	let { data }: PageProps = $props();
	const filters = [
		['tenant_id', 'Tenant ID'], ['table', 'Table'], ['record_id', 'Record ID'], ['action', 'Action'],
		['actor_email', 'Actor email'], ['since', 'Since (RFC3339)'], ['until', 'Until (RFC3339)'], ['limit', 'Limit']
	];
</script>

<svelte:head><title>Audit trail</title></svelte:head>
<PageHeader title="Audit trail" description="Read events across tenants. Each read of this list also records an event." />

<form method="GET" class="my-6 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
	{#each filters as [key, label] (key)}
		<label for={`audit-${key}`} class="flex flex-col gap-1 text-sm">{label}
			<Input id={`audit-${key}`} name={key} value={data.query[key] ?? ''}
				type={key === 'tenant_id' || key === 'limit' ? 'number' : key === 'actor_email' ? 'email' : 'text'}
				min={key === 'limit' ? 0 : key === 'tenant_id' ? 1 : undefined} max={key === 'limit' ? 200 : undefined} />
		</label>
	{/each}
	<label for="audit-offset" class="flex flex-col gap-1 text-sm">Offset
		<Input id="audit-offset" name="offset" type="number" min={0} max={10000} value={data.query.offset ?? '0'} />
	</label>
	<div class="flex items-end"><Button type="submit">Filter</Button></div>
</form>

{#if data.events.length === 0}
	<p role="status" class="text-muted-foreground py-8">No events match these filters.</p>
{:else}
	<Table.Root>
		<Table.Header><Table.Row>
			<Table.Head>Time</Table.Head><Table.Head>Tenant</Table.Head><Table.Head>Action</Table.Head>
			<Table.Head>Record</Table.Head><Table.Head>Actor</Table.Head><Table.Head>Details</Table.Head>
		</Table.Row></Table.Header>
		<Table.Body>
			{#each data.events as event (event.id)}
				<Table.Row>
					<Table.Cell>{new Date(event.occurred_at).toLocaleString()}</Table.Cell><Table.Cell>{event.tenant_id ?? '—'}</Table.Cell>
					<Table.Cell>{event.action}</Table.Cell><Table.Cell>{event.table_name} #{event.record_id}</Table.Cell>
					<Table.Cell>{event.actor.email ?? '—'} {event.actor.role ?? ''}</Table.Cell>
					<Table.Cell><details><summary>Details</summary>
						<p>{event.actor.reason ?? ''}</p><pre class="max-w-sm overflow-auto text-xs">{JSON.stringify(event.changes, null, 2)}</pre>
					</details></Table.Cell>
				</Table.Row>
			{/each}
		</Table.Body>
	</Table.Root>
{/if}
<nav aria-label="Audit pages" class="mt-4 flex gap-3">
	{#if data.previous}<Button href={data.previous} variant="outline">Previous page</Button>{/if}
	{#if data.next}<Button href={data.next} variant="outline">Next page</Button>{/if}
</nav>
