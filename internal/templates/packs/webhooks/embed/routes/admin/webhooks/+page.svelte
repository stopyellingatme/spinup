<script lang="ts">
	import { goto, invalidate } from '$app/navigation';
	import LoaderCircleIcon from '@lucide/svelte/icons/loader-circle';
	import { toast } from 'svelte-sonner';
	import {
		STATUSES,
		WEBHOOKS_ADMIN_DEP,
		filterQuery,
		replayEvent,
		replayMode,
		type EventStatus,
		type WebhookEvent
	} from '#lib/webhooks-admin.js';
	import { session } from '#lib/session.svelte.js';
	import PageHeader from '#lib/components/app/page-header.svelte';
	import * as AlertDialog from '#lib/components/ui/alert-dialog/index.js';
	import { Badge } from '#lib/components/ui/badge/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import * as Card from '#lib/components/ui/card/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import * as Table from '#lib/components/ui/table/index.js';
	import type { PageProps } from './$types';

	let { data }: PageProps = $props();

	const events = $derived(data.page.events);

	// Dates show in UTC, so every browser shows the same text.
	function when(value: string | null): string {
		if (!value) return '-';
		const iso = new Date(value).toISOString();
		return `${iso.slice(0, 10)} ${iso.slice(11, 16)} UTC`;
	}

	function variant(status: EventStatus): 'default' | 'secondary' | 'destructive' | 'outline' {
		if (status === 'done') return 'secondary';
		if (status === 'failed' || status === 'unresolved') return 'destructive';
		return 'outline';
	}

	// The filter form writes the query of the page URL. The load reads it again.
	async function filter(event: SubmitEvent) {
		event.preventDefault();
		const fd = new FormData(event.currentTarget as HTMLFormElement);
		const status = String(fd.get('status') ?? '');
		const query = filterQuery({
			status: (STATUSES as readonly string[]).includes(status) ? (status as EventStatus) : '',
			source: String(fd.get('source') ?? '').trim(),
			before_id: null
		});
		await goto(`/admin/webhooks${query}`, { keepFocus: true });
	}

	const olderHref = $derived(
		data.page.next_before_id === null
			? null
			: `/admin/webhooks${filterQuery({ ...data.filter, before_id: data.page.next_before_id })}`
	);
	const newestHref = $derived(`/admin/webhooks${filterQuery({ ...data.filter, before_id: null })}`);

	// The event that the replay dialog asks about. It stays set while the dialog closes.
	let target = $state<WebhookEvent | null>(null);
	let confirming = $state(false);
	let replaying = $state(false);
	let replayError: string | undefined = $state();
	const force = $derived(target !== null && replayMode(target) === 'force');

	function confirmReplay(event: WebhookEvent) {
		target = event;
		replayError = undefined;
		confirming = true;
	}

	async function replay(event: SubmitEvent) {
		event.preventDefault();
		if (!target || replaying) return;
		const started = session.generation;
		replaying = true;
		try {
			const result = await replayEvent(fetch, target.id, force);
			// A sign-out or a departure started during the call: the answer belongs to the old session.
			if (started !== session.generation) return;
			if (!result.ok) {
				replayError = result.message;
				return;
			}
			replayError = undefined;
			toast.success(`Event ${target.id} is queued again.`);
			await invalidate(WEBHOOKS_ADMIN_DEP);
		} finally {
			replaying = false;
			confirming = false;
		}
	}

	// The look of a native select, next to the Input component.
	const select = 'border-input bg-background h-9 rounded-md border px-3 text-sm';
</script>

<svelte:head>
	<title>Webhooks</title>
</svelte:head>

<PageHeader
	title="Webhooks"
	description="The vendor events that the app stored, newest first. The page shows no payload."
/>

