// Managed by spinup: `spinup upgrade` keeps this file current.
// The tests of lib/billing.ts: the requests of the five calls, the answers of the billing
// endpoints, the root read, and the Stripe redirect. Only loadBilling writes to the console.
import { afterEach, beforeEach, describe, expect, it, vi, type MockInstance } from 'vitest';
import {
	BILLING_DEP,
	checkout,
	getBilling,
	listPlans,
	loadBilling,
	portal,
	redirectTo,
	syncBilling
} from './billing.js';

const mocks = vi.hoisted(() => ({ observed: 0 }));
vi.mock('#lib/session-watch.js', () => ({
	observedFetch: (fetch: typeof globalThis.fetch) => {
		mocks.observed++;
		return fetch;
	}
}));

type Fetch = typeof globalThis.fetch;
type Sent = { url: string; method: string; body: string | undefined };

const summary = {
	plan: 'pro',
	features: ['export'],
	status: 'active',
	current_period_end: '2026-12-27T00:00:00Z',
	cancel_at_period_end: false,
	has_customer: true,
	can_manage: true
};
const price = {
	lookup_key: 'pro_monthly',
	currency: 'usd',
	unit_amount: 1900,
	interval: 'month',
	interval_count: 1,
	usage_type: 'licensed',
	product_name: 'Pro'
};
const checkoutURL = 'https://checkout.stripe.com/c/pay/cs_test_1';
const portalURL = 'https://billing.stripe.com/p/session/bps_1';

function json(status: number, body: unknown): Response {
	return new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } });
}

