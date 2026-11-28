import { error } from '@sveltejs/kit';
import { listPlans } from '#lib/billing.js';
import type { PageLoad } from './$types';

// The pricing page is public. The Go API answers 503 when Stripe is not configured, and the error
// page shows its text. The page reads data.user of the root load to pick the button of each price.
export const load: PageLoad = async ({ fetch }) => {
	const result = await listPlans(fetch);
	if (!result.ok) {
		error(result.status, result.errors.form ?? Object.values(result.errors.fields).join(' '));
	}
	return { plans: result.data.plans };
};
