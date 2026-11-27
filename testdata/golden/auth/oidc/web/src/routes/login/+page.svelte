<script lang="ts">
	import { Button } from '#lib/components/ui/button/index.js';
	import * as Card from '#lib/components/ui/card/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import { Label } from '#lib/components/ui/label/index.js';
	import type { PageProps } from './$types';
	import OidcButtons from '#lib/components/OidcButtons.svelte';

	import { authForm } from '#lib/auth-form.js';
	import { loginSchema } from './schema';

	let { data }: PageProps = $props();
	// The browser posts to /api/auth/login. The Go API sets the session cookie.
	const { form, errors, message, submitting, enhance } = authForm(loginSchema, '/api/auth/login', () => data.redirectTo);
	const redirectQuery = $derived('?redirectTo=' + encodeURIComponent(data.redirectTo));

	// The session watch of the next document reads this marker. A return from the provider is then
	// a sign-in that the other tabs must hear about. The marker holds no credential.
	function markOidcStart(event: MouseEvent) {
		const link = event.target instanceof Element ? event.target.closest('a[href^="/api/auth/oidc/"]') : null;
		if (!link || event.button !== 0 || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
		try {
			sessionStorage.setItem('spinup:oidc-pending', '1');
		} catch {
			// Storage is not available. The other tabs then learn of the sign-in when they become visible.
		}
	}
</script>

<svelte:head>
	<title>Sign in</title>
</svelte:head>

<Card.Root class="mx-auto w-full max-w-sm">
	<Card.Header>
		<Card.Title>Sign in</Card.Title>
		<Card.Description>Enter your email address and password.</Card.Description>
	</Card.Header>
	<Card.Content>
		<form method="POST" class="grid gap-4" use:enhance>
			{#if $message}
				<p class="text-destructive text-sm" role="alert" data-testid="form-error">{$message}</p>
			{:else if data.rateLimited}
				<p class="text-destructive text-sm" role="alert" data-testid="form-error">
					Too many sign-in attempts. Try again later.
				</p>
			{/if}
			<div class="grid gap-2">
				<Label for="email">Email</Label>
				<Input
					id="email"
					name="email"
					type="email"
					autocomplete="email"
					required
					bind:value={$form.email}
					aria-invalid={$errors.email ? true : undefined}
					aria-describedby={$errors.email ? 'email-error' : undefined}
				/>
				{#if $errors.email}
					<p id="email-error" class="text-destructive text-sm">{$errors.email[0]}</p>
				{/if}
			</div>
			<div class="grid gap-2">
				<Label for="password">Password</Label>
				<Input
					id="password"
					name="password"
					type="password"
					autocomplete="current-password"
					required
					maxlength={512}
					bind:value={$form.password}
					aria-invalid={$errors.password ? true : undefined}
					aria-describedby={$errors.password ? 'password-error' : undefined}
				/>
				{#if $errors.password}
					<p id="password-error" class="text-destructive text-sm">{$errors.password[0]}</p>
				{/if}
			</div>
			<Button type="submit" disabled={$submitting}>Sign in</Button>
		</form>
		<div role="presentation" onclickcapture={markOidcStart}>
			<OidcButtons next={data.redirectTo} />
		</div>
	</Card.Content>
	<Card.Footer class="text-sm">
		<span class="text-muted-foreground">No account?</span>
		<a href={`/register${redirectQuery}`} class="ml-1 font-medium hover:underline">Create one</a>
	</Card.Footer>
</Card.Root>
