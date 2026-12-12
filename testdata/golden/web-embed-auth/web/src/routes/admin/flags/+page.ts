import { error } from '@sveltejs/kit';
import { requireOperator } from '#lib/auth.js';
import { FLAGS_ADMIN_DEP, listFlags } from '#lib/flags-admin.js';
import type { PageLoad } from './$types';

// The guard runs before the admin read: only an operator opens this page (ADR 0043 section 14.3).
// The Go API checks the operator mark on every call. A save invalidates FLAGS_ADMIN_DEP to read the list again.
export const load: PageLoad = async ({ fetch, parent, url, depends }) => {
	depends(FLAGS_ADMIN_DEP);
	const { user } = await parent();
	requireOperator(user, url);
	const result = await listFlags(fetch);
	if (!result.ok) {
		error(result.status, result.errors.form ?? Object.values(result.errors.fields).join(' '));
	}
	return { admin: result.data };
};
