<script lang="ts">
	import { onDestroy } from 'svelte';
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
	import Fields from '../fields.svelte';
	import { applyFailure, unreachable } from '../form';
	import { schema, toBody } from '../schema';

	// SPA mode: the browser checks the values with the schema, then posts them to the Go API. The
	// field errors of the API problem show at the inputs. A failed request keeps the values.
	const adapter = zod4(schema);
	// A late answer after the user left this page does not open the new note.
	let closed = false;
	onDestroy(() => (closed = true));
	const form = superForm(defaults(adapter), {
		SPA: true,
		id: 'notes-new',
		validators: adapter,
		resetForm: false,
		async onUpdate({ form, cancel }) {
			if (!form.valid) return;
			const result = await api
				.POST('/api/notes', { fetch: observedFetch(fetch), body: toBody(form.data) })
				.catch((err: unknown) => {
					console.error('notes: the create failed:', err);
					return undefined;
				});
			if (closed) {
				// The user left: the answer changes nothing and does not move the user.
				cancel();
				if (result?.data) toast.success('Note created.');
				return;
			}
			if (!result) {
				// The request did not complete. The values stay, and the user can submit again.
				setMessage(form, unreachable, { status: 503 });
				return;
			}
			const { data, error: problem, response } = result;
			if (!data) {
				applyFailure(form, problem, response.status);
				return;
			}
			toast.success('Note created.');
			await goto(`/notes/${data.id}`);
		}
	});
	const { enhance, message, submitting } = form;
</script>

<svelte:head>
	<title>New note</title>
</svelte:head>

<div class="max-w-2xl">
	<a
		href="/notes"
		class="text-muted-foreground hover:text-foreground mb-4 inline-flex items-center gap-1 text-sm underline-offset-4 hover:underline"
	>
		<ArrowLeftIcon aria-hidden="true" class="size-4" />
		Notes
	</a>

	<PageHeader title="New note" description="Fill in the fields, then create the note." />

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
						Create note
					</Button>
					<Button href="/notes" variant="outline">Cancel</Button>
				</div>
			</form>
		</Card.Content>
	</Card.Root>
</div>
