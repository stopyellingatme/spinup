<script lang="ts">
	import { liveRefresh } from '#lib/live.svelte.js';
	import { invalidate } from '$app/navigation';
	import ChevronLeftIcon from '@lucide/svelte/icons/chevron-left';
	import ChevronRightIcon from '@lucide/svelte/icons/chevron-right';
	import InboxIcon from '@lucide/svelte/icons/inbox';
	import LoaderCircleIcon from '@lucide/svelte/icons/loader-circle';
	import PlusIcon from '@lucide/svelte/icons/plus';
	import { toast } from 'svelte-sonner';
	import { api } from '#lib/api/client.js';
	import PageHeader from '#lib/components/app/page-header.svelte';
	import RowMenu, { RowMenuState } from '#lib/components/app/row-menu.svelte';
	import * as AlertDialog from '#lib/components/ui/alert-dialog/index.js';
	import { Button, buttonVariants } from '#lib/components/ui/button/index.js';
	import * as Card from '#lib/components/ui/card/index.js';
	import * as Pagination from '#lib/components/ui/pagination/index.js';
	import * as Table from '#lib/components/ui/table/index.js';
	import { observedFetch } from '#lib/session-watch.js';
	import { RESOURCE_DEP, unreachable } from './form';
	import { itemTitle, problemMessage, type Item } from './schema';
	import type { PageProps } from './$types';

	let { data }: PageProps = $props();
	// A live patch reruns only the loads of the note data, not the session load.
	liveRefresh('notes', { invalidate: RESOURCE_DEP });

	// The writes go through the session watch: a 401 asks for a new session read.
	const apiFetch = observedFetch(fetch);

	// pageHref returns the address of a page of the list.
	function pageHref(n: number): string {
		return n > 1 ? `?page=${n}` : '/notes';
	}

	// The one menu of the row buttons (see RowMenu). The page renders it once, outside the rows.
	const menu = new RowMenuState();

	// The note that the delete dialog asks about. It stays set while the dialog closes.
	let target: Item | null = $state(null);
	let confirming = $state(false);
	let deleting = $state(false);

	function confirmDelete(id: number) {
		target = data.items.find((item) => item.id === id) ?? null;
		confirming = target !== null;
	}

	async function remove(event: SubmitEvent) {
		event.preventDefault();
		if (!target || deleting) return;
		deleting = true;
		try {
			const { error: problem, response } = await api.DELETE('/api/notes/{id}', {
				fetch: apiFetch,
				params: { path: { id: target.id } }
			});
			// A note that is already gone is not an error.
			if (!response.ok && response.status !== 404) {
				toast.error(problemMessage(problem, response.status));
				return;
			}
			toast.success('Note deleted.');
			// The list reads the same page again. A page past the end shows the last page.
			await invalidate(RESOURCE_DEP);
		} catch (err) {
			console.error('notes: the delete failed:', err);
			toast.error(unreachable);
		} finally {
			deleting = false;
			confirming = false;
		}
	}
</script>

<svelte:head>
	<title>Notes</title>
</svelte:head>

<PageHeader
	title="Notes"
	description={data.total === 1 ? 'One note.' : `${data.total} notes.`}
