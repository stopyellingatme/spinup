<script lang="ts">
	import { invalidateAll } from '$app/navigation';
	import { canMark, lifecycleRequest } from '#lib/tenant-lifecycle.js';
	import { session } from '#lib/session.svelte.js';
	import { recheckSession } from '#lib/session-watch.js';
	import PageHeader from '#lib/components/app/page-header.svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import type { PageProps } from './$types';

	let { data }: PageProps = $props();
	let name = $state('');
	let reason = $state('');
	let pending = $state(false);
	let message = $state('');
	async function send(path: string, body?: unknown) {
		if (pending) return;
		pending = true;
		message = '';
		try {
			const result = await lifecycleRequest(globalThis.fetch, path, 'POST', body);
			if (!result.ok) { message = result.message; return; }
			recheckSession();
			await invalidateAll();
		} catch {
			message = 'The page could not refresh because the API failed.\nTry: reload the page.';
		} finally { pending = false; }
	}
</script>

<svelte:head><title>Tenant data</title></svelte:head>
<PageHeader title="Tenant data" description="Export the data or request removal of this tenant." />
{#if message}<p role="alert" class="text-destructive my-4 whitespace-pre-line">{message}</p>{/if}
<section aria-labelledby="export-title" class="my-6 space-y-3 rounded-md border p-4">
	<h2 id="export-title" class="text-lg font-semibold">Export</h2>
	<Button disabled={pending || data.exports.some((item) => item.state === 'queued' || item.state === 'running')} onclick={() => send('/api/tenant/exports')}>Export the data</Button>
	<Button variant="outline" disabled={pending} onclick={() => invalidateAll()}>Refresh the list</Button>
	<ul class="space-y-2">
		{#each data.exports as item (item.id)}
			<li>
				Export #{item.id}: {item.state}. Expires {new Date(item.expires_at).toISOString().slice(0, 10)}.
				{#if item.state === 'ready'}<a class="underline" href={`/api/tenant/exports/${item.id}/download`}>Download</a>{/if}
				{#if item.error}<p role="alert" class="text-destructive whitespace-pre-line">{item.error}</p>{/if}
			</li>
		{/each}
	</ul>
</section>
<section aria-labelledby="delete-title" class="my-6 space-y-3 rounded-md border p-4">
	<h2 id="delete-title" class="text-lg font-semibold">Delete this tenant</h2>
	<p>The default wait is 14 days. The server uses TENANT_DELETE_WAIT_DAYS and returns the removal date after confirmation.</p>
	{#if session.data.delete_after}<p>Removal date: {new Date(session.data.delete_after).toISOString().slice(0, 10)}.</p>{/if}
	<form class="space-y-3" onsubmit={(event) => { event.preventDefault(); void send('/api/tenant/delete', { name, reason }); }}>
		<label for="delete-name" class="block space-y-1">Type the exact tenant name: {data.tenant?.name}
			<Input id="delete-name" bind:value={name} disabled={pending} required autocomplete="off" />
		</label>
		<label for="delete-reason" class="block space-y-1">Reason
			<Input id="delete-reason" bind:value={reason} disabled={pending} required minlength={10} maxlength={500} />
		</label>
		<Button type="submit" variant="destructive" disabled={pending || session.data.tenant_state !== 'active' || !canMark(data.tenant?.name ?? '', name, reason)}>Mark for removal</Button>
	</form>
</section>