<div class="grid gap-6">
	<Card.Root>
		<Card.Content class="pt-6">
			<form method="GET" onsubmit={filter} class="flex flex-wrap items-end gap-4">
				<div class="grid gap-2">
					<label for="webhooks-status" class="text-sm font-medium">Status</label>
					<select id="webhooks-status" name="status" class={select} value={data.filter.status}>
						<option value="">Each status</option>
						{#each STATUSES as status (status)}
							<option value={status}>{status}</option>
						{/each}
					</select>
				</div>
				<div class="grid gap-2">
					<label for="webhooks-source" class="text-sm font-medium">Source</label>
					<Input id="webhooks-source" name="source" value={data.filter.source} placeholder="Each source" />
				</div>
				<Button type="submit" variant="outline">Filter</Button>
			</form>
			{#each data.problems as problem (problem)}
				<p role="alert" class="text-destructive mt-2 text-sm">{problem}</p>
			{/each}
			{#if replayError}
				<p role="alert" class="text-destructive mt-2 text-sm">{replayError}</p>
			{/if}
		</Card.Content>
	</Card.Root>

	{#if events.length === 0}
		<Card.Root>
			<Card.Content class="text-muted-foreground py-8 text-center text-sm">
				No event matches the filter. A vendor event shows here after the app stores it.
			</Card.Content>
		</Card.Root>
	{:else}
		<Card.Root>
			<Card.Content class="pt-6">
				<Table.Root>
					<Table.Header>
						<Table.Row>
							<Table.Head>ID</Table.Head>
							<Table.Head>Source</Table.Head>
							<Table.Head>Type</Table.Head>
							<Table.Head>Tenant</Table.Head>
							<Table.Head>Status</Table.Head>
							<Table.Head class="text-right">Tries</Table.Head>
							<Table.Head>Error</Table.Head>
							<Table.Head>Received</Table.Head>
							<Table.Head><span class="sr-only">Replay</span></Table.Head>
						</Table.Row>
					</Table.Header>
					<Table.Body>
						{#each events as event (event.id)}
							<Table.Row>
								<Table.Cell>{event.id}</Table.Cell>
								<Table.Cell><code>{event.source}</code></Table.Cell>
								<Table.Cell>{event.type || '-'}</Table.Cell>
								<Table.Cell>{event.tenant_id ?? '-'}</Table.Cell>
								<Table.Cell><Badge variant={variant(event.status)}>{event.status}</Badge></Table.Cell>
								<Table.Cell class="text-right">{event.attempts}</Table.Cell>
								<Table.Cell>
									{#if event.last_error_code}
										<code>{event.last_error_code}</code>
										<span class="text-muted-foreground block text-xs">{event.last_error}</span>
									{:else}
										-
									{/if}
								</Table.Cell>
								<Table.Cell>{when(event.received_at)}</Table.Cell>
								<Table.Cell class="text-right">
									{#if !event.has_payload}
										<span class="text-muted-foreground text-xs">The payload is gone. No replay.</span>
									{:else if replayMode(event) !== 'none'}
										<Button
											type="button"
											variant="outline"
											size="sm"
											disabled={replaying && target?.id === event.id}
											onclick={() => confirmReplay(event)}
										>
											{replayMode(event) === 'force' ? 'Run again' : 'Replay'}<span class="sr-only"> event {event.id}</span>
										</Button>
									{/if}
								</Table.Cell>
							</Table.Row>
						{/each}
					</Table.Body>
				</Table.Root>
			</Card.Content>
		</Card.Root>
	{/if}

	<div class="flex gap-2">
		{#if data.filter.before_id !== null}
			<Button href={newestHref} variant="outline" size="sm">Newest events</Button>
		{/if}
		{#if olderHref}
			<Button href={olderHref} variant="outline" size="sm">Older events</Button>
		{/if}
	</div>
</div>

<AlertDialog.Root bind:open={confirming}>
	<AlertDialog.Content>
		<form method="POST" onsubmit={replay} class="grid gap-4">
			<AlertDialog.Header>
				<AlertDialog.Title>{force ? 'Run this event again?' : 'Replay this event?'}</AlertDialog.Title>
				<AlertDialog.Description>
					{#if force}
						The event {target?.id} of {target?.source} is done. Its handler runs a second time with the stored bytes.
					{:else}
						The event {target?.id} of {target?.source} goes back in the queue. Its handler runs with the stored bytes.
					{/if}
				</AlertDialog.Description>
			</AlertDialog.Header>
			<AlertDialog.Footer>
				<AlertDialog.Cancel type="button" disabled={replaying}>Cancel</AlertDialog.Cancel>
				<Button type="submit" disabled={replaying}>
					{#if replaying}<LoaderCircleIcon aria-hidden="true" class="animate-spin" />{/if}
					{force ? 'Run again' : 'Replay'}
				</Button>
			</AlertDialog.Footer>
		</form>
	</AlertDialog.Content>
</AlertDialog.Root>
