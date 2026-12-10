import { error } from '@sveltejs/kit';
import { requireRole } from '#lib/auth.js';
import { ADMIN_APIKEYS_DEP, listAccounts } from '#lib/apikeys.js';
import { adminRole } from '#lib/apikeys.gen.js';
import type { PageLoad } from './$types';

// The guard runs before the admin read: only the admin role of spinup.toml opens this page. The Go
// API checks the operator mark on every call. A write invalidates ADMIN_APIKEYS_DEP to read the list again.
export const load: PageLoad = async ({ fetch, parent, url, depends }) => {
	depends(ADMIN_APIKEYS_DEP);
	const { user } = await parent();
	requireRole(user, url, adminRole);
	const result = await listAccounts(fetch);
	if (!result.ok) {
		error(result.status, result.errors.form ?? Object.values(result.errors.fields).join(' '));
	}
	return { admin: result.data };
};
