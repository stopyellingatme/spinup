<script lang="ts">
	import { onDestroy, untrack } from 'svelte';
	import { SvelteSet } from 'svelte/reactivity';
	import { toStore } from 'svelte/store';
	import { goto } from '$app/navigation';
	import ArrowLeftIcon from '@lucide/svelte/icons/arrow-left';
	import CircleAlertIcon from '@lucide/svelte/icons/circle-alert';
	import LoaderCircleIcon from '@lucide/svelte/icons/loader-circle';
	import { toast } from 'svelte-sonner';
	import { defaults, setMessage, superForm } from 'sveltekit-superforms';
	import { zod4 } from 'sveltekit-superforms/adapters';
	import { api } from '#lib/api/client.js';
	import PageHeader from '#lib/components/app/page-header.svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import * as Card from '#lib/components/ui/card/index.js';
	import { observedFetch } from '#lib/session-watch.js';
	import Fields from '../../fields.svelte';
	import { RESOURCE_DEP, applyFailure, unreachable } from '../../form';
	import { fromItem, itemTitle, schema, toBody } from '../../schema';
	import type { PageProps } from './$types';

	let { data }: PageProps = $props();

	// SPA mode: superForm starts with the loaded announcement. The browser checks the values with the
	// schema, then sends the full announcement to the Go API with PUT. A failed request keeps the values.
	// The form, its save, and its busy state belong to one announcement: original.
	const adapter = zod4(schema);
	let original = untrack(() => data.item);
	// The ids of the announcement items whose save runs.
	const saving = new SvelteSet<number>();
	// A visit of this page ends when the id changes or the page closes. A late answer of an older
	// visit changes no value, error, or draft of the page that the user sees now, and it does not
	// move the user. The id alone is not enough: the user can go from one announcement to another
	// and back.
	let visit = 0;
	onDestroy(() => visit++);
	const form = superForm(defaults(fromItem(original), adapter), {
		SPA: true,
		id: 'announcements-edit',
		validators: adapter,
		resetForm: false,
		// superForm counts a submit as running until its onUpdate returns, also after the page shows
		// another announcement. With 'prevent', a held save of one announcement would drop the submit of the
		// next one without a message. The saving set below prevents a second save of one announcement.
		multipleSubmits: 'allow',
		async onUpdate({ form, cancel }) {
			if (!form.valid) return;
			const item = original;
			if (saving.has(item.id)) {
				// A save of this announcement runs: a double submit sends no second request.
				cancel();
				return;
			}
			const path = { id: item.id };
			const started = visit;
			saving.add(item.id);
			const result = await api
				.PUT('/api/announcements/{id}', {
					fetch: observedFetch(fetch),
					params: { path },
					body: toBody(form.data)
				})
				.catch((err: unknown) => {
					console.error('announcements: the save failed:', err);
					return undefined;
				})
				.finally(() => {
					saving.delete(path.id);
				});
			if (started !== visit) {
				// The user left this visit. The answer belongs to the old form, so it changes no value,
				// error, or message of the page that the user sees now.
				cancel();
				if (result?.data) toast.success('Changes saved.');
				return;
			}
			if (!result) {
				// The request did not complete. The values stay, and the user can submit again.
				setMessage(form, unreachable, { status: 503 });
				return;
			}
			const { data: saved, error: problem, response } = result;
			if (response.status === 404) {
				// The announcement is gone: the read view shows the 404 view.
				await goto(`/announcements/${path.id}`, { invalidate: [RESOURCE_DEP] });
				return;
			}
			if (!saved) {
				applyFailure(form, problem, response.status);
				return;
			}
			toast.success('Changes saved.');
			await goto(`/announcements/${saved.id}`, { invalidate: [RESOURCE_DEP] });
		}
	});
	const { enhance, message } = form;
	// The save button is busy only for the save of the announcement that the page shows.
	const submitting = toStore(() => saving.has(data.item.id));

	// SvelteKit keeps this page when only the id changes, for example on a client navigation from
	// /announcements/1/edit to /announcements/2/edit. The form then starts again with the new announcement.
	// A new load of the same announcement (an invalidation) keeps the draft of the user.
	$effect.pre(() => {
		const item = data.item;
		if (item.id === original.id) return;
		original = item;
		visit++;
		form.reset({ data: fromItem(item), newState: fromItem(item) });
	});
</script>

<svelte:head>
	<title>Edit {itemTitle(data.item)}</title>
</svelte:head>

<div class="max-w-2xl">
	<a
		href="/announcements/{data.item.id}"
		class="text-muted-foreground hover:text-foreground mb-4 inline-flex items-center gap-1 text-sm underline-offset-4 hover:underline"
	>
		<ArrowLeftIcon aria-hidden="true" class="size-4" />
		{itemTitle(data.item)}
	</a>

	<PageHeader title="Edit announcement" description="Change the fields, then save the changes." />

	<Card.Root>
		<Card.Content>
			<form method="POST" use:enhance novalidate class="grid gap-6">
				{#if $message}
					<div role="alert" class="border-destructive/50 text-destructive flex items-start gap-2 rounded-lg border px-3 py-2 text-sm">
						<CircleAlertIcon aria-hidden="true" class="mt-0.5 size-4 shrink-0" />
						<p>{$message}</p>
					</div>
				{/if}
				<Fields {form} />
				<div class="flex flex-wrap gap-2">
					<Button type="submit" disabled={$submitting}>
						{#if $submitting}<LoaderCircleIcon aria-hidden="true" class="animate-spin" />{/if}
						Save changes
					</Button>
					<Button href="/announcements/{data.item.id}" variant="outline">Cancel</Button>
				</div>
			</form>
		</Card.Content>
	</Card.Root>
</div>
