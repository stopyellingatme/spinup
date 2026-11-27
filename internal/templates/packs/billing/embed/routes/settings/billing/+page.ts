import { error } from '@sveltejs/kit';
import { requireUser } from '#lib/auth.js';
import { BILLING_DEP, getBilling } from '#lib/billing.js';
import type { PageLoad } from './$types';

// The guard runs before the read. The Go API checks the session on every call. The sync of a
// Checkout session is a write, so the page component runs it, not this load. A sync invalidates
// BILLING_DEP to read the entitlement again.
export const load: PageLoad = async ({ fetch, parent, url, depends }) => {
	depends(BILLING_DEP);
	const { user } = await parent();
	requireUser(user, url);
	const result = await getBilling(fetch);
	if (!result.ok) {
		error(result.status, result.errors.form ?? Object.values(result.errors.fields).join(' '));
	}
	return { billing: result.data };
};
