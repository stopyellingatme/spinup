<script lang="ts">
	import { checkout, redirectTo, type BillingErrors } from '#lib/billing.js';
	import { session } from '#lib/session.svelte.js';
	import PageHeader from '#lib/components/app/page-header.svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import * as Card from '#lib/components/ui/card/index.js';
	import type { PageProps } from './$types';

	let { data }: PageProps = $props();
	let submitting = $state(false);
	// The message of the last failed checkout, and the field error of the price.
	let failed: { message?: string; price?: string } | undefined = $state();

	function amount(value: number, currency: string): string {
		const formatter = new Intl.NumberFormat('en', { style: 'currency', currency });
		const digits = formatter.resolvedOptions().maximumFractionDigits ?? 2;
		return formatter.format(value / 10 ** digits);
	}

	function fail(errors: BillingErrors) {
		const price = errors.fields.price;
		const others = Object.entries(errors.fields).filter(([field]) => field !== 'price');
		const message = errors.form ?? (others.length > 0 ? others.map(([, text]) => text).join(' ') : undefined);
		failed = { message, price };
	}

	// The Go API answers with the address of the Stripe page, which is another origin. The CSP has
	// form-action 'self', so the page never posts a form to Stripe. It sends the request with fetch
	// and then opens the Stripe page. The button stays disabled while the browser leaves the page.
	async function subscribe(lookupKey: string) {
		if (submitting) return;
		const started = session.generation;
		submitting = true;
		failed = undefined;
		const result = await checkout(fetch, lookupKey);
		// A sign-out or a departure started during the call: the answer belongs to the old session.
		if (started !== session.generation) {
			submitting = false;
			return;
		}
		if (!result.ok) {
			submitting = false;
			fail(result.errors);
			return;
		}
		if (!redirectTo(result.data.url)) {
			submitting = false;
			failed = { message: 'The payment page address is not valid.' };
		}
	}
</script>

<svelte:head><title>Pricing</title></svelte:head>
<svelte:window onpageshow={(event) => { if (event.persisted) submitting = false; }} />

<div class="mx-auto grid w-full max-w-5xl gap-6">
	<PageHeader title="Pricing" description="Select a plan. Stripe handles your payment details." />
	{#if failed?.message}<p role="alert" class="text-destructive">{failed.message}</p>{/if}
	{#if failed?.price}<p role="alert" class="text-destructive">{failed.price}</p>{/if}
	<div class="grid gap-6 md:grid-cols-2 xl:grid-cols-3">
		{#each data.plans as plan (plan.name)}
			<Card.Root>
				<Card.Header><Card.Title>{plan.name}</Card.Title></Card.Header>
				<Card.Content class="grid gap-4">
					{#if plan.features.length > 0}
						<ul class="list-inside list-disc text-sm">
							{#each plan.features as feature (feature)}<li>{feature}</li>{/each}
						</ul>
					{/if}
					{#if plan.prices.length === 0}
						<p class="text-muted-foreground text-sm">No paid price is available for this plan.</p>
					{/if}
					{#each plan.prices as price (price.lookup_key)}
						<div class="grid gap-2">
							<p class="font-medium">{price.product_name}</p>
							<p class="text-sm">{amount(price.unit_amount, price.currency)} / {price.interval_count} {price.interval}</p>
							{#if price.usage_type === 'metered'}<p class="text-muted-foreground text-sm">The charge depends on your API key usage.</p>{/if}
							{#if price.usage_type === 'metered' && plan.prices.some((other) => other.usage_type !== 'metered')}
								<p class="text-muted-foreground text-sm">This charge is included when you subscribe to the plan.</p>
							{:else if data.user && data.billing && !data.billing.can_manage}
								<p class="text-muted-foreground text-sm">Ask an admin of the team to subscribe.</p>
							{:else if data.user}
								<div>
									<Button type="button" disabled={submitting} onclick={() => subscribe(price.lookup_key)}>Subscribe to {plan.name}</Button>
								</div>
							{:else}
								<Button href="/login?redirectTo=%2Fpricing">Sign in to subscribe</Button>
							{/if}
						</div>
					{/each}
				</Card.Content>
			</Card.Root>
		{/each}
	</div>
	{#if data.user}<a href="/settings/billing" class="text-sm underline">Manage billing</a>{/if}
</div>
