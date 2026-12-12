// Managed by spinup: `spinup upgrade` keeps this file current.
// The tests of lib/apikeys.ts: the answers of the key endpoints, the requests of the six calls,
// the create input with its role, and the pending key of each form. No helper writes to the console.
import { afterEach, beforeEach, describe, expect, it, vi, type MockInstance } from 'vitest';
import { createSchema } from '../routes/settings/api-keys/schema';
import {
	adminRevokeKey,
	createKey,
	listAccounts,
	listKeys,
	pendingKey,
	rawCreateInput,
	revokeKey,
	setPlan
} from './apikeys.js';

const mocks = vi.hoisted(() => ({ observed: 0 }));
vi.mock('#lib/session-watch.js', () => ({
	observedFetch: (fetch: typeof globalThis.fetch) => {
		mocks.observed++;
		return fetch;
	}
}));

type Fetch = typeof globalThis.fetch;
type Sent = { url: string; method: string; body: string | undefined };

const key = {
	id: 7,
	name: 'ci',
	scope: 'read',
	role: 'staff',
	maker_email: 'ada@example.com',
	mine: true,
	display: 'key_abc',
	created_at: '2026-11-27T10:00:00Z',
	last_used_at: null,
	expires_at: null
};
const secret = 'key_0123456789abcdefghijklmnopqrstuvwxyzABCDEFG';

function json(status: number, body: unknown): Response {
	return new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } });
}

// fake answers each request with the response of answer and records it.
function fake(answer: () => Response | Promise<Response>): { fetch: Fetch; sent: Sent[] } {
	const sent: Sent[] = [];
	const fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
		sent.push({ url: String(input), method: init?.method ?? 'GET', body: init?.body as string | undefined });
		return answer();
	}) as Fetch;
	return { fetch, sent };
}

const consoleSpies: MockInstance[] = [];

beforeEach(() => {
	mocks.observed = 0;
	for (const name of ['log', 'info', 'warn', 'error', 'debug'] as const) {
		consoleSpies.push(vi.spyOn(console, name).mockImplementation(() => {}));
	}
});

afterEach(() => {
	for (const spy of consoleSpies) {
		expect(spy).not.toHaveBeenCalled();
		spy.mockRestore();
	}
	consoleSpies.length = 0;
});

describe('createKey', () => {
	it('gives the new key and its token', async () => {
		const { fetch, sent } = fake(() => json(201, { key, token: secret }));
		const result = await createKey(fetch, { name: 'ci', scope: 'read' });
		expect(result).toEqual({ ok: true, data: { key, token: secret } });
		expect(sent).toEqual([{ url: '/api/me/keys', method: 'POST', body: '{"name":"ci","scope":"read"}' }]);
		expect(mocks.observed).toBe(1);
	});

	it('sends the expiry only when it is set', async () => {
		const { fetch, sent } = fake(() => json(201, { key, token: secret }));
		await createKey(fetch, { name: 'ci', scope: 'write', expires_in_days: 30 });
		await createKey(fetch, { name: 'ci', scope: 'write', expires_in_days: undefined });
		expect(sent.map((s) => s.body)).toEqual([
			'{"name":"ci","scope":"write","expires_in_days":30}',
			'{"name":"ci","scope":"write"}'
		]);
	});

	it('sends the role only when it is set', async () => {
		const { fetch, sent } = fake(() => json(201, { key, token: secret }));
		await createKey(fetch, { name: 'ci', scope: 'read', role: 'staff' });
		await createKey(fetch, { name: 'ci', scope: 'read', role: '' });
		await createKey(fetch, { name: 'ci', scope: 'read', role: undefined });
		expect(sent.map((s) => s.body)).toEqual([
			'{"name":"ci","scope":"read","role":"staff"}',
			'{"name":"ci","scope":"read"}',
			'{"name":"ci","scope":"read"}'
		]);
	});

	it('maps a field error of a problem document to its field', async () => {
		const { fetch } = fake(() =>
			json(400, {
				detail: 'The request is not valid.',
				errors: [
					{ field: 'name', message: 'Use another name.' },
					{ field: 'name', message: 'A second message.' }
				]
			})
		);
		const result = await createKey(fetch, { name: 'ci', scope: 'read' });
		expect(result).toEqual({ ok: false, status: 400, errors: { fields: { name: 'Use another name.' } } });
	});

	it('uses the detail of a problem document without field errors', async () => {
		const { fetch } = fake(() => json(409, { detail: 'You have 10 keys. Revoke a key first.' }));
		const result = await createKey(fetch, { name: 'ci', scope: 'read' });
		expect(result).toEqual({
			ok: false,
			status: 409,
			errors: { fields: {}, form: 'You have 10 keys. Revoke a key first.' }
		});
	});
});

