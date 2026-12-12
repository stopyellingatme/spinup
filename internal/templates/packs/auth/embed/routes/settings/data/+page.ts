import { error } from '@sveltejs/kit';
import { requireRole } from '#lib/auth.js';
import { lifecycleAdminRole, type ExportItem } from '#lib/tenant-lifecycle.js';
import { observedFetch } from '#lib/session-watch.js';
import type { PageLoad } from './$types';

export const load: PageLoad = async ({ fetch, parent, url }) => {
	const { user, tenant, entry } = await parent();
	requireRole(user, url, lifecycleAdminRole);
	if (entry) error(403, 'An operator entry cannot manage tenant data.\nTry: exit the entry and use the operator list.');
	const res = await observedFetch(fetch)('/api/tenant/exports', { credentials: 'same-origin', headers: { accept: 'application/json' } }).catch(() => null);
	if (!res?.ok) {
		const problem = await res?.json().catch(() => null);
		const detail = typeof problem?.detail === 'string' ? problem.detail : 'The export list could not be read because the API failed.\nTry: reload the page.';
		error(res?.status ?? 503, detail);
	}
	return { tenant, exports: await res.json() as ExportItem[] };
};
