import { error } from '@sveltejs/kit';
import { requireOperator } from '#lib/auth.js';
import { WEBHOOKS_ADMIN_DEP, listEvents, readFilter } from '#lib/webhooks-admin.js';
import type { PageLoad } from './$types';

// The guard runs before the admin read: only an operator opens this page (ADR 0043 section 14.3).
// The Go API checks the operator mark on every call. A replay invalidates WEBHOOKS_ADMIN_DEP to read
// the list again. The filter comes from the query of the page URL.
export const load: PageLoad = async ({ fetch, parent, url, depends }) => {
	depends(WEBHOOKS_ADMIN_DEP);
	const { user } = await parent();
	requireOperator(user, url);
	const { filter, problems } = readFilter(url.searchParams);
	const result = await listEvents(fetch, filter);
	if (!result.ok) {
		error(result.status, result.message);
	}
	return { page: result.data, filter, problems };
};