describe('failures', () => {
	it('gives a 503 result for a transport failure and does not throw', async () => {
		const { fetch } = fake(() => Promise.reject(new TypeError('Failed to fetch')));
		await expect(listKeys(fetch)).resolves.toEqual({
			ok: false,
			status: 503,
			errors: { fields: {}, form: 'The server is not available. Try again later.' }
		});
		await expect(createKey(fetch, { name: 'ci', scope: 'read' })).resolves.toMatchObject({ ok: false, status: 503 });
	});

	it('gives a 502 result for an answer that is not JSON', async () => {
		const { fetch } = fake(() => new Response('<html>proxy page</html>', { status: 200 }));
		const result = await listKeys(fetch);
		expect(result).toEqual({
			ok: false,
			status: 502,
			errors: { fields: {}, form: 'Something went wrong on the server. Try again later.' }
		});
		expect(JSON.stringify(result)).not.toContain('proxy page');
	});

	it('gives the server text for a 5xx answer other than 503', async () => {
		const { fetch } = fake(() => new Response('upstream down', { status: 502 }));
		const result = await revokeKey(fetch, 7);
		expect(result).toEqual({
			ok: false,
			status: 502,
			errors: { fields: {}, form: 'Something went wrong on the server. Try again later.' }
		});
	});

	it('never puts the token in a message', async () => {
		const { fetch } = fake(() => json(400, { errors: [{ field: 'name', message: 'Use another name.' }] }));
		const result = await createKey(fetch, { name: secret, scope: 'read' });
		expect(JSON.stringify(result)).not.toContain(secret);
	});
});

describe('requests', () => {
	it('sends the method and the relative URL of each call', async () => {
		const { fetch, sent } = fake(() => json(200, { keys: null, usage: null, plans: null, accounts: null }));
		await listKeys(fetch);
		await createKey(fetch, { name: 'ci', scope: 'read' });
		await revokeKey(fetch, 7);
		await listAccounts(fetch);
		await setPlan(fetch, 12, 'pro');
		await adminRevokeKey(fetch, 9);
		expect(sent.map((s) => [s.method, s.url])).toEqual([
			['GET', '/api/me/keys'],
			['POST', '/api/me/keys'],
			['DELETE', '/api/me/keys/7'],
			['GET', '/api/admin/apikeys'],
			['PUT', '/api/admin/apikeys/tenants/12/plan'],
			['DELETE', '/api/admin/apikeys/keys/9']
		]);
		expect(sent[4].body).toBe('{"plan":"pro"}');
		expect(mocks.observed).toBe(6);
	});

	it('gives an empty answer for a 204', async () => {
		const { fetch } = fake(() => new Response(null, { status: 204 }));
		await expect(adminRevokeKey(fetch, 9)).resolves.toEqual({ ok: true, data: undefined });
	});

	it('turns null lists into empty lists', async () => {
		const { fetch } = fake(() =>
			json(200, {
				plan: { name: 'free', per_minute: 60, per_day: 1000 },
				max_keys: 10,
				today: 0,
				keys: null,
				usage: null,
				assignable_roles: null,
				default_plan: 'free',
				plans: null,
				accounts: [{ tenant_id: 12, name: 'Ada', plan: 'free', today: 0, keys: null }]
			})
		);
		const keys = await listKeys(fetch);
		expect(keys.ok && keys.data.keys).toEqual([]);
		expect(keys.ok && keys.data.usage).toEqual([]);
		expect(keys.ok && keys.data.assignable_roles).toEqual([]);
		const accounts = await listAccounts(fetch);
		expect(accounts.ok && accounts.data.plans).toEqual([]);
		expect(accounts.ok && accounts.data.accounts[0].keys).toEqual([]);
	});
});

describe('rawCreateInput', () => {
	it('leaves an empty expiry out', () => {
		expect(rawCreateInput('  ci  ', 'read', '  ')).toEqual({ name: 'ci', scope: 'read' });
		expect('expires_in_days' in rawCreateInput('ci', 'read', '')).toBe(false);
		expect(createSchema.safeParse(rawCreateInput('ci', 'read', '')).success).toBe(true);
	});

	it('converts a numeric expiry', () => {
		expect(rawCreateInput('ci', 'write', '30')).toEqual({ name: 'ci', scope: 'write', expires_in_days: 30 });
		const parsed = createSchema.safeParse(rawCreateInput('ci', 'write', '30'));
		expect(parsed.success && parsed.data).toEqual({ name: 'ci', scope: 'write', expires_in_days: 30 });
	});

	it('leaves an empty role out, and keeps a chosen role', () => {
		expect('role' in rawCreateInput('ci', 'read', '', '  ')).toBe(false);
		expect(rawCreateInput('ci', 'read', '', 'staff')).toEqual({ name: 'ci', scope: 'read', role: 'staff' });
		const parsed = createSchema.safeParse(rawCreateInput('ci', 'read', '', 'staff'));
		expect(parsed.success && parsed.data).toEqual({ name: 'ci', scope: 'read', role: 'staff' });
	});

	it('gives NaN for a text expiry, and the schema rejects it', () => {
		const input = rawCreateInput('ci', 'read', 'abc');
		expect(Number.isNaN(input.expires_in_days)).toBe(true);
		const parsed = createSchema.safeParse(input);
		expect(parsed.success).toBe(false);
		expect(parsed.error?.issues[0]).toMatchObject({
			path: ['expires_in_days'],
			message: 'Use a whole number from 1 to 365.'
		});
	});
});

describe('pendingKey', () => {
	it('gives the create form one key', () => {
		expect(pendingKey('create')).toBe(pendingKey('create', 'anything'));
	});

	it('gives each revoke the key of its key id', () => {
		expect(pendingKey('revoke', 7)).not.toBe(pendingKey('revoke', 8));
		expect(pendingKey('revoke', 7)).not.toBe(pendingKey('adminRevoke', 7));
	});

	it('gives the plan writes of one tenant one key', () => {
		expect(pendingKey('plan', 12)).toBe(pendingKey('plan', '12'));
		expect(pendingKey('plan', 12)).not.toBe(pendingKey('plan', 13));
	});
});
