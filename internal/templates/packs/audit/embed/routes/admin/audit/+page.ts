import { error } from '@sveltejs/kit';
import { requireOperator } from '#lib/auth.js';
import { observedFetch } from '#lib/session-watch.js';
import type { PageLoad } from './$types';

type AuditEvent = {
	id: number; occurred_at: string; tenant_id?: number; table_name: string; record_id: string; action: string;
	actor: { email?: string; role?: string; reason?: string }; changes: unknown;
};

export const load: PageLoad = async ({ fetch, parent, url }) => {
	const { user } = await parent();
	requireOperator(user, url);
	const query = new URLSearchParams();
	for (const key of ['tenant_id', 'table', 'record_id', 'action', 'actor_email', 'since', 'until', 'limit', 'offset']) {
		const value = url.searchParams.get(key);
		if (value) query.set(key, value);
	}
	const res = await observedFetch(fetch)(`/api/admin/audit?${query}`, {
		credentials: 'same-origin', headers: { accept: 'application/json' }
	}).catch(() => null);
	if (!res?.ok) {
		const problem = await res?.json().catch(() => null);
		error(res?.status ?? 503, `${problem?.detail ?? 'The audit list could not be read because the API failed.'}\nTry: check the filters and retry.`);
	}
	const { events } = await res.json() as { events: AuditEvent[] };
	const offset = Number(query.get('offset') ?? 0);
	const limit = Number(query.get('limit') || 50) || 50;
	const link = (value: number) => {
		const next = new URLSearchParams(query);
		next.set('offset', String(value));
		return `?${next}`;
	};
	return {
		events, query: Object.fromEntries(query),
		previous: offset > 0 ? link(Math.max(0, offset - limit)) : null,
		next: events.length === limit && offset + limit <= 10000 ? link(offset + limit) : null
	};
};
