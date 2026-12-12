<script lang="ts">
	import CheckIcon from '@lucide/svelte/icons/check';
	import UsersIcon from '@lucide/svelte/icons/users';
	import * as DropdownMenu from '#lib/components/ui/dropdown-menu/index.js';
	import { switchTenant } from '#lib/auth.js';
	import { announceSessionChange } from '#lib/session-watch.js';
	import { session } from '#lib/session.svelte.js';

	// The tenants of the user in the order of the session answer, and the active one (ADR 0043
	// section 14.4). The Go API checks the membership again on the switch.
	const tenants = $derived(session.data.tenants);
	const active = $derived(session.data.tenant);
	const activeRole = $derived(tenants.find((tenant) => tenant.id === active?.id)?.role);
	let switching = $state(false);
	let message: string | undefined = $state();

	// choose switches the session to another tenant. A success loads the document again at home, so
	// no page, draft, or stream of the old tenant stays. The other tabs read the session again. A
	// failure shows its reason in the menu, and the menu stays open.
	async function choose(event: Event, id: number) {
		event.preventDefault();
		if (switching || id === active?.id) return;
		switching = true;
		message = undefined;
		const result = await switchTenant(globalThis.fetch, id);
		if (result.ok) {
			announceSessionChange();
			return;
		}
		message = result.message;
		switching = false;
	}
</script>

{#if tenants.length > 1}
	<DropdownMenu.Group>
		<DropdownMenu.Label class="text-muted-foreground text-xs font-medium">Tenant</DropdownMenu.Label>
		{#each tenants as tenant (tenant.id)}
			<DropdownMenu.Item
				disabled={switching}
				aria-current={tenant.id === active?.id ? 'true' : undefined}
				onSelect={(event) => void choose(event, tenant.id)}
			>
				<CheckIcon aria-hidden="true" class={tenant.id === active?.id ? '' : 'invisible'} />
				<span class="min-w-0 flex-1 truncate">{tenant.name}</span>
				<span class="text-muted-foreground text-xs">{tenant.role}</span>
			</DropdownMenu.Item>
		{/each}
	</DropdownMenu.Group>
{:else if active}
	<DropdownMenu.Label class="flex items-center gap-2 font-normal">
		<span class="min-w-0 flex-1 truncate">{active.name}</span>
		{#if activeRole}<span class="text-muted-foreground text-xs">{activeRole}</span>{/if}
	</DropdownMenu.Label>
{/if}
{#if message}
	<p role="alert" class="text-destructive px-2 py-1 text-sm" data-testid="tenant-switch-error">{message}</p>
{/if}
<DropdownMenu.Item>
	{#snippet child({ props })}
		<a {...props} href="/settings/team">
			<UsersIcon aria-hidden="true" />
			Team
		</a>
	{/snippet}
</DropdownMenu.Item>
