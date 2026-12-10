<script lang="ts">
	import { onDestroy, untrack } from 'svelte';
	import { goto } from '$app/navigation';
	import ArrowLeftIcon from '@lucide/svelte/icons/arrow-left';
	import LoaderCircleIcon from '@lucide/svelte/icons/loader-circle';
	import PencilIcon from '@lucide/svelte/icons/pencil';
	import Trash2Icon from '@lucide/svelte/icons/trash-2';
	import { toast } from 'svelte-sonner';
	import { api } from '#lib/api/client.js';
	import PageHeader from '#lib/components/app/page-header.svelte';
	import * as AlertDialog from '#lib/components/ui/alert-dialog/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import * as Card from '#lib/components/ui/card/index.js';
	import { observedFetch } from '#lib/session-watch.js';
	import { RESOURCE_DEP, unreachable } from '../form';
	import { formatTime, itemTitle, problemMessage } from '../schema';
	import type { PageProps } from './$types';

	let { data }: PageProps = $props();

	const item = $derived(data.item);
	const title = $derived(itemTitle(item));

	// The delete button asks first. The dialog sends the delete to the Go API. The dialog, the busy
	// state, and the error belong to the note that the page shows.
	let confirming = $state(false);
	// The id of the note whose delete runs.
	let deleting: number | null = $state(null);
	let failure = $state('');

	// A visit of this page ends when the id changes or the page closes. A late answer of an older
	// visit changes nothing on the page that the user sees now, and it does not move the user. The
	// id alone is not enough: the user can go from one note to another and back.
	let visit = 0;
	onDestroy(() => visit++);

	// SvelteKit keeps this page when only the id changes. The dialog and the error of the old
	// note then go away.
	let shown = untrack(() => data.item.id);
	$effect.pre(() => {
		const id = data.item.id;
		if (id === shown) return;
		shown = id;
		visit++;
		confirming = false;
		failure = '';
	});

	function confirmDelete(event: MouseEvent) {
		event.preventDefault();
		confirming = true;
	}

	async function remove(event: SubmitEvent) {
		event.preventDefault();
		const id = item.id;
		if (deleting === id) return;
		const started = visit;
		deleting = id;
		failure = '';
		try {
			const { error: problem, response } = await api.DELETE('/api/notes/{id}', {
				fetch: observedFetch(fetch),
				params: { path: { id } }
			});
			// A note that is already gone is not an error.
			const deleted = response.ok || response.status === 404;
			// The user left this visit: the answer changes nothing on the page.
			if (started !== visit) {
				if (deleted) toast.success('Note deleted.');
				return;
			}
			if (!deleted) {
				failure = problemMessage(problem, response.status);
				toast.error(failure);
				return;
			}
			toast.success('Note deleted.');
			await goto('/notes', { invalidate: [RESOURCE_DEP] });
		} catch (err) {
			console.error('notes: the delete failed:', err);
			if (started !== visit) return;
			failure = unreachable;
			toast.error(failure);
		} finally {
			if (deleting === id) deleting = null;
			if (started === visit) confirming = false;
		}
	}
</script>

<svelte:head>
	<title>{title}</title>
</svelte:head>

<div class="max-w-2xl">
	<a
		href="/notes"
		class="text-muted-foreground hover:text-foreground mb-4 inline-flex items-center gap-1 text-sm underline-offset-4 hover:underline"
	>
		<ArrowLeftIcon aria-hidden="true" class="size-4" />
		Notes
	</a>

	<PageHeader {title}>
		{#snippet actions()}
			<Button href="/notes/{item.id}/history" variant="outline">History</Button>
			<Button href="/notes/{item.id}/edit" variant="outline">
				<PencilIcon aria-hidden="true" />
				Edit
			</Button>
			<form id="delete-item" method="POST" onsubmit={remove} class="contents">
				<Button type="submit" variant="destructive" onclick={confirmDelete}>
					<Trash2Icon aria-hidden="true" />
					Delete
				</Button>
			</form>
		{/snippet}
	</PageHeader>

	{#if failure}
		<p role="alert" class="border-destructive/50 text-destructive mb-6 rounded-lg border px-3 py-2 text-sm">
			{failure}
		</p>
	{/if}

	<Card.Root>
		<Card.Content>
			<dl class="divide-y">
				<div class="grid gap-1 py-3 first:pt-0 last:pb-0 sm:grid-cols-[10rem_1fr] sm:gap-4">
					<dt class="text-muted-foreground text-sm font-medium">Title</dt>
					<dd class="min-w-0 text-sm">{item.title}</dd>
				</div>
				<div class="grid gap-1 py-3 first:pt-0 last:pb-0 sm:grid-cols-[10rem_1fr] sm:gap-4">
					<dt class="text-muted-foreground text-sm font-medium">Body</dt>
					<dd class="whitespace-pre-wrap min-w-0 text-sm">{item.body}</dd>
				</div>
				<div class="grid gap-1 py-3 first:pt-0 last:pb-0 sm:grid-cols-[10rem_1fr] sm:gap-4">
					<dt class="text-muted-foreground text-sm font-medium">Project ID</dt>
					<dd class="min-w-0 text-sm">{item.project_id}</dd>
				</div>
				<div class="grid gap-1 py-3 first:pt-0 last:pb-0 sm:grid-cols-[10rem_1fr] sm:gap-4">
					<dt class="text-muted-foreground text-sm font-medium">Created</dt>
					<dd class="min-w-0 text-sm">{formatTime(item.created_at)}</dd>
				</div>
				<div class="grid gap-1 py-3 first:pt-0 last:pb-0 sm:grid-cols-[10rem_1fr] sm:gap-4">
					<dt class="text-muted-foreground text-sm font-medium">Updated</dt>
					<dd class="min-w-0 text-sm">{formatTime(item.updated_at)}</dd>
				</div>
			</dl>
		</Card.Content>
	</Card.Root>
</div>

<AlertDialog.Root bind:open={confirming}>
	<AlertDialog.Content>
		<AlertDialog.Header>
			<AlertDialog.Title>Delete this note?</AlertDialog.Title>
			<AlertDialog.Description>“{title}” will be deleted. You cannot undo this.</AlertDialog.Description>
		</AlertDialog.Header>
		<AlertDialog.Footer>
			<AlertDialog.Cancel disabled={deleting === item.id}>Cancel</AlertDialog.Cancel>
			<Button type="submit" form="delete-item" variant="destructive" disabled={deleting === item.id}>
				{#if deleting === item.id}<LoaderCircleIcon aria-hidden="true" class="animate-spin" />{/if}
				Delete
			</Button>
		</AlertDialog.Footer>
	</AlertDialog.Content>
</AlertDialog.Root>
