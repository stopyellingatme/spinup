<script lang="ts">
	import { invalidate } from '$app/navigation';
	import { untrack } from 'svelte';
	import { toast } from 'svelte-sonner';
	import { SESSION_DEP } from '#lib/auth.js';
	import PageHeader from '#lib/components/app/page-header.svelte';
	import * as AlertDialog from '#lib/components/ui/alert-dialog/index.js';
	import { Badge } from '#lib/components/ui/badge/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import * as Card from '#lib/components/ui/card/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import * as Table from '#lib/components/ui/table/index.js';
	import { home } from '#lib/nav.gen.js';
	import { announceSessionChange } from '#lib/session-watch.js';
	import { leaveSession, session } from '#lib/session.svelte.js';
	import {
		deleteInvitation,
		invite,
		NO_INVITATION_MAIL,
		removeMember,
		renameTenant,
		setMemberRole,
		TEAM_DEP,
		teamMessage,
		teamView,
		type Invitation,
		type Member,
		type TeamResult
	} from '#lib/team.js';
	import type { PageProps } from './$types';

	let { data }: PageProps = $props();
	// The parts of the page come from GET /api/tenant/members. The Go API checks each write again.
	const view = $derived(teamView(data.team));
	const me = $derived(data.user?.id);

	// Dates show in UTC, so every browser shows the same text.
	function day(value: string): string {
		return new Date(value).toISOString().slice(0, 10);
	}

	// The controls that wait for the API, and the message of the last failure next to each control.
	let pending: Record<string, true> = $state({});
	let messages: Record<string, string> = $state({});

	// act runs one call for the control key. The control waits while its call runs. A call that ends
	// after a sign-out or a departure changes nothing. A failure shows its message next to the control.
	async function act<T>(key: string, call: () => Promise<TeamResult<T>>, done: (data: T) => Promise<void> | void) {
		if (pending[key]) return false;
		const started = session.generation;
		pending[key] = true;
		delete messages[key];
		try {
			const result = await call();
			if (started !== session.generation) return false;
			if (!result.ok) {
				messages[key] = teamMessage(result.errors);
				return false;
			}
			await done(result.data);
			return true;
		} finally {
			delete pending[key];
		}
	}

	// The rename form starts with the name of the active tenant.
	let name = $state(untrack(() => data.tenant?.name ?? ''));
	async function rename(event: SubmitEvent) {
		event.preventDefault();
		await act('rename', () => renameTenant(fetch, name), async (tenant) => {
			name = tenant.name;
			toast.success('Tenant renamed.');
			// The tenant switcher reads the name from the session.
			await invalidate(SESSION_DEP);
		});
	}

	// A change of the own role is a change of identity: the session read then loads the document again.
	async function changeRole(member: Member, select: HTMLSelectElement) {
		const role = select.value;
		const changed = await act(`role:${member.user_id}`, () => setMemberRole(fetch, member.user_id, role), async () => {
			toast.success(`${member.email} has the role ${role}.`);
			await invalidate(member.user_id === me ? SESSION_DEP : TEAM_DEP);
		});
		if (!changed) select.value = member.role;
	}

	// The member that the remove dialog asks about. It stays set while the dialog closes.
	let target = $state<Member | null>(null);
	let confirming = $state(false);
	const leaving = $derived(target !== null && target.user_id === me);
	const removing = $derived(target !== null && pending[`remove:${target.user_id}`] === true);

	function confirmRemove(member: Member) {
		target = member;
		confirming = true;
	}

	// A member leaves with the own user ID. After a leave the document goes home, so no page of the
	// tenant stays. The next request of the session has no membership in it.
	async function remove(event: SubmitEvent) {
		event.preventDefault();
		const member = target;
		if (!member) return;
		const own = member.user_id === me;
		try {
			await act(`remove:${member.user_id}`, () => removeMember(fetch, member.user_id), async () => {
				if (own) {
					announceSessionChange();
					leaveSession(home);
					return;
				}
				toast.success(`${member.email} is no longer a member.`);
				await invalidate(TEAM_DEP);
			});
		} finally {
			confirming = false;
		}
	}

	// The invite form. An empty role gives the default role of the app.
	let email = $state('');
	let inviteRole = $state('');
	async function send(event: SubmitEvent) {
		event.preventDefault();
		await act('invite', () => invite(fetch, email, inviteRole), async (sent) => {
			email = '';
			inviteRole = '';
			toast.success(`Invitation sent to ${sent.email}.`);
			await invalidate(TEAM_DEP);
		});
	}

	async function withdraw(invitation: Invitation) {
		await act(`invitation:${invitation.id}`, () => deleteInvitation(fetch, invitation.id), async () => {
			toast.success(`The invitation of ${invitation.email} is deleted.`);
			await invalidate(TEAM_DEP);
		});
	}
