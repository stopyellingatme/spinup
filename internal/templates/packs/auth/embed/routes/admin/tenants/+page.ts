import { error } from '@sveltejs/kit';
import { requireOperator } from '#lib/auth.js';
import { observedFetch } from '#lib/session-watch.js';
import type { PageLoad } from './$types';

export type TenantRow = {
	id: number;
	name: string;
	state: 'active' | 'marked' | 'removing';
	members: number;
	plan: string | null;
	created_at: string;
	delete_after: string | null;
};

export const load: PageLoad = async ({ fetch, parent, url }) => {
	const { user } = await parent();
	requireOperator(user, url);
	const query = new URLSearchParams();
	for (const key of ['q', 'state', 'after', 'limit']) {
		const value = url.searchParams.get(key);
		if (value) query.set(key, value);
	}
	const res = await observedFetch(fetch)(`/api/admin/tenants?${query}`, {
		credentials: 'same-origin', headers: { accept: 'application/json' }
	}).catch(() => null);
	if (!res?.ok) {
		const problem = await res?.json().catch(() => null);
		error(res?.status ?? 503, `${problem?.detail ?? 'The tenant list could not be read because the API failed.'}\nTry: check the filters and retry.`);
	}
	const list = await res.json() as { tenants: TenantRow[]; next: number | null; entry: boolean };
	const next = new URLSearchParams(query);
	if (list.next !== null) next.set('after', String(list.next));
	return { list, query: Object.fromEntries(query), next: list.next !== null ? `?${next}` : null };
};
