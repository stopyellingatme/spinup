import { error } from '@sveltejs/kit';
import { requireOperator } from '#lib/auth.js';
import { ADMIN_APIKEYS_DEP, listAccounts } from '#lib/apikeys.js';
import type { PageLoad } from './$types';

// The guard runs before the admin read: only an operator opens this page (ADR 0043 section 14.3).
// The Go API checks the operator mark on every call. A write invalidates ADMIN_APIKEYS_DEP to read the list again.
export const load: PageLoad = async ({ fetch, parent, url, depends }) => {
	depends(ADMIN_APIKEYS_DEP);
	const { user } = await parent();
	requireOperator(user, url);
	const result = await listAccounts(fetch);
	if (!result.ok) {
		error(result.status, result.errors.form ?? Object.values(result.errors.fields).join(' '));
	}
	return { admin: result.data };
};
