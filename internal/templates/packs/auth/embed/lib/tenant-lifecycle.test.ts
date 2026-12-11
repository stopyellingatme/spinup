import { describe, expect, it, vi } from 'vitest';
import { canMark, removalBanner, lifecycleRequest } from './tenant-lifecycle.js';

vi.mock('#lib/nav.gen.js', () => ({ home: '/' }));

describe('tenant removal', () => {
	it('shows the UTC date and the banner to every member', () => {
		expect(removalBanner('marked', '2026-12-25T01:00:00+02:00', 'member', 'admin')).toEqual({
			text: 'This tenant is marked for removal on 2026-12-24.', cancel: false
		});
		expect(removalBanner('active', null, 'admin', 'admin')).toBeNull();
	});
	it('permits only the admin to cancel', () => {
		expect(removalBanner('marked', '2026-12-24T00:00:00Z', 'admin', 'admin')?.cancel).toBe(true);
		expect(removalBanner('marked', '2026-12-24T00:00:00Z', 'member', 'admin')?.cancel).toBe(false);
	});
	it('requires the exact name before it enables the delete button', () => {
		expect(canMark('Tenant A', '', 'Synthetic reason')).toBe(false);
		expect(canMark('Tenant A', 'Tenant A ', 'Synthetic reason')).toBe(false);
		expect(canMark('Tenant A', 'Tenant A', 'Synthetic reason')).toBe(true);
		expect(canMark('Tenant A', 'Tenant A', 'short')).toBe(false);
	});
	it('preserves the API error and its recovery instruction', async () => {
		const detail = 'The subscription renews.\nTry: cancel the subscription first.';
		const fetch = async () => new Response(JSON.stringify({ detail }), { status: 409 });
		expect(await lifecycleRequest(fetch, '/api/tenant/delete', 'POST', {})).toEqual({ ok: false, message: detail });
	});
});


describe('the session removal state', () => {
	it('preserves the state and date from the same session response', async () => {
		vi.resetModules();
		const { readSession, session } = await import('./session.svelte.js');
		let marked = true;
		const fetch = async (path: RequestInfo | URL) => Response.json(String(path) === '/api/session' ? {
			user: { id: 9, email: 'admin@example.com', role: 'manager', tenant_id: 7, operator: false },
			tenant: { id: 7, name: 'Tenant A', personal: false }, tenants: [], entry: null,
			tenant_state: marked ? 'marked' : 'active', delete_after: marked ? '2026-12-24T00:00:00Z' : null
		} : { flags: {} });
		await readSession(fetch);
		expect(session.data.tenant_state).toBe('marked');
		expect(session.data.delete_after).toBe('2026-12-24T00:00:00Z');
		marked = false;
		await readSession(fetch);
		expect(session.data.tenant_state).toBe('active');
		expect(session.data.delete_after).toBeNull();
	});
});