function problem(status: number, detail: string): Response {
	return new Response(JSON.stringify({ title: 'Error', status, detail }), {
		status,
		headers: { 'content-type': 'application/problem+json' }
	});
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

const consoleSpies: Partial<Record<'log' | 'info' | 'warn' | 'error' | 'debug', MockInstance>> = {};

beforeEach(() => {
	mocks.observed = 0;
	for (const name of ['log', 'info', 'warn', 'error', 'debug'] as const) {
		consoleSpies[name] = vi.spyOn(console, name).mockImplementation(() => {});
	}
});

afterEach(() => {
	for (const name of ['log', 'info', 'error', 'debug'] as const) {
		expect(consoleSpies[name]).not.toHaveBeenCalled();
	}
	vi.restoreAllMocks();
	vi.unstubAllGlobals();
});

describe('requests', () => {
	it('reads the entitlement', async () => {
		const { fetch, sent } = fake(() => json(200, { ...summary, features: null }));
		const result = await getBilling(fetch);
		expect(result).toEqual({ ok: true, data: { ...summary, features: [] } });
		expect(sent).toEqual([{ url: '/api/me/billing', method: 'GET', body: undefined }]);
		expect(mocks.observed).toBe(1);
	});

	it('shows no billing action without can_manage', async () => {
		// JSON leaves out a field with the value undefined.
		const { fetch } = fake(() => json(200, { ...summary, can_manage: undefined }));
		expect(await getBilling(fetch)).toEqual({ ok: true, data: { ...summary, can_manage: false } });
	});

	it('reads the plans and normalizes empty lists', async () => {
		const { fetch, sent } = fake(() =>
			json(200, { plans: [{ name: 'pro', features: null, prices: [price] }, { name: 'free', features: [], prices: null }] })
		);
		const result = await listPlans(fetch);
		expect(result).toEqual({
			ok: true,
			data: {
				plans: [
					{ name: 'pro', features: [], prices: [price] },
					{ name: 'free', features: [], prices: [] }
				]
			}
		});
		expect(sent).toEqual([{ url: '/api/billing/plans', method: 'GET', body: undefined }]);
	});

	it('posts only the lookup key of the price to checkout', async () => {
		const { fetch, sent } = fake(() => json(200, { url: checkoutURL }));
		const result = await checkout(fetch, 'pro_monthly');
		expect(result).toEqual({ ok: true, data: { url: checkoutURL } });
		expect(sent).toEqual([{ url: '/api/me/billing/checkout', method: 'POST', body: '{"price":"pro_monthly"}' }]);
	});

	it('posts no body to the portal', async () => {
		const { fetch, sent } = fake(() => json(200, { url: portalURL }));
		const result = await portal(fetch);
		expect(result).toEqual({ ok: true, data: { url: portalURL } });
		expect(sent).toEqual([{ url: '/api/me/billing/portal', method: 'POST', body: undefined }]);
	});

	it('posts the session id to the sync', async () => {
		const { fetch, sent } = fake(() => json(200, summary));
		const result = await syncBilling(fetch, 'cs_test_1');
		expect(result).toEqual({ ok: true, data: summary });
		expect(sent).toEqual([{ url: '/api/me/billing/sync', method: 'POST', body: '{"session_id":"cs_test_1"}' }]);
	});

	it('exports the dependency key of the billing reads', () => {
		expect(BILLING_DEP).toBe('app:billing');
	});
});

describe('answers', () => {
	it('gives the detail of a 503 plans answer', async () => {
		const detail = 'Billing is not configured on this server. Try: set STRIPE_SECRET_KEY.';
		const { fetch } = fake(() => problem(503, detail));
		expect(await listPlans(fetch)).toEqual({ ok: false, status: 503, errors: { fields: {}, form: detail } });
	});

	it('gives the detail of a 409 portal answer', async () => {
		const detail = 'You have no billing account yet. Try: subscribe to a plan on /pricing first.';
		const { fetch } = fake(() => problem(409, detail));
		expect(await portal(fetch)).toEqual({ ok: false, status: 409, errors: { fields: {}, form: detail } });
	});

	it('maps a field error of a problem document to its field', async () => {
		const { fetch } = fake(() =>
			json(400, { detail: 'The request is not valid.', errors: [{ field: 'price', message: 'Select an available price.' }] })
		);
		expect(await checkout(fetch, 'nope')).toEqual({
			ok: false,
			status: 400,
			errors: { fields: { price: 'Select an available price.' } }
		});
	});

	it('hides the body of a server error', async () => {
		const { fetch } = fake(() => problem(500, 'pq: secret detail'));
		expect(await syncBilling(fetch, 'cs_test_1')).toEqual({
			ok: false,
			status: 500,
			errors: { fields: {}, form: 'Something went wrong on the server. Try again later.' }
		});
	});

	it('gives a 502 result for an answer that is not JSON', async () => {
		const { fetch } = fake(() => new Response('<html></html>', { status: 200 }));
		const result = await getBilling(fetch);
		expect(result).toMatchObject({ ok: false, status: 502 });
	});

	it('gives a 503 result for a transport failure and does not throw', async () => {
		const fetch = (async () => {
			throw new TypeError('Failed to fetch');
		}) as Fetch;
		for (const result of [await getBilling(fetch), await checkout(fetch, 'pro_monthly'), await syncBilling(fetch, 'cs_test_1')]) {
			expect(result).toEqual({
				ok: false,
				status: 503,
				errors: { fields: {}, form: 'The server is not available. Try again later.' }
			});
		}
		expect(consoleSpies.warn).not.toHaveBeenCalled();
	});
});

describe('loadBilling', () => {
	it('gives the entitlement and does not warn', async () => {
		const { fetch } = fake(() => json(200, summary));
		expect(await loadBilling(fetch)).toEqual(summary);
		expect(consoleSpies.warn).not.toHaveBeenCalled();
	});

	it('gives null and warns once for a failed read', async () => {
		const { fetch } = fake(() => problem(500, 'boom'));
		expect(await loadBilling(fetch)).toBeNull();
		expect(consoleSpies.warn).toHaveBeenCalledTimes(1);
		expect(consoleSpies.warn).toHaveBeenCalledWith('billing: the account cannot be read');
	});

	it('gives null and warns once for a transport failure', async () => {
		const fetch = (async () => {
			throw new TypeError('Failed to fetch');
		}) as Fetch;
		await expect(loadBilling(fetch)).resolves.toBeNull();
		expect(consoleSpies.warn).toHaveBeenCalledTimes(1);
		expect(consoleSpies.warn).toHaveBeenCalledWith('billing: the account cannot be read');
	});
});

describe('redirectTo', () => {
	let assign: MockInstance<(url: string) => void>;

	beforeEach(() => {
		assign = vi.fn<(url: string) => void>();
		vi.stubGlobal('window', { location: { assign } });
	});

	it('opens an https: address', () => {
		expect(redirectTo(checkoutURL)).toBe(true);
		expect(assign).toHaveBeenCalledTimes(1);
		expect(assign).toHaveBeenCalledWith(checkoutURL);
	});

	it('refuses a javascript: address', () => {
		expect(redirectTo('javascript:alert(1)')).toBe(false);
		expect(assign).not.toHaveBeenCalled();
	});

	it('refuses a string that is not an address', () => {
		expect(() => redirectTo('not a url')).not.toThrow();
		expect(redirectTo('not a url')).toBe(false);
		expect(assign).not.toHaveBeenCalled();
	});
});
