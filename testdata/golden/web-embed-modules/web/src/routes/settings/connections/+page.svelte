<script lang="ts">
	import { untrack } from 'svelte';
	import { goto, invalidate } from '$app/navigation';
	import { page } from '$app/state';
	import LoaderCircleIcon from '@lucide/svelte/icons/loader-circle';
	import { toast } from 'svelte-sonner';
	import {
		CONNECT_DEP,
		authorizeURL,
		providerLabel,
		readReturn,
		reasonText,
		removeConnection,
		removeText,
		returnParams,
		startConnection,
		type Connection,
		type ConnectionStatus,
		type ReturnNotice
	} from '#lib/connect.js';
	import { session } from '#lib/session.svelte.js';
	import PageHeader from '#lib/components/app/page-header.svelte';
	import * as AlertDialog from '#lib/components/ui/alert-dialog/index.js';
	import { Badge } from '#lib/components/ui/badge/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import * as Card from '#lib/components/ui/card/index.js';
	import * as Table from '#lib/components/ui/table/index.js';
	import type { PageProps } from './$types';

	let { data }: PageProps = $props();

	const providers = $derived(data.list.providers);
	const connections = $derived(data.list.connections);

	// Dates show in UTC, so every browser shows the same text.
	function when(value: string): string {
		const iso = new Date(value).toISOString();
		return `${iso.slice(0, 10)} ${iso.slice(11, 16)} UTC`;
	}

	function variant(status: ConnectionStatus): 'default' | 'secondary' | 'destructive' | 'outline' {
		if (status === 'active') return 'secondary';
		if (status === 'needs_reconnect') return 'destructive';
		return 'outline';
	}

	const statusText: Record<ConnectionStatus, string> = {
		active: 'Active',
		needs_reconnect: 'Needs a new connection',
		revoked: 'Removed'
	};

	// The provider whose flow starts. The button stays disabled while the browser leaves the page.
	let starting = $state<string | null>(null);
	let failed: string | undefined = $state();

	// The Go API answers with the authorize address of the provider, which is another origin. The page
	// sends the request with fetch and then opens that address (ADR 0049 section 11.3).
	async function connect(provider: string) {
		if (starting !== null) return;
		const started = session.generation;
		starting = provider;
		failed = undefined;
		const result = await startConnection(fetch, provider);
		// A sign-out or a departure started during the call: the answer belongs to the old session.
		if (started !== session.generation) {
			starting = null;
			return;
		}
		if (!result.ok) {
			starting = null;
			failed = result.message;
			return;
		}
		const target = authorizeURL(result.data.url);
		if (target === null) {
			starting = null;
			failed = 'The address of the provider is not valid. Try: connect again.';
			return;
		}
		location.href = target;
	}

	// The provider returns through the API to this page with connected or connect_error in the query.
	// The page shows the fixed text, and it removes the parameters from the address without a new load.
	let notice: ReturnNotice = $state(null);

	$effect(() => {
		const params = page.url.searchParams;
		if (!returnParams.some((name) => params.has(name))) return;
		untrack(() => {
			notice = readReturn(params, providers);
			const url = new URL(page.url.href);
			for (const name of returnParams) url.searchParams.delete(name);
			void goto(url, { replace: true, shallow: true, state: page.state });
		});
	});

	// The connection that the removal dialog asks about. It stays set while the dialog closes.
	let target = $state<Connection | null>(null);
	let confirming = $state(false);
	let removing = $state(false);
	let removeError: string | undefined = $state();

	function confirmRemove(connection: Connection) {
		target = connection;
		removeError = undefined;
		confirming = true;
	}

	async function remove(event: SubmitEvent) {
		event.preventDefault();
		if (!target || removing) return;
		const started = session.generation;
		removing = true;
		try {
			const result = await removeConnection(fetch, target.id);
			if (started !== session.generation) return;
			if (!result.ok) {
				removeError = result.message;
				return;
			}
			removeError = undefined;
			const text = removeText(result.data);
			if (result.data.deleted && result.data.revoke === 'done') {
				toast.success(text);
			} else {
				notice = { kind: 'error', text };
			}
			await invalidate(CONNECT_DEP);
		} finally {
			removing = false;
			confirming = false;
		}
	}
</script>

<svelte:head>
	<title>Connections</title>
</svelte:head>
<svelte:window onpageshow={(event) => { if (event.persisted) starting = null; }} />

