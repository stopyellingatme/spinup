import { afterEach, describe, expect, it, vi } from 'vitest';
import { entryBanner, type OperatorEntry } from './operator-entry.js';

vi.mock('#lib/nav.gen.js', () => ({ home: '/' }));

const now = new Date('2026-12-01T10:00:00Z');
const entry: OperatorEntry = {
	id: 41, tenant_id: 7, tenant_name: 'Example Team',
	expires_at: '2026-12-01T10:30:00Z', write_until: null
};

afterEach(() => { vi.unstubAllGlobals(); vi.restoreAllMocks(); });

describe('the operator banner', () => {
	it('shows the tenant, read mode, and remaining minutes', () => {
		expect(entryBanner(entry, now)).toEqual({ text: 'Operator view of Example Team', mode: 'read only', minutes: 30 });
	});
	it('shows the write end in local time', () => {
		const until = new Date('2026-12-01T10:15:00Z');
		const clock = `${String(until.getHours()).padStart(2, '0')}:${String(until.getMinutes()).padStart(2, '0')}`;
		expect(entryBanner({ ...entry, write_until: until.toISOString() }, now)).toEqual({
			text: 'Operator view of Example Team', mode: `write until ${clock}`, minutes: 30
		});
	});
	it('rounds remaining minutes up and never below zero', () => {
		expect(entryBanner(entry, new Date('2026-12-01T10:29:01Z'))?.minutes).toBe(1);
		expect(entryBanner(entry, new Date('2026-12-01T10:31:00Z'))?.minutes).toBe(0);
	});
	it('returns to read mode when the write period ends', () => {
		expect(entryBanner({ ...entry, write_until: now.toISOString() }, now)?.mode).toBe('read only');
	});
	it('has no banner outside an entry', () => { expect(entryBanner(null, now)).toBeNull(); });
});

describe('the entry identity', () => {
	it('leaves the session when only the entry ID changes', async () => {
		vi.resetModules();
		const replace = vi.fn();
		vi.stubGlobal('window', { location: { replace } });
		const { readSession, session } = await import('./session.svelte.js');
		let active = entry;
		const fetch = vi.fn(async (path) => Response.json(String(path) === '/api/session' ? {
			user: { id: 9, email: 'operator@example.com', role: 'admin', tenant_id: 7, operator: false },
			tenant: { id: 7, name: 'Example Team', personal: false }, tenants: [], entry: active
		} : { flags: {} })) as typeof globalThis.fetch;
		await readSession(fetch);
		expect(session.data.entry).toEqual(entry);
		active = { ...entry, id: 42 };
		void readSession(fetch);
		await vi.waitFor(() => expect(replace).toHaveBeenCalledWith('/'));
		expect(session.changingUser).toBe(true);
		expect(session.data.entry).toBeNull();
	});
});
