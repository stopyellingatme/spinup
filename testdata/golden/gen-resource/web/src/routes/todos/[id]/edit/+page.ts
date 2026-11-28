import { RESOURCE_DEP, getItem } from '../../form';
import type { PageLoad } from './$types';

export const load: PageLoad = async ({ fetch, params, depends }) => {
	depends(RESOURCE_DEP);
	return { item: await getItem(fetch, params.id) };
};
