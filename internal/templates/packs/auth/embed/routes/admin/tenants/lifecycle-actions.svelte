<script lang="ts">
	import { invalidateAll } from '$app/navigation';
	import { lifecycleRequest } from '#lib/tenant-lifecycle.js';
	import { session } from '#lib/session.svelte.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import type { TenantRow } from './+page.js';
	let { tenant }: { tenant: TenantRow } = $props();
	let reason = $state('');
	let pending = $state(false);
	let message = $state('');
	async function change(method: 'POST' | 'DELETE') {
		if (pending) return;
		pending = true;
		message = '';
		try {
			const result = await lifecycleRequest(globalThis.fetch, `/api/admin/tenants/${tenant.id}/delete`, method, method === 'POST' ? { reason } : undefined);
			if (!result.ok) { message = result.message; return; }
			await invalidateAll();
		} catch {
			message = 'The tenant list could not refresh because the API failed.\nTry: reload the page.';
		} finally { pending = false; }
	}
</script>

{#if !session.data.entry && tenant.state !== 'removing'}
	<form class="mt-2 flex flex-wrap items-end gap-2" onsubmit={(event) => { event.preventDefault(); void change(tenant.state === 'active' ? 'POST' : 'DELETE'); }}>
		{#if tenant.state === 'active'}
			<label for={`reason-${tenant.id}`}>Removal reason
				<Input id={`reason-${tenant.id}`} bind:value={reason} required minlength={10} maxlength={500} disabled={pending} />
			</label>
		{/if}
		<Button type="submit" size="sm" variant="outline" disabled={pending || (tenant.state === 'active' && (Array.from(reason.trim()).length < 10 || Array.from(reason.trim()).length > 500))}>
			{tenant.state === 'active' ? 'Mark for removal' : 'Cancel the removal'}
		</Button>
	</form>
	{#if tenant.delete_after}<p class="text-sm">Removal: {new Date(tenant.delete_after).toISOString().slice(0, 10)}</p>{/if}
	{#if message}<p role="alert" class="text-destructive whitespace-pre-line">{message}</p>{/if}
{/if}
