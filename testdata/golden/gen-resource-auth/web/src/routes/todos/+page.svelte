<script lang="ts">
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
	import { Badge } from '#lib/components/ui/badge/index.js';
	import { Button, buttonVariants } from '#lib/components/ui/button/index.js';
	import * as Card from '#lib/components/ui/card/index.js';
	import * as Pagination from '#lib/components/ui/pagination/index.js';
	import * as Table from '#lib/components/ui/table/index.js';
	import { observedFetch } from '#lib/session-watch.js';
	import { RESOURCE_DEP, unreachable } from './form';
	import { priorityLabels, formatDate, fromItem, itemTitle, problemMessage, toBody, type Item } from './schema';
	import type { PageProps } from './$types';

	let { data }: PageProps = $props();

	// The writes go through the session watch: a 401 asks for a new session read.
	const apiFetch = observedFetch(fetch);

	// pageHref returns the address of a page of the list.
	function pageHref(n: number): string {
		return n > 1 ? `?page=${n}` : '/todos';
	}

	// The done values that a toggle has sent and the API has not saved yet, by id.
	let pending: Record<number, boolean> = $state({});

	// The checkbox shows the new value at once, and goes back with an error toast when the save fails.
	// PUT replaces the whole todo, so the page reads the current todo first. A second click while
	// the first save runs does nothing. The button stays enabled, so it keeps the focus.
	async function toggle(event: SubmitEvent) {
		event.preventDefault();
		const form = new FormData(event.currentTarget as HTMLFormElement);
		const id = Number(form.get('id'));
		if (id in pending) return;
		const value = form.get('value') === 'true';
		pending[id] = value;
		const path = { id };
		try {
			const current = await api.GET('/api/todos/{id}', { fetch: apiFetch, params: { path } });
			if (!current.data) {
				toast.error(problemMessage(current.error, current.response.status));
				return;
			}
			const saved = await api.PUT('/api/todos/{id}', {
				fetch: apiFetch,
				params: { path },
				body: { ...toBody(fromItem(current.data)), done: value }
			});
			if (!saved.data) {
				toast.error(problemMessage(saved.error, saved.response.status));
				return;
			}
			await invalidate(RESOURCE_DEP);
		} catch (err) {
			// The request did not complete. The checkbox goes back, and the user can click again.
			console.error('todos: the toggle failed:', err);
			toast.error(unreachable);
		} finally {
			delete pending[id];
		}
	}

	// The one menu of the row buttons (see RowMenu). The page renders it once, outside the rows.
	const menu = new RowMenuState();

	// The todo that the delete dialog asks about. It stays set while the dialog closes.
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
			// The list reads the same page again. A page past the end shows the last page.
			await invalidate(RESOURCE_DEP);
		} catch (err) {
			console.error('todos: the delete failed:', err);
			toast.error(unreachable);
		} finally {
			deleting = false;
			confirming = false;
		}
	}
</script>

<svelte:head>
	<title>Todos</title>
</svelte:head>

<PageHeader
	title="Todos"
	description={data.total === 1 ? 'One todo.' : `${data.total} todos.`}
>
	{#snippet actions()}
		<Button href="/todos/new">
			<PlusIcon aria-hidden="true" />
			New todo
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
				<h2 class="font-medium">No todos yet</h2>
				<p class="text-muted-foreground text-sm">Create the first todo, and it shows here.</p>
			</div>
			<Button href="/todos/new">
				<PlusIcon aria-hidden="true" />
				New todo
			</Button>
		</Card.Content>
	</Card.Root>
{:else}
	<Card.Root class="py-2">
		<Card.Content class="px-2">
			<Table.Root>
				<Table.Header>
					<Table.Row>
						<Table.Head class="w-10"><span class="sr-only">Done</span></Table.Head>
						<Table.Head>Title</Table.Head>
						<Table.Head>Due</Table.Head>
						<Table.Head>Priority</Table.Head>
						<Table.Head class="w-12"><span class="sr-only">Actions</span></Table.Head>
					</Table.Row>
				</Table.Header>
				<Table.Body>
					{#each data.items as item (item.id)}
						<Table.Row>
							<Table.Cell>
								<form method="POST" onsubmit={toggle} class="flex items-center">
									<input type="hidden" name="id" value={item.id} />
									<input type="hidden" name="value" value={String(!item.done)} />
									<!-- A submit button with the checkbox role. It looks like the Checkbox component. The page sends the change to the Go API. -->
									<button
										type="submit"
										role="checkbox"
										aria-checked={pending[item.id] ?? item.done}
										aria-label="Done: {itemTitle(item)}"
										class="border-input dark:bg-input/30 aria-checked:bg-primary aria-checked:text-primary-foreground dark:aria-checked:bg-primary aria-checked:border-primary focus-visible:border-ring focus-visible:ring-ring/50 relative flex size-4 shrink-0 items-center justify-center rounded-[4px] border transition-colors outline-none after:absolute after:-inset-x-3 after:-inset-y-2 focus-visible:ring-3"
									>
										{#if pending[item.id] ?? item.done}
											<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" class="size-3.5" aria-hidden="true"><path d="M20 6 9 17l-5-5" /></svg>
										{/if}
									</button>
								</form>
							</Table.Cell>
							<Table.Cell class="max-w-xs truncate">
								<a href="/todos/{item.id}" class="font-medium underline-offset-4 hover:underline">
									{itemTitle(item)}
								</a>
							</Table.Cell>
							<Table.Cell>{item.due ? formatDate(item.due) : '—'}</Table.Cell>
							<Table.Cell><Badge variant="secondary">{priorityLabels[item.priority]}</Badge></Table.Cell>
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
<RowMenu {menu} items={data.items} href="/todos" ondelete={confirmDelete} />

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
				<AlertDialog.Title>Delete this todo?</AlertDialog.Title>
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