</script>

<svelte:head>
	<title>Team</title>
</svelte:head>

<PageHeader title="Team" description="The members of {data.tenant?.name ?? 'this tenant'} and their roles." />

<div class="grid gap-6">
	{#if view.manage}
		<Card.Root>
			<Card.Header>
				<Card.Title>Tenant name</Card.Title>
			</Card.Header>
			<Card.Content>
				<form method="POST" onsubmit={rename} class="flex max-w-xl flex-wrap items-end gap-2">
					<div class="grid min-w-0 flex-1 gap-2">
						<label for="tenant-name" class="text-sm font-medium">Name</label>
						<Input
							id="tenant-name"
							name="name"
							required
							maxlength={254}
							bind:value={name}
							aria-invalid={messages.rename ? true : undefined}
							aria-describedby={messages.rename ? 'tenant-name-error' : undefined}
						/>
					</div>
					<Button type="submit" disabled={pending.rename === true}>Save</Button>
				</form>
				{#if messages.rename}
					<p role="alert" id="tenant-name-error" class="text-destructive mt-2 text-sm">{messages.rename}</p>
				{/if}
			</Card.Content>
		</Card.Root>
	{/if}

	<Card.Root>
		<Card.Header>
			<Card.Title>Members</Card.Title>
			<Card.Description>{data.team.members.length} members. Each member can leave this tenant.</Card.Description>
		</Card.Header>
		<Card.Content>
			<div class="overflow-x-auto">
				<Table.Root>
					<Table.Header>
						<Table.Row>
							<Table.Head>Email</Table.Head>
							<Table.Head>Role</Table.Head>
							<Table.Head>Member since</Table.Head>
							<Table.Head class="text-right"><span class="sr-only">Actions</span></Table.Head>
						</Table.Row>
					</Table.Header>
					<Table.Body>
						{#each data.team.members as member (member.user_id)}
							<Table.Row>
								<Table.Cell class="font-medium">
									{member.email}
									{#if member.user_id === me}<Badge variant="secondary">you</Badge>{/if}
								</Table.Cell>
								<Table.Cell>
									{#if view.manage}
										<select
											aria-label="The role of {member.email}"
											class="border-input dark:bg-input/30 h-8 rounded-lg border bg-transparent px-2.5 text-sm"
											value={member.role}
											disabled={pending[`role:${member.user_id}`] === true}
											onchange={(event) => void changeRole(member, event.currentTarget)}
										>
											{#each data.team.roles as option (option)}
												<option value={option}>{option}</option>
											{/each}
										</select>
									{:else}
										<Badge variant="outline">{member.role}</Badge>
									{/if}
									{#if messages[`role:${member.user_id}`]}
										<p role="alert" class="text-destructive text-sm">{messages[`role:${member.user_id}`]}</p>
									{/if}
								</Table.Cell>
								<Table.Cell>{day(member.created_at)}</Table.Cell>
								<Table.Cell class="text-right">
									{#if member.user_id === me}
										<Button type="button" variant="outline" size="sm" onclick={() => confirmRemove(member)}>Leave</Button>
									{:else if view.manage}
										<Button type="button" variant="outline" size="sm" onclick={() => confirmRemove(member)}>
											Remove<span class="sr-only"> {member.email}</span>
										</Button>
									{/if}
									{#if messages[`remove:${member.user_id}`]}
										<p role="alert" class="text-destructive text-sm">{messages[`remove:${member.user_id}`]}</p>
									{/if}
								</Table.Cell>
							</Table.Row>
						{/each}
					</Table.Body>
				</Table.Root>
			</div>
		</Card.Content>
	</Card.Root>

	{#if view.invitations}
		<Card.Root>
			<Card.Header>
				<Card.Title>Open invitations</Card.Title>
				<Card.Description>An invitation link works once, for 7 days. A deleted invitation stops its link.</Card.Description>
			</Card.Header>
			<Card.Content class="grid gap-4">
				{#if data.invitations.length === 0}
					<p class="text-muted-foreground text-sm">No invitation is open.</p>
				{:else}
					<div class="overflow-x-auto">
						<Table.Root>
							<Table.Header>
								<Table.Row>
									<Table.Head>Email</Table.Head>
									<Table.Head>Role</Table.Head>
									<Table.Head>Expires</Table.Head>
									<Table.Head class="text-right"><span class="sr-only">Actions</span></Table.Head>
								</Table.Row>
							</Table.Header>
							<Table.Body>
								{#each data.invitations as invitation (invitation.id)}
									<Table.Row>
										<Table.Cell class="font-medium">{invitation.email}</Table.Cell>
										<Table.Cell><Badge variant="outline">{invitation.role}</Badge></Table.Cell>
										<Table.Cell>{day(invitation.expires_at)}</Table.Cell>
										<Table.Cell class="text-right">
											<Button
												type="button"
												variant="outline"
												size="sm"
												disabled={pending[`invitation:${invitation.id}`] === true}
												onclick={() => void withdraw(invitation)}
											>
												Delete<span class="sr-only"> the invitation of {invitation.email}</span>
											</Button>
											{#if messages[`invitation:${invitation.id}`]}
												<p role="alert" class="text-destructive text-sm">{messages[`invitation:${invitation.id}`]}</p>
											{/if}
										</Table.Cell>
									</Table.Row>
								{/each}
							</Table.Body>
						</Table.Root>
					</div>
				{/if}

				{#if view.inviteForm}
					<form method="POST" onsubmit={send} class="grid max-w-xl gap-4">
						{#if messages.invite}
							<p role="alert" class="text-destructive text-sm">{messages.invite}</p>
						{/if}
						<div class="grid gap-2">
							<label for="invite-email" class="text-sm font-medium">Email</label>
							<Input id="invite-email" name="email" type="email" autocomplete="off" required bind:value={email} />
						</div>
						<div class="grid gap-2">
							<label for="invite-role" class="text-sm font-medium">Role</label>
							<select
								id="invite-role"
								name="role"
								class="border-input dark:bg-input/30 h-8 rounded-lg border bg-transparent px-2.5 text-sm"
								bind:value={inviteRole}
							>
								<option value="">The default role</option>
								{#each data.team.roles as option (option)}
									<option value={option}>{option}</option>
								{/each}
							</select>
						</div>
						<div>
							<Button type="submit" disabled={pending.invite === true}>Send the invitation</Button>
						</div>
					</form>
				{:else if view.noMail}
					<p class="text-muted-foreground text-sm" data-testid="no-invitation-mail">{NO_INVITATION_MAIL}</p>
				{/if}
			</Card.Content>
		</Card.Root>
	{/if}
</div>

<AlertDialog.Root bind:open={confirming}>
	<AlertDialog.Content>
		<form method="POST" onsubmit={remove} class="grid gap-4">
			<AlertDialog.Header>
				<AlertDialog.Title>{leaving ? 'Leave this tenant?' : 'Remove this member?'}</AlertDialog.Title>
				<AlertDialog.Description>
					{#if leaving}
						You lose the access to {data.tenant?.name ?? 'this tenant'} at once. An admin can invite you again.
					{:else}
						{target?.email} loses the access to {data.tenant?.name ?? 'this tenant'} at once.
					{/if}
				</AlertDialog.Description>
			</AlertDialog.Header>
			<AlertDialog.Footer>
				<AlertDialog.Cancel type="button" disabled={removing}>Cancel</AlertDialog.Cancel>
				<Button type="submit" variant="destructive" disabled={removing}>{leaving ? 'Leave' : 'Remove'}</Button>
			</AlertDialog.Footer>
		</form>
	</AlertDialog.Content>
</AlertDialog.Root>
