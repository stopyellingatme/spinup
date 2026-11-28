import { requireRole } from '#lib/auth.js';
import type { PageLoad } from './$types';

// The new page reads no data. The guard runs before the form shows. The Go API checks each write.
export const load: PageLoad = async ({ parent, url }) => {
	const { user } = await parent();
	requireRole(user, url, 'manager', 'staff');
};
