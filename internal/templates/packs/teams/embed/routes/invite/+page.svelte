<script lang="ts">
	import { untrack } from 'svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import * as Card from '#lib/components/ui/card/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import { home } from '#lib/nav.gen.js';
	import { announceSessionChange } from '#lib/session-watch.js';
	import { leaveSession, session } from '#lib/session.svelte.js';
	import { signOut } from '#lib/sign-out.js';
	import {
		acceptInvitation,
		INVITE_INVALID,
		INVITE_OTHER_EMAIL,
		INVITE_SIGN_IN,
		inviteState,
		teamMessage,
		type AcceptFailure
	} from '#lib/team.js';
	import type { PageProps } from './$types';

	let { data }: PageProps = $props();
	// The load took the token from the fragment of the mail link. It stays in memory only.
	const token = $derived(data.token);
	const info = $derived(data.lookup?.ok ? data.lookup.data : null);
	// A failed accept can move the page to another state, with the message of the API.
	let failed = $state<{ step: AcceptFailure; message: string } | null>(null);
	const step = $derived(failed?.step ?? inviteState(data.token, data.lookup, data.user));
	const lookupMessage = $derived(data.lookup && !data.lookup.ok ? teamMessage(data.lookup.errors) : INVITE_INVALID);
	let password = $state('');
	let passwordError = $state<string | undefined>();
	let accepting = $state(false);

	// A second invitation link can arrive while the page shows. The page then starts again.
	let shownToken = untrack(() => data.token);
	$effect.pre(() => {
		const next = data.token;
		if (next === shownToken) return;
		shownToken = next;
		failed = null;
		password = '';
		passwordError = undefined;
	});

	// accept joins the tenant. After a success the session is in the tenant of the invitation: the
	// other tabs read the session again, and the document goes home.
	async function accept(event: SubmitEvent) {
		event.preventDefault();
		if (accepting || token === null) return;
		const started = session.generation;
		accepting = true;
		try {
			const result = await acceptInvitation(fetch, token, step === 'password' ? password : undefined);
			if (started !== session.generation) return;
			if (result.ok) {
				announceSessionChange();
				leaveSession(home);
				return;
			}
			if (result.state === 'password') {
				passwordError = result.errors.fields.password ?? teamMessage(result.errors);
				return;
			}
			failed = { step: result.state, message: teamMessage(result.errors) };
		} finally {
			accepting = false;
		}
	}
</script>

<svelte:head><title>Accept an invitation</title><meta name="referrer" content="no-referrer" /></svelte:head>

<section class="mx-auto grid w-full max-w-md gap-4">
	<Card.Root>
		<Card.Header>
			<Card.Title><h1 class="text-xl font-semibold tracking-tight">Accept an invitation</h1></Card.Title>
			{#if info && step !== 'invalid' && step !== 'error'}
				<Card.Description>
					{info.email} is invited to {info.tenant_name} with the role {info.role}.
				</Card.Description>
			{/if}
		</Card.Header>
		<Card.Content class="grid gap-4">
			{#if step === 'invalid'}
				<p role="alert" data-testid="form-error">{failed?.message ?? INVITE_INVALID}</p>
			{:else if step === 'error'}
				<p role="alert" data-testid="form-error">{failed?.message ?? lookupMessage}</p>
			{:else if step === 'other-email'}
				<p role="alert" data-testid="form-error">{INVITE_OTHER_EMAIL}</p>
				<div>
					<Button type="button" variant="outline" disabled={session.signingOut} onclick={() => void signOut()}>Sign out</Button>
				</div>
			{:else if step === 'sign-in'}
				<p role="alert" data-testid="form-error">{INVITE_SIGN_IN}</p>
				<p class="text-muted-foreground text-sm">
					The sign-in page does not keep the invitation. After you sign in, open the link in the mail again.
				</p>
				<div>
					<Button href="/login?redirectTo=%2Finvite">Sign in</Button>
				</div>
			{:else if step === 'accept'}
				<form method="POST" onsubmit={accept}>
					<Button type="submit" disabled={accepting}>Join {info?.tenant_name}</Button>
				</form>
			{:else}
				<form method="POST" onsubmit={accept} class="grid gap-4">
					<p class="text-sm">Choose a password for the new account {info?.email}.</p>
					<div class="grid gap-2">
						<label for="password" class="text-sm font-medium">Password</label>
						<Input
							id="password"
							name="password"
							type="password"
							autocomplete="new-password"
							minlength={12}
							maxlength={512}
							required
							bind:value={password}
							aria-invalid={passwordError ? true : undefined}
							aria-describedby={passwordError ? 'password-error' : undefined}
						/>
						{#if passwordError}<p role="alert" id="password-error" class="text-destructive text-sm">{passwordError}</p>{/if}
					</div>
					<div>
						<Button type="submit" disabled={accepting}>Create the account and join</Button>
					</div>
				</form>
			{/if}
		</Card.Content>
	</Card.Root>
</section>
