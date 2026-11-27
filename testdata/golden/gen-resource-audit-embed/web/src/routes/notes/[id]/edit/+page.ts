import { requireRole } from '#lib/auth.js';
import { RESOURCE_DEP, getItem } from '../../form';
import type { PageLoad } from './$types';

export const load: PageLoad = async ({ fetch, params, parent, url, depends }) => {
	depends(RESOURCE_DEP);
	const { user } = await parent();
	requireRole(user, url, 'manager', 'staff');
	return { item: await getItem(fetch, params.id) };
};
