import { error } from '@sveltejs/kit';
import { requireUser } from '#lib/auth.js';
import { APIKEYS_DEP, listKeys } from '#lib/apikeys.js';
import type { PageLoad } from './$types';

// The guard runs before the read: a signed-out visitor goes to sign-in. The Go API checks the
// session again on every call. A create or a revoke invalidates APIKEYS_DEP to read the keys again.
// The load never returns a token: the page keeps the one-time token in component state only.
export const load: PageLoad = async ({ fetch, parent, url, depends }) => {
	depends(APIKEYS_DEP);
	const { user } = await parent();
	requireUser(user, url);
	const result = await listKeys(fetch);
	if (!result.ok) {
		error(result.status, result.errors.form ?? Object.values(result.errors.fields).join(' '));
	}
	return { overview: result.data };
};
