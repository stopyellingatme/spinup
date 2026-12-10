import { error } from '@sveltejs/kit';
import { api } from '#lib/api/client.js';
import { requireUser } from '#lib/auth.js';
import { observedFetch } from '#lib/session-watch.js';
import { RESOURCE_DEP, unreachable } from '../../form';
import type { PageLoad } from './$types';

export const load: PageLoad = async ({ fetch, parent, url, params, depends }) => {
	depends(RESOURCE_DEP);
	const { user } = await parent();
	requireUser(user, url);
	const id = Number(params.id);
	if (!Number.isSafeInteger(id) || id < 1) error(400, 'Invalid record ID. Try: use a positive whole number.');
	const cursor = url.searchParams.get('before_id');
	const before = cursor === null ? undefined : Number(cursor);
	if (before !== undefined && (!Number.isSafeInteger(before) || before < 1)) {
		error(422, 'Invalid history cursor. Try: open the newest events.');
	}
	const { data, response } = await api
		.GET('/api/announcements/{id}/history', {
			fetch: observedFetch(fetch),
			params: { path: { id }, query: { limit: 50, before_id: before } }
		})
		.catch((err: unknown): never => {
			console.error('announcements: the history read failed:', err);
			error(503, unreachable);
		});
	if (!data) error(response.status, 'Cannot read history. Try: retry the request.');
	const events = data.items;
	return { id, events, nextBeforeID: events.length === 50 ? events[events.length - 1].id : null };
};
