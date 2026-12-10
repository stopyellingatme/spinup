import { error, redirect } from '@sveltejs/kit';
import { api } from '#lib/api/client.js';
import { requireUser } from '#lib/auth.js';
import { observedFetch } from '#lib/session-watch.js';
import { RESOURCE_DEP, unreachable } from './form';
import { problemMessage } from './schema';
import type { PageLoad } from './$types';

/** The number of announcements on one page of the list. */
const perPage = 20;

// pageNumber reads ?page=. A missing or invalid value is the first page.
function pageNumber(value: string | null): number {
	const n = Number(value);
	return Number.isSafeInteger(n) && n > 0 ? n : 1;
}

export const load: PageLoad = async ({ fetch, parent, url, depends }) => {
	depends(RESOURCE_DEP);
	const { user } = await parent();
	requireUser(user, url);
	const page = pageNumber(url.searchParams.get('page'));
	const { data, error: problem, response } = await api
		.GET('/api/announcements', {
			fetch: observedFetch(fetch),
			params: { query: { limit: perPage, offset: (page - 1) * perPage } }
		})
		.catch((err: unknown): never => {
			console.error('announcements: the list read failed:', err);
			error(503, unreachable);
		});
	if (!data) error(response.status, problemMessage(problem, response.status));
	const pages = Math.max(1, Math.ceil(data.total / perPage));
	if (page > pages) {
		// The page is past the end, for example after a delete: show the last page.
		const last = new URL(url);
		last.searchParams.set('page', String(pages));
		redirect(303, last.pathname + last.search);
	}
	return { items: data.items, total: data.total, page, perPage };
};
