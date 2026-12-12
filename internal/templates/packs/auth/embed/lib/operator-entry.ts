// Managed by spinup: `spinup upgrade` keeps this file current.
import { observedFetch } from '#lib/session-watch.js';

export type OperatorEntry = {
	id: number;
	tenant_id: number;
	tenant_name: string;
	expires_at: string;
	write_until: string | null;
};

export function entryBanner(entry: OperatorEntry | null, now: Date) {
	if (!entry) return null;
	const until = entry.write_until ? new Date(entry.write_until) : null;
	const clock = until ? `${String(until.getHours()).padStart(2, '0')}:${String(until.getMinutes()).padStart(2, '0')}` : '';
	return {
		text: `Operator view of ${entry.tenant_name}`,
		mode: until && until > now ? `write until ${clock}` : 'read only',
		minutes: Math.max(0, Math.ceil((Date.parse(entry.expires_at) - now.getTime()) / 60000))
	};
}

export type EntryResult = { ok: true } | { ok: false; message: string };

// The browser stores the renewed cookie. A caller discards the old document after entry or exit.
export async function changeEntry(
	fetch: typeof globalThis.fetch,
	path: `/api/admin/${string}`,
	method: 'POST' | 'DELETE',
	body?: { reason: string; minutes: number }
): Promise<EntryResult> {
	try {
		const res = await observedFetch(fetch)(path, {
			method, credentials: 'same-origin',
			headers: { accept: 'application/json', ...(body ? { 'content-type': 'application/json' } : {}) },
			body: body ? JSON.stringify(body) : undefined
		});
		if (res.ok) return { ok: true };
		const problem = await res.json().catch(() => null);
		const detail = typeof problem?.detail === 'string' ? problem.detail : `The request failed with status ${res.status}.`;
		const fields = Array.isArray(problem?.errors) ? problem.errors.flatMap((e: { message?: unknown }) => typeof e.message === 'string' ? [e.message] : []).join(' ') : '';
		return { ok: false, message: `${detail}${fields ? ` ${fields}` : ''}\nTry: check the reason and the minutes, then retry.` };
	} catch {
		return { ok: false, message: 'The request failed because the API could not be reached.\nTry: check the connection, then retry.' };
	}
}
