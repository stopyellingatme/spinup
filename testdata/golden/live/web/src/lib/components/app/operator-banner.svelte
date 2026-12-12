<script lang="ts">
	import { onMount } from 'svelte';
	import { changeEntry, entryBanner } from '#lib/operator-entry.js';
	import { leaveSession, session } from '#lib/session.svelte.js';
	import { announceSessionChange, recheckSession } from '#lib/session-watch.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';

	let now = $state(new Date());
	const banner = $derived(entryBanner(session.data.entry, now));
	let editing = $state(false);
	let reason = $state('');
	let minutes = $state(15);
	let pending = $state(false);
	let message = $state('');

	onMount(() => {
		const timer = setInterval(() => {
			now = new Date();
			if (banner?.minutes === 0) recheckSession();
		}, 1000);
		return () => clearInterval(timer);
	});

	async function send(action: 'write' | 'stop' | 'exit') {
		if (pending) return;
		pending = true;
		message = '';
		const result = await changeEntry(globalThis.fetch,
			`/api/admin/entry/${action === 'exit' ? 'exit' : 'write'}`,
			action === 'stop' ? 'DELETE' : 'POST', action === 'write' ? { reason, minutes } : undefined);
		if (result.ok) {
			announceSessionChange();
			if (action === 'exit') { leaveSession('/admin/tenants'); return; }
			editing = false;
			reason = '';
			recheckSession();
		} else message = result.message;
		pending = false;
	}
</script>

{#if banner}
	<section aria-label="Operator entry" class="bg-accent text-accent-foreground border-b px-4 py-3">
		<div class="mx-auto flex max-w-5xl flex-wrap items-center gap-3">
			<strong>{banner.text}</strong>
			<span>{banner.mode}</span>
			<span>{banner.minutes} minutes left</span>
			<Button variant="outline" size="sm" disabled={pending} onclick={() => editing = !editing}>Write mode</Button>
			{#if session.data.entry?.write_until && Date.parse(session.data.entry.write_until) > now.getTime()}
				<Button variant="outline" size="sm" disabled={pending} onclick={() => void send('stop')}>End write mode</Button>
			{/if}
			<Button variant="outline" size="sm" disabled={pending} onclick={() => void send('exit')}>Exit</Button>
		</div>
		{#if editing}
			<form class="mx-auto mt-3 flex max-w-5xl flex-wrap items-end gap-3" onsubmit={(event) => { event.preventDefault(); void send('write'); }}>
				<label class="flex min-w-48 flex-1 flex-col gap-1" for="write-reason">Reason
					<Input id="write-reason" bind:value={reason} required minlength={10} maxlength={500} disabled={pending} />
				</label>
				<label class="flex flex-col gap-1" for="write-minutes">Minutes
					<Input id="write-minutes" type="number" min={1} max={15} bind:value={minutes} required disabled={pending} />
				</label>
				<Button type="submit" disabled={pending}>Start write mode</Button>
			</form>
		{/if}
		{#if message}<p role="alert" class="mx-auto mt-2 max-w-5xl whitespace-pre-line">{message}</p>{/if}
	</section>
{/if}
