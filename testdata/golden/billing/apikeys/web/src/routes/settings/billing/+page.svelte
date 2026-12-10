<script module lang="ts">
	// The Checkout session ids that this page life posted to the sync. A rerender or a second visit
	// with the same id sends no second POST. A reload starts a new module with an empty set.
	const processed = new Set<string>();
</script>

<script lang="ts">
	import { untrack } from 'svelte';
	import { goto, invalidate } from '$app/navigation';
	import { page } from '$app/state';
	import { BILLING_DEP, portal, redirectTo, syncBilling } from '#lib/billing.js';
	import { session } from '#lib/session.svelte.js';
	import PageHeader from '#lib/components/app/page-header.svelte';
	import { Badge } from '#lib/components/ui/badge/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import * as Card from '#lib/components/ui/card/index.js';
	import type { PageProps } from './$types';

	let { data }: PageProps = $props();
	let submitting = $state(false);
	const billing = $derived(data.billing);
	// The message of the last failed portal request.
	let failed: string | undefined = $state();

	// The Go API answers with the address of the Stripe page, which is another origin. The CSP has
	// form-action 'self', so the page never posts a form to Stripe. It sends the request with fetch
	// and then opens the Stripe page. The button stays disabled while the browser leaves the page.
	async function openPortal() {
		if (submitting) return;
		const started = session.generation;
		submitting = true;
		failed = undefined;
		const result = await portal(fetch);
		// A sign-out or a departure started during the call: the answer belongs to the old session.
		if (started !== session.generation) {
			submitting = false;
			return;
		}
		if (!result.ok) {
			submitting = false;
			failed = result.errors.form ?? Object.values(result.errors.fields).join(' ');
			return;
		}
		if (!redirectTo(result.data.url)) {
			submitting = false;
			failed = 'The payment page address is not valid.';
		}
	}

	// Stripe returns to this page with ?session_id=... after Checkout. The sync is a write, so it runs
	// here and not in the load, which can run again. A server error or a transport failure keeps the
	// parameter in the address, so a retry or a reload can post it again.
	let syncing = $state(false);
	let syncError: string | undefined = $state();
	let retryID: string | undefined = $state();

	// stripSessionID removes the parameter from the address without a new load.
	function stripSessionID() {
		const url = new URL(page.url.href);
		url.searchParams.delete('session_id');
		void goto(url, { replace: true, shallow: true, state: page.state });
	}

	async function sync(id: string) {
		if (id === '') {
			stripSessionID();
			return;
		}
		if (processed.has(id)) return;
		processed.add(id);
		const started = session.generation;
		syncing = true;
		syncError = undefined;
		retryID = undefined;
		try {
			const result = await syncBilling(fetch, id);
			if (started !== session.generation) return;
			if (result.ok) {
				await invalidate(BILLING_DEP);
				stripSessionID();
				return;
			}
			syncError = result.errors.form ?? Object.values(result.errors.fields).join(' ');
			if (result.status >= 500) {
				retryID = id;
				return;
			}
			// A forged or a foreign id: the answer does not change on a retry.
			stripSessionID();
		} finally {
			syncing = false;
		}
	}

	function retry() {
		if (retryID === undefined) return;
		const id = retryID;
		processed.delete(id);
		void sync(id);
	}

	// Only a member with the admin role can sync. For another member the page removes the parameter.
	$effect(() => {
		const id = page.url.searchParams.get('session_id');
		if (id === null) return;
		untrack(() => void sync(billing.can_manage ? id : ''));
	});
</script>

<svelte:head><title>Billing</title></svelte:head>
<svelte:window onpageshow={(event) => { if (event.persisted) submitting = false; }} />

<div class="mx-auto grid w-full max-w-3xl gap-6">
	<PageHeader title="Billing" description="View the plan of the team and manage its subscription with Stripe." />
	{#if syncError}
		<div class="flex flex-wrap items-center gap-3">
			<p role="alert" class="text-destructive">{syncError}</p>
			{#if retryID !== undefined}
				<Button type="button" variant="outline" disabled={syncing} onclick={retry}>Try again</Button>
			{/if}
		</div>
	{/if}
	{#if failed}<p role="alert" class="text-destructive">{failed}</p>{/if}
	<Card.Root>
		<Card.Header><Card.Title>Current plan</Card.Title></Card.Header>
		<Card.Content class="grid gap-4">
			<div class="flex items-center gap-3">
				<p class="text-xl font-semibold">{billing.plan}</p>
				{#if billing.status}<Badge variant="secondary">{billing.status}</Badge>{/if}
			</div>
			{#if billing.current_period_end}
				<p class="text-sm">The current period ends on {billing.current_period_end.slice(0, 10)} (UTC).</p>
			{/if}
			{#if billing.cancel_at_period_end}
				<p class="text-sm">Your subscription will cancel at the end of this period.</p>
			{/if}
			{#if billing.features.length > 0}
				<ul class="list-inside list-disc text-sm">
					{#each billing.features as feature (feature)}<li>{feature}</li>{/each}
				</ul>
			{/if}
			{#if billing.can_manage}
				<div class="flex flex-wrap gap-3">
					<Button href="/pricing" variant="outline">Upgrade</Button>
					{#if billing.has_customer}
						<Button type="button" disabled={submitting} onclick={openPortal}>Manage billing</Button>
					{/if}
				</div>
			{:else}
				<p class="text-muted-foreground text-sm">The plan belongs to the team. Ask an admin of the team to change it.</p>
			{/if}
		</Card.Content>
	</Card.Root>
</div>