>
	{#snippet actions()}
		<Button href="/notes/new">
			<PlusIcon aria-hidden="true" />
			New note
		</Button>
	{/snippet}
</PageHeader>

{#if data.total === 0}
	<Card.Root>
		<Card.Content class="flex flex-col items-center gap-4 py-10 text-center">
			<div class="bg-muted text-muted-foreground flex size-12 items-center justify-center rounded-full">
				<InboxIcon aria-hidden="true" class="size-6" />
			</div>
			<div class="grid gap-1">
				<h2 class="font-medium">No notes yet</h2>
				<p class="text-muted-foreground text-sm">Create the first note, and it shows here.</p>
			</div>
			<Button href="/notes/new">
				<PlusIcon aria-hidden="true" />
				New note
			</Button>
		</Card.Content>
	</Card.Root>
{:else}
	<Card.Root class="py-2">
		<Card.Content class="px-2">
			<Table.Root>
				<Table.Header>
					<Table.Row>
						<Table.Head>Title</Table.Head>
						<Table.Head>Project ID</Table.Head>
						<Table.Head class="w-12"><span class="sr-only">Actions</span></Table.Head>
					</Table.Row>
				</Table.Header>
				<Table.Body>
					{#each data.items as item (item.id)}
						<Table.Row>
							<Table.Cell class="max-w-xs truncate">
								<a href="/notes/{item.id}" class="font-medium underline-offset-4 hover:underline">
									{itemTitle(item)}
								</a>
							</Table.Cell>
							<Table.Cell>{item.project_id}</Table.Cell>
							<Table.Cell class="text-right">
								<button {...menu.button(item.id, `Actions for ${itemTitle(item)}`)}>
									<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" class="size-4" aria-hidden="true"><circle cx="12" cy="12" r="1" /><circle cx="19" cy="12" r="1" /><circle cx="5" cy="12" r="1" /></svg>
								</button>
							</Table.Cell>
						</Table.Row>
					{/each}
				</Table.Body>
			</Table.Root>
		</Card.Content>
	</Card.Root>

	{#if data.total > data.perPage}
		<Pagination.Root count={data.total} perPage={data.perPage} page={data.page} class="mt-6">
			{#snippet children({ pages, currentPage })}
				<Pagination.Content>
					<Pagination.Item>
						{#if currentPage > 1}
							<a href={pageHref(currentPage - 1)} class={buttonVariants({ variant: 'ghost' })}>
								<ChevronLeftIcon aria-hidden="true" />
								<span>Previous</span>
							</a>
						{/if}
					</Pagination.Item>
					{#each pages as entry (entry.key)}
						<Pagination.Item>
							{#if entry.type === 'ellipsis'}
								<Pagination.Ellipsis />
							{:else}
								<a
									href={pageHref(entry.value)}
									aria-current={entry.value === currentPage ? 'page' : undefined}
									class={buttonVariants({ variant: entry.value === currentPage ? 'outline' : 'ghost', size: 'icon' })}
								>
									{entry.value}
								</a>
							{/if}
						</Pagination.Item>
					{/each}
					<Pagination.Item>
						{#if currentPage * data.perPage < data.total}
							<a href={pageHref(currentPage + 1)} class={buttonVariants({ variant: 'ghost' })}>
								<span>Next</span>
								<ChevronRightIcon aria-hidden="true" />
							</a>
						{/if}
					</Pagination.Item>
				</Pagination.Content>
			{/snippet}
		</Pagination.Root>
	{/if}
{/if}

<!-- One menu for all rows. It opens at the button of the row that the user chose. -->
<RowMenu {menu} items={data.items} href="/notes" ondelete={confirmDelete} />

<AlertDialog.Root bind:open={confirming}>
	<!-- The dialog has no trigger. When it closes, the row button of the menu gets the focus back. -->
	<AlertDialog.Content
		onCloseAutoFocus={(event) => {
			event.preventDefault();
			menu.anchor?.focus();
		}}
	>
		<form method="POST" onsubmit={remove} class="grid gap-4">
			<input type="hidden" name="id" value={target?.id} />
			<AlertDialog.Header>
				<AlertDialog.Title>Delete this note?</AlertDialog.Title>
				<AlertDialog.Description>
					“{target ? itemTitle(target) : ''}” will be deleted. You cannot undo this.
				</AlertDialog.Description>
			</AlertDialog.Header>
			<AlertDialog.Footer>
				<AlertDialog.Cancel type="button" disabled={deleting}>Cancel</AlertDialog.Cancel>
				<Button type="submit" variant="destructive" disabled={deleting}>
					{#if deleting}<LoaderCircleIcon aria-hidden="true" class="animate-spin" />{/if}
					Delete
				</Button>
			</AlertDialog.Footer>
		</form>
	</AlertDialog.Content>
</AlertDialog.Root>
