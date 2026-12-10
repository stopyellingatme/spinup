import { error } from '@sveltejs/kit';
import { requireRole } from '#lib/auth.js';
import { connectAdminRole } from '#lib/connect-role.js';
import { CONNECT_DEP, listConnections } from '#lib/connect.js';
import type { PageLoad } from './$types';

// The guard runs before the read: only a user with the admin role of the active tenant opens this
// page (ADR 0049 section 6.3). The Go API checks the role again on every call. A removal
// invalidates CONNECT_DEP to read the list again. The list holds no token.
export const load: PageLoad = async ({ fetch, parent, url, depends }) => {
	depends(CONNECT_DEP);
	const { user } = await parent();
	requireRole(user, url, connectAdminRole);
	const result = await listConnections(fetch);
	if (!result.ok) {
		error(result.status, result.message);
	}
	return { list: result.data };
};
