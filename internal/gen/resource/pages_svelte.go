package resource

// formMarkup returns the form card of a page, with the label of its submit
// button and the address of its cancel button.
func formMarkup(submit, cancel string) string {
	return `
	<Card.Root>
		<Card.Content>
			<form method="POST" use:enhance novalidate class="grid gap-6">
				{#if $message}
					<div role="alert" class="border-destructive/50 text-destructive flex items-start gap-2 rounded-lg border px-3 py-2 text-sm">
						<CircleAlertIcon aria-hidden="true" class="mt-0.5 size-4 shrink-0" />
						<p>{$message}</p>
					</div>
				{/if}
				<Fields {form} />
				<div class="flex flex-wrap gap-2">
					<Button type="submit" disabled={$submitting}>
						{#if $submitting}<LoaderCircleIcon aria-hidden="true" class="animate-spin" />{/if}
						` + submit + `
					</Button>
					<Button href="` + cancel + `" variant="outline">Cancel</Button>
				</div>
			</form>
		</Card.Content>
	</Card.Root>
</div>
`
}

const fieldsSvelte = `<!-- The inputs of a [[ .Words ]]. The new and edit pages share them. -->
<script lang="ts">
	import type { SuperForm } from 'sveltekit-superforms';
	import Field from '#lib/components/app/field.svelte';
[[- if .Checkbox ]]
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
[[- end ]]
[[- if .Input ]]
	import { Input } from '#lib/components/ui/input/index.js';
[[- end ]]
	import { [[ range .Enums ]][[ .Labels ]], [[ end ]]type Values } from './schema';

	let { form }: { form: SuperForm<Values> } = $props();

	// The stores of the form. A page creates its form once.
	const values = $derived(form.form);
	const errors = $derived(form.errors);
[[- if .Control ]]

	// The look of the Input component, for the native textarea and select elements.
	const control =
		'border-input dark:bg-input/30 focus-visible:border-ring focus-visible:ring-ring/50 aria-invalid:border-destructive aria-invalid:ring-destructive/20 dark:aria-invalid:ring-destructive/40 w-full min-w-0 rounded-lg border bg-transparent px-2.5 py-1 text-base outline-none transition-colors focus-visible:ring-3 aria-invalid:ring-3 md:text-sm';
[[- end ]]
</script>
[[ range .Fields ]]
<Field label="[[ .Label ]]" name="[[ .Col ]]" errors={$errors.[[ .Col ]]}[[ if .Description ]] description="[[ .Description ]]"[[ end ]]>
	{#snippet children({ props })}
		[[ indent .Control "\t\t" ]]
	{/snippet}
</Field>
[[- end ]]
`
