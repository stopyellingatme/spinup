import { observedFetch } from '#lib/session-watch.js';

// Match [auth] admin_role when the app uses another role.
export const lifecycleAdminRole = 'manager';
export type TenantState = 'active' | 'marked' | 'removing';

export function removalBanner(state: TenantState, after: string | null, role: string, admin: string) {
	if (state !== 'marked' || !after || !Number.isFinite(Date.parse(after))) return null;
	return { text: `This tenant is marked for removal on ${new Date(after).toISOString().slice(0, 10)}.`, cancel: role === admin };
}

export function canMark(name: string, typed: string, reason: string): boolean {
	const length = Array.from(reason.trim()).length;
	return name.length > 0 && typed === name && length >= 10 && length <= 500;
}

export type ExportItem = { id: number; state: string; size: number | null; created_at: string; expires_at: string; error: string | null };
export type LifecycleResult = { ok: true } | { ok: false; message: string };

export async function lifecycleRequest(
	fetch: typeof globalThis.fetch, path: string, method: 'POST' | 'DELETE', body?: unknown
): Promise<LifecycleResult> {
	try {
		const res = await observedFetch(fetch)(path, {
			method, credentials: 'same-origin', headers: { accept: 'application/json', ...(body ? { 'content-type': 'application/json' } : {}) },
			body: body ? JSON.stringify(body) : undefined
		});
		if (res.ok) return { ok: true };
		const problem = await res.json().catch(() => null);
		const detail = typeof problem?.detail === 'string' ? problem.detail : `The request failed with status ${res.status}.`;
		const fields = Array.isArray(problem?.errors) ? problem.errors.flatMap((e: { message?: unknown }) => typeof e.message === 'string' ? [e.message] : []) : [];
		const message = [detail, ...fields].join('\n');
		return { ok: false, message: message.includes('Try:') ? message : `${message}\nTry: check the request and retry.` };
	} catch {
		return { ok: false, message: 'The request failed because the API could not be reached.\nTry: check the connection and retry.' };
	}
}