<div class="mx-auto grid w-full max-w-4xl gap-6">
	<PageHeader
		title="Connections"
		description="Connect the outside accounts of the team. The app keeps the access sealed and never shows it."
	/>

	{#if notice}
		<p role={notice.kind === 'error' ? 'alert' : 'status'} class={notice.kind === 'error' ? 'text-destructive' : ''}>
			{notice.text}
		</p>
	{/if}
	{#if failed}<p role="alert" class="text-destructive">{failed}</p>{/if}
	{#if removeError}<p role="alert" class="text-destructive">{removeError}</p>{/if}

	{#if providers.length === 0}
		<Card.Root>
			<Card.Content class="text-muted-foreground py-8 text-center text-sm">
				The app has no outside service to connect yet.
			</Card.Content>
		</Card.Root>
	{:else}
		<div class="grid gap-4 sm:grid-cols-2">
			{#each providers as provider (provider)}
				<Card.Root>
					<Card.Header><Card.Title>{providerLabel(provider)}</Card.Title></Card.Header>
					<Card.Content>
						<Button type="button" disabled={starting !== null} onclick={() => connect(provider)}>
							{#if starting === provider}<LoaderCircleIcon aria-hidden="true" class="animate-spin" />{/if}
							Connect<span class="sr-only"> {providerLabel(provider)}</span>
						</Button>
					</Card.Content>
				</Card.Root>
			{/each}
		</div>
	{/if}

	{#if connections.length > 0}
		<Card.Root>
			<Card.Content class="pt-6">
				<Table.Root>
					<Table.Header>
						<Table.Row>
							<Table.Head>Provider</Table.Head>
							<Table.Head>Account</Table.Head>
							<Table.Head>Status</Table.Head>
							<Table.Head>Connected</Table.Head>
							<Table.Head><span class="sr-only">Actions</span></Table.Head>
						</Table.Row>
					</Table.Header>
					<Table.Body>
						{#each connections as connection (connection.id)}
							<Table.Row>
								<Table.Cell>{providerLabel(connection.provider)}</Table.Cell>
								<Table.Cell>{connection.account_label || '-'}</Table.Cell>
								<Table.Cell>
									<Badge variant={variant(connection.status)}>{statusText[connection.status] ?? connection.status}</Badge>
									{#if connection.status === 'needs_reconnect'}
										<span class="text-muted-foreground block text-xs">{reasonText(connection.reason)}</span>
									{/if}
								</Table.Cell>
								<Table.Cell>{when(connection.created_at)}</Table.Cell>
								<Table.Cell class="text-right">
									<div class="flex justify-end gap-2">
										{#if connection.status === 'needs_reconnect' && providers.includes(connection.provider)}
											<Button
												type="button"
												variant="outline"
												size="sm"
												disabled={starting !== null}
												onclick={() => connect(connection.provider)}
											>
												Connect again<span class="sr-only"> {providerLabel(connection.provider)}</span>
											</Button>
										{/if}
										<Button
											type="button"
											variant="outline"
											size="sm"
											disabled={removing && target?.id === connection.id}
											onclick={() => confirmRemove(connection)}
										>
											Remove<span class="sr-only"> {providerLabel(connection.provider)} {connection.account_label}</span>
										</Button>
									</div>
								</Table.Cell>
							</Table.Row>
						{/each}
					</Table.Body>
				</Table.Root>
			</Card.Content>
		</Card.Root>
	{/if}
</div>

<AlertDialog.Root bind:open={confirming}>
	<AlertDialog.Content>
		<form method="POST" onsubmit={remove} class="grid gap-4">
			<AlertDialog.Header>
				<AlertDialog.Title>Remove this connection?</AlertDialog.Title>
				<AlertDialog.Description>
					The app stops its access to {target ? providerLabel(target.provider) : ''}
					{target?.account_label || ''}, and it asks the provider to end the access.
				</AlertDialog.Description>
			</AlertDialog.Header>
			<AlertDialog.Footer>
				<AlertDialog.Cancel type="button" disabled={removing}>Cancel</AlertDialog.Cancel>
				<Button type="submit" variant="destructive" disabled={removing}>
					{#if removing}<LoaderCircleIcon aria-hidden="true" class="animate-spin" />{/if}
					Remove
				</Button>
			</AlertDialog.Footer>
		</form>
	</AlertDialog.Content>
</AlertDialog.Root>
